# algorithm-platform

算法库管理 + 算法运行时编排服务。负责算法的注册、版本流转、文件托管与进程拉起，并对外提供统一的算法调用入口。

**技术栈**：Go + Gin + PostgreSQL（GORM） + Dapr sidecar + 自研 SigV4 S3 客户端（RustFS / 任意 S3 兼容存储）。

**核心能力**

- 算法与版本的完整生命周期：注册 → 草稿 → 上传文件 → 发布 → 归档 / 回滚
- 基于 `algorithm.yaml` 契约的启动校验、健康检查与端口分配
- 发布闸门：只允许调用当前 `released` 版本，防止继续对外提供旧代码
- 有状态算法会话（`X-Session-Id`）解析、续期与同会话串行化
- 进程自愈（退出自动重启）、发布失败自动回滚、旧进程回收
- Prometheus 指标、结构化日志、优雅退出

---

## 环境要求

| 组件 | 版本 / 说明 |
|---|---|
| Go | 以 `go.mod` 为准（当前 `go 1.27`） |
| PostgreSQL | 16（CI 使用 `postgres:16-alpine`） |
| Dapr CLI | 需在 `PATH` 中，运行时通过 `dapr run` 拉起算法 |
| 对象存储 | 任意 S3 兼容服务；本地推荐 RustFS 容器 |
| Docker Desktop | 仅本地一键启动（PostgreSQL / RustFS）时需要 |

---

## 分层结构

```
algorithm-platform/
├── main.go                        # 组装依赖、启动 HTTP 服务、优雅退出
├── config.yaml                    # 配置（敏感值用 ${ENV} 占位）
├── .env.example                   # 本地环境变量模板（复制为 .env）
├── CODING_STANDARDS.md            # 编码规范（分层、方法、错误、并发、测试）
├── internal/
│   ├── app/                       # 应用层编排：调用→会话→转发；同会话 keyed mutex
│   ├── config/                    # 配置加载（.env + ${VAR} 展开 + 默认值/启动校验）
│   ├── domain/
│   │   ├── do/entity|request/     # 领域实体与请求模型
│   │   ├── enum/                  # 枚举（语言、分类、版本状态、会话状态…）
│   │   ├── errs/                  # 带类别的领域错误（HTTP 映射依据）
│   │   ├── manifest/              # algorithm.yaml 启动契约模型与解析
│   │   ├── port/                  # 端口：仓储 / 文件存储 / 运行时接口
│   │   ├── service/               # 领域服务接口
│   │   └── serviceimpl/           # 领域服务实现（算法/版本/信息/会话）
│   ├── middleware/                # request-id、访问日志、CORS、体积限制、限流、可选鉴权、panic 恢复
│   ├── handler/                   # HTTP 协议转换（薄层）
│   ├── repository/
│   │   ├── dao/                   # GORM 连接、模型与自动建表
│   │   └── gormrepo/              # 仓储实现（GORM，方言无关查询）
│   ├── runtime/                   # 算法运行时编排（dapr run、暂存、健康检查、自愈、发布闸门）
│   ├── filestorage/               # S3 兼容对象存储实现（自研 SigV4，零第三方 SDK）
│   ├── syncsource/                # 离线版拉取中心数据的 HTTP 客户端
│   ├── metrics/                   # Prometheus 指标（带标签基数上限）
│   ├── paging/                    # limit/offset 归一化
│   ├── idgen/                     # 业务 ID 生成
│   └── router/                    # 路由注册
└── pkg/                           # logger / response / reqctx
```

依赖方向：

```
handler → app → domain(service/port) ← repository/runtime/filestorage
```

领域层不反向依赖执行层或存储实现；`port` 只定义接口，由外层适配器实现。

---

## 快速启动

```bash
cp .env.example .env     # 填入本地 PostgreSQL / S3 凭据（.env 已被 gitignore）
go mod tidy
go run .
```

服务默认监听 `http://localhost:8080`；`/health` 为存活检查，`/ready` 为就绪检查（PostgreSQL、对象存储、dapr 可执行文件与运行时 workspace）。

也可以使用 `start-dev.ps1`（Windows，会先拉起 PostgreSQL 与 RustFS 容器，再启动后端）：

```powershell
powershell -ExecutionPolicy Bypass -File start-dev.ps1
```

