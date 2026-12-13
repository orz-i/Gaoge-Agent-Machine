# Go 工具链与依赖安全基线

核验日期：2026-12-02。起点为 `206ab5262900e3ed50f7aec5e96c35c82a357d33`；首轮最终验证针对验收时尚未提交的治理工作树，分段提交及 `e9c14ec` 提交后本地补验见 [治理验收记录](archive/QUALITY_ACCEPTANCE.md)。依赖修改仅涉及 `go.mod`、`go.sum`，本文记录修复选择、兼容性与验收范围。

## 固定版本与修复依据

| 项目 | 原版本 | 当前固定版本 | 依据 |
| --- | --- | --- | --- |
| 发布/默认建议工具链 | go1.26.7 | **go1.27.4** | 官方下载接口标记为稳定版；已通过 `GOTOOLCHAIN=go1.27.4 go version` 实际运行。覆盖原报告的 12 项标准库可达漏洞修补。 |
| 最低 Go 声明 | 1.25.0 | **1.26.0** | OTel v1.47.0、gobwas/ws v1.5.0 均明确要求 Go 1.26，无法在完整修补时保留 Go 1.25。 |
| `go.opentelemetry.io/otel`、`otel/metric`、`otel/trace` | v1.35.0 | **v1.47.0** | GO-2026-6974 的 trace 修复起点；同组模块同步解析。 |
| `go.opentelemetry.io/otel/log` | 未显式列出 | **v1.47.0** | OTel v1.47.0 模块依赖引入。 |
| `go.opentelemetry.io/auto/sdk` | v1.1.0 | **v1.2.1** | OTel v1.47.0 要求的配套版本。 |
| `github.com/gobwas/ws` | v1.4.0 | **v1.5.0** | GO-2026-6940 的稳定修复版本；通过 chromedp 引入。 |
| `github.com/gorilla/websocket` | v1.5.3 | **v1.5.4-0.20240701034025-d67f41855da4** | GO-2026-6278 指定的修复提交；核验时版本列表没有更高稳定标签。模块代理确认提交为 `d67f41855da42d7bccd9ef050c49f7e54e783b95`，掩码密钥使用 `crypto/rand`。 |
| `golang.org/x/net` | 由 Gorilla 修补版本引入 v0.26.0 | **v0.62.0** | 清理 GO-2025-3503 等包级告警，以及 GO-2026-6860/6866 等模块级告警；按数据库已发布修复边界选择。 |
| `golang.org/x/sys` | v0.38.0 | **v0.49.0** | x/net v0.62.0 要求；同时覆盖 GO-2026-5024 的 v0.44.0 修复。 |
| `golang.org/x/term` | v0.37.0 | **v0.47.0** | x/net v0.62.0 要求，与 x/sys v0.49.0 协调。 |

上述版本通过官方 Go module proxy 的 `.info` / `.mod` 与实际 Go 模块解析核验，下载后的模块完整性检查通过。没有使用无版本约束的 `@latest` 或 `go get -u`。

`go.mod` 使用 `go 1.26.0` 和 `toolchain go1.27.4`，并已与主 agent 协调 CI/发布固定构建版本为 Go 1.27.4。`toolchain` 指令是自动选择工具链的建议下限；显式 `GOTOOLCHAIN` 或更高版本环境仍可覆盖它，发布入口应核对实际 `go version`。只改模块文件不会替换已发布二进制。

## 依赖兼容性

chromedp 仍为 v0.14.2，Moby API/client 仍为 v1.53.0/v0.2.2，`otelhttp` 仍为 v0.60.0；这些上游依赖使用修补后的传递依赖参与构建和回归。OTel 还要求 `logr v1.4.4`、`xxhash/v2 v2.3.0`，tidy 相应更新了间接依赖及依赖测试的校验和。

`go.sum` 和 `go list -m all` 仍可能出现 OTel `sdk`、`sdk/metric v1.35.0`：`go mod why go.opentelemetry.io/otel/sdk` 指向 `otelhttp.test` 的上游测试依赖。这两个模块没有进入本次产品构建和扫描的实际载入模块；本次没有运行第三方依赖自身的测试。此项不应被描述成整个模块图的所有潜在漏洞均已修复。

Go 1.26 分支使用已修补的 **go1.26.11** 完成 `go test -run '^$' ./...`，8 个包均编译通过；该检查只证明当前代码在这一最低主次版本分支可编译，不代表已在 Go 1.26 上完成运行验收。

