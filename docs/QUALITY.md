# 代码质量检查

本地和 CI 使用 `go run ./tools/quality <command>`。工具版本统一记录在
`.quality-tools.json`，不依赖开发者全局安装的最新版。发布编译器固定为
Go 1.27.4。根模块和 `api/` 的最低声明为 Go 1.26.0，最低受支持分支的兼容性任务使用已修补的
Go 1.26.11。OTel 1.47 和 gobwas/ws 1.5 要求 Go 1.26。
`workbench/` 的 Go 版本和独立 CI 见 [Workbench 指南](../workbench/README.md)。

## 本地入口

从仓库根目录运行，工具安装需要 PowerShell 7.4+。Linux/macOS 也使用 `pwsh`。
安装器只安装所选的固定版本；Go 工具和下载的原生程序放在 `.cache/quality/bin`，
PSScriptAnalyzer 使用固定模块版本。

```sh
pwsh -NoProfile -File scripts/install-quality-tools.ps1
go run ./tools/quality check
```

| 命令 | 检查内容 |
| --- | --- |
| `fmt` | 统一受治理源码和配置的 CRLF 为 LF，执行 gofumpt/goimports |
| `lint` | LF、配置校验、全平台文件格式、根模块和 `api/` 各自的当前平台严格 Go lint、actionlint |
| `scripts` | POSIX ShellCheck、shfmt、PSScriptAnalyzer |
| `api` | 核验独立协议模块和根模块引用，离线运行协议 race 测试并核对关键契约 |
| `test` | 先执行 `api`，再执行根模块原生 race 测试、产品覆盖率对比并记录 skip |
| `acceptance` | 构建真实服务并执行跨进程 PTy、mTLS、本机远程 fixture；指定入口缺失或 skip 即失败 |
| `capabilities` | 复用真实 Docker、Browser、Desktop、远程节点验收，包含下列专用桌面检查 |
| `desktop` | 独立构建当前服务，验收受管 Worker、严格服务、回环 mTLS 操作者轮换和双 Xvfb 并行操作 |
| `build` | Linux/macOS/Windows × amd64/arm64 六目标构建、编译器核对、SHA-256 |
| `dup` | 全平台生产 Go 重复率为 0；测试、Shell、PowerShell 分别输出观察报告 |
| `security` | 根模块与 `api/` 分别运行 `go mod verify`、`go mod tidy -diff`，另做根模块当前平台源扫描及重新构建制品的 govulncheck 二进制扫描 |
| `versions` | 校验实际 Go 工具和 jscpd 版本 |
| `check` | 顺序执行 lint/scripts/test/build/dup/security，任一步失败即返回非零；真实服务/外部能力验收单独运行 |

`fmt` 会修改文件，其他检查不会自动修复或刷新债务。脚本格式化使用
`shfmt -i 2 -ci`，自动格式化 Go 后仍需检查脚本。PowerShell 构建入口继续兼容
Windows PowerShell 5.1。`scripts` 和包含它的 `check` 需要 PowerShell 7.4+，
`api`、`test` 可直接使用 Go 工具链和可用的 C 编译器。

报告默认写入 `.cache/quality/reports`，可用 `QUALITY_REPORT_DIR` 指定其他目录。
报告包含源码 Git SHA、工作区状态、源码树内容哈希、工具版本和 lint 配置哈希。
六目标制品有独立的构建信息及哈希清单；交叉构建不能代替目标系统原生验收。

## 核心规则与例外

`.golangci.yml` 显式启用正确性和生命周期规则，包括 `errcheck` 的显式丢弃错误、
类型断言检查，以及 `gocyclo` 的生产函数复杂度上限 15。测试代码仍检查错误返回值、
编译、类型和其他正确性问题，仅不应用生产函数复杂度门槛。当前核心规则没有按告警
总数放行的历史基线；必须全量通过。

重要写入、同步和发布错误应向调用方返回或合并。失败路径的资源回收、已经消费完的
只读句柄关闭、诊断输出等如需保留 best effort，使用窄范围的
`//nolint:<规则> // 具体原因`。`nolintlint` 强制指定规则、给出解释并拒绝无效豁免。
不能用 `_ = f()` 或排除整个测试目录代替错误处理。

扩展规则（例如 gosec 的信任边界、认知复杂度、导出 API 文档和 SDK 枚举穷尽性）
需要按原调研报告继续分诊，不把所有命中自动当作已确认缺陷或核心检查通过的前提。
新增阻断规则时必须记录实际适用范围与必要例外。生产 jscpd 使用原调研相同的
100 tokens、10 行、weak 模式，扫描完整源码集合，包含所有平台；不通过增大分母
或只扫描修改文件隐藏克隆。
扫描覆盖新增加的顶层源码目录；对超出显式 10 MiB/100000 行限制的生产文件，
预检直接失败，不允许 jscpd 静默跳过它们。

