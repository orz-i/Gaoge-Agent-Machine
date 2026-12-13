# GAM MyGo 工作台（便携验证版）

独立 Go module 原生 Windows 工作台：用 GAM 现有认证 client 和 PTY WebSocket
连接远端/本地运行中的机器。终端不会运行工作台本机 shell，也不会启动 GAM 服务。
profile 和令牌仅保存在当前进程内存；切换 profile/机器、断开连接或关闭窗口都会
关闭旧 PTY，不自动重连、不重放输入。durable operations 不受终端生命周期影响。

## 日常管理流程

1. 设置当前连接，刷新真实机器和工作区列表。工作区支持异步创建、删除；删除确认明确列出
   ID：成功后删除工作区卷及其中全部数据，可能包含容器挂载的工作区数据；占用检查由
   后端决定，可能拒绝删除。先核对绑定并备份，不依赖占用检查保护数据。
   `local` 不支持删除。创建/删除后刷新列表核对；不确定的写入不自动重试。
2. 环境页支持容器创建、启动、停止、移除。创建输入服务端允许的已加载镜像、已有工作区
   ID 和资源 JSON（`nano_cpus`、`memory`、`pids_limit`、`network_mode`、`tmpfs_size`、
   `shm_size`）。零值采用服务端有限默认值；服务端仍检查资源与镜像策略。
   API 没有独立 Docker 能力探测：仅已观察到容器机器 / 非 local 工作区时启用提交创建；
   全新空端点可先创建工作区确认容器后端。移除确认列出精确机器 ID，说明仅删除容器及
   可写层（包括该层任务状态 / 输出），保留工作区卷。停止不会触发工作区删除。
3. 选中运行中的 local 或提供 guest / terminal 能力的容器，在“文件”页或机器“文件”
   tab 浏览工作区、输入路径、进入 / 返回目录、新建目录、上传、下载、删除文件或空目录、
   搜索文本及精确替换。远端路径相对于工作区；客户端负责 URL 转义，不经 shell。
   上传 / 下载提供系统文件选择器，也接受明确填写的本机绝对路径。Beta.9 选择器未人工
   验证，路径输入可直接使用。下载成功后替换目标；失败不发布临时文件。所有文件 I/O
   和网络均在后台执行，无模拟百分比；只在成功响应后显示 API 的实际字节数。
4. 任务页提交 JSON 字符串数组 `argv`（如 `["program","argument with spaces"]`）和
   工作区相对 `cwd`。每次提交在发送前生成并记录一个随机 ID，仅执行一次 PUT。
   超时 / EOF / 断线不是任务结束证明：显示结果未确认，保留 ID，以查询 / 恢复输出重试，
   不重放命令。可显式取消；取消请求不等于已观察到取消，最终结果和退出码来自服务端。
   关闭终端、窗口或输出读取仅停止观察，不调用任务取消接口。
5. 任务列表仅为本客户端当前连接会话创建或按已知 ID 查询的索引（最多 200 条），
   服务端没有列表端点。切换连接 / 断开 / 关闭会丢失索引；保留机器和任务 ID 后可重新
   按 ID 查询。本阶段未实现持久化或自动恢复任务索引；没有持久 token、任务凭据或历史文件。

输出恢复先查询，再按已消费 stdout / stderr 字节偏移读取；已观察到终态且两路输出完整时
直接结束观察，否则连接 Events。断线后保留偏移，由用户选择继续。每路界面只保留最后
128 KiB，偏移仍累计；服务端也可能截断
保留输出。目录最多显示 1000 项，搜索最多 100 条，补丁每段最多 64 KiB，argv 最多
16 KiB / 256 项。机器 ID、路径、输出均用原生文本控件，不解释为 HTML。
HTTP / transport / receipt 错误映射为短的固定信息，不显示原始服务端错误文本；
profile 和 selection generation 拒绝旧结果和过期确认，离开读取视图会停止其读取。

## 版本和依赖

- MyGo 固定 `github.com/egoist/mygo v1.0.0-beta.9`；插件 `Options.Conn` 提供
  `io.ReadWriteCloser` 和 `Resize(cols, rows int)`。
- `workbench/go.mod` 需要 Go 1.27.3+（本机验证 Go 1.27.4）；根 GAM module 的
  `go 1.26.0` / `toolchain go1.27.4` 不变。