> 本地用 RustFS 容器时，默认账号为 `rustfsadmin` / `rustfsadmin`，对应 `start-rustfs-docker.ps1` 中设置的环境变量；记得同步到 `.env` 的 `S3_ACCESS_KEY` / `S3_SECRET_KEY`。

算法接入规范（多语言示例）见 [docs/算法接入标准-v1.0-多语言示例.docx](docs/算法接入标准-v1.0-多语言示例.docx)；架构边界见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)，平台实例租约与 Stateful Session 所有权说明见 [docs/INSTANCE_LEASES.md](docs/INSTANCE_LEASES.md)，本轮改动与验证情况见 [docs/REFACTOR_NOTES.md](docs/REFACTOR_NOTES.md)，编码约定见 [CODING_STANDARDS.md](CODING_STANDARDS.md)。

---

## 部署形态：中心版 / 离线版

同一套二进制，通过 `deploy.mode` 切换角色，无需维护两个分支：

| 模式 | 职责 | 同步接口 |
|---|---|---|
| `central`（中心版） | 持有权威数据，供离线端拉取 | `GET /api/v1/sync/snapshot`、`GET /api/v1/sync/files` |
| `offline`（离线版） | 内网/隔离环境运行，联网时一键拉取中心数据 | `POST /api/v1/sync/pull` |

> 离线版是中心数据的只读镜像：同步以中心为准，离线端本地产生的会话与变更日志会在对应算法
> 数据被覆盖时丢弃（中心端保留权威审计历史）；离线端的本地改动不会回传中心。

中心版配置（`config.yaml` 保持默认即可，暴露同步接口）：

```yaml
deploy:
  mode: central
auth:
  token: ${API_TOKEN}          # 离线端用同一个 token 拉取
```

本地开发若不想配置 token，可设置 `SYNC_ALLOW_UNAUTHENTICATED=true`（`sync.allowUnauthenticated`
默认取该环境变量，缺省为 `false`）；此时需保持 `API_TOKEN` 为空，前端无需带鉴权头。

> 中心版启动时校验 `auth.token` 非空：否则 `/api/v1/sync/snapshot`、`/api/v1/sync/files`
> 会无鉴权暴露全量算法元数据与版本文件。仅本地开发可用 `sync.allowUnauthenticated: true`
> 显式放行，服务器部署禁止使用。

离线版通过环境变量配置中心地址与凭据：

```env
DEPLOY_MODE=offline
SYNC_CENTRAL_URL=https://central.example.com
SYNC_TOKEN=<中心版的 API_TOKEN>
```

```yaml
deploy:
  mode: ${DEPLOY_MODE:-central}
sync:
  centralURL: ${SYNC_CENTRAL_URL:-}
  token: ${SYNC_TOKEN:-}
  timeout: 8m        # 单次同步总超时，应小于 server.writeTimeout
  concurrency: 4     # 文件下载并发数
```

一键同步：`POST /api/v1/sync/pull`（需要离线版本地的 `auth.token`）。返回标准响应信封，`data` 为同步摘要，包括更新/跳过的算法数、下载/跳过的文件数、已重新拉起的算法以及逐算法的错误：

> 部署注意：`pull` 是同步长请求（最长 `sync.timeout`，默认 8m），反向代理需要放行——
> 例如 nginx 的 `proxy_read_timeout` / `proxy_send_timeout` 需 ≥ 600s，否则连接被中间截断。
> 每个算法内部的写入是原子的，但整个 pull 不是：被截断时已完成的算法会保留、未完成的
> 下次同步自动补齐。快照目前全量生成（内存组装 + 批量查询版本与文件元数据），规模增大后再考虑分页或流式传输。

```json
{
  "generatedAt": "2026-12-11T02:00:00Z",
  "algorithmsUpdated": 3,
  "algorithmsSkipped": 12,
  "versionsUpdated": 5,
  "filesDownloaded": 18,
  "filesSkipped": 240,
  "launched": ["demo-a", "demo-b"],
  "warnings": [],
  "errors": []
}
```

同步语义：

