# 编码规范（awesomeProject）

本规范基于本仓库现有代码约定整理，重点约束**方法怎么写**。提交前 CI 会执行
`gofmt -l`、`go build ./...`、`go vet ./...`、`staticcheck`、`go test -race ./...`，
本地必须先跑通同样的命令。

---

## 1. 分层与依赖方向

```
handler → app → domain/service ← domain/serviceimpl
                     ↑                    ↓
              domain/port ← repository/gormrepo、runtime、filestorage
```

硬性规则：

- `internal/domain/**` 只依赖标准库与 `domain` 内部包，**禁止** import gin、gorm、`pkg/response`、`internal/runtime`。
- `domain/port` 只放接口，由外层适配器实现；杜绝反向依赖。
- `handler` 只做协议转换（绑定参数、调用 service、返回 response），不写业务分支。
- `app` 只做跨领域编排（invoke 的 gate → session → 转发），不直接碰 DB 与 HTTP 细节。
- 上层依赖下层时**依赖接口**（`service.XxxService`、`port.XxxRepository`），构造函数参数也声明为接口。

---

## 2. 文件与命名

| 对象 | 约定 | 示例 |
|---|---|---|
| 包名 | 全小写、无下划线、单词 | `serviceimpl`、`gormrepo` |
| 文件 | snake_case，按职责拆分 | `version_publish.go`、`session_service_impl.go` |
| 接口 | 名词；放在消费方包 | `service.AlgorithmService` |
| 实现类型 | 小写不导出，文件名体现实现 | `algorithmService`、`gormAlgorithmRepo` |
| 构造函数 | `NewXxx`，返回具体类型 | `NewAlgorithmService(...) *algorithmService` |
| 私有校验方法 | `validateXxx` | `validateRegister`、`validateAlgorithmName` |
| 私有转换方法 | `toXxxModel` / `fromXxxModel` | `dao.NewAlgorithmModel` |
| 布尔方法 | `isXxx` / `hasXxx` / `canXxx` | `validateLaunchable` 返回 error 而非 bool |

- 接收者用类型首字母小写单字符：`s`（service）、`h`（handler）、`r`（repo）、`m`（Manager）。
- 同一类型所有方法统一用指针接收者。
- 实现接口时显式断言：

```go
var _ port.AlgorithmRepository = (*gormAlgorithmRepo)(nil)
```

---

## 3. 方法签名

### 3.1 固定顺序：ctx 第一、error 最后

```go
func (s *algorithmService) Register(ctx context.Context, req request.RegisterAlgorithmRequest) (*entity.Algorithm, error)
func (h *AlgorithmHandler) List(c *gin.Context)                      // gin 处理器例外：ctx 从 c.Request 取
func (r *gormAlgorithmRepo) Delete(ctx context.Context, id string) error
```

- 需要访问 DB / 网络 / 文件 / Runtime 的方法**必须**接收 `ctx context.Context` 并透传到底层（`db.WithContext(ctx)`、`http.NewRequestWithContext`）。
- 纯内存计算（校验、格式化、纯函数）不传 ctx。
- 不要用 `context.TODO()` 占位，也不要把 `ctx` 存进结构体字段。

### 3.2 返回值

- 「单实体 + 可能失败」→ `(*entity.X, error)`；「列表 + 总数」→ `([]entity.X, int, error)`。
- 不要返回 `(T, bool)` 表示业务失败，用 error 类别表达；`(ok bool)` 只用于 map 查询这类无失败语义的场景。
- 不使用命名返回值（现有代码统一显式 `return`），也不使用裸 `return`。
- 返回结构体指针时，调用方不修改的部分不要做深拷贝；需要隔离时在构造函数里复制。

### 3.3 参数设计

- 超过 3 个业务参数时聚合为 `request.XxxRequest`（`internal/domain/do/request`），**不要**拉一长串 string。
- 禁止布尔开关参数（`func List(..., includeArchived bool)`），改为独立方法（`ListArchived`）或请求字段。
- 同一含义的 ID 不要同时出现多种形态；外部传 code、内部用 ID 时，在方法名或注释里说明。
- 可选可调参数通过构造器 Options / 配置注入，方法签名保持稳定。

### 3.4 接口与实现

- 接口定义在**使用方**：handler 需要的方法 → `service` 包；service 需要的基础能力 → `port` 包。
- 接口尽量小：一个接口对应一类职责，不为一个方法拆接口，也不把 10 个方法塞进一个"万能接口"。
- 接口方法附带签名注释时，说明**语义与失败条件**，而不是复述方法名。

---

## 4. 方法体写法

### 4.1 卫语句 + 早返回

校验与前置条件放最前，失败立即返回；正常路径保持"零缩进"。