- Ghostty terminal renderer 为 MyGo beta.9 依赖。MyGo CLI 从插件 manifest 按
  Windows GOARCH 下载发布库并核对 SHA-256，然后将 `ghostty-vt.dll` 放入
  `PathResources`；不复制机器上随机找到的 DLL，也不安装系统依赖。SHA 和来源见
  [`resources/licenses/PROVENANCE.txt`](resources/licenses/PROVENANCE.txt)；两份
  MIT 许可证随包交付。
- `workbench/mygo.json` 为 native-only 配置，列出和 `gam.exe` 的资源映射。

## 本地测试和开发构建

从仓库根目录：

```powershell
cd workbench
go test ./...
go vet ./...
go test -race ./internal/app ./internal/workbench
go build -trimpath -o bin/gam-workbench.exe ./cmd/gam-workbench
```

真实本机服务验收为 opt-in，默认测试会跳过。从仓库根目录执行：

```powershell
go build -mod=readonly -o workbench/bin/gam-acceptance.exe ./cmd/gam
cd workbench
$env:GAM_WORKBENCH_SERVER_BINARY = (Resolve-Path ./bin/gam-acceptance.exe).Path
go test -mod=readonly ./internal/app -run '^TestLocalServiceAcceptance$' -count=1 -v
go test -race -mod=readonly ./internal/app -run '^TestLocalServiceAcceptance$' -count=1 -v
Remove-Item Env:GAM_WORKBENCH_SERVER_BINARY
```

该测试只在临时工作区和私有状态目录启动独立前台 CLI 进程，并在结束时回收；不安装
OS 服务、不使用用户默认配置，也不启动真实 GUI。覆盖范围见下文和[验收记录](../docs/archive/WORKBENCH_ACCEPTANCE.md)。

插件原生库测试可通过 MyGo 测试验证其发布 manifest 的下载和 SHA-256；测试库缺失或
不匹配时会报错，不能忽略错误：
```powershell
cd workbench
go test github.com/egoist/mygo/plugins/terminal -run 'TestKeys|TestPaint' -count=1
```

## 本机发现与管理状态

首次使用先在解压后的便携包目录通过 CLI 启动本机 API，再打开 `gam-workbench.exe`：

```powershell
.\gam.exe connect --local-only --workspace 'D:\trusted-workspace'
```

将示例路径换成已存在、受信任的工作区。保留此终端可前台运行；需要后台服务时，明确使用
`gam connect --local-only --daemon --workspace DIR`，或 `gam daemon install --local-only --workspace DIR`。
服务安装、`gam daemon start/stop/restart` 和 `gam daemon status --json` 均由 CLI 执行；
工作台只连接已运行的服务，不提供安装或启停服务的 GUI。

上述首次启动命令使用默认 `os.UserConfigDir()/gam` 状态目录，工作台随后自动发现并认证
本机 API；启动工作台后才启动 CLI 时，可点击“重新发现本机 GAM”。不需要 Gaoge 账号、
配对或隧道凭据。自定义 `--state-dir` 不属于默认自动发现范围，需手动配置连接。
完整服务控制与旧 Windows 任务兼容规则见 [API 文档](../docs/API.md)。

原生 MyGo UI 提供：

- 顶部工具栏：设置连接、刷新、断开；
- 左侧导航：环境、工作区、任务、连接；
- 主区域：机器表格、机器详情 / 连接状态 / 终端标签页；
- 底部：服务/进程、本地 API、隧道、刷新时间；
- 连接表单：地址、名称和 Bearer 令牌仅存在本次进程会话，令牌始终使用
  MyGo 的密码输入控件，不写入 UI 文本、日志或配置文件。

启动时控制器会在后台检查默认用户状态目录
`os.UserConfigDir()/gam`。本机发现只读取最终约定的私有
`<state-dir>/management.json` 和 `<state-dir>/local-management-token`，通过私有文件校验、回环地址
校验和实时认证状态核对 `InstanceID`、`PID`、`StartedAt`；发现失败时仍显示
普通设置表单。令牌只存在于本次会话的内存 profile，不会显示、写入
`ProfileInfo`/snapshot 或持久化到工作台；不会读取 `tunnel-credentials.json`。

## API 边界