- **单向**：中心 → 离线，离线端不会向中心回传任何数据。
- **范围**：算法元数据 + 全部版本 + 版本文件对象；保留中心的 `released` / `archived` 状态与 active 标记。
- **冲突**：以中心为准覆盖。本地同 `code` 但 ID 不同时，用中心 ID 替换本地算法；本地多出的版本会被移除，被替换算法的本地变更日志也会清空（变更日志不参与同步）。未变化的算法与文件按内容比对后直接跳过，不做重复传输。
- **不同步**：会话、变更日志、监听端口。端口由各部署的运行时自行分配；算法数据被替换后会清理该算法的本地会话。
- **自动拉起/回收**：同步完成后自动对「存在 active released 版本」的算法调用运行时拉起；中心已归档（无 active released 版本）的算法会回收本地进程。拉起失败记录在 `warnings`，不影响其他算法。
- **删除不传播**：中心删除的算法不会自动从离线端移除，避免误删离线数据。

注意事项：

- 中心版必须对离线端开放 `/api/v1/sync/*`，并保证两侧 `SYNC_TOKEN` 与中心 `auth.token` 一致。
- 同步为同步 HTTP 调用，`sync.timeout` 需小于 `server.writeTimeout`（默认 10m），否则连接可能在同步完成前被写超时关闭。
- 文件按中心的对象 key 原样落盘到离线对象存储，因此两侧 `fileStorage.s3` 只需各自可达，key 布局无需额外配置。
- 前端通过 `/health` 返回的 `deployMode` 判断部署形态：只有 `offline` 才在页头显示「一键同步」按钮，点击后调用 `POST /api/v1/sync/pull` 并展示同步摘要。

---

## 配置

所有运行参数统一在 `config.yaml`（支持 `${VAR}` / `${VAR:-default}` 展开），敏感值从环境变量或 `.env` 注入。加载时拒绝未知字段（拼写错误会直接启动失败）。

### 环境变量

