# 协商桌面会话接入

公共入口见 [`machine/desktop_session.go`](../../desktop_session.go)，驱动约定见 [`driver.go`](driver.go)。`machine` 使用别名，`hostdesktop` 直接导入 `machine/internal/desktop`，两者持有同一个 `*desktop.Session`。

## G · HTTP 和生命周期

在启动前校验摘要、严格解码、用途授权、目标、运行实例和 `discovery.Match(req)`。`discovery` 为服务端按策略过滤的 `v1.DesktopDiscovery`，`Desktops` 和 `Capabilities` 都须非 nil。创建和登记沿用 `openComputer` 的准入锁、限额、`c.info` 和 `c.ctx`。用创建时的 `desktopauth.Policy` 和受信 `desktopauth.Target` 构造回调。

```go
opts := machine.StrictDesktopOptions{
    Info: c.info, Request: req, Discovery: discovery,
    Reauthorize: func(ctx context.Context) error {
        if err := ctx.Err(); err != nil { return err }
        return policy.Reauthorize(target, req.Require)
    },
}
// 由适配器准备实际资源。无现有租约的驱动可直接调用公共构造器。
strict, created, err := machine.NewStrictDesktopSession(c.ctx, opts, driver)
if err != nil { return err }
if err := strict.Check(c.ctx); err != nil { return errors.Join(err, strict.Close()) }
```

`New` 接收驱动所有权，即使创建失败也会关闭并合并清理错误。Host 在自身包内传入原锁和 gate 并完成 `desktop.New`，G 直接接收同一组返回值。注册前仍需核对服务端固定的运行实例。201 单次返回 `created`。`computerSession` 仅持 `*machine.StrictDesktopSession`，订阅 `strict.Done()` 令 `c.cancel()` 生效，回收时调用幂等 `strict.Close()` 并报告错误。策略回调可多次、并发调用，不取服务准入锁，不捕获已结束的 HTTP 请求。`Info()` 是脱敏副本。两种列表都用它，跳过已结束会话。

```go
state := strict.Info()
shot, err := strict.Screenshot(ctx, token, v1.DesktopScreenshotOptions{})
snapshot, err := strict.Snapshot(ctx, token, query) // v1.DesktopElementQuery
result, err := strict.Action(ctx, action)           // v1.DesktopStrictAction

// 换权请求独立处理，先核对签名和用途。只在成功分支传 true。
values := r.Header.Values(desktopauth.AuthorizationHeader)
if err := policy.AuthorizeControl(target, *state.Bound, state.ID, change, values); err != nil {
    return err
}
grant, err := strict.Control(ctx, change, true) // v1.DesktopStrictControl
```

观察返回 `v1.DesktopScreenshotResult` 或 `v1.DesktopSnapshot`。编码完成后、写出响应头前调用 `strict.CheckObservation(ctx, observationID)`。它会重查运行绑定、授权、采集目标和观察号，失败时整帧丢弃。`Current` 仅检查缓存。保留观察 ID、显示 ID 和实际几何响应头。可写观察使用本轮 `X-Desktop-Control-Token`，只读传空串。列窗传空查询，随后用列表中的 `windowId` 和 `IncludeTree`。公共层返回控件树前清空所有 `Password` 控件的 `Value`。

只开放 HTTP，在直连升级和隧道 Ready 前拒绝协商会话的 WS。调用 `Control` 前不要持会话外层互斥锁或等待 `Check` 和动作结束。`Action` 与 `Control` 成功分别回 200 `v1.DesktopActionResult` 和 `v1.DesktopControlResult`。交还请求解码后即按手动令牌和代次登记断线清理，直到成功或拒绝响应刷新完毕。`strict.Cause()` 保留首次终止原因，包含后台复核失败，清理错误由 `Close()` 返回。

## H · 私有驱动和后续适配器

`machine.StrictDesktopDriver` 即 `desktop.Driver`。没有现成控制器时同时留空 `opts.Lease` 和 `opts.Gate`。每次 `Binding(ctx, target)` 在 gate 内、租约锁外执行，可向工作进程查证。返回 `machine.StrictDesktopBinding`，其中 `MachineID`、`Instance` 固定机器运行实例、登录域或新工作进程和实际采集源，`IsolationID` 仅私有域填写，固定独占显示和输入设备。`Bound` 由实际资源和获准范围产生，与请求精确相等，`Display` 为所选整帧像素映射。`View` 标识会变化的原生目标版本，跨查询可比较，同名窗口替换、焦点转移或控件归属变化要更新。分配新的公开引用本身不改变 `View`。`Target{}` 核验会话，非空 `Target` 还需查验当前窗口、弹窗、控件、焦点、点击位置和原生动作资格。