## 测试和覆盖率口径

根目录的 `go test ./...` 会跳过嵌套的 `api/go.mod`。`test` 和 `check` 都包含独立的
`api` 步骤。两套快速测试固定使用 Go 1.27.4、`-race -count=1 -timeout=180s`，清空继承的
`GAM_*` 能力开关，设置 `GOWORK=off`、`GOFLAGS=-mod=readonly` 和 `CGO_ENABLED=1`。
缺少 race 所需的 C 编译器会失败。已安装固定 Go 工具链时，可单独离线复查协议。

```sh
GOWORK=off GOPROXY=off GONOPROXY=none go run ./tools/quality api
```

`api` 关闭模块下载，核对 `go -C api list -m all` 只列出协议模块本身，并确认根模块实际使用
本仓库的 `./api`。`go -C api test` 运行全部协议包。[必过清单](../tools/quality/api.go)使用完整包名
`github.com/orz-i/Gaoge-Agent-Machine/api/v1`，覆盖 Schema 与导出类型、Operation 扩展、旧版
JSON、协议往返及可选环境字段。桌面协议还要求四种策略分别通过，覆盖单候选精确匹配、授权参数和
白名单、正文摘要、旧入口拒绝协商、严格 JSON、观察范围、凭据轮换、动作结果与禁止重试、协商报文
和会话列表 Schema。证据保存在 `api-tests.jsonl` 和 `api-tests-summary.json`，独立 lint 报告为
`api-lint.json`。

覆盖率比较仅使用根模块的 `go list ./...` 产品包，保持 `-covermode=atomic` 和 `-coverpkg`
共同插桩。独立 API 测试不合入根模块 profile，也不要求历史基准具备当前的协议测试。
治理工具代码不计入产品覆盖率，但其测试仍执行。根模块事件保存在 `tests.jsonl`，通过/失败计数和每个跳过入口保存在
`tests-summary.json`。这与调研报告中的包内插桩 39.0% 不是同一口径。

所有 native CI 作业在同一 runner 上以同一个已修补编译器、相同命令重新测试基准提交，
要求快速测试总覆盖率不下降。比较直接使用 profile 的已覆盖/总语句数，合并同一代码块的
多包计数，并以精确比例判断；50.00% 降到 49.99% 也不能因显示舍入而放行。可本地复现：

```sh
QUALITY_BASE_REF=origin/main go run ./tools/quality test
```

```powershell
$env:QUALITY_BASE_REF = 'origin/main'
go run ./tools/quality test
Remove-Item Env:QUALITY_BASE_REF
```

入口创建临时 detached worktree，读取基准，不修改当前分支。基准 ref 无法解析、测试
失败、覆盖率缺失或损坏都会阻断；不会自动建立一个较低的新基线。对比报告以 `base-`
开头。PR 和合并队列使用事件基准，main push 使用推送前的提交，定时运行使用第一父提交，手动运行须指定基准。CI 缺失基准、基准等于候选或不属于候选祖先均失败。无基准的本地运行只报告候选结果，不能作为覆盖率对照。

覆盖率总数不能替代关键行为断言。worker 锁交接、去重冲突、unknown 不重放、进程树
取消、路径边界、TLS/ACL 和终端断连仍由专项测试验证。新增逻辑的 80% 变更覆盖率
暂不作为门禁；跨进程与 guest/worker 的计数回收稳定前，不将其与快速测试数据混合。

## CI 与验收

`.github/workflows/quality.yml` 覆盖 pull request、main push、merge group、手动和每周
定时运行。所有第三方 Action 固定到 commit；依赖和 Action 更新由 Dependabot 提交
供审查。CI 保存 lint JSON、测试事件、skip 清单、覆盖率、扫描文本及构建信息。

Windows/Linux 执行严格 lint、脚本、重复检查和漏洞扫描。Windows/Linux/macOS 执行两套
原生 race。Go 1.26 兼容性任务另行离线执行 API 测试并编译根模块测试。六目标构建独立运行。
服务任务构建带覆盖率插桩的真实 CLI，用 `github.com/orz-i/Gaoge-Agent-Machine/api/...`
匹配独立协议包，运行跨进程 WebSocket/PTy、mTLS 和本机远程 fixture，独立保留 `GOCOVERDIR`。
强制终止的子进程可能没有完整写出 counters，该数据不并入快速测试门槛。