| 变量 | 必填 | 说明 |
|---|---|---|
| `PG_DSN` | 是 | PostgreSQL 连接串 |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` | 是 | 对象存储凭据 |
| `API_TOKEN` | release 必填 | 非空时要求 `Authorization: Bearer <token>`；debug/test 可留空 |
| `API_OPERATOR` | 否 | 已鉴权请求的审计操作人，优先于 query/form 的 `operator` |
| `DEPLOY_MODE` | 否 | `central` / `offline`，默认 `central` |
| `SYNC_CENTRAL_URL` / `SYNC_TOKEN` | offline 必填 URL | 中心地址与中心 API token |
| `SERVER_HOST` / `SERVER_PORT` | 否 | 默认 `0.0.0.0:8080` |
| `SERVER_MODE` | 否 | `debug` / `release` / `test`，默认 `debug` |
| `LOG_LEVEL` | 否 | 默认 `info` |
| `S3_ENDPOINT` / `S3_BUCKET` | 否 | 默认 `127.0.0.1:9000` / `algorithm-files` |
| `RUNTIME_WORKSPACE` / `DAPR_BIN` | 否 | 留空使用用户缓存目录；`dapr` 默认取 PATH |

### 服务与安全（`server`）

| 配置 | 默认值 | 说明 |
|---|---|---|
| `readTimeout` / `writeTimeout` / `idleTimeout` | `5m` / `10m` / `60s` | 长任务（发布拉起、大文件上传、打包下载）需要较长写超时 |
| `shutdownTimeout` | `15s` | 优雅退出等待时间 |
| `maxJsonBodyBytes` | 8 MiB | 普通 JSON 请求体上限（算法调用按此值） |
| `maxUploadBodyBytes` | 1 GiB | multipart 请求体总上限 |
| `maxFileBytes` | 256 MiB | 单文件上限 |
| `maxMultipartMemoryBytes` | 8 MiB | multipart 内存缓冲阈值，超出写临时文件 |
| `rateLimit` | 关闭 | 每客户端 IP 令牌桶：`perSecond` 平均速率、`burst` 突发容量 |
| `corsAllowOrigins` | `[]` | 跨域白名单；留空不启用，`["*"]` 显式允许所有来源 |
| `trustedProxies` | `[]` | 反向代理白名单；留空不信任任何代理、忽略 `X-Forwarded-For` |

### 仓储（`repository`）

| 配置 | 默认值 | 说明 |
|---|---|---|
| `sql.driver` | `postgres` | 也支持 `mysql` |
| `sql.dsn` | `${PG_DSN}` | 连接串 |
| `sql.maxOpenConns` / `maxIdleConns` | `20` / `5` | 连接池 |
| `sql.connMaxLifetime` / `connMaxIdleTime` | `30m` / `5m` | 连接寿命 |
| `sql.autoMigrate` | `true` | 启动时自动建表/补索引；生产建议设为 `false` 并使用 goose/atlas 等迁移工具 |

### 运行时（`runtime`）

| 配置 | 默认值 | 说明 |
|---|---|---|
| `workspace` | 用户缓存目录 | 算法暂存、日志与 daprd 工作目录 |
| `daprBin` | `dapr` | Dapr CLI 路径 |
| `releaseCheck` | `true` | 发布闸门：最新版本非 `released` 一律拒绝调用（fail-closed） |
| `releaseCacheTTL` | `30s` | 闸门结果缓存 |
| `invokeTimeout` | `60s` | 单次算法调用超时 |
| `maxResponseBytes` | 32 MiB | 单次算法响应体上限，超出返回 502 |
| `maxRestarts` | `3` | 进程异常退出后的自动重启上限（0 表示不重启） |

### 会话（`session`）

| 配置 | 默认值 | 说明 |
|---|---|---|
| `ttl` | `30m` | 会话空闲过期时间 |
| `gcInterval` | `5m` | 过期会话清理周期 |
| `maxPerAlgorithm` | `0` | 单算法活跃会话上限，0 不限制 |
| `statefulCacheTTL` | `30s` | 算法是否有状态的缓存 |
| `touchInterval` | `15s` | 续期降频：同一会话最多每 15s 写库一次 |
| `lockWait` | `30s` | 同一会话调用串行化的等待上限，超时返回 429 |

### 鉴权（`auth`）

| 配置 | 默认值 | 说明 |
|---|---|---|
| `token` | 空 | 非空时启用 Bearer 鉴权；`server.mode=release` 时为空将启动失败 |
| `operator` | 空 | 已鉴权请求的审计操作人 |

---

## 主要接口

| 模块 | 接口 |
|------|------|
| 算法 | `GET /api/v1/algorithms/getByList`、`/getByID/:id`、`/getByCode/:code`；`POST /register`、`/update`、`/delete` |
| 版本 | `/api/v1/versions...`，`/publish`、`/archive`、`/files`、`/changelog` |
| 信息 | `/api/v1/info/algorithms/:id`、`/api/v1/info/dashboard` |
| 执行 | `POST /api/v1/{code}/{method}`、`GET /api/v1/{code}/metadata`、`GET /api/v1/{code}/contract` |
| 同步 | 中心：`GET /api/v1/sync/snapshot`、`GET /api/v1/sync/files`；离线：`POST /api/v1/sync/pull` |
| 探针 | `GET /health`（存活，返回 `deployMode`）、`GET /ready`（数据库、对象存储、dapr、workspace） |
| 指标 | `GET /metrics`（Prometheus 文本格式，鉴权中间件放行） |

执行接口保持既有路径以兼容前端；调用前会做「最新版本必须为 released」的发布闸门校验。
有状态算法通过 `X-Session-Id` 复用会话，首次调用由平台 mint 并回写响应头/响应体；同一会话的并发调用在平台侧串行执行；解析时会重新校验数据库中的会话状态，续期采用带状态与过期时间条件的原子更新，避免陈旧读取复活已关闭或已过期会话。

列表接口（算法 `getByList`、版本列表、版本 changelog）支持 keyset 游标翻页：请求可带可选参数
`afterId`（上一页返回的 `nextId`），服务端按 `(created_at, id)` 严格向后查找，避免深 offset
的全表跳跃；不传 `afterId` 时保持原有 offset 分页行为不变。

---

## 可观测性（Prometheus + Grafana）

服务在 `/metrics` 暴露 Prometheus 文本指标，建议只在内网访问。

| 指标 | 说明 |
|------|------|
| `awesome_http_requests_total` | HTTP 请求数，按 `method/route/status` 维度 |
| `awesome_http_request_duration_seconds` | HTTP 接口耗时直方图，按 `method/route/status` 维度 |
| `awesome_invoke_phase_duration_seconds` | 算法调用分阶段耗时，按 `code/method/phase` 维度 |
| `awesome_invoke_total` | 算法调用结果计数，按 `code/method/status` 维度 |

`phase` 口径：

- `total`：平台一次调用总耗时
- `gate`：实例检查 + 发布闸门
- `meta`：算法元数据读取（带缓存）
- `session`：有状态算法会话解析
- `dapr_call`：平台 → Dapr → 算法 → 返回（含算法自身执行时间与 Dapr 转发开销）
- `postprocess`：会话注入、算法元数据回填
- `platform`：`total - dapr_call`，平台侧纯开销

平台开销 = `platform`。Dapr 直连算法（不插入中间代理），`dapr_call` 内部不再拆分算法纯耗时与
Dapr 转发开销；需要算法侧精确耗时时可在算法内自行埋点。

每个指标的时间序列设有基数上限（5000），超出部分折叠为 `overflow="true"` 标签，避免用户可控的
`code/method` 取值异常时打爆内存。

本地启动 Prometheus + Grafana：

```bash
docker compose -f deploy/observability/docker-compose.yml up -d
```

- Prometheus：`http://localhost:9091`
- Grafana：`http://localhost:3000`（admin / admin），已自动配置 Prometheus 数据源和 “Awesome Algorithm Platform” 仪表盘
- 默认抓取 `host.docker.internal:8080`；平台不在本机时修改 `deploy/observability/prometheus.yml`

