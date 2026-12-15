# Stateful Session 并发与多副本部署边界

## 当前保证

- Invoke 通过 `port.SessionExecutionGuard` 请求同一 Session 的执行临界区，不再依赖具体锁实现。
- 默认注入 `internal/sessionlock.LocalGuard`，它仅在当前进程内串行化同一 Session。
- `NewInvokeAppWithGuard` 是替换执行协调策略的装配点；接入分布式实现时，必须同时提供租约过期、所有者 fencing 和故障恢复语义。

- `internal/app/keyed_mutex.go` 按 `session_id` 在**单个进程内**串行化有状态算法调用。
- Session 的创建、状态校验、续期和过期清理由数据库负责，因此多副本可以共享 Session 持久化状态。
- `lockWait` 只限制当前进程内等待同一 Session 锁的时间；它不是跨实例锁。

## 多副本部署限制

当前实现不能宣称已经支持有状态算法的无粘性多副本调用。虽然执行保护已经抽象为可替换端口，但默认实现仍是本地锁。原因不只是锁：算法进程及其内存状态由 Runtime 管理，而 Runtime 实例属于具体平台进程。即使增加数据库分布式锁，如果同一个 Session 的连续请求被负载均衡到不同平台副本，也可能访问不同的算法进程，无法延续同一份算法内存状态。

在实现完整的多副本有状态会话前，部署必须满足以下任一条件：

1. 有状态算法流量固定路由到同一个 Runtime 所有者，并保证该所有者故障时 Session 能明确失效或恢复；或
2. 将算法状态外置到共享存储/独立状态服务，使不同 Runtime 实例可以安全处理同一 Session。

仅添加数据库锁不能替代 Runtime 所有权与状态亲和性。

## 后续设计要求

若采用 Runtime 所有者路由，需要定义并持久化 `session_id -> runtime_owner` 映射、所有者健康状态、租约/续约、故障转移语义和旧所有者 fencing。所有者切换时不能默默把 Session 路由到一个空白进程；必须有状态恢复协议，或将该 Session 标记为不可恢复并要求客户端创建新 Session。

若采用外置状态，则算法协议需要明确状态读写边界、事务/版本冲突语义和幂等性。两条路线应在产品部署约束确定后择一实现，不应在当前 keyed mutex 上简单叠加一个数据库锁并宣称完成横向扩展。