```go
func (s *algorithmService) Register(ctx context.Context, req request.RegisterAlgorithmRequest) (*entity.Algorithm, error) {
	if err := s.validateRegister(req); err != nil {
		return nil, err
	}

	algo := &entity.Algorithm{ /* ... */ }
	if err := s.repo.Create(ctx, algo); err != nil {
		logger.Error("register algorithm failed", "error", err)
		return nil, err
	}
	return algo, nil
}
```

禁止：

- `if err == nil { ... 30 行 ... } else { return err }` 的倒置逻辑。
- 用 `panic` 处理可预期错误；panic 只允许出现在 `main` 装配期的不可恢复配置错误。

### 4.2 长度与职责

- 单个方法目标 ≤ 40 行；超过 60 行必须拆分。
- 拆出的私有方法用**动词短语**命名（`validateLaunchable`、`restorePrevious`、`observe`），不叫 `handlePart2`。
- 一个方法只做一件事：`Publish` 里"校验 → 解析 code → 事务迁移 → 启动进程 → 失败补偿"各段独立可读，副作用按发生顺序排列并加注释。
- 循环体超过 10 行时抽方法；`for` 内只保留过滤与一次调用。

### 4.3 事务与副作用顺序

- **先校验、后变更**：能在事务前失败的检查（code 是否存在、文件是否齐全）绝不放到事务后。
- DB 事务提交成功后再做外部副作用（启动进程、删对象存储），失败走补偿：

```go
restoreID, err := s.verRepo.ActivateVersion(ctx, v.AlgorithmID, v.ID, paramSpec, v.Revision)
if err != nil {
	return nil, err
}
// 事务已提交：启动失败必须回滚发布状态；restoreID 在仓储事务内读取
if err := s.rt.Launch(launchCtx, code); err != nil {
	if rerr := s.RevertPublish(launchCtx, v.ID, restoreID, operator); rerr != nil { /* 记录 */ }
	return nil, errs.Wrap(errs.KindInternal, err, "launch failed")
}
```

- 提交后的后台工作使用 `context.WithoutCancel(ctx)` 再叠加独立超时，避免请求结束即取消启动流程。
- 多步写操作要么在同一仓储事务方法内完成（`ActivateVersion`），要么写成可补偿的步骤序列，不允许"改一半"。

### 4.4 加锁作用域

- 锁内只做内存读写，网络/DB/文件 IO 一律移到锁外：

```go
inst.mu.Lock()
ready := inst.manifest != nil
daprHTTPPort := inst.daprHTTP
inst.mu.Unlock()

if !ready { ... }   // 判断在锁外
```

- 跨方法的进程级状态用 `atomic.Value` / `atomic.Bool`，不要无锁读写普通字段（race detector 会挂）。
- 需要串行的业务键（如 session）用 `keyedMutex`：`acquire` 失败（ctx 超时）必须释放引用，`defer release()` 紧跟成功之后。

### 4.5 超时与上限

- 每个外部调用都要有超时：`context.WithTimeout(ctx, m.opts.InvokeTimeout)`，`defer cancel()`。
- 读取外部响应必须限量：`io.LimitReader(body, max+1)`，超限返回明确错误，禁止裸 `io.ReadAll`。
- 新增上限值走 `Options`/`config`，方法内用常量兜底（如 `defaultMaxResponseBytes`）。

---

## 5. 错误处理

### 5.1 用 errs 分类，不靠字符串匹配

```go
return errs.New(errs.KindBadRequest, "algorithm category must be one of: 通用, 采集, 决策")
return errs.NotFoundf("algorithm not found: %s", id)
return errs.Wrap(errs.KindInternal, err, "launch failed")
```

- 业务失败一律 `errs.New/Wrap/NotFoundf`，并选对 `Kind`：
  `BadRequest` 400、`NotFound` 404、`Conflict` 400、`TooMany` 429、`BadGateway` 502、`Unavailable` 503、`Internal` 500。
- 仓储层把驱动错误翻译成领域错误（`gorm.ErrDuplicatedKey → KindConflict`），上层不再感知 gorm。
- handler 统一 `respondError(c, err)`，禁止在 handler 里 `if strings.Contains(err.Error(), ...)`。
- `KindInternal` 的原始错误只进日志，对外消息固定为 `internal server error`。

### 5.2 包装与日志的边界

- 只在**能补充上下文**的层包装一次（`errs.Wrap(..., "download object")`），避免每层都包。
- 同一个错误只在最接近根因的一层打日志；上层返回即可，避免重复刷屏。
- 日志用结构化键值：`logger.Error("register algorithm failed", "error", err, "code", code)`，禁止 `fmt.Sprintf` 拼进 message。
- 禁止吞错：`_ = doSomething()` 仅允许用于明确的 best-effort 清理，并加注释说明。

---

## 6. 各层方法模板