> 多个算法同时运行时，每个 daprd 需要独立的 `--metrics-port` 才能被 Prometheus 分别抓取；当前 Demo 默认不启用 daprd 指标。

PostgreSQL 下启动时会自动创建 `pg_trgm` 扩展与算法名称/代码、版本号的 trigram 索引，加速
`LIKE '%...%'` 模糊搜索；受限数据库角色无法安装扩展时自动降级为顺序扫描（仅告警，不阻塞启动）。

---

## 关键行为

- **发布**：事务内归档同算法其它版本并置当前版本 released，再拉起算法进程；发布新版本时会校验运行中的实例是否为当前 released 版本，不一致先回收旧进程再拉起新版本，避免继续对外提供旧代码；拉起失败自动回滚发布状态，并重新拉起被恢复的上一已发布版本。
- **升级**：已发布版本存在时可直接创建新草稿（同一时间只允许一个草稿），上传完成后再发布，避免先归档造成的停机。
- **归档**：逻辑删除；当算法已无已发布版本时回收进程。
- **删除**：删除算法时同步清理其会话记录与暂存目录；数据库层禁止删除仍有活跃已发布版本的算法。
- **运行时**：启动时按有限并发（4）拉起已发布算法并带指数退避重试；进程异常退出按 `runtime.maxRestarts` 自动重启（线性退避）；发布成功后清理旧版本暂存目录；算法与 daprd 日志按实例写入 `workspace/<code>/logs/instance-*.log`（保留最近 10 个），不再混入平台 stdout；算法进程只继承白名单环境变量，不会拿到数据库/对象存储/API 凭据；Linux 下按进程组回收整棵进程树。
- **文件**：按版本独立存储于 S3 兼容对象存储；上传路径会校验并禁止绝对路径与 `..`；文件集合修改使用 revision 乐观锁，避免并发覆盖；批量下载流式打包并净化 zip 条目名。
- **会话**：有状态会话解析会重新校验持久化状态；续期使用 `status=active AND expires_at > now` 条件更新，防止陈旧读取复活已关闭或已过期会话。续期仍按 `session.touchInterval` 降频写库；同一会话的调用串行化是进程内的（keyed mutex）。有状态算法多副本部署还需要 Runtime 所有者亲和/状态恢复机制，单独增加分布式锁并不足以保证会话状态一致，详见 [`docs/SESSION_SCALING.md`](docs/SESSION_SCALING.md)。
- **删除**：删除版本时同步清理对象存储中的文件对象（best-effort，存储失败只会留下孤儿对象）。
- **审计**：创建/编辑/发布/归档/文件变更写入 `version_change_logs`（只读操作不再写审计）。

---

## 开发与测试

Windows PowerShell 可直接运行统一验证脚本：

```powershell
.\scripts\verify.ps1 -GoExe "C:\Program Files\Go\bin\go.exe"
```

