# 重构记录与迁移说明

本轮以保持现有 HTTP API 和业务语义为前提，先处理运行时并发、发布补偿和同步查询热点。未改变数据库表结构，也未要求调用方调整请求/响应格式。

## 本轮代码变更

### Runtime 启动竞争

- 将 `Manager.Launch` 的轮询等待从不可取消的 `time.Sleep` 改为 Context 驱动等待。
- 消除 CAS 失败时递归调用 `Launch` 的路径。
- 对等待其他启动的操作设置超时，并区分等待超时与调用方取消。
- 竞争成功后再次检查健康状态，避免在并发启动刚完成时重复启动。

### 发布失败恢复

- 启动期限与恢复期限分离。
- 当启动 Context 已超时时，数据库回滚和进程清理仍可使用独立的恢复期限执行。
- 原有发布成功/失败 API 语义保持不变。

### 同步快照批量加载

- `VersionRepository` 增加 `ListAllByAlgorithms`。
- GORM 实现一次读取多个算法的版本，再批量读取这些版本的文件元数据。
- `Snapshot` 按算法 ID 分组版本，同时保持算法列表原有顺序。
- 对空 ID 列表、空 ID 和重复 ID 做保护。
- 离线同步清理 Session 失败时将错误追加到 `warnings`。

### Invoke 指标可选

- 指标采集器未注入时，调用流程仍可正常运行，不因记录调用计数而触发 nil pointer panic。



### Session 状态校验与原子续期

- `SessionService.Resolve` 不再只信任首次 `Get` 返回的实体；在继续调用算法前，会重新向仓储确认会话仍为 active 且未过期。
- `SessionRepository` 新增 `ValidateActive` 端口，用于检查数据库中的当前状态；会话被其他实例关闭、删除或过期时，不再仅凭陈旧实体继续处理。
- `Touch` 改为带 `status = active` 和 `expires_at > now` 谓词的条件更新；并发关闭或过期后，旧请求不能把会话重新续活。
- 保留 `touchInterval` 降低续期写入频率；降频期间仍执行有效性查询。
- 仓储集成测试增加过期会话续期拒绝用例，Service 测试增加持久化状态失效用例。

### Runtime 与 Version 状态一致性

- Runtime 在暂存完成、启动进程前检查一次最新 released 版本，避免明显过期的暂存结果被启动。
- 健康检查通过后再次查询最新 released 版本，覆盖“启动前检查完成、进程创建前版本被归档/替换”的竞态窗口。
- 健康状态只在二次版本校验成功后发布，并在实例锁内确认当前进程仍存在且未进入 stopping 状态，避免进程退出或被回收后，迟到的健康检查把实例重新标记为健康。
- 新增 Runtime 就绪状态单元测试，覆盖正常进程、进程已退出和进程正在回收三种情况。

### Version 生命周期并发约束

- 版本创建、发布、回滚和归档统一先锁定算法行，在同一算法范围内串行化生命周期写操作。
- 创建草稿在事务内检查是否已有草稿；PostgreSQL 部分唯一索引继续作为第二道防线，MySQL 通过算法行锁实现相同的应用级约束。
- 发布使用读取版本文件时的 `revision` 做条件更新。如果预检完成后文件集发生变化，发布返回冲突，必须重新读取并校验，防止使用过期清单发布。
- 旧 active 版本 ID 在发布事务持有算法行锁时读取并返回，不再依赖事务前的快照推断回滚目标。
- 发布只接受 `draft`；回滚只接受 `released`，恢复旧版本只接受同一算法下的 `archived`；重复归档返回冲突。
- 仓储集成测试覆盖并发草稿创建、过期 revision 发布、非法状态转换及重复归档。需要配置 `TEST_DSN` 才会实际运行 PostgreSQL 集成测试。

## 兼容性

- 不修改现有 HTTP 路由、请求字段或响应结构。
- 不修改数据库 schema。
- `VersionRepository` 是内部 Go 接口；本轮调整了 `ActivateVersion` 的返回值和 revision 参数，并新增 `ListAllByAlgorithms`，所有自定义实现都需要同步适配。
- 新增同步 `warnings` 项只丰富原有结果字段，不改变成功/失败主流程。

## 验证情况

本轮修改文件已执行 `gofmt`。**本轮新增的 Session 状态校验与原子续期尚未在本工作环境中执行 Go 测试或 `go vet`；此前 Runtime 与 Version 一致性修复也仍需在目标 Go 环境复验。** 当前环境只有 Go 1.23.2，而项目 `go.mod` 要求 Go 1.27.5；本环境无法下载所需 toolchain（网络/DNS 不可用）。因此不能将本轮代码描述为测试通过。请在 Go 1.27.5 环境执行：

```bash
go test ./...
go test -race ./internal/app ./internal/runtime ./internal/domain/serviceimpl
```

仓储集成测试还需要可用的 PostgreSQL 测试数据库配置。

## v5：Invoke 会话锁健壮性与扩展边界