`internal/app` 只持有连接 profile、轮询控制器和无凭据的 UI snapshot。
GAM adapter 调用现有的 `client.New`、`ListMachines` 和 `ManagementStatus`，不
读取 tunnel credentials、不启动 `gam`、不复制 host business logic。管理状态
使用正式的 authenticated endpoint：

```text
GET /v1/management/status
Authorization: Bearer <profile token>
```

响应是 `api/v1.ConnectStatus`；`process_running` 映射为服务运行中/已停止，
`local_api.listening` 和 `tunnel_state` 分别独立显示。机器列表 HTTP 成功
不会推断隧道或本地 API 已连接；状态接口缺失、失败或无效响应会显示安全的
不可用信息，不渲染服务端原始错误。轮询、启动发现和请求取消在 `Controller`
中运行，不在 UI callback 里执行网络 I/O。连接设置中的“重新发现本机 GAM”
会触发同一后台发现流程。

## Windows 便携发布包

从仓库根目录执行（只构建本地文件；不发布、不安装 GUI、不安装 service、不生成
NSIS installer）：

```powershell
.\scripts\build-workbench.ps1 -Arch amd64
# Windows ARM64:
.\scripts\build-workbench.ps1 -Arch arm64
```

也可运行 `sh scripts/build-workbench.sh [amd64|arm64]`。脚本依次：

1. `go build -mod=readonly -trimpath -o workbench/bin/gam.exe ./cmd/gam`，构建与此
   checkout 匹配的 root GAM CLI。
2. 在 `workbench/` 执行
   `go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.9 build -platform windows/amd64 -skip-installer -o bin/portable`
   （ARM64 时使用 `windows/arm64`）。CLI 从依赖插件的已校验 manifest 取得 DLL，
   生产构建 `gam-workbench.exe` 并复制配置资源。
3. `go run ./cmd/portable -arch amd64`（ARM64 相应更换）核对模块版本、目标架构、
   两个 exe 的 Go build info、Ghostty DLL SHA、许可和来源，再写入 `BUNDLE.json`
   与 ZIP。

直接执行上述命令时先进入 `workbench/`，并按所选架构在 `workbench/bin/gam.exe` 准备
匹配的 GAM：

```powershell
cd workbench
go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.9 build -platform windows/amd64 -skip-installer -o bin/portable
go run ./cmd/portable -arch amd64
```

输出位于 `workbench/bin/portable/windows-amd64/`，归档为
`workbench/bin/portable/gam-workbench-windows-amd64.zip`。解压整个 ZIP，保留
`gam-workbench.exe`、`gam.exe`、`ghostty-vt.dll`、`licenses/`、`PORTABLE.txt` 和
`BUNDLE.json` 在同一目录。便携包不含安装程序或更新机制；当前本地构建未签名。

## 终端行为和限制

- 只对快照中 `running` 且 GAM 报告 `terminal` capability 的选中机器启用“打开终端”。
- 空 `machine.Command{}` 让 GAM 选择该机器 shell。输入、输出及列/行 resize 均通过
  GAM 认证 WebSocket；MyGo 列/行顺序会转换为 GAM 行/列。尺寸范围为 1–65535。
- 读操作按需拉取 WebSocket 输出，不创建无界输出队列；UTF-8 和控制字节不做转换。
  GAM `ProcessResult` 单独呈现；EOF、socket 错误和用户关闭不会伪造正常或取消的
  process result。意外断开显示“连接已断开”。
- 网络及终端插件创建/关闭在 worker goroutine 中；UI 回调使用 MyGo UI context
  `Post`，并通过 session generation 拒绝过期 open/poll 结果。
- 基础 UI 控件测试不载入 Ghostty；native terminal 测试用真实 beta.9 库和内存
  MyGo tester 验证输出、键盘、resize 和退出，不启动 GUI 或 shell；缺库/ABI 错误会
  使测试失败。WebSocket 和 controller 生命周期也有自动化测试。IME、DPI、多显示器、
  真实 GUI、生产签名/分发尚未人工验证。