## 漏洞扫描结果

使用 **govulncheck v1.10.0** 文本输出、符号级默认分析及官方数据库 `https://vuln.go.dev`。工具报告数据库更新时间为 **2026-11-24 15:56:00 UTC**。

| 目标 | 实际工具链 | 范围 | 结果 |
| --- | --- | --- | --- |
| Windows/amd64 | go1.27.4 | 当前工作树 `./...`，8 个根包、32 个载入模块及标准库 | **No vulnerabilities found**，退出码 0；没有额外包级或模块级告警。 |
| Linux/amd64、Darwin/arm64 | go1.26.11 | 当前工作树 `./...`，各 8 个根包、32 个载入模块及标准库，CGO 关闭 | **No vulnerabilities found**，均退出码 0；作为 Go 1.26 受支持分支的补充扫描。 |
| Linux/amd64、Darwin/arm64 | go1.27.4 | Windows 交叉静态扫描的初轮环境，PATH 基础 Go 为 1.26.7 | **初轮检查失败，退出码 1**；标准库语言版本探测错配。后续对照已定位，见下节，不属于必然的 Go 1.27 不兼容。 |
| Linux/amd64、Darwin/arm64 | go1.27.4 | Windows 交叉源码扫描，真实 go1.27.4/bin 位于 PATH 首位、`GOTOOLCHAIN=local` | 均为 **No vulnerabilities found**，退出码 0；各 8 个根包、32 个载入模块。 |
| Linux/amd64 原生 WSL2 | go1.27.4 | 真实 go1.27.4/bin 位于 PATH 首位，Linux scanner 同样由 go1.27.4 构建 | 历史及续接直连扫描因官方数据库 TLS 超时退出 1，均保留失败；`e9c14ec` 续接使用已有进程级代理后完整成功，8 个根包、32 个模块及标准库 **No vulnerabilities found，退出 0**，见续接记录。 |
| Windows/amd64、Linux/amd64、Darwin/arm64 | go1.27.4 | 本次重新构建的三个产品制品，`-mode=binary` 文本扫描 | 三个制品均为 **No vulnerabilities found**，退出码 0；二进制符号分析不替代源码调用链扫描。 |

原报告的 15 项静态可达漏洞包括 12 项标准库及 3 项第三方依赖。最初只完成三条第三方依赖链修补时，稳定源码快照扫描已降为 **0 项可达、2 项导入包级、19 项模块级**；这些非可达告警没有被算作可达漏洞，也没有因退出码为 0 而被忽略，随后通过 x/net/x/sys 的协调升级清理。

扫描过程中，其他 agent 的源码拆分曾导致 `Operations.Submit` 或质量工具方法暂时缺失，返回包加载失败。这些失败没有被计为“0 漏洞”。数据库网络失败、包加载失败、跨目标工具执行失败都必须单独判为检查失败；只有成功完成分析、打印结果并核对退出码后，才可记录本次零发现。静态扫描结论仅针对上述日期、数据库、构建目标及载入范围，不等同于逐项利用验证。

## Go 1.27 源码扫描的工具链探测问题

**结论：该错误可以在原生 Linux 复现，但不是 govulncheck v1.10.0 对 Go 1.27 的必然不兼容。** 错误触发条件是 PATH 上的基础 `go` 仍为 1.26，而模块模式通过 `GOTOOLCHAIN` 切换到 1.27.4。CI 若将真实 Go 1.27.4 的 `bin` 放在 PATH 首位，便消除了本次已验证的版本错配条件；只用 `GOTOOLCHAIN=go1.27.4 go install` 安装 scanner，仍不足以保证后续探测正确。

Windows 与 Linux 的 scanner 均由 **Go 1.27.4** 执行 `go install golang.org/x/vuln/cmd/govulncheck@v1.10.0` 构建，`go version -m` 均明确报告 `go1.27.4`、`golang.org/x/vuln v1.10.0` 和 `golang.org/x/tools v0.53.0`。Linux scanner 的构建目标为 linux/amd64、CGO_ENABLED=1；Windows 为 windows/amd64、CGO_ENABLED=1。不是 scanner 使用旧 Go 编译器的问题。

