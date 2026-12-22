# GAM MyGo 工作台（便携验证版）

原生 Windows 工作台通过 GAM 客户端连接已运行的本机或远端服务。在“环境”中选择机器，
在“监控”中查看服务和刷新结果，在“连接”中设置本机发现、刷新间隔或手动连接。

## 本机发现与管理状态

解压整个[便携包](#windows-便携发布包)，在解压目录打开 PowerShell。将示例路径换成已存在、
受信任的工作区，运行以下命令启动本机 GAM。

```powershell
.\gam.exe connect --local-only --workspace 'D:\trusted-workspace'
```

保留 PowerShell 窗口，打开 `gam-workbench.exe`。默认会自动发现并认证本机服务，
无需 Gaoge 账号、配对或隧道凭据。如果先开了工作台，等服务启动后点“重新发现本机 GAM”。
在“环境”中选中运行中的 `local`，点“终端”→“打开终端”即可使用工作区。

工作台只连接已有服务。需要后台运行时，用 `gam connect --local-only --daemon --workspace DIR`
或 `gam daemon install --local-only --workspace DIR` 安装用户服务。启停、重启和
`gam daemon status --json` 由 CLI 执行，详见 [API 文档](../docs/API.md#outbound-reverse-tunnel-gam-connect)。

### 连接与本地偏好

点工具栏“设置连接”或侧栏“连接”。可在页首的“当前配置”核对本次会话使用的名称和地址。

- **本机发现**默认读取 `%APPDATA%\gam`。若启动 GAM 时指定了 `--state-dir`，在“本机 GAM 状态目录”
  点“选择目录…”或填入同一私有目录的绝对路径。该目录应在工作区之外，留空使用默认目录。
  点“重新发现本机 GAM”可直接用尚未保存的路径验证，无需手输令牌。按钮下方显示进度和结果。
  看到“已发现并连接本机 GAM”即已切换到本机连接。验证失败会保留已有连接，请核对服务、目录和权限。
- **手动设置连接**时填写名称、管理 API 基础地址（不带 `/v1`）和令牌（不带 `Bearer` 前缀和空格）。
  远端须用 HTTPS，HTTP 仅允许回环 IP。点“应用连接”后，工作台先验证带身份认证的管理状态；独立服务未提供状态接口时，改用带身份认证的协议接口。只有操作协议修订为 2 才切换连接并读取机器列表。验证失败保留原连接，不显示服务端返回的私密内容。验证成功后返回“环境”，
  请到“监控”核对请求结果。“清除输入”只清除令牌和表单错误。要结束当前连接，请点工具栏“断开”。
- **本地偏好**可开关“启动时在后台自动发现本机 GAM”，并将“自动刷新间隔”设为“仅手动”
  或 2、5、10、30、60 秒。点“保存偏好”成功后，刷新间隔立即生效。下次启动时按保存的开关和目录发现服务。
  关闭启动发现后仍可手动发现。点“恢复默认”会立即保存三项默认值，即目录留空、开启启动发现、每 5 秒刷新。
  保存和恢复都不会触发发现或切换当前连接。保存失败时沿用原刷新间隔，可检查用户配置目录权限和可用空间。

工作台只在 `%APPDATA%\gam-workbench\preferences.json` 保存状态目录、启动发现开关和刷新间隔。
首次启动使用默认值，读取失败时会提示并使用默认值。连接名称、地址、令牌、刷新历史和任务索引
只留在内存中。GAM 服务自己的状态与凭据保存在其状态目录，详见[发现校验](#api-边界)。

## 监控与刷新

从侧栏打开“监控”，也可在“环境”→“连接状态”点“查看监控”。“监控总览”分别显示服务进程与 PID、
本地 API 与监听地址、隧道状态，以及启动时间、机器总数与运行数、本会话任务数和刷新模式。
`--local-only` 下隧道显示“已停止”是正常现象。

- 工具栏“刷新”（`Ctrl+R`）并发读取管理状态和机器列表，等两项请求都结束后一次更新。各轮刷新串行执行。
  底栏显示刷新模式和检查时间。
  “仅手动”只关闭定时刷新，连接建立时和机器操作结束后仍会刷新。工作区列表需单独点“刷新工作区”。
- “刷新耗时”显示整轮请求用时，最新在右。“刷新历史”最新在前。悬停在柱条或历史行上可看详情。
  两处都只保留当前连接最近 **30 次已完成的刷新**。切换页面、机器或刷新间隔会保留历史。
  重新应用连接、成功重新发现、断开或关闭窗口会清空历史，旧连接的迟到结果不会写入新会话。
- “部分请求失败”表示只有一项读取失败。管理状态读取失败时，本地 API 显示“状态接口不可用”，
  服务与隧道状态未知，仍可查看成功返回的机器列表。
  列表失败时仍可查看管理状态，机器数显示 `—`，旧列表失效。两项都失败时显示“刷新失败”。
- 任一请求失败，该轮“连续失败”只加 1。两项都成功才更新“最近成功”并清零计数，恢复首轮显示
  “刷新已恢复”。“历史错误”保留上次错误及时间。“最近成功”和“连续失败”按整个连接会话统计，
  可以追溯到 30 次刷新之前。

## 日常管理流程

### 查找机器和打开终端

在“环境”按 `Ctrl+F` 聚焦搜索框。机器 ID、工作区、镜像、后端、状态、系统、架构和 Shell
都可搜索。空格分隔的关键词须全部匹配，忽略大小写。可叠加“全部 / 运行中 / 已停止 / 已创建”筛选。
搜索框内按 `Esc` 清除关键词，点“清空筛选”同时重置状态。若筛选隐藏了已选机器，工作台会保留选择和
已打开的终端，暂时禁用本页的机器操作、终端和文件面板。清空筛选或另选机器后即可操作。

在列表中用方向键切换机器。“终端”和“文件”标签页可点“展开面板”，点“显示机器列表”返回。
终端通过认证 WebSocket 使用所选机器的 shell。“关闭终端”、切换机器或连接、断开或关闭窗口
都会结束旧 PTY。工作台不会自动重连或重放输入，持久任务独立运行。

### 创建和启动容器机器

使用 Docker 时，先在服务端准备 [Linux 引擎和 GAM 来宾镜像](../README.md#windows-quick-start-powershell)。
在上面的 `gam connect` 命令末尾加上 `--docker --docker-scope personal --image gaoge-agent-machine:dev`，
将镜像名换成已加载的镜像，重启服务时沿用同一 scope。

1. 到“工作区”点“刷新工作区”。若列表为空或只有 `local`，点“创建工作区”，成功后再点“刷新工作区”。
   当前连接读到容器机器或非 `local` 工作区后才可提交创建。
2. 到“环境”点“创建机器…”，填入服务端允许的镜像，点“选择工作区”或填写已有容器工作区 ID。
3. 在“资源限制”中按核数填 CPU，按 MiB 填内存、tmpfs 和 shm。进程上限填整数，网络可选默认、
   `none`（禁用网络）或 `bridge`（桥接）。数值留空或填 `0` 使用服务端默认值。
   tmpfs 和 shm 共用内存额度，WSLC 不支持指定进程上限。
   表单与“资源 JSON”双向同步。JSON 用纳核和字节，例如 0.5 核、256 MiB 对应
   `{"nano_cpus":500000000,"memory":268435456}`。另支持 `pids_limit`、`network_mode`、`tmpfs_size` 和 `shm_size`。
   提示未同步时请修正当前输入或点“重置资源”。服务端仍会检查镜像与资源策略。
4. 点“提交创建”，按返回的机器 ID 找到新机器。Docker 首次创建后状态为“已创建”（`created`），
   选中该行点“启动”，等刷新显示“运行中”再打开终端或使用文件。若按“已创建”筛选，启动后点
   “清空筛选”即可重新看到该机器。已停止的容器也可点“启动”。

“停止”会中断机器进程和连接。“移除机器…”删除容器及可写层，包括该层的任务状态和输出，保留工作区卷。
“删除工作区…”会删除工作区卷及其中全部数据。请先核对确认框中的 ID、机器绑定并备份，
占用检查由后端决定。`local` 不支持删除。删除后刷新列表核对，结果未确认的写入不会自动重试。

### 文件和任务

1. 选中运行中的 `local` 或提供 guest / terminal 能力的运行中容器，在“文件”页或机器“文件”
   标签页浏览工作区、输入路径、进入 / 返回目录、新建目录、上传、下载、删除文件或空目录、
   搜索文本及精确替换。远端路径相对于工作区；客户端负责 URL 转义，不经 shell。
   上传 / 下载提供系统文件选择器，也接受明确填写的本机绝对路径。Beta.9 选择器未人工
   验证，路径输入可直接使用。下载成功后替换目标；失败不发布临时文件。所有文件 I/O
   和网络均在后台执行，无模拟百分比；只在成功响应后显示 API 的实际字节数。
2. 任务页提交 JSON 字符串数组 `argv`（如 `["program","argument with spaces"]`）和
   工作区相对 `cwd`。每次提交在发送前生成并记录一个随机 ID，仅执行一次 PUT。
   超时 / EOF / 断线不是任务结束证明：显示结果未确认，保留 ID，以查询 / 恢复输出重试，
   不重放命令。可显式取消；取消请求不等于已观察到取消，最终结果和退出码来自服务端。
   关闭终端、窗口或输出读取仅停止观察，不调用任务取消接口。
3. 任务列表仅为本客户端当前连接会话创建或按已知 ID 查询的索引（最多 200 条），
   服务端没有列表端点。切换连接、断开或关闭窗口会清空索引。请记下机器和任务 ID，方便重连后按 ID 查询。

输出恢复先查询并核对任务 ID、机器和代次，再从各自已消费的字节偏移并发读取 stdout 和 stderr，
每路首次最多 32 KiB。按 stdout、stderr 顺序消费，若 stderr 随后失败，已消费的 stdout 及其偏移仍会保留。
读取成功后，已观察到终态且两路输出完整时直接结束观察，否则从新偏移连接 Events。
断线后保留偏移，由用户选择继续。每路界面只保留最后
128 KiB，偏移仍累计；服务端也可能截断
保留输出。目录最多显示 1000 项，搜索最多 100 条，补丁每段最多 64 KiB，argv 最多
16 KiB / 256 项。机器 ID、路径、输出均用原生文本控件，不解释为 HTML。
HTTP / transport / receipt 错误映射为短的固定信息，不显示原始服务端错误文本；
profile 和 selection generation 拒绝旧结果和过期确认，离开读取视图会停止其读取。

## 桌面会话

1. 在“环境”页选中一台运行中的机器，进入“桌面”，点击“查询能力和会话”。该页按需调用
   `client.DiscoverDesktops`，列出目标端报告的策略、白名单 `appId`、显示器、观察方式和逐项动作。
   机器轮询、切换页面都不会发起桌面查询。旧端的 `desktop` 标记和旧会话列表不能证明隔离。
   已协商会话仅展示绑定、会话 ID、到期时间、锁定与控制状态，列表不能用来取得控制权或关闭会话。
2. 选择一条完整策略并确认。交互桌面需要先选显示器。`read_only` 只读，`targeted` 应用可能自行激活，
   `shared` 允许共享输入。`managed / isolated` 在 800×600 私有显示中新开所列应用。
   `OpenStrictDesktop` 再次发现、逐项匹配后只向 `/desktops/strict` 创建，工作台进一步核对用户所见的
   显示几何。缺项、拒绝、超时或响应不明时停止，不会降低要求、改选另一屏或调用旧创建接口。
3. 对本次工作台创建并核验的会话，按实际绑定点击“列出窗口”，再选窗口“读取控件树”，或单独选择
   “预览整屏一帧”。整屏可能包含其他窗口。控件树只显示层次、角色和名称，隐藏密码控件内容和所有值。
   观察失败不会改为截屏。清除预览、离开页面或收到 MyGo 窗口隐藏通知时，工作台取消观察并清掉画面和窗口信息，保留会话。
   只读会话和本轮持有手动令牌的私有应用可以点击“开始连续预览”。每帧返回后等一秒，再通过 HTTP
   取下一帧。一次只取一帧，失败即停。点击“停止并清除预览”可随时取消。连续预览只供查看，
   停止后需另取单帧才能操作。若取消时手动观察请求仍在传输，服务端可能撤销本轮令牌。
   工作台会在请求中断时暂停操作，请先刷新会话状态，再重新签名接管。
   Agent 控制期间只允许显式按次观察。协商会话全程使用 HTTP。
4. 点击“刷新会话状态”通过 `StrictDesktop.Refresh` 复核原绑定与控制代次。只有本次创建的可写会话支持
   “手动接管…”和重新接管。“交还 Agent…”还需要工作台持有本轮手动令牌。请在外部受信任的签名端
   使用 `client.SignDesktopControl`，参数包括操作者私钥和表单列出的机器 ID、会话 ID、目标 `owner`
   （`manual` 或 `agent`）、**当前**代次。只将返回的 Base64 签名填入密码框并提交，由目标端验证。
   工作台不读取私钥，不生成签名。提交、撤回或离开表单会清除签名输入。控制令牌只留在控制器和
   SDK 内存中，签名和控制令牌都不进入 UI 快照、日志或配置文件。
5. 对本工作台创建、核验且已签名接管的 `managed / isolated` 会话，点击“预览整屏一帧”。
   画面下方仅列出 `bound` 允许的手动动作。点击画面只填入坐标，确认后点“发送左击”。
   留白区域无效，也可直接输入以左上角 `(0,0)` 为起点的帧像素。单行文本使用密码框，
   输入 1–4096 个 UTF-8 字节后点“发送文本”。单键从绑定列表选取，再点“发送单键”。
   工作台不监听或自动转发键鼠。动作参数仅随单次请求传递，不写入日志、控制器快照或配置。
   文本进入应用后可能出现在其后续画面中，应用也可保存内容。
6. 每次提交都会核对连接、机器、界面代次和所见帧版本，控制器与 SDK 使用本轮令牌、控制代次
   和一次性观察号。提交时立即丢弃旧帧，换权、刷新状态、切换或到期也会清除观察。
   `verified` 表示目标已回读操作效果，`unverified` 表示已派发、效果未核实。请取新帧核对。
   `not_delivered` 表示已拒绝且未送达。断线或回执不完整可能为 `outcome_unknown`，效果未知。
   出错时先刷新会话状态并重新观察，工作台不会重放。交互桌面不提供这些动作按钮。
7. 点击“关闭会话…”确认关闭。切换机器或连接、断开、窗口退出、机器停止时，工作台也会异步回收
   自己核验过的会话。若切换时取消了在途的状态刷新，工作台只补查一次原绑定，匹配后才关闭。
   会话到期或窗口隐藏时，待确认的桌面对话框会撤销。私有应用未保存的内容可能丢失。
   机器列表短暂失败会清除预览，恢复后请刷新会话。
   创建、换权或关闭结果未知时只查询状态，不重发请求或按列表 ID 删除。换权结果未知且代次未变时
   保持暂停。代次更新后需明确授权重新接管。无法复核时，“停止管理此会话”只丢弃本地会话，
   远端可能运行至到期。退出时的清理失败只记录固定提示，重新连接后可查询确认。

## 移动端会话

工作台在“环境”页的后端列为 `backend: "android"` 的机器显示 `Android` 徽章。当 Android 机器
处于 `running` 且服务报告 `terminal: true`（Phase 2 端侧沙箱）时，可复用“文件”与“任务”工作流；
物理/端侧设备的容器生命周期按钮（启动/停止/移除）保持禁用。

1. 选中运行中的 Android 机器后，从侧栏进入“移动端”，点击“查询能力和会话”按需调用
   `client.DiscoverMobiles`。顶部卡片显示设备型号、系统/API 版本、序列尾号、传输方式徽章
   （`USB` / `无线 TLS` / `模拟器` / `TCP` / `端侧 App`）、权限层级徽章（`L0`–`L4`）与当前旋转角。
2. 选择一条完整策略并确认：交互屏幕须先选显示器；`managed` 虚拟显示支持输入宽高（默认
   `720×1280`），若为 `managed / shared`，会话页会显式提示 `audio` / `clipboard` / `notifications`
   共享通道。
3. 当会话权限层级为 `root`、`device_owner` 或 `system_privileged` 时，页面顶部显示红色高权限
   警告条，并提供无需二次弹窗的**“立即停写并关闭”**按钮。
4. 可写会话通过外部 Ed25519 签名换权（域 `gam.mobile.control.v1`，可用
   `client.SignMobileControl` 生成）。控制令牌、一次性观察号与签名均不进入 UI 快照、日志或配置。
5. 预览画布按竖屏（520）与横屏（360）自适应高度。点击画面只填入点按坐标，拖动（> 12px）只填入
   滑动起止坐标，均需点击“发送点按”/“发送长按 (600ms)”/“发送滑动 (300ms)”才会发送；下方按实际
   绑定显示快捷系统按键、文本通道密码输入、应用启停/清数据（`stop_app` 与 `pm_clear` 需破坏性确认）
   和 `settings_put`（需破坏性确认）。`targeted` 控件树隐藏密码控件内容（显示 `[密码内容已隐藏]`）
   并提供 `invoke` / `set_value` 操作。`FLAG_SECURE`、设备锁屏与屏幕旋转会显示对应提示横幅。
6. 移动端页面于 2026-12-18 通过离线 `-race` HTTP 替身与 MyGo 内存 Tester 验证（`internal/app`
   65.405 s、`internal/workbench` 11.620 s、`vet`、共享 `golangci-lint` 0 问题及 `go build -trimpath`）；
   同日 `internal/app.Controller` 已在真机 OnePlus 8T 上通过两条实时冒烟：
   USB `gam serve`（12.30 s：`discover` 998 ms / `open` 只读 4.011 s / `screenshot` 1.343 s /
   `close` 361 ms，服务端零 stderr）与 `on_device` 反向隧道（1.76 s：`discover` 236 ms /
   `open` 只读 506 ms / `screenshot` 568 ms / `close` 220 ms），全程快照 JSON 零凭据泄漏。
   真实原生 GUI 渲染、Windows DPI 缩放与 IME 仍待人工验证。

## 版本和依赖

- MyGo 固定 `github.com/egoist/mygo v1.0.0-beta.9`；插件 `Options.Conn` 提供
  `io.ReadWriteCloser` 和 `Resize(cols, rows int)`。
- `workbench/go.mod` 需要 Go 1.27.3+（本机验证 Go 1.27.4）；根 GAM module 的
  `go 1.26.0` / `toolchain go1.27.5` 不变。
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

本次使用 Go 1.27.4 和已缓存的 Go 依赖。Darwin arm64 的 Ghostty 原生库按固定版本的
`plugins/terminal/mygo-plugin.json` 下载并在临时目录校验。以下命令在 `workbench/` 下执行。
下载需要联网。`MYGO_GHOSTTY_VT` 会直接指定加载路径，设置前须核对 SHA-256。
两个真实服务测试默认跳过，按下文启用。

```sh
set -eu
export GOWORK=off GOPROXY=off GONOPROXY=none
go mod verify
libdir=$(mktemp -d)
lib="$libdir/libghostty-vt.dylib"
curl --proto '=https' --fail --location --output "$lib" \
  https://github.com/egoist/mygo/releases/download/libghostty-vt-befcdfd2c3a1/libghostty-vt-darwin-arm64.dylib
printf '%s  %s\n' 6f385d3221f8c776ba40530db9baf8c71478907897959849896eeb0ddbf16b41 "$lib" | shasum -a 256 --check
MYGO_GHOSTTY_VT="$lib" go test -mod=readonly -count=1 ./...
MYGO_GHOSTTY_VT="$lib" go test -mod=readonly -race -count=1 ./...
go vet -mod=readonly ./...
../.cache/quality/bin/golangci-lint run --config ../.golangci.yml ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -mod=readonly -trimpath ./...
GOOS=windows GOARCH=arm64 CGO_ENABLED=0 go build -mod=readonly -trimpath ./...
```

桌面离线测试使用真实 SDK、本地 HTTP 替身、合成 PNG 和 MyGo 内存 Tester，覆盖显式选择、
显示重映射、只读和共享输入限制、脱敏、控制代次变化、过期、失效帧、四种动作结果、未知结果
不重放、预览停止及断开清理。点选测试从内存渲染结果查找标记，核对 1180 / 900 逻辑宽度下
1、1.25、1.5、2 倍缩放和留白点击。替身只核对签名传递，真实验签另见下文。

从仓库根目录执行以下命令可单独启用真实本机服务验收。

```powershell
go build -mod=readonly -o workbench/bin/gam-acceptance.exe ./cmd/gam
cd workbench
$env:GAM_WORKBENCH_SERVER_BINARY = (Resolve-Path ./bin/gam-acceptance.exe).Path
go test -mod=readonly ./internal/app -run '^TestLocalServiceAcceptance$' -count=1 -v
go test -race -mod=readonly ./internal/app -run '^TestLocalServiceAcceptance$' -count=1 -v
Remove-Item Env:GAM_WORKBENCH_SERVER_BINARY
```

该测试在临时工作区和私有状态目录启动独立前台 CLI 进程，并在结束时回收。测试不安装
OS 服务、不使用用户默认配置，也不启动真实 GUI。覆盖范围见下文和[验收记录](../docs/archive/WORKBENCH_ACCEPTANCE.md)。

### 私有桌面真实验收

在已运行的专用 Linux 容器引擎中预载 `Dockerfile.desktop` 对应的 `xvfb-1` 镜像。
从仓库根目录运行以下命令。将镜像名和引擎地址替换为测试环境中的值，默认引擎可省略 `GAM_DOCKER_HOST`。

```sh
go build -race -mod=readonly -trimpath -o workbench/bin/gam-managed ./cmd/gam
GAM_WORKBENCH_DESKTOP=1 \
GAM_WORKBENCH_SERVER_BINARY="$PWD/workbench/bin/gam-managed" \
GAM_DOCKER_DESKTOP_IMAGE=gam-h1:desktop-xvfb-1 \
GAM_DOCKER_HOST="unix://$HOME/.docker/run/docker.sock" \
go -C workbench test -race -mod=readonly -count=1 -timeout=180s -v \
  -run '^Test(DesktopManagedServiceAcceptance|LocalServiceAcceptance)$' ./internal/app
```

若要同时运行全模块测试，在以上环境变量中加入 `MYGO_GHOSTTY_VT="$lib"` 指向本平台已校验的原生库，
并将 `-run` 及其后续参数替换为 `./...`。普通测试使用 `CGO_ENABLED=0` 构建 CLI，构建和测试都去掉 `-race`。

`TestDesktopManagedServiceAcceptance` 启动前台 `gam connect --local-only`，使用随机 Docker scope，
创建独立工作区卷和测试容器。初始策略不授权任何桌面，随后仅授权该容器 ID、镜像内容 ID、
`docker`、`xvfb-1` 和 `gam.fixture.editor` 的截图、帧左击、文本和 Enter，有效期两分钟。
策略保存在工作区外的私有临时目录，Ed25519 私钥仅在测试进程内存中。测试通过工作台控制器
验证错代签名被拒绝、接管、连续预览首帧与停止、逐帧操作、交还以及会话关闭。另通过来宾
Operation 读取已保存草稿的 SHA-256，核对带随机编号的中文文本与换行精确出现一次。
结束时回收本次容器、卷和 CLI 进程。仅在本次自建 Xvfb 中操作，测试不申请宿主桌面权限。

### 本次复核记录

2026-12-15，Darwin arm64、Go 1.27.4，测试镜像为 Linux arm64 `gam-h1:desktop-xvfb-1`，
内容 ID 为 `sha256:04ae3717a5273187ccff0544b4f09b16172d68731e01a0c24d7750e5b9a44fca`。

- 从当前源码分别构建 `CGO_ENABLED=0` 和 `-race` CLI。两轮全模块测试均启用上述两项真实验收，
  各通过 85 项顶层测试，含 `internal/app` 66 项、`internal/workbench` 19 项。其中桌面 22 项，
  无排除、失败或跳过。两轮的容器验收均精确回读 46 字节。race 下本机和容器验收分别用时 1.55 秒和 10.24 秒。
- 两轮语句覆盖率相同。`internal/app` 为 88.7%，`internal/workbench` 为 83.3%，
  两包的 `desktop*.go` 生产文件合计 91.4%（587 / 642）。计入两个未运行的命令入口后全模块为 82.1%。
  vet、严格 lint、工作台 27 个生产文件的重复检查及 Windows amd64 / arm64 纯 Go 交叉编译通过。
- `TestNativeTerminalViewOverGAMWebSocket` 使用真实 Ghostty、MyGo 内存 Tester 和回环 WebSocket 替身，
  验证了中文输入输出、窗口尺寸变化和退出。另跑插件 `TestKeys` 和 `TestPaint` 均通过。
- 另用临时 Go overlay 连接 MyGo 内存界面、真实控制器、CLI 和专用容器。900×640、1.25 倍缩放下，
  Tk 和 IDLE 分别通过签名撤回、接管、两帧连续预览后停止、模拟窗口隐藏、逐帧输入、保存、交还和关闭，
  各精确回读 44 字节。中断在途手动预览后，工作台暂停控制，刷新并重新签名后可取新帧。
  刷新时切换机器后，原机器剩余会话为零。本地代理另在真实服务成功后丢弃接管、文本和关闭回执，
  工作台均报告结果未知，未重放，草稿精确回读 43 字节。临时验收未计入全模块统计。
- 未验证真实 GUI、Windows 便携包、宿主键鼠或物理桌面并行无干扰。窗口隐藏和缩放仅在内存中模拟。
  多屏 DPI、输入法、跨网络预览和换权、工作台经隧道及 WSLC 仍需实机验证。

### 终端插件

插件首次自动下载原生库时会按发布 manifest 校验 SHA-256。以下命令可单独验证按键和绘制。
```powershell
cd workbench
go test github.com/egoist/mygo/plugins/terminal -run 'TestKeys|TestPaint' -count=1
```

## API 边界

本机发现检查所选状态目录（默认 `os.UserConfigDir()/gam`）及其中 `management.json`、
`local-management-token` 的私有权限。工作台只向记录中的回环地址请求实时管理状态，
核对运行状态、监听地址、`instance_id`、`pid` 和 `started_at`。令牌只用于当前会话，
手动输入使用密码框，令牌不进入 `ProfileInfo`、UI snapshot、日志或工作台偏好。
工作台不读取 `tunnel-credentials.json`。

`internal/app` 通过现有 `client.New`、`ManagementStatus` 和 `ListMachines` 连接和刷新。
管理状态使用以下认证接口。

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

1. 从 `dist/candidate` 校验全部六件 GAM 候选、模块与摘要，只把对应 Windows 资产原样复制到 `workbench/bin/gam.exe`。若没有现成候选，请下载 Workbench 的 `gam-candidates` 工件，或在 macOS 的 `workbench/` 运行 `go mod download` 和 `go run ./cmd/candidate`。生产器在冻结摘要前只给 Intel macOS GAM 添加稳定的本地 ad hoc 签名，不使用证书、不公证，候选仍是禁止发布的 `local-unsigned-candidate`；缺件或无效的输入不会回退到重新编译。
2. 在 `workbench/` 执行
   `go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.9 build -platform windows/amd64 -skip-installer -o bin/portable`
   （ARM64 时使用 `windows/arm64`）。CLI 从依赖插件的已校验 manifest 取得 DLL，
   生产构建 `gam-workbench.exe` 并复制配置资源。
3. `go run ./cmd/portable -arch amd64`（ARM64 相应更换）核对模块版本、目标架构、
   两个 exe 的 Go build info、Ghostty DLL SHA、许可和来源，再写入 `BUNDLE.json`
   与 ZIP。

也可用已冻结的候选直接复核：

```powershell
cd workbench
go run ./cmd/portable -stage -arch amd64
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
  Tester 验证原生表单、确认 / 撤回、过期选择、文字字面显示和实际退出码。上述工作流替身测试
  不启动真实服务或 workload。真实 CLI 与控制器验收见下文，Docker 私有桌面验收见上文。
  系统文件选择器、大文件中断与 GUI 手工回归仍未验证。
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
