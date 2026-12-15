# 架构说明

## 1. 架构决策

项目采用模块化单体（Modular Monolith）与依赖倒置的分层设计。当前业务共享同一部署单元、数据库和运行时资源，暂不拆分微服务；模块边界通过包职责和接口约束，而不是通过网络调用建立。

核心约束：

- HTTP、数据库、对象存储和进程编排属于外层适配器，不进入领域规则。
- `domain` 定义业务实体、规则、服务契约和端口；不得依赖 `handler`、`repository`、`runtime`、`filestorage` 等基础设施包。
- `app` 负责跨领域用例编排；不直接操作 GORM、Gin 或 S3 实现。
- `handler` 只负责 HTTP 参数/响应转换；不承载事务、发布、同步等业务流程。
- `main.go` 是组合根，负责创建实现、注入接口并启动服务。

## 2. 模块职责

| 模块 | 职责 | 不应承担 |
|---|---|---|
| `internal/domain/do/entity` | 算法、版本、文件、会话、同步快照等业务对象 | HTTP/GORM 标签以外的传输细节、外部 IO |
| `internal/domain/service` | 领域服务契约 | 具体基础设施实现 |
| `internal/domain/serviceimpl` | 算法与版本生命周期、会话规则、发布补偿 | HTTP 路由和协议编码 |
| `internal/domain/port` | 仓储、运行时、文件存储、同步来源等端口 | GORM/S3/Dapr 具体实现 |
| `internal/app` | Invoke、Sync 等跨服务用例编排 | SQL、HTTP 框架细节 |
| `internal/handler` | HTTP 请求解析、状态码和响应封装 | 直接编排发布或同步流程 |
| `internal/repository/dao` | 数据库连接、表模型和迁移/建表支持 | 业务策略 |
| `internal/repository/gormrepo` | 端口的 GORM 实现、查询与事务 | HTTP 表现层逻辑 |
| `internal/runtime` | 算法进程暂存、启动、健康检查、重启、回收和发布闸门 | 版本业务状态的持久化规则 |
| `internal/filestorage` | S3 兼容对象读写 | 版本生命周期决策 |
| `internal/syncsource` | 中心端同步 API 的 HTTP 客户端 | 离线同步业务编排 |
| `internal/metrics` | 指标采集与暴露 | 业务流程控制 |
| `internal/config` | 配置加载、默认值与启动校验 | 运行期业务状态 |

依赖方向：

```text
handler ──> app ──> domain(service / port / entity)
                       ▲
                       │ implements ports
       repository / runtime / filestorage / syncsource

main.go ──> constructs and wires all modules
```

## 3. 核心用例

### 3.1 版本生命周期与发布

版本状态只允许按 `draft -> released -> archived` 前进；发布失败的补偿是受控的 `released -> draft` 回滚。每个算法最多一个 draft 和一个 active 版本；只有 `released` 版本可以标记为 active。

创建、发布、回滚和归档均在仓储事务中先锁定所属算法行，统一串行化同一算法的生命周期写入。创建草稿时在锁内检查已有 draft；发布时同时校验读取文件清单时的 `revision`，若预检后文件被修改，则拒绝发布并要求重新读取、校验，避免用过期的 `algorithm.yaml` 校验结果发布新文件集。PostgreSQL 部分唯一索引作为额外约束；其他数据库依赖算法行锁和事务内检查。

1. 读取待发布版本并校验状态。
2. 检查 `algorithm.yaml`、启动入口和对应文件是否齐全。
3. 读取当前版本集合，准备变更日志数据。
4. 通过仓储事务锁定算法行，在锁内读取旧 active 版本 ID，并按预检时的文件 `revision` 将目标版本设为 released/active、归档其他非归档版本。仓储返回的旧 active ID 用于失败补偿。
5. Runtime 暂存完成后、启动进程前校验 released 版本；健康检查通过后再次校验，只有版本仍匹配且进程仍存活时才发布 healthy 状态。
6. 启动失败或启动期间版本被替换/归档时，Runtime 回收该进程；发布启动失败时 Service 使用独立恢复 Context 回滚数据库状态，存在旧版本时重新拉起旧版本，否则回收进程。

关键不变量：数据库状态切换由仓储事务完成；进程启动失败必须触发补偿；恢复操作不能依赖可能已经超时的启动 Context。

### 3.2 算法调用

1. 检查 Runtime 实例是否存在，并执行 released 版本闸门。
2. 读取算法元数据（带 TTL 缓存）。
3. 有状态算法解析/创建 Session。
4. 对同一 Session 使用 keyed mutex 串行化，避免算法进程内状态被并发请求交错修改。
5. Session 从仓储读取后再次校验持久化状态；续期通过 `session_id + active + expires_at > now` 条件更新，防止陈旧实体将已关闭或过期会话续活。
5. 转发到算法进程，并注入 Request ID / Session ID。
6. 对响应信封做轻量 JSON 装饰，保留业务 payload 中数字字面量。