调用路径为 `vulncheck.LoadPackagesAndMods` → `packages.Load` → x/tools `gocommand.GoVersion`。x/tools v0.53.0 的 `internal/gocommand/version.go:24–33` 在获取 `context.ReleaseTags` 时强制 `GO111MODULE=off`；源码注释引用上游问题 [golang/go#68495](https://github.com/golang/go/issues/68495)。本机实测该模式绕过了工具链切换：Windows 报 go1.26.7，原生 WSL Linux 报 go1.26.0，而正常模块模式加载 go1.27.4 的标准库。`go/packages` 随后按探测值为标准库设置 `types.Config.GoVersion=go1.26`，检查 Go 1.27 源码时拒绝新语言特性。提前构建目标仅填充缓存，不会修正这个探测值。

在原生 Linux（Rocky WSL2，x86_64）使用上述 go1.27.4 构建的 Linux scanner，PATH 仍指向基础 go1.26.0、`GOTOOLCHAIN=go1.27.4`，稳定复现以下报错，退出码 **1**：

```text
.../go1.27.4.linux-amd64/src/internal/poll/splice_linux.go:237:21: use of promoted field splicePipeFields.rfd in struct literal of type splicePipe requires go1.27 or later
.../go1.27.4.linux-amd64/src/internal/poll/splice_linux.go:237:34: use of promoted field splicePipeFields.wfd in struct literal of type splicePipe requires go1.27 or later
.../go1.27.4.linux-amd64/src/math/rand/v2/rand.go:213:18: generic method requires go1.27 or later
```

Windows 交叉 Linux 得到相同文件、行列和诊断；交叉 Darwin 报 `math/rand/v2/rand.go:213:18`。将 Windows PATH 首位改为实际 go1.27.4/bin、使用 `GOTOOLCHAIN=local`，同一 scanner、同一工作树的 Linux 和 Darwin 交叉源码扫描均完整成功，无漏洞、退出码 **0**。原生 Linux 同样固定真实 1.27.4 入口后已越过类型加载，两次在数据库请求 `https://vuln.go.dev/index/modules.json.gz` 发生 `net/http: TLS handshake timeout`，均退出码 **1**；这些运行仅证明语言错误不再出现，没有计为完整扫描成功，也不能代替 Linux CI 的成功结果。

### CI 预检与门禁选择

默认方案仍是 Linux/Windows 原生 **Go 1.27.4 + govulncheck v1.10.0 源码扫描**。安装器与扫描进程应继承相同的真实 Go bin 路径；每个原生任务在安装前、扫描前都应保存并检查：

1. `go version` 和 `go env GOROOT`：实际为目标 Go 1.27.4。
2. `GO111MODULE=off GOTOOLCHAIN=local go version`：同样为 Go 1.27.4；不能只检查模块模式。
3. `GO111MODULE=off GOTOOLCHAIN=local go list -e -f '{{context.ReleaseTags}}' -- unsafe`：最高 release tag 为 `go1.27`。
4. `go version -m <govulncheck>`：scanner 为 v1.10.0，构建 Go 为 1.27.4。

第 2、3 条为 POSIX 环境变量写法；PowerShell 应在对应子进程环境设置同名变量。预检失败必须中止任务并报告版本错配；应修正 PATH，不应把包加载错误判为通过。

主线已据此使用固定 `GOTOOLCHAIN=go1.27.4` 的 `go env GOROOT` 解析真实工具链位置，Go 命令使用该位置的绝对路径，并将其 `bin` 置于所有工具 driver 子进程的 PATH 首位。**当前 CI 保持 Go 1.27.4 源码扫描，不启用 1.26.11/source + 1.27.4/binary 的替代门禁。** 上表 Go 1.26.11 结果和已完成的 binary 扫描属于独立补充证据。

原生 CI 的通过条件为“工具版本预检成功 **且** scanner 安装成功 **且** Go 1.27.4 源码扫描完整成功、退出码 0”。数据库失败、类型加载错误、panic、工具执行失败或任一非零退出都阻断；不得使用 `continue-on-error`、`|| true`，不得在加载错误后自动切换检查方式并放行。若未来改变检查方案，需单独审查配置及验收语义。

## 构建与运行验证

| 检查 | 实测结果 |
| --- | --- |
| `go mod tidy` | 通过。 |
| `go mod tidy -diff` | 退出码 0，无差异。 |
| `go mod verify` | `all modules verified`。 |
| Go 1.27.4 Windows/amd64 产品构建 | 通过；`go version -m` 确认二进制使用 go1.27.4 及上表依赖版本，源码基线 `206ab52`、`vcs.modified=true`。 |
| Go 1.27.4 Linux/amd64、Darwin/arm64 产品交叉构建 | 通过；构建信息确认 go1.27.4、最终依赖及 `CGO_ENABLED=0`，未执行目标二进制。 |
| 当前工作树 Windows race 回归 | **通过，退出码 0**。启用实际 Edge 和重新构建的服务二进制，7 个含测试包全部通过；142 个顶层测试通过，含子测试共 730 个通过事件，0 失败。 |
| 实际浏览器链 | Edge **158.0.4370.45**；`TestBrowserAcceptance`、`TestBrowserEndsWithTerminatedOwner`、`TestBrowserService` 通过，覆盖动作、截图、关闭/重开及进程回收。 |
| WebSocket/mTLS 服务 | `TestServerProcess`、`TestRemoteService` 通过，覆盖 PTY、文件、鉴权、TLS 信任拒绝、重连及服务重启。 |
| 修复后的三个 fixture | `TestScreenshotWriteFailureDoesNotAppendJSON`、`TestServeConsoleClose`、`TestRemoteAcceptanceFixture` 均在上述全仓 race 运行中通过，最后一项包含 A–F 业务与重启后的清理。 |

这次最终回归显式设置 `GAM_SERVER_BINARY` 为本次 Go 1.27.4 重新生成的 `gam-final-security-windows-amd64.exe`，同时设置 `GAM_BROWSER_EXECUTABLE` 为上述 Edge，执行 `go test -race -count=1 -timeout 240s -json ./...`。它是独立于主线 `quality test` 默认快测的额外验收；integration 包 28.51 秒、machine 包 33.57 秒。共跳过 14 个测试：12 项仍缺环境的外部能力入口，以及 `TestWindowsTTYHelper`、`TestWindowsLockHelper` 两个仅供辅助进程调用的入口；没有把无测试文件的 api/v1 包计入测试跳过数。首轮暴露的 ACL、已退出进程清理和重启前旧 client 问题，由对应代码 owner 修复后均在本轮验证通过。

本节首轮尚未满足的外部验收包括 Docker/guest/desktop、物理双设备、Linux 浏览器/服务及 macOS 原生运行。`e9c14ec` 续接已补齐 Linux 浏览器、真实服务、Docker/guest/desktop/本机远程节点专项及完整统一能力入口，其余边界见最新 [治理验收记录](archive/QUALITY_ACCEPTANCE.md)。交叉构建或静态扫描不代表这些运行验收已完成。已有 `dist/`、已部署二进制及容器没有在本子任务中替换，发布时需以修补工具链重新生成并检查构建信息。

## Linux 原生产品补充验证

2026-12-02 在 Rocky WSL2 的 `/mnt/d/Gaoge-Agent-Machine` 对当前工作树执行独立验证。真实工具链为 `/root/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.4.linux-amd64/bin`，位于 PATH 首位；设置 `GOTOOLCHAIN=local`、`CGO_ENABLED=1`、`GOFLAGS=-mod=readonly`。报告根目录为 **`/root/.cache/gam-security-linux-20261202-product`**，位于 Linux 文件系统且在仓库外，没有覆盖 Windows 报告。

| 检查 | Linux 原生结果 | 报告 |
| --- | --- | --- |
| `QUALITY_REPORT_DIR=.../quality-test go run ./tools/quality test` | **通过，退出码 0**。90 个顶层测试通过，含子测试共 676 个通过事件，0 失败；8 个包均完成，machine 包 8.342 秒。 | `quality-test/tests.jsonl`、`tests-summary.json`、`validation-summary.json`、`exit-code.txt`。 |
| 默认能力集产品覆盖率 | **51.1%，1694 / 3313 条语句**。统一入口要求 race，使用 `-covermode=atomic` 并通过 `-coverpkg` 汇总产品包，排除 tools 包的覆盖率分母。未设置基准 ref，本轮没有执行覆盖率基线比较。 | `quality-test/coverage.out`、`coverage.txt`、`coverage-counts.json`。 |
| 全仓 golangci-lint v2.14.0 `run ./...` | **本轮退出码 1，产品代码 0 条告警**。3 条临时告警均在同期收尾的 tools/quality 中：`coverage.go:30` 的 gofumpt、goimports，以及 `main_test.go:112` 的 staticcheck SA1019（`runtime.GOROOT` 已废弃）。最终工具告警状态以主线收尾后的全仓 lint 报告为准。 | `lint/lint.json`、`lint.txt`、`version.txt`、`build-info.txt`、`exit-code.txt`。 |
| govulncheck v1.10.0 源码 `./...` | **检查失败，退出码 1**：`Get "https://vuln.go.dev/index/modules.json.gz": net/http: TLS handshake timeout`。本轮按请求仅补扫一次，没有自动放行，也没有计为零漏洞。 | `govulncheck/govulncheck.txt`、`version.txt`、`build-info.txt`、`exit-code.txt`。 |

golangci-lint 由真实 Go 1.27.4 执行 `go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0` 固定构建，版本输出为 `2.14.0 built with go1.27.4`，`config verify` 通过。上述三条已交由主线门禁 review 收尾；本子任务未改动工具或产品代码，也未将该次非零退出改记为通过。

主线收尾已修正这些工具告警。随后使用真实 Go 1.27.4 驱动完成 Windows 全仓、
Linux/amd64 与 Darwin/arm64 交叉全仓严格 lint，均为 **0 issues**；相应 JSON 位于
`.cache/quality/reports/lint.json`、`lint-linux.json`、`lint-darwin.json`。
最终统一入口及六目标制品扫描结果另见 [治理验收记录](archive/QUALITY_ACCEPTANCE.md)。

这轮使用统一入口的默认能力集，17 个跳过项全部为显式外部能力入口：integration 的 BrowserService、DesktopService、RemoteAcceptance、RemoteAcceptanceFixture、RemoteDockerNode、RemoteService、ServerProcess，以及 machine 的 BrowserAcceptance、DockerDesktopFixture、DockerGuestFiles、DockerOperations、DockerPolicyEngine、DockerPolicyRejectImageVolumes、DockerScopeEngine、DockerTerminalInputDoesNotBlockLease、DockerTerminalLease、DockerLifecycle。具体原因保存在 JSON 日志，均为缺少相应 `GAM_*` 验收配置。本轮未运行 Docker、远程物理设备或 Linux 浏览器/服务能力验收；不将这些 skip 当作完成。

统一测试于 08:17:18–08:17:44 UTC 完成，metadata 记录源码基线为 `206ab5262900e3ed50f7aec5e96c35c82a357d33`、`sourceTreeSHA256=d1a36c76016dc45501d9aacdb0394fcb08413a34a738abf24ca26babc7ca49be`，当前工作树包含同期治理改动。Linux 默认能力集的原生 race/覆盖率验证已完成，产品代码在本次全仓 lint 中零命中；临时工具告警以最终主线 lint 为准。原生源码漏洞门禁的数据库网络失败保持未通过，不将上述成功项表述为 Linux 全部验收成功。

## 续接：Linux 原生扫描与能力补验

2026-12-02 对干净的 `e9c14ec4b72ee5f9d4c1cfb42855c06504f3c841` 补验。
固定工具链的真实 bin 仍位于 PATH 首位，`GOTOOLCHAIN=local`；正常及
`GO111MODULE=off` 探测均为 **go1.27.4**，最高 release tag 为 `go1.27`。
复用的原生 linux/amd64 govulncheck **v1.10.0** 经 ELF、构建信息和 SHA-256 核验，
实际由 **go1.27.4** 构建，没有降低扫描工具链或更改失败门禁。

| 本轮原生源码扫描 | UTC 时间 | 结果 |
| --- | --- | --- |
| `attempt-01-direct` | 09:55:40–09:56:27 | 官方数据库 `index/modules.json.gz` 请求 TLS handshake timeout，**退出 1**，保留为失败。 |
| `attempt-02-existing-proxy` | 09:58:04–09:58:18 | 仅对子进程设置已有的 `HTTP_PROXY` / `HTTPS_PROXY` 和本机 `NO_PROXY`，TLS 校验开启；**8 个根包、32 个模块、Go 1.27.4 标准库完整分析，No vulnerabilities found，退出 0**。 |

成功命令为原生 scanner 的 `-db=https://vuln.go.dev -format=text -show=verbose ./...`。
官方数据库 metadata 请求经同一已有代理返回 HTTP **200**、TLS 验证结果 **0**，
`modified=2026-11-24T15:56:00Z`。没有改动全局代理、持久环境、模块或跟踪文件。
直连通路仍未恢复；成功复现需要证据中记录的已有进程级代理或其他已验证通路。
此次成功补齐原生源码扫描，但不覆盖或改记任何历史网络失败。

证据在 `/root/.cache/gam-quality-resume-20261202-095447-sOxkkT/security`，
含 `summary.json`、两次完整文本及真实退出码、预检、数据库原始响应、
`SHA256SUMS.txt` 与退出 0 的证据校验结果。

同一提交还完成 Linux 原生严格 lint **0 issues**、真实服务三个指定顶层测试
及 Chrome **145.0.7632.159** 的两个浏览器/服务顶层测试，均取得 exact pass、
0 fail、0 skip；服务进程 counters 独立保留，不并入快速测试覆盖率。
Windows 完整统一入口亦在显式原始基准 `206ab52` 下重新通过，模块完整性、整洁性、
源码及新原生制品扫描均成功。新证据路径见 [治理验收记录](archive/QUALITY_ACCEPTANCE.md)。
现有 Docker Desktop 正常启动后，11 个 Docker/guest/desktop/本机远程节点指定测试
均通过；随后完整 `quality capabilities` 退出 0，17 个指定能力入口全部 exact pass。
原有镜像和卷保留，临时资源清理；这些本机 fixture 结果不替代物理双设备验收。

## 复现与证据

本机原始证据保存在仓库外：`C:\Users\mouta\AppData\Local\Temp\opencode\gam-dependency-security-20261202`。最终 Windows 回归为 `test-final-edge-service-windows.jsonl`、同名前缀的 `-stderr.txt` / `-exit.txt` 和 `binary-buildinfo-final-windows.txt`；最终 Windows 源码扫描为 `govulncheck-final-native-windows.txt`。PATH 对照证据为 `govulncheck-{linux,darwin}-fixed-path.txt`、`govulncheck-native-linux-old-bootstrap.txt`、`govulncheck-native-linux-go1274*.txt` 和 `scanner-buildinfo-native-linux.txt`；兼容编译及三平台制品扫描保存在相应命名日志中。临时二进制也位于该目录，不作为已发布制品。

PowerShell 中可使用以下固定版本命令复现；实际扫描要保存文本结果及进程退出码：

```powershell
$env:GOTOOLCHAIN = 'go1.27.4'
$securityGoRoot = (go env GOROOT).Trim()
$securityGo = Join-Path $securityGoRoot 'bin\go.exe'
$env:PATH = (Join-Path $securityGoRoot 'bin') + ';' + $env:PATH
$env:GOTOOLCHAIN = 'local'
$env:GOFLAGS = '-mod=readonly'
& $securityGo version
& $securityGo mod tidy -diff
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
& $securityGo mod verify
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
& $securityGo run golang.org/x/vuln/cmd/govulncheck@v1.10.0 -db=https://vuln.go.dev -format=text -show=verbose ./...
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

# 用真实的报告目录及浏览器绝对路径替换占位符。
$env:GAM_SERVER_BINARY = '<report-dir>\gam-final-security-windows-amd64.exe'
$env:GAM_BROWSER_EXECUTABLE = '<browser-path>\msedge.exe'
& $securityGo build -o $env:GAM_SERVER_BINARY ./cmd/gam
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
& $securityGo version -m $env:GAM_SERVER_BINARY
& $securityGo test -race -count=1 -timeout 240s -json ./...
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
```

交叉静态扫描应先在主机平台安装固定版本 `govulncheck`，再给该原生工具设置目标 `GOOS/GOARCH`；不能在 Windows 上带着 `GOOS=linux` 直接 `go run` 工具并尝试执行 Linux 程序。

资料：

- [Go 官方稳定版本接口](https://go.dev/dl/?mode=json)、[工具链选择规则](https://go.dev/doc/toolchain)。
- [GO-2026-6974](https://pkg.go.dev/vuln/GO-2026-6974)、[GO-2026-6940](https://pkg.go.dev/vuln/GO-2026-6940)、[GO-2026-6278](https://pkg.go.dev/vuln/GO-2026-6278)。
- [GO-2026-5024](https://pkg.go.dev/vuln/GO-2026-5024)、[GO-2025-3503](https://pkg.go.dev/vuln/GO-2025-3503)、[GO-2026-6860](https://pkg.go.dev/vuln/GO-2026-6860)、[GO-2026-6866](https://pkg.go.dev/vuln/GO-2026-6866)。
- [OTel v1.47.0 模块最低版本](https://proxy.golang.org/go.opentelemetry.io/otel/@v/v1.47.0.mod)、[gobwas/ws v1.5.0 模块最低版本](https://proxy.golang.org/github.com/gobwas/ws/@v/v1.5.0.mod)、[x/net v0.62.0 配套约束](https://proxy.golang.org/golang.org/x/net/@v/v0.62.0.mod)。