脚本依次执行 `gofmt` 检查、`go vet ./...`、`go test ./...` 和 `go build ./...`。
若已安装支持 CGO 的 C 编译器，可额外执行竞态检测：

```powershell
$env:CGO_ENABLED = "1"
.\scripts\verify.ps1 -GoExe "C:\Program Files\Go\bin\go.exe" -Race
```

Linux CI 还会运行 `staticcheck`、`govulncheck` 与 `go test -race ./...`。

集成测试使用独立的临时数据库，只有设置 `TEST_DSN` 时才运行（未设置则整体跳过，普通单测不受影响）：

```bash
$env:TEST_DSN = "host=127.0.0.1 port=5432 user=postgres password=postgres dbname=postgres sslmode=disable"
go test ./internal/repository/gormrepo -v
```

测试套件会自动创建并在结束后删除 `awesome_test` 数据库，不会触碰开发库。

CI（`.github/workflows/ci.yml`）在 Linux 上执行：`go mod tidy` 一致性、`gofmt`、`go vet`、
`staticcheck`、`govulncheck`、`go test -race`；Windows 任务额外执行 `go build ./...` 与 `go test ./...`。

编码约定（分层、方法签名与写法、错误分类、事务与并发、测试规范）见 [CODING_STANDARDS.md](CODING_STANDARDS.md)。

### 常见问题

| 现象 | 排查方向 |
|---|---|
| 启动报 `config: unknown field` | `config.yaml` 有拼写错误，加载器拒绝未知字段 |
| 启动报缺少 `auth.token` | `server.mode=release` 时必须配置 `API_TOKEN` |
| `/ready` 返回 503 | 检查 PostgreSQL、S3 凭据、`dapr` 是否在 PATH、workspace 是否可写 |
| 调用返回 503 | 算法实例未就绪或发布闸门判定最新版本不是 `released` |
| 调用返回 502 | 算法响应超过 `runtime.maxResponseBytes`，或 Dapr/算法进程异常 |
| 调用返回 429 | 同会话调用串行等待超过 `session.lockWait`，或触发 `server.rateLimit` |
| 上传大文件失败 | 调整 `maxUploadBodyBytes` / `maxFileBytes`，并确认反向代理的 body 限制 |


### 多实例 Session 路由（v17）

平台实例通过 `platform_instances` 数据库租约注册身份与 fencing generation。每个节点必须设置唯一、可被其他节点直接访问的 `instance.advertiseURL`（环境变量 `INSTANCE_ADVERTISE_URL`），例如 `http://10.0.0.11:8080`；不要填写 `localhost`，也不要填写会把请求分发给其他实例的负载均衡地址。所有节点还必须设置相同且至少 32 字节的 `CLUSTER_HMAC_SECRET`；启用该密钥时，启动配置会强制要求 `instance.advertiseURL`。地址必须是根路径 HTTP(S) URL，不能带路径前缀、查询参数或片段。

对于携带已有 `X-Session-Id` 的有状态算法调用，平台会只读查询 Session owner，按 `instance_id + generation` 查找有效租约，并将请求一次性签名转发到 owner 的 `advertiseURL`。接收端通过 HMAC 验证后走本地执行路径，重新验证 Session 所有权和租约，不会再次转发。首个不带 Session ID 的请求仍在接收节点创建 Session；无状态调用仍在当前节点执行。

转发不做自动重试。网络超时可能发生在 owner 已经执行之后，客户端无法确定操作是否完成；对非幂等操作不要盲目重放。owner 租约失效后不会自动迁移进程内状态，客户端需要重新创建 Session。内部请求上限为 12 MiB（适配默认 8 MiB 公共请求的 Base64 扩张），内部响应上限为 48 MiB（适配默认 32 MiB 算法响应）。详细部署约束见 `docs/SESSION_ROUTING_READINESS.md`、`docs/INTERNAL_INVOKE_ENDPOINT.md` 和 `docs/INTERNAL_TRANSPORT_SECURITY.md`。


### Instance lease lifecycle

The instance lease heartbeat is bound to the process-lifetime context. Do not bind it to
the startup timeout context: once startup initialization completes, that context may expire
and silently stop heartbeats while the HTTP server remains running. The application starts
the lease manager with its long-lived lifecycle context and releases the lease during graceful
shutdown.