- 工作区 / 文件 / 任务 controller 用 fake app API 验证异步意图、相对路径、全部文件
  endpoint、提交不重放、EOF 未知结果、输出字节偏移恢复与窗口关闭不取消任务；MyGo
  Tester 验证原生表单、确认 / 撤回、过期选择、文字字面显示和实际退出码。上述 fake /
  Tester 测试不启动真实服务或 workload；另有下述真实 CLI 与控制器验收。真实 Docker /
  guest、系统文件选择器、大文件中断与 GUI 手工回归仍未验证。
- 2026-12-10 此前基线在 Windows amd64 / Go 1.27.4 验证通过：root `go test -count=1 ./...`、
  `go run ./tools/quality lint`（零问题）、脚本检查（9 个 shell / 14 个 PowerShell）；
  root 还以 `GOTOOLCHAIN=local` 和缓存的 Go 1.26.11 完整运行测试通过。
- 此前基线的 workbench `go test -count=1 ./...`、`go vet ./...`、app / workbench
  `go test -race -count=1`、共享配置的严格 golangci-lint（零问题）全部通过；六个受影响的
  机器 / 文件 / 任务测试另以 `-race -count=50` 通过。固定 beta.9 插件的
  `TestKeys|TestPaint`、Windows 构建和 amd64 便携脚本（归档 / DLL SHA / build info）通过。
  Linux amd64 / Darwin arm64 的 `GOOS go build ./...` 仅编译通过，未执行。
- 同日本轮真实 CLI 验收普通及 race 均通过：控制器仅提交一次并保留生成的 ID，关闭首个
  控制器 / client 后重新发现同一前台服务、重建空任务索引的控制器；原 ID 查询仍为 running，
  stdout / stderr 按已消费字节偏移续接，最终保留原始 `failed/23` 回执且副作用一次。
  新控制器按该 ID 恢复回执和保留输出也通过；同时验证正式管理状态、鉴权和 Unicode 文件操作。
  完整 app 测试、包含真实验收的 app race、app vet、workbench 严格 lint 和 root quality lint 通过。
- 协调方另以显式 Go 1.27.4 驱动完成 workbench 全模块 `govulncheck`，结果为
  `No vulnerabilities found`。
- 最终组合在 Windows amd64 / Go 1.27.4 通过：先构建匹配的根 CLI，再设置绝对路径启用真实
  验收，执行 workbench 全模块 `go test -mod=readonly -race -count=1 ./...`；workbench 全模块
  vet、严格 lint 和 root quality lint 通过，lint 零问题。Linux amd64 / Darwin arm64 的
  `CGO_ENABLED=0 go build -mod=readonly ./...` 通过，仅编译，未执行。
- [布局审查](../docs/archive/WORKBENCH_LAYOUT_REVIEW.md)记录独立布局树已完成并获审查接受的
  48 场景矩阵：两种逻辑尺寸、四档 Tester scale。最终组合重跑了提交的全部测试，包括
  `TestWorkbenchTaskColumnsAtSupportedSizes` 在 scale 1 / 1.25 / 1.5 / 2 下从 1180×780
  resize 到 900×640 的任务列 bounds 回归；没有在整合树重跑完整 48 场景 overlay。
  Tester 截图和 bounds 证据不代表真实 GUI、Windows DPI、IME 或多屏人工验收。
- 最终便携包在提交验证记录、确认源码干净后执行一次 `scripts/build-workbench.ps1 -Arch amd64`。
  产物证据为包内 `BUNDLE.json` 和 ignored 的 `.cache/quality/reports/workbench-final/verification.json`：
  CLI / UI 应同为最终 HEAD、`vcs.modified=false`，七个文件 SHA 与 ZIP 内容一致，DLL SHA 固定。
- Windows CI 已接入当前 checkout 构建 CLI 后的真实验收，路径变量仅在该测试 step 设置；
  workflow 已通过本地检查，托管 CI 尚未运行。临时前台服务的启动和认证关闭已验收；
  OS 服务安装 / 后台启停、开机或登录自启、账号登录流程仍未验收。上述控制器测试不代表
  真实 GUI、IME、DPI / 多屏或系统选择器人工验收通过。
  完整命令、历史门禁和验证边界见 [验收记录](../docs/archive/WORKBENCH_ACCEPTANCE.md)。

工作台无全局注册、服务安装、browser shell 或本地 terminal process。所有生成的
`bin/`、`build/`、`dist/` 和 MyGo Windows staging 文件由 `.gitignore` 排除。