- `keyedMutex.acquire` 在取得信号量后再次检查 Context，避免已取消请求进入临界区。
- 返回的释放函数改为幂等，重复清理不会二次消费信号量或破坏引用计数。
- 新增取消上下文与重复释放测试；这两个测试在隔离的标准库测试模块中通过 `go test -race -count=20`。
- 新增 `docs/SESSION_SCALING.md`，明确当前锁是进程内锁，并解释多副本有状态调用必须先解决 Runtime 所有者亲和与状态恢复，不能把数据库锁误当成完整的多副本方案。
- 当前环境无法联网下载 Go 1.27.5 所需工具链/依赖，因此未执行全项目测试；项目 `go.mod` 保持 `go 1.27.5`。


## v6：Session 执行协调解耦

- 将 Session 执行互斥抽象为 `port.SessionExecutionGuard`。
- 将 keyed mutex 迁移到 `internal/sessionlock.LocalGuard`，明确其仅保证单进程串行化。
- Invoke 应用通过构造函数注入 guard；主程序显式装配本地实现。
- 多副本能力仍未启用；后续分布式实现必须具备租约、fencing 和 Runtime 状态恢复，不把普通数据库互斥误当作完整解决方案。

## Phase 7 — platform process registration and lease fencing

- Added the `platform_instances` persistence model and repository port.
- Added database-backed claim, heartbeat renewal, conditional release, and current-owner checks.
- Every process lease uses a cryptographically random owner token and a monotonically increasing generation. Stale generations cannot renew a lease after takeover.
- Added `instance.id`, `instance.leaseTTL`, and `instance.heartbeatInterval` configuration. An omitted ID is generated per process.
- Startup now claims the instance lease before serving; readiness fails after lease loss; graceful shutdown releases only the matching owner generation.
- Added unit tests for lease manager lifecycle and PostgreSQL integration coverage for conflicting claims, expired takeover, and stale-owner fencing.
- Important: this phase registers platform processes but does not yet bind Sessions to an instance or implement Runtime routing/failover. See `INSTANCE_LEASES.md`.


### Stage 8 — database-clock instance leases

- Moved lease time authority from application hosts to the database clock.
- Claim, renewal, current-owner checks, and release now share `CURRENT_TIMESTAMP` semantics; repository APIs accept a TTL instead of caller-supplied timestamps.
- This reduces clock-skew risk between application instances. It does not yet implement Session-to-instance routing or multi-instance Runtime failover.


## v9 — Stateful Session ownership fencing

- Added `owner_instance_id` and `owner_generation` to persisted sessions.
- Newly minted sessions inherit the current process lease identity and generation.
- Legacy unowned sessions fail closed and require clients to create a new session; they are never assigned opportunistically to a potentially incorrect Runtime process.
- Invocation rejects sessions whose owner identity/generation differs from the receiving process, rather than running them against unrelated in-memory Runtime state.
- Added PostgreSQL/MySQL migration `0008_session_instance_owner`.
- This release does not implement inter-instance forwarding, service discovery addresses, or state migration; ingress affinity/single-instance deployment remains required.

## v11 — internal transport authentication primitives

- Added HMAC-SHA256 request signing bound to method, escaped path, timestamp, nonce, and body hash.
- Added timestamp-window validation, bounded body reading, constant-time signature comparison,
  request-body restoration, and per-process nonce replay rejection.
- Added tests for body preservation, replay rejection, path/body binding, and minimum secret length.
- This is a security foundation only: cross-instance Invoke routing and internal HTTP endpoints are
  intentionally not enabled in this release.

## v17 — cross-instance routing hardening and operational convergence

- Added application-layer routing tests for remote owner forwarding, local owner execution, and fail-closed behavior when the exact owner generation is no longer active.
- Hardened the internal receiver: exact JSON media type, full bounded-body read (including trailing whitespace), strict JSON validation, required Session ID, and local result validation.
- Aligned transport limits with JSON base64 expansion: 12 MiB internal request cap for the default 8 MiB public request and 48 MiB internal response cap for the default 32 MiB algorithm response. The internal route receives its own body limit without raising public API limits.
- Restricted advertised endpoints to root HTTP(S) URLs and require `instance.advertiseURL` whenever `CLUSTER_HMAC_SECRET` enables node forwarding.
- Configured a bounded direct peer HTTP transport with connection pooling, no ambient proxy, disabled redirects, and graceful idle-connection cleanup.
- Bounded the process-local nonce replay cache and changed saturation to fail closed with HTTP 503; periodic pruning avoids scanning the full cache on every request.
- Changed lease renewal to lock the lease row before reading database time, preventing lock-wait time from shortening the renewed lease.
- Rewrote multi-instance transport and readiness documentation. A two-process shared-database staging test remains a release gate; this code does not claim exactly-once delivery or Session memory migration.
- Formatting was checked with `gofmt`. Go tests and `go vet` could not run in the build environment because it has Go 1.23.2 while this module requires Go 1.27.5, and dependency downloads were unavailable.