### 6.1 Handler 方法（统一四步）

```go
func (h *AlgorithmHandler) Update(c *gin.Context) {
	var req request.UpdateAlgorithmRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.Error(c, response.CodeBadRequest, err.Error())
		return
	}
	req.UpdateUser = operatorOf(c)          // 身份相关字段只从上下文取
	algo, err := h.svc.Update(c.Request.Context(), req.ID, req)
	if err != nil {
		respondError(c, err)
		return
	}
	response.SuccessWithMessage(c, "updated", algo)
}
```

- 顺序固定：**绑定 → 覆盖可信字段 → 调 service → respondError → 成功响应**。
- handler 不写校验细节、不拼 SQL、不访问 runtime。
- 分页参数统一 `req.Limit, req.Offset = paging.Normalize(...)`。

### 6.2 Service 方法

- 输入是 request DO，输出是 entity；不要直接暴露 dao model。
- 校验抽成 `validateXxx`，每个校验返回带 `KindBadRequest` 的 errs 错误。
- 跨仓储写操作放到仓储事务方法里（`ActivateVersion`、`CreateLimited`），service 不手写 `db.Begin()`。
- 修改内存实体后再统一 `UpdatedAt = time.Now()`。

### 6.3 Repository 方法

```go
func (r *gormAlgorithmRepo) Update(ctx context.Context, algo *entity.Algorithm) error {
	res := r.db.WithContext(ctx).Model(&dao.AlgorithmModel{}).
		Where("id = ?", algo.ID).
		Updates(map[string]any{ /* 显式字段 */ })
	if res.Error != nil {
		if errors.Is(res.Error, gorm.ErrDuplicatedKey) {
			return errs.New(errs.KindConflict, "algorithm code already exists: "+algo.Code)
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.NotFoundf("algorithm not found: %s", algo.ID)
	}
	return nil
}
```

- 每个方法第一行 `r.db.WithContext(ctx)`。
- 更新用 `map[string]any` 显式列字段，不用 `Save` 全量覆盖。
- 一律检查 `RowsAffected` 判断"不存在"；唯一键冲突翻译成 `KindConflict`。
- 关联写入用 `Omit(clause.Associations)` 防隐式 upsert。
- SQL 常量（join / select）提到包级常量，并用注释说明跨方言的原因。

### 6.4 Runtime / 适配器方法

- Manager 的公开方法（`Invoke`、`Launch`、`ReleaseCheck`）先取快照再判断，返回值带 `httpStatus` 供上层映射。
- 资源方法成对出现：`startInstance` ↔ `killProcess`、`acquire` ↔ `release`，任何退出路径都要走到清理。
- 平台差异放 `process_windows.go` / `process_unix.go` + build tag，主逻辑不写 `runtime.GOOS` 分支。

---

## 7. 注释

- 导出类型/方法必须有注释，以名称开头，说明**做什么、失败条件、并发语义**：

```go
// Publish transitions a draft version to released and launches the algorithm process.
// A failed launch rolls the publish back and restores the previously released version.
func (s *versionService) Publish(...)
```

- 注释解释"为什么"，不复述代码；反直觉的取舍（fail-closed、锁外快照、方言兼容）必须写原因。
- 行内注释只放在非显而易见的行；不要给每行代码加注释。
- 注释语言与现有代码保持一致（英文）。

---

## 8. 测试方法

- 命名：`TestXxx_Method_Scenario`，如 `TestCORSWildcard`、`TestAcquireSerializesSameKey`。
- 表驱动用 `tests := []struct{ name string; ... }` + `t.Run(tc.name, ...)`。
- 只用标准库 `testing`，不引入第三方断言库；比较用 `reflect.DeepEqual` 或逐字段断言。
- 涉及并发的测试必须能过 `go test -race`；用 `sync.WaitGroup` + channel 收集结果，不 sleep 等结果。
- 集成测试加 build tag（`//go:build integration`）并用环境变量开关，默认 `go test ./...` 不依赖外部服务。
- 测试辅助函数调 `t.Helper()`；临时目录用 `t.TempDir()`，不要写死路径（跨平台）。

---

## 9. 提交前自查清单

- [ ] 新方法有 `ctx` 且透传了吗？
- [ ] 错误是否用 `errs` 分类，handler 是否只走 `respondError`？
- [ ] 校验是否在写操作之前？副作用是否在事务提交之后并有补偿？
- [ ] 锁内是否没有 IO？新增共享状态是否用了 atomic/mutex？
- [ ] 外部调用是否有超时与读取上限？
- [ ] 方法是否 ≤ 40 行、正常路径零缩进？
- [ ] 新增指标标签是否有基数上限？
- [ ] `gofmt -l .`、`go vet ./...`、`go test -race ./...` 是否干净？