```go
// 在 Execute(ctx, action, dispatch) 内逐批执行。send 和 await 为驱动实现。
for _, batch := range batches {
    if err := dispatch(func() error { return send(batch) }); err != nil {
        return machine.StrictDesktopReceipt{}, err
    }
    if err := await(ctx, batch); err != nil {
        return machine.StrictDesktopReceipt{}, err
    }
}
return machine.StrictDesktopReceipt{}, nil // 已确认派发，尚未回读目标效果
```

`dispatch` 会先再次调用 `Binding`，再在租约读锁内执行短发送。不能跨 `dispatch` 持有 `Binding` 要取的命令锁。禁止把等待工作进程回复、策略读取或整段输入塞入回调。串行提交，上一批确认后才可发下一批，取消后等待已提交批次停下。`Stop(ctx)` 在 gate 内确认停止并释放按键和按钮，可以重复调用。`Done()` 返回非 nil 通道，资源永久退出时关闭。`Close()` 在 gate 外执行，释放本会话资源，驱动丢失或排空超时时要能打断未完成的传输。仅当回读核实目标效果才设置 `Receipt.EffectReadBack`。

## I · 物理宿主

```go
opts.Gate = d.gate
if opts.Request.Require.InputPolicy != v1.DesktopPolicyReadOnly {
    opts.Lease, opts.Notify = &d.lease, d.events.NotifyState
}
strict, created, err := desktop.New(d.ctx, opts, adapter)
```

在启用监听、公布会话前初始化，复用填好一个槽的 gate 和新鲜的原租约。只读跳过写租约、热键及输入监控。使用底层采集、显式原生输入或显式 `accessibility` 路径。驱动读结果带实际尺寸、显示 ID，快照带 `Windows` 和 `Displays` 列表，清空控制和观察字段。控件公开引用每棵树重新生成，公共层传回驱动原引用。不可重入旧动作流程、`AcknowledgeLocked`、默认窗口选择或拔屏后改选首屏。

仅共享桌面的可信本机接管走 `strict.PhysicalTakeover(ctx)`。已确认的手动断开走 `strict.DisconnectManual(cleanupCtx, epoch, token)`，用独立清理上下文。两者均保持 manual 且不发令牌。普通 HTTP 请求结束不代表手动断开。重领需重新授权并换代，交还还需当前手动令牌。

驱动事件使用 `strict.Invalidate(reason)`。可写宿主已经持有原租约写锁时，原子更新缓存并调用 `strict.InvalidateLocked(reason)`。锁屏传 `desktop.ErrLocked`，目标失效传 `v1.ErrElementStale` 或 `control.ErrStaleObservation`，永久撤权、采集源丢失和替换传 `desktop.ErrEvidenceLost`。原生错误可用 `errors.Join` 保留。空闲时每秒复核一次，锁屏恢复后仍须重新观察。显示映射或实例改变即关闭，需要再次协商。换权、停止及关闭排空各自最多等待 5 秒，驱动须遵守取消并限时完成原生清理。

## 错误和契约测试

按 `errors.Is` 处理，优先匹配 `machine.ErrDesktopOutcomeUnknown` 或 `machine.ErrDesktopFrozen`。返回 503 `outcome_unknown`、`retry:false`，省略 `delivery`，不得重放。只有派发前可证明的拒绝（含 `machine.ErrDesktopNotDelivered`）才能返回 `delivery:not_delivered` 和 `retry:false`。定向引用过期时优先返回 `element_stale`。明确的录屏或输入权限丢失返回 403，优先于通用能力不足。

`New` 和 `Close` 的清理失败可用 `errors.As` 提取 `*machine.DesktopCleanupError`，也匹配 `machine.ErrDesktopOutcomeUnknown`。若适配器在调用 `New` 前自行回滚失败，应将非空清理错误包装为 `&machine.DesktopCleanupError{Err: cleanupErr}` 再与启动错误合并。服务保留首个清理失败供 `Server.Close` 诊断，HTTP 仅发送脱敏消息。

在适配器替身或专用可写测试环境中复用 `machine/internal/desktop/desktoptest`。`Run` 接管并关闭测试会话。`RunInterrupted` 接收另一份尚未构造会话的可写驱动，在首批发送后取消请求，检查停写确认和未知送达。定向样例另传 `Sample.WindowID` 和 `Mode: "accessibility"`。公共故障测试可用 `go test -race ./machine/internal/desktop` 运行。

```go
sample := desktoptest.Sample{Action: v1.DesktopStrictAction{Kind: "type", Text: new("fixture")}}
desktoptest.Run(t, strict, created, sample)
desktoptest.RunInterrupted(t, freshOpts, freshDriver, sample)
```