锁的作用域是单进程；多副本部署若要求跨副本同 Session 串行化，需要引入分布式协调机制。

### 3.3 中心到离线同步

中心端快照包含算法、全部版本和版本文件元数据，不包含 Session、变更日志和机器本地端口。快照仍在内存中构建并作为单个 JSON 响应返回；版本与文件元数据通过批量仓储查询加载，避免按算法逐次查询。

离线端按算法比较快照，只下载缺失或变化的文件，再通过 `ApplyAlgorithmSnapshot` 原子替换单个算法的数据。单个算法失败会记录到结果，不阻断其他算法。数据替换后清理本地 Session；清理失败会进入 `warnings`，不会被静默忽略。

同步是单向镜像，不传播中心删除操作；整个 Pull 不是一个跨所有算法的大事务，已完成算法会保留，后续 Pull 可继续补齐。

## 4. 并发与超时

- Runtime 启动槽通过原子 CAS 竞争；等待者遵循调用方 Context，并有独立等待上限。
- Runtime 在启动前和健康检查后核对最新 released 版本；健康状态与当前进程存活检查在实例锁内原子化，避免归档/发布竞态导致旧版本残留或迟到的健康状态写入。
- Session 锁按 Session ID 分片管理，并以引用计数清理空闲锁条目。
- Session 解析会复核数据库状态；续期是带状态和过期时间谓词的原子更新。续期降频时仍会执行一次持久化有效性校验。
- 同一实例的 Sync Pull 通过互斥锁拒绝并发全量同步。
- 长耗时启动、回滚、同步和进程清理均应有明确超时边界；恢复操作使用独立 Context。
- 所有后台 goroutine 应有明确退出条件，避免无限轮询或脱离生命周期的任务。

## 5. 测试策略

- 领域服务：用 fake ports 验证状态流转、错误补偿和业务边界。
- 应用层：用 fake repositories/runtime 验证用例编排和调用次数。
- 仓储层：用集成测试验证事务、排序、批量加载和文件关联。
- Runtime：用原子状态和可控 Context 验证并发竞争、取消和超时。
- HTTP 层：验证协议映射和兼容性，不重复测试领域规则。

## 6. 已知边界与后续演进

- 快照仍然是全量内存模型；数据量继续增长时再引入分页/流式协议，并同步演进中心与离线端。
- 本地 keyed mutex 不提供跨实例互斥；多副本部署需评估 Redis/数据库锁或会话分区策略。
- 运行时进程管理属于单机资源编排；若未来需要多节点调度，应先抽象调度端口，再评估拆分服务。
- 生产数据库 schema 应逐步从启动自动建表迁移到显式版本化迁移工具。


## Stateful Session 的扩展边界

同一 Session 的并发调用目前由 App 进程内 keyed mutex 串行化。数据库负责 Session 持久化状态，但不负责跨进程调用锁，也不决定 Runtime 所有权。有状态算法不能仅凭共享数据库就安全地部署为无粘性多副本；必须先解决 Session 到 Runtime 所有者的亲和路由及所有者故障后的状态恢复，或将算法状态外置。设计约束与后续要求见 [`SESSION_SCALING.md`](SESSION_SCALING.md)。


## Session 执行协调边界

Invoke 应用通过 `port.SessionExecutionGuard` 获取同一 Session 的执行临界区。默认实现为 `internal/sessionlock.LocalGuard`，仅提供单进程互斥；应用层不依赖 keyed mutex 的具体实现。多副本部署需要替换该适配器，并配套 Runtime 所有权、租约 fencing 与状态恢复协议，不能仅替换为数据库锁就宣称支持无粘性路由。

## Platform process registration

Each running process claims a row in `platform_instances` and renews its time-bounded lease. The row's owner token plus monotonically increasing generation fences stale processes from renewing or releasing a lease after takeover. The lease manager is infrastructure orchestration and exposes health through the HTTP readiness check.

This registration layer is not a Session scheduler: existing Sessions are not assigned to an instance, and Runtime process state is not migrated or reconstructed. Multi-instance stateful invocation therefore remains unsupported until owner affinity, request routing, and recovery are implemented as one feature.


## Stateful Session ownership

Stateful Session rows are pinned to the platform instance ID and lease generation that created them. The invocation path verifies both the Session owner and the local instance lease before execution, and checks lease health again after waiting for the per-session execution lock. Requests arriving at a different instance are rejected; inter-instance forwarding and Runtime state recovery are not implemented yet.