各类 CI 事件还会在 Ubuntu 24.04 runner 运行 `go run ./tools/quality capabilities`。CI 指定
`GAM_DOCKER_HOST=unix:///var/run/docker.sock`，在同一引擎拉取 `node:24-bookworm-slim` 和
`postgres:16-alpine`，用当前源码构建 `gaoge-agent-machine:ci-desktop`，检查 Worker 标签
`xvfb-1` 并记录 `docker version`。`verify-v03.sh`（Windows 为 `verify-v03.ps1`）预检真实浏览器
和桌面镜像，调用 `verify-v02`，再独立运行远程节点 fixture。每次新建 `capabilities-*` 报告目录。
所有必过项均按完整包名和测试路径核对一次 pass，缺失、跳过、重复通过、子项跳过、进程失败或
JSON 损坏都会阻断。常规快速测试允许记录外部能力 skip。

- `machine/browser` 必须通过 `TestBrowserAcceptance` 和 `TestBrowserLiveEngine`，Windows 还要求
  `TestBrowserEndsWithTerminatedOwner`。单独复验时应指定 `./machine/browser`，`./machine` 不含子包。
- `integration` 核对 `TestBrowserService`、`TestDesktopService`、`TestServerProcess`、`TestRemoteService`
  和 `TestRemoteAcceptanceFixture`，Windows 还要求 `TestServeConsoleClose`。
- `remote-node-tests.jsonl` 单独核对 `integration/TestRemoteDockerNode` 及其子项
  `TestRemoteDockerNode/local_rejects_isolated`。该节点在 Docker bridge 上监听，宿主只发布回环端口。
  两种隔离请求都必须返回 409 且零会话。完整清单见 [capabilities.go](../tools/quality/capabilities.go)。

`capabilities-tests.jsonl` 保留上述全包验收及 `machine/TestDockerDesktopFixture`，还要求当前版本
的旧 Guest 入口通过 `TestDockerDesktopLegacyTextTakeover`、`TestDockerDesktopLegacyManualDisconnect`、
`TestDockerDesktopLegacyIdleEditorLoss` 及退出、挂起、Worker 中断、按键未释放四个子项。
`verify-v02` 从全包阶段（POSIX 150 秒，Windows 400 秒）移出耗时的
专用桌面测试，复用同一次构建的 `GAM_SERVER_BINARY`、Docker 地址和桌面镜像。质量入口为下列
四组分别运行 `go test -race -count=1 -json`。每组都有独立超时和 `*-summary.json`。

| 原始报告 | 超时 | [专用桌面必过清单](../tools/quality/desktop.go) |
| --- | --- | --- |
| `desktop-machine.jsonl` | 300 秒 | `machine/TestDockerDesktopWorker*` 和 `TestDockerDesktopStrict*`，含两款编辑器、目标失效、接管、撤权、PTY 中断、停写和回收故障 |
| `desktop-service.jsonl` | 360 秒 | `integration/TestStrictDesktopService`，`direct`、`reverse`、`mtls` 及各自的 `gam.fixture.editor`、`org.python.idle`，提供旧服务时还须验证旧端 |
| `desktop-remote.jsonl` | 180 秒 | `integration/TestRemoteDesktopAcceptanceFixture`，`rotate_operator`、`gam.fixture.editor`、`org.python.idle`，核实原会话失效和私有草稿回读 |
| `go-test.jsonl` | 240 秒 | `machine/TestDockerDesktopIsolationParallel`，`baseline`、`focus_restore`、`gam.fixture.editor`、`org.python.idle` |

`capabilities` 依次从 `GAM_DOCKER_HOST`、`DOCKER_HOST`、当前 Docker context 选择本机引擎，
固定到同一 Unix socket、Windows 本地命名管道或回环 IP 及端口。它只传入浏览器、镜像、引擎和可选的旧服务路径，
重设其余 `GAM_*` 环境变量。`verify-v02` 的全包测试也精确排除 `TestRemoteDesktopAcceptance`、
`TestRemoteAcceptance` 和单独运行的 `TestRemoteDockerNode`。外部设备只能通过各自的专项入口验收，
详见[远端私有桌面验收](DESKTOP_REMOTE.md)和[双设备验收手册](archive/REMOTE_ACCEPTANCE.md)。

本机已预载三种镜像时，可以直接执行以下命令。按本机安装情况替换浏览器、套接字和桌面镜像。
浏览器测试以 `--headless=new` 启动独立 Chromium，每个会话创建新 profile，访问本地测试站点。
macOS arm64 上已用 Chrome for Testing 159.0.8154.6 通过上述三项浏览器测试。Playwright 缓存中的
`chromium_headless_shell-1248` 和 `chromium_headless_shell-1255` 在 `TestBrowserLiveEngine` 的历史
导航中出现 `Not attached to an active page (-32000)`，复验时可指定 Chrome for Testing 的完整程序。

```sh
set -eu
export GAM_BROWSER_EXECUTABLE=/absolute/path/to/chrome
export GAM_DOCKER_HOST=unix:///var/run/docker.sock
export GAM_DOCKER_DESKTOP_IMAGE=gaoge-agent-machine:desktop-dev
export QUALITY_REPORT_DIR="$(mktemp -d)"
go run ./tools/quality capabilities
python3 -I -B machine/testdata/desktop_isolation/verify.py "$QUALITY_REPORT_DIR"/capabilities-*/
```

### 独立复验专用桌面

`go run ./tools/quality desktop` 只运行上表四组，重新构建当前树的 race 服务，结束时移除二进制。
该命令需要显式指定 Linux Docker Engine 地址和预载的 `Dockerfile.desktop` 镜像。引擎须允许
`pidfd_open`、`pidfd_send_signal` 和 `PR_SET_PDEATHSIG`，并提供 cgroup v2 的 `memory.peak`。
按实际引擎替换下面的套接字。已有镜像时可省略构建步骤。

```sh
set -eu
export GAM_DOCKER_HOST=unix:///var/run/docker.sock
export GAM_DOCKER_DESKTOP_IMAGE=gaoge-agent-machine:desktop-dev
DOCKER_HOST="$GAM_DOCKER_HOST" sh scripts/build-desktop.sh "$GAM_DOCKER_DESKTOP_IMAGE"
export QUALITY_REPORT_DIR="$(mktemp -d)"
go run ./tools/quality desktop
python3 -I -B machine/testdata/desktop_isolation/verify.py "$QUALITY_REPORT_DIR"/desktop-*/
```

两个质量入口在严格服务及回环桌面测试中设置 `GAM_STRICT_DESKTOP=1`，在并行测试中设置
`GAM_DESKTOP_PARALLEL=1`。直接调用 `go test` 或独立运行 `verify-v02`、`verify-v03` 时，
须自行启用相应开关，否则这些用例跳过。并行证据由工具设置
`GAM_DESKTOP_PARALLEL_EVIDENCE_DIR` 写到本次新目录。CI 同样运行 `verify.py` 离线复核事件、
保存回读、时间线和画面。独立输入法试验需要额外的镜像，两个质量入口
均关闭 `GAM_DESKTOP_IME`。双 Xvfb 的中文字符回读仅证明该测试的按键映射和文本输入。

**独立旧服务可选。** 普通浅克隆和默认 CI 无需旧二进制，日志会标明旧服务未验。
有 `a60289a` 历史时，在运行任一质量入口前可从仓库根目录构建旧服务并导出路径。

```sh
legacy=$(mktemp -d)
git archive a60289a go.mod go.sum api cmd client internal machine | tar -x -C "$legacy"
GOWORK=off go -C "$legacy" build -mod=readonly -trimpath -o "$legacy/gam" ./cmd/gam
export GAM_STRICT_DESKTOP_LEGACY_BINARY="$legacy/gam"
```

只要 `GAM_STRICT_DESKTOP_LEGACY_BINARY` 非空，就必须通过 `TestStrictDesktopLegacyServer` 及
`direct`、`reverse` 两项。旧服务无法启动、缺项或跳过都会失败。

本机反向隧道使用测试 Hub，mTLS 为回环服务。双 Xvfb 证据范围及物理桌面步骤见
[桌面并行操作专项复验](DESKTOP_PARALLEL_ACCEPTANCE.md)。发版前另行保存物理双设备验收结果。

### CI 汇总与工具链

合并汇总检查 `Quality / gate` 对失败、取消和非预期 skipped 都返回失败。
仓库管理员应将它设为受保护分支和 merge queue 的 required check。workflow 文件
无法自行开启 GitHub 分支保护；本次代码改动不修改远端仓库设置。

govulncheck 使用文本模式：可达 finding 和加载/网络错误都会返回失败。不能换成只看
JSON/SARIF 进程状态的实现，因为机器报告模式可能在发现漏洞时返回 0。漏洞数据库
随时间更新，每周扫描即使依赖未变也会重新验收。

入口解析固定工具链的实际 GOROOT，显式传给子进程，并把对应 bin 放在 PATH 首位。
这是为了避免分析器以 `GO111MODULE=off` 探测版本时绕过模块工具链选择，拿较旧的
PATH Go 分析新版标准库。成功设置 `GOTOOLCHAIN` 不能替代实际驱动版本的一致性。
每次检查先在关闭模块工具链选择的模式核对实际 Go 版本，结果保存为
`go-driver-version.txt`，版本不符即失败。

## 实施记录

初始数据及规则取舍保留在 [调研报告](CODE_QUALITY_GOVERNANCE.md)，依赖修复与专项
验收见 [安全基线记录](DEPENDENCY_SECURITY.md)。本轮最终检查结果及分段提交记录见
[治理验收记录](archive/QUALITY_ACCEPTANCE.md)。纯格式化提交 `0e4c4a7` 已登记到
`.git-blame-ignore-revs`；可用 `git blame --ignore-revs-file .git-blame-ignore-revs <path>`
查看跳过该提交的行历史。依赖、各核心模块、脚本工具和 CI 分别提交，便于独立审阅。
