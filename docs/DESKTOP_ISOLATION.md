# 虚拟屏、宿主并行操作与统一桌面接口

技术决策调研 · 2026-12-14 · 基线 [`a60289a`](https://github.com/orz-i/Gaoge-Agent-Machine/commit/a60289ade64b6f088df8bc135f6a11e1f249dfe3) · 2026-12-15 按实现更新

**当前可以在获准的 Docker Linux 来宾里新开 Tk 或受限 IDLE 编辑器。** 两款应用使用独立 Xvfb 和输入环境。已有宿主窗口只能按目标机提供的交互策略操作。Windows、Linux、macOS 共用同一套接口，实际能力由目标节点逐项验证。三端物理宿主并行操作仍需专用席位验收。

[部署、签名与 Go 调用](COMPUTER.md#run-a-private-desktop) · [现行 v1 协议](API.md#negotiated-desktops) · [三端支持范围](COMPUTER.md#desktop-support-and-evidence) · [并行与输入法](DESKTOP_PARALLEL_ACCEPTANCE.md) · [远程调用](DESKTOP_REMOTE.md) · [验收总表](DESKTOP_ACCEPTANCE.md)

## 建议先做私有桌面

**用户持续打字时，Agent 若要自由点击、输入和处理弹窗，建议在有独立焦点和指针的会话里另开应用。** 若任务必须接续用户已打开的窗口，又要求任意键鼠操作且严格不干扰，GAM 应拒绝请求。不能擅自重开应用、换窗或接管宿主。

调用方选定 Machine，声明目标、允许的输入方式和必需动作。GAM 负责匹配和核验，平台驱动提供各自的能力证明。无法满足隔离要求时就停止，禁止自动切到宿主键鼠。下文保留[协议草案的取舍及演变](#统一会话协议草案)。

| 任务 | 建议选择 | 干扰与代价 |
|---|---|---|
| 只读观察原窗口 | 申请 `read_only`，先列窗再按 `windowId` [读控件树](API.md#observe-before-each-action)。获准查看整屏时才请求截图 | 无需聚焦或输入。自绘控件可能读不到，截图会拍到遮挡目标的其他窗口 |
| 定向填写原窗口的字段、按按钮 | 申请 `targeted`，用选定的 `windowId`、最新 `ref` 和 `mode=accessibility` 尝试 `set_value`、`invoke`，再回读 | 只用控件声明的动作。应用可能自行激活、抬窗或弹框，能接受这些影响才选 |
| 网页可重新打开 | 用现有 Browser 启动独立无头 Chromium | 成本低，需另行登录，限浏览器内操作 |
| 可重开的 Linux 图形应用 | 按 `managed` 和 `isolated` 在私有 Xvfb 新开白名单应用 | 已有两款编辑器、中文字体和受控弹窗。尚无通用窗口管理器，另计软件绘制开销 |
| 需要隔离运行 Windows 或 macOS 专属应用 | 暂无可用驱动。先评估已部署的独占节点，其次评估相应系统的专用虚拟机 | 需独立安装、授权和登录，另计内存、冷启动、镜像维护和远程延迟 |

**共享虚拟屏**适合集中预览窗口，或给无显示器的测试机提供输出。[Windows 虚拟桌面](https://learn.microsoft.com/en-us/windows/win32/api/shobjidl_core/nn-shobjidl_core-ivirtualdesktopmanager)和 [macOS 空间](https://support.apple.com/guide/mac-help/work-in-multiple-spaces-mh14112/mac)可以给窗口分组。两种做法都没有给 Agent 分配独立键鼠。同一交互桌面上，用户按键可能被另一屏的菜单接收。事后恢复焦点撤不回误投的输入，还可能让 Agent 正在操作的弹窗消失。

**三端先验证同一条 Linux 来宾路径。** 服务端需能访问[满足资源限制的 Linux Docker Engine](../machine/docker_policy.go)。Linux 可原生运行，Windows 和 macOS 可用 [Docker Desktop 的 Linux 虚拟机](https://docs.docker.com/desktop/features/networking/)。预载与架构匹配的[桌面镜像](../Dockerfile.desktop)，配置 [`--docker-scope`、`--image` 和 `--desktop-policy-file`](../cmd/gam/service_config.go)，[创建并启动容器 Machine](../integration/computer_test.go)。按实际 Machine、镜像内容 ID、Worker、应用和有效期授权。发现并核对候选后才发起协商创建，无需开启宿主控制。

在专用测试机上让用户持续打字，Agent 同时在来宾编辑器里点击、输入另一串文字并保存。除[旧 Tk 草稿回读](../machine/desktop_test.go)和[协商应用回读](../integration/desktop_strict_test.go)外，还要核对用户输入，全程记录焦点和指针变化。新增应用要使用独立配置，单实例转交给用户进程时必须停止。文件交换需另行授权使用 Workspace。当前两款应用只保存会话临时草稿，原窗口、未保存内容和登录态不会自动迁移。

**私有交互的验收目标**是从启动到接管、关闭都在目标会话内截图和输入，不借用宿主键鼠、焦点或输入法，不改变用户的屏幕布局、工作区和窗口层级。禁用宿主图形和输入设备映射、剪贴板同步、通知与音频转发。私有显示本身不提供多租户安全边界，文件、网络、同权限进程、资源竞争和业务副作用需另行控制。

即使没有任何点击，后台同步也可能影响用户。一个 [WSLg 1.0.73.2 的用户报告](https://github.com/microsoft/wslg/issues/1499)记录了 Windows 截图复制受阻，远程桌面客户端占用剪贴板约 2.2 秒。这个案例说明应验证共享通道，不能推断 GAM 的 WSLC 私有 Xvfb 有同一问题。

## 当前实现与证据范围

### 调研基线 a60289a

2026-12-14 的调研只核对源码、历史验收和公开资料，未运行探针或操作宿主 UI。[M7 初始规划](PLAN.md#10-m7-语义计算能力v05-规划)与 [GAM-21 评估](archive/WINDOWS_DESKTOP_EVALUATION.md)早于宿主控制的交付。下面记录当时的接口和问题，供维护旧端时查阅。

- **Browser** 仅在[服务端 `local`](../internal/server/computer.go) 有可用浏览器时开放。[临时配置](../machine/browser/browser.go)与日常浏览器分开，页面经 CDP 操作。[导航检查](../machine/browser/browser_policy.go)不覆盖重定向和子资源，宿主通知、音频仍待验证。
- **宿主桌面（Host）** 需显式启用 [`--allow-host-desktop`](COMPUTER.md#windows-and-macos-host-desktop)。Windows 需要可交互桌面。macOS 14+ 预览需录屏权限，读 AX 树还需辅助功能，旧端控制再需输入监控和接管监听。Linux 宿主尚不支持。[Windows](../machine/hostdesktop/host_desktop_capture_windows.go) 和 [macOS](../machine/hostdesktop/host_desktop_capture_darwin.go) 均按显示器取图，裁切不能单独捕获被遮挡的窗口。
- **Linux 来宾**经[受管终端](../machine/desktop.go)启动独立 Xvfb，禁用 TCP 监听。普通终端不会自动加入。[旧工作进程](../machine/desktop_guest_worker.go)只打开固定的 Tk 临时草稿，支持 HTTP 全屏 PNG、左击、文本和有限单键。尚无通用启动器、窗口管理器、控件树或直播。Docker 有[历史验收](archive/QUALITY_ACCEPTANCE.md#续接本地补验旧快照2026-12-02e9c14ec)，[Windows WSLC](../machine/wslc_terminal.go) 复用启动路径，需[显式接受无 PID 限制](API.md#deployment-and-compatibility)，桌面镜像待单独验收。

**Browser 和 Host 在基线已经共用 [`machine/internal/control.Lease` 和 `Operation`](../machine/internal/control/lease.go)。** 每个会话独立维护控制者和代次，换手时请求取消在途输入，交还后点击或打字前要重新观察。排队与执行都可取消，[Browser](../machine/browser/browser.go) 继承 CDP 上下文，[Host](../machine/hostdesktop/host_desktop_actions.go) 继承请求期限。两者都支持直播和接管，Host 上用户的物理输入还可能触发接管。

**当时的来宾按[最新令牌](https://github.com/orz-i/Gaoge-Agent-Machine/blob/a60289ade64b6f088df8bc135f6a11e1f249dfe3/internal/server/computer.go#L540-L615)控制写入。** 换手时更新令牌，两种模式均凭 `control_token` 写入，成功返回 204。动作全程持锁，接管可能等到长文本发完。点击只取坐标，忽略 `ref`、`coordSpace` 和 `button`。

**旧接口无法强制只读或私有输入。** `Machine.desktop` 只能粗筛。[创建参数](../api/v1/computer.go)只有尺寸和 `displayId`，[服务端](../internal/server/desktop.go)仅给 Host 传选屏参数。即便调用方只想看一张截图，[Windows 旧宿主会话在创建时](../machine/hostdesktop/host_desktop_windows.go)就注册了紧急接管热键。

**旧宿主动作的 `mode` 只选派发方式。** [`auto`](../machine/hostdesktop/host_desktop_accessibility_actions.go) 对 `ref` 不回退到物理点击，无引用的普通动作仍可用全局键鼠。Windows 的 `backgroundDispatch` 表示支持窗口消息，未指定目标时[可能取活动窗](../machine/hostdesktop/host_desktop_accessibility_actions.go#L55-L85)。[macOS AX](../machine/hostdesktop/host_desktop_ax_darwin.go) 可操作非前台控件，应用仍可能自行激活，显式 `background` 不受支持。旧端读树和动作示例见 [UIA 与 AX](COMPUTER.md#windows-ui-automation-and-macos-accessibility)。

### 现行实现和验证边界

- [协议](../api/v1/desktop_strict.go)、[目标授权](../internal/desktopauth/README.md)、[SDK](../client/desktop_strict.go) 和 [Workbench](../workbench/README.md#桌面会话) 已接入同一套协商。`Machine.desktop` 受旧协议授权约束，可能为 `false` 而协商发现有候选。两种列表都不能用来获取协商令牌。
- [旧来宾](../machine/desktop_legacy.go)保留令牌用法和动作成功的 204 回执，现已复用公共租约和可取消批次。[严格来宾](../machine/desktop_guest_docker.go)在 Docker 上有两款应用的实测记录。WSLC 缺少设备及重定向证据，发现返回空候选，严格启动明确拒绝。
- Windows 和 macOS 的[交互驱动](../machine/hostdesktop/strict.go)具备条件式只读、定向和共享路径。现有离线替身、故障注入和交叉编译只能验证对应行为或编译兼容。专用 Linux 虚拟席位已经做过并发输入、弹窗、拖选、焦点恢复负对照和 IBus 拼音组词。物理宿主、原生隔离、独占节点及 VM 仍缺实机证据。
- 基线质量检查遗漏了[独立 Go 模块](../api/go.mod)，还用旧包名查找[浏览器验收](../machine/browser/browser_test.go)和 [Windows 进程回收测试](../machine/browser/browser_windows_test.go)。现行 [API 门禁](../tools/quality/api.go)单独运行协议测试，[能力验收](../tools/quality/capabilities.go)使用 `machine/browser`，按[完整包名和测试名](../tools/quality/test.go)核对结果。专用桌面入口和环境要求见[质量指南](QUALITY.md#独立复验专用桌面)。

## 公开证据如何影响选择

### 在用户桌面上增加显示或定向操作

**Windows** 的 [IddCx](https://learn.microsoft.com/en-us/windows-hardware/drivers/display/indirect-display-driver-model-overview) 能提供虚拟显示输出。即使另建 Win32 桌面，同一[窗口站](https://learn.microsoft.com/en-us/windows/win32/winstation/window-stations)也共享剪贴板，同时只有一个[输入桌面](https://learn.microsoft.com/en-us/windows/win32/winstation/desktops)。[SendInput](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-sendinput) 写入键鼠输入流，UIA 的 [Invoke](https://learn.microsoft.com/en-us/windows/win32/winauto/uiauto-implementinginvoke) 也可能打开模态框。若只允许采集指定窗口，可评估 [WGC 单窗源](https://learn.microsoft.com/en-us/windows/win32/api/windows.graphics.capture.interop/nf-windows-graphics-capture-interop-igraphicscaptureiteminterop-createforwindow)。Windows 11 24H2 起的[附属窗口选项](https://learn.microsoft.com/en-us/uwp/api/windows.graphics.capture.graphicscapturesession.includesecondarywindows)默认关闭，打开后也只收符合相交和层级条件的弹窗或工具窗，越界部分会被裁掉。

**macOS** 的 [ScreenCaptureKit 单窗流](https://developer.apple.com/videos/play/wwdc2022/10155/?time=430)能观察被遮挡的窗口，最小化可能停帧，独立弹窗需另验。[Agent Screen 0.1.53，2026-12-13](https://github.com/Fanzzzd/agent-screen/blob/v0.1.53/README.md#L107-L117) 使用私有 `CGVirtualDisplay` 和 SkyLight。项目记录新窗移走前在用户屏出现约 30 毫秒，最长 140 毫秒，另一屏的菜单可能接走按键。[同一应用的多窗仍争键盘焦点](https://github.com/Fanzzzd/agent-screen/blob/v0.1.53/docs/adr/0001-background-input-through-skylight.md#L11-L17)。在[微信案例](https://github.com/Fanzzzd/agent-screen/blob/v0.1.53/docs/adr/0028-a-popup-holds-the-grant.md#L3-L5)中，恢复用户前台后菜单消失，下一次点击落到了下层聊天区。

**Linux** 的 [portal 1.22.1，2026-06-17](https://github.com/flatpak/xdg-desktop-portal/blob/1.22.1/data/org.freedesktop.portal.ScreenCast.xml#L213-L301) 将虚拟源定义为扩展屏，逻辑尺寸可缺省，[输入另行授权](https://flatpak.github.io/xdg-desktop-portal/docs/doc-org.freedesktop.portal.RemoteDesktop.html)。[2026-10-22 的复现](https://github.com/flatpak/xdg-desktop-portal/issues/2077#issuecomment-6346881301)中，GNOME Shell 50.1 与 portal 1.21.1 已协商 1568×1088 视频流，绝对定位仍报 `Invalid position`。坐标映射未经确认时应拒绝坐标动作。

### 独立运行应用的候选环境

| 公开资料与工程记录 | 对 GAM 的判断，均待对应环境验证 |
|---|---|
| [Chrome 159，2026-12-08](https://chromereleases.googleblog.com/2026/12/stable-channel-update-for-desktop_01009249016.html) 对应的 Chromium 159.0.8154.58 在 Linux 选择[无头显示后端](https://github.com/chromium/chromium/blob/159.0.8154.58/chrome/browser/headless/headless_mode_init.cc#L97-L113)，无头模式有[独立剪贴板实现](https://github.com/chromium/chromium/blob/159.0.8154.58/components/headless/clipboard/headless_clipboard.cc#L20-L45) | 纯网页无需先起 Xvfb。按实际浏览器和版本验收，不能推及所有 Chromium 衍生版 |
| [Xvfb](https://www.x.org/releases/current/doc/man/man1/Xvfb.1.xhtml) 无需物理显示和输入设备。Anthropic 的 [computer-use-demo，2026-10-29](https://github.com/anthropics/claude-quickstarts/blob/12349bb27f860fa924780ba6c0d8c011dfecf540/computer-use-demo/image/start_all.sh#L5-L9) 在容器内启动 Xvfb、tint2 和 Mutter，[截图和 xdotool 输入指向同一显示](https://github.com/anthropics/claude-quickstarts/blob/12349bb27f860fa924780ba6c0d8c011dfecf540/computer-use-demo/computer_use_demo/tools/computer.py#L119-L265) | 每会话独占 X server，在其中管理窗口。按键仍跟随[焦点](https://www.x.org/releases/current/doc/man/man3/XSetInputFocus.3.xhtml)，派发前须核对前台窗口属于目标应用。必须用 Wayland 时再评估[私有 Weston](https://wayland.pages.freedesktop.org/weston/toc/running-weston.html) 的渲染、输入和采集 |
| [Windows Child Session](https://learn.microsoft.com/en-us/windows/win32/termserv/child-sessions) 用回环 RDP 创建，全机同时限一个活动且已连接的子会话，父会话终止时随之结束。[Power Automate](https://learn.microsoft.com/en-us/power-automate/desktop-flows/run-desktop-flows-pip) 的子会话支持键鼠，但共享剪贴板，Office 不能两边同时开。其虚拟桌面预览版不支持直接键鼠和截图 | 有本机并行需求再试。自建子会话另核启用权限、认证、重定向、父锁屏和断连。产品限制不能直接外推到系统 API |
| [Microsoft MXC 1.2.0，2026-12-05](https://github.com/microsoft/mxc/releases/tag/v1.2.0) 的 `IsolationSession` 需要[交互登录等条件](https://github.com/microsoft/mxc/blob/v1.2.0/docs/backends/isolation-session/availability.md#L8-L50)。[微软实测](https://github.com/microsoft/mxc/blob/v1.2.0/docs/development/architecture/backends/isolation-session/state-aware-rust.md#L243-L258)能建窗、绘制并使用会话剪贴板，`SendInput` 返回 `ERROR_ACCESS_DENIED` | 无法直接复用当前 Windows 键鼠驱动。截图和 UIA 未证实，暂不作为通用桌面后端 |
| [Apple Remote Desktop](https://support.apple.com/guide/remote-desktop/choose-how-to-control-and-observe-apd4f46319e/mac) 在另一用户已登录时，需用不同账号并选择连接虚拟显示。同账号或无人登录时看到本机画面 | 按 [macOS 27 英文许可 §2I(iii)，第 4–5 页](https://www.apple.com/legal/sla/docs/macOS27.pdf#page=4)，远控与本机画面不同的独立图形会话时，同时限一台 Apple 品牌设备且须经 Screen Sharing。GAM 自有协议的适用性及会话能否通过 [`onConsole` 检查](../machine/hostdesktop/host_desktop_darwin.go#L20-L40)需另核 |
| [Apple silicon 虚拟机](https://developer.apple.com/documentation/virtualization/running-macos-in-a-virtual-machine-on-apple-silicon)可运行 macOS。[Tart 2.43.0，2026-12-10](https://github.com/cirruslabs/tart/blob/2.43.0/Sources/tart/Commands/Run.swift#L71-L99) 的 `--no-graphics` 仅表示不打开本机窗口，`--no-clipboard` 关闭 [SPICE 剪贴板通道](https://github.com/cirruslabs/tart/blob/2.43.0/Sources/tart/VM.swift#L351-L401) | 按 [§2B(iii)，第 2 页](https://www.apple.com/legal/sla/docs/macOS27.pdf#page=2)，通过 Mac App Store 或自动下载获许可时，每台已运行该系统的自有或受控 Apple 电脑可额外运行最多两个虚拟实例，限软件开发、开发期测试、macOS Server 或个人非商业用途。商业 GUI 自动化按实际许可确认 |

在**独占节点或虚拟机**上，建议让 GAM 在目标交互会话内采集和输入。需验证不打开本机窗口时客体仍可交互，分别检查宿主和客体锁屏、断连及共享通道。[Hyper-V 增强会话](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/enhanced-session-mode)默认重定向剪贴板和音频播放。Windows 断连时 [OpenInputDesktop](https://learn.microsoft.com/en-us/windows/win32/api/winuser/nf-winuser-openinputdesktop) 仍可返回重连后才激活的桌面句柄，仅凭 [GAM 的桌面检查](../machine/hostdesktop/host_desktop_windows.go#L47-L68)无法确认连接状态。

## 统一会话协议草案

本节记录草案如何落地。报文、状态码和签名以 [API.md](API.md#negotiated-desktops) 为准。`D` 代表 `/v1/machines/{mid}/desktops`。三端所有策略按草案共用 `POST D/strict`，`strict` 只要求完整匹配 `require`。调用方或 GAS 按应用、系统、工作区和授权选定 Machine，GAM 只能在该机上满足要求。各策略共用桌面资源、会话列表和 `D/{session}` 下的操作。虚拟屏随会话回收，独立操作系统仍由 Machine 管理。

基线的 [创建处理函数](https://github.com/orz-i/Gaoge-Agent-Machine/blob/a60289ade64b6f088df8bc135f6a11e1f249dfe3/internal/server/computer.go#L343-L362)允许 `POST D` 携带[空请求体](https://github.com/orz-i/Gaoge-Agent-Machine/blob/a60289ade64b6f088df8bc135f6a11e1f249dfe3/internal/server/server.go#L342-L362)。若沿用它协商，中间层丢掉 `require` 就可能启动获准共享的宿主桌面，检查回包已经太晚。[旧路由表](https://github.com/orz-i/Gaoge-Agent-Machine/blob/a60289ade64b6f088df8bc135f6a11e1f249dfe3/internal/server/computer.go#L90-L109)没有 `POST D/strict`，即使正文全丢也进不了创建逻辑。新端在独立路径上强制校验 `require` 和正文摘要，SDK 遇到拒绝、重定向或超时均不得改投 `POST D`。

### 一个能力描述，三处复用

[Cua Driver 0.73.7 预发布版，2026-12-08 的跨端测试](https://github.com/trycua/cua/blob/fb3fb6b9a05ac64c9a3775e226814aab2718a0c9/libs/cua-driver/rust/crates/cua-driver-e2e/tests/cross_platform_behavior_test.rs#L1087-L1244)绑定进程、窗口和元素，按应用事件判定结果。其[实测表](https://github.com/trycua/cua/blob/fb3fb6b9a05ac64c9a3775e226814aab2718a0c9/libs/cua-driver/docs/action-support.md#L3-L47)中，同一 Electron 测试应用的后台元素左击在三端均生效，右击仅 macOS 生效，Windows 和 Linux/X11 各有明确的拒绝原因。

发现结果 `capabilities[]`、创建硬要求 `require`、实际绑定 `bound` 共用 `DesktopProfile`。[匹配器](../api/v1/desktop_profile.go)逐个候选核对 `target`、`inputPolicy`、应用、观察和动作组合。显示器可选、可以截图、可以输入、保证隔离各有独立条件。支持左击不能推断支持右击，支持一个单键也不能推断支持组合键。创建时可收窄候选，绑定后不得扩大权限。

交互策略从 `displays` 明确选屏。`read_only` 无写租约或输入监听。`targeted` 依赖选定窗口和最新控件引用，只派发显式辅助功能动作。读树失败不能自动截图或点击。`shared` 允许用户桌面输入，可能抢占用户操作。只有 `managed` 配合 `isolated` 在新显示和输入域内启动应用。四种组合的参数和限制见[现行匹配表](API.md#match-one-profile)。

### 谁可以声明隔离

所有 `interactive` 策略都须在目标机启用 [`--allow-host-desktop`](COMPUTER.md#windows-and-macos-host-desktop)，包括只读观察和访问远端用户桌面。操作者明确授权具体用途后，才检查宿主就绪状态和相应系统权限。私有域按 Machine 和应用单独授权，不借用宿主许可，不安装宿主输入监听或全局热键。

只有目标端 GAM 能发布 `isolated`。操作者在目标机上用私有策略文件明确记录已验收的范围。GAM 取授权范围和实时驱动候选的交集，策略本身不能使驱动多出能力。

- 当前 Docker 私有显示由运行时检查设备、挂载、网络、命名空间、镜像和运行实例。启动后工作进程还要证明新进程、窗口、焦点和采集源同属该域。单实例转发到已有进程不能通过。
- VM 或独占节点仍是设计条件。需要受信的虚拟化管理器或节点调度器提供限时独占凭据，绑定 Machine 运行实例和登录会话，保证排他使用并关闭宿主重定向。目标 GAM 还要在该环境内核实应用归属。远端 `local`、配对信息和客户端自报都不足以证明独占。

GAM 在启动前、登记 `bound` 前及运行中复核授权和证据。实例替换、授权过期、私有显示或工作进程丢失时停写、废弃缓存帧并关闭相关会话。只回收本会话拥有的资源。未来支持 VM 或独占节点时还要检测外部登录、独占凭据到期和重定向开启。

### 三端使用相同调用

原草案以 `gam.fixture.editor` 举例，候选含左击、输入和 Enter，只要求前两项时 `bound` 不能保留 Enter。删掉一个动作后 `require` 仍可能合法，因此在创建前对请求的原始字节核验 [Content-Digest](https://www.rfc-editor.org/rfc/rfc9530.html#section-2)。摘要只检出意外改写，不能保护路径或代替授权。原例的多行正文与摘要已纳入[协议测试](../api/v1/desktop_json_test.go)，见[现行报文](API.md#create-and-verify)。

以下两组原始字节供协议回归使用。每组正文以 LF 分行，末尾无换行。第一组要求左击和输入，第二组要求把现有交互桌面隔离，即使摘要正确也必须拒绝。

```text
POST D/strict
Content-Digest: sha-256=:knPG+k6wLFPUfFmYQrdLy7yGcphdJnMWj9eAScbhSL8=:
{"width":800,"height":600,"require":{"target":"managed","inputPolicy":"isolated",
 "appId":"gam.fixture.editor","observations":["screenshot"],
 "actions":[{"kind":"click","coordSpace":"frame","button":"left"},{"kind":"type"}]}}
```

```text
POST /v1/machines/local/desktops/strict
Content-Digest: sha-256=:hzAJt18hyT7NzYGSAzRfYl8xnigWriRhVqYGp4Nq4Ws=:
{"displayId":"d1","require":{"target":"interactive","inputPolicy":"isolated",
 "observations":["screenshot"],"actions":[{"kind":"type"}]}}
```

草案的换权示意省略了人工授权头。现行服务要求操作者对 Machine、会话、目标控制者和当前代次签名。仅发 `owner` 和 `expectedEpoch` 会被拒绝。[可编译示例](COMPUTER.md#go-operator-example)展示最小授权下的整帧观察、文本输入、签名接管、手动输入、签名交还和关闭。[工作台](COMPUTER.md#workbench-and-managed-applications)接受外部签名，只有自己创建并核验的私有会话在手动接管后才提供动作按钮。

### 拒绝、兼容和送达

- **拒绝降级。** 旧端只回 `{"desktops":[]}` 时 SDK 得到零候选。发现不启动应用，不试发输入。`interactive` 配 `isolated` 的反例仍保留在摘要测试中。即使绕开发现且宿主已获共享授权，也无法通过匹配。旧服务切换场景见[新旧服务联调](../integration/desktop_legacy_test.go)。
- **兼容边界。** 普通 `GET D` 保留[旧结构](../api/v1/schema.json)。创建入口决定会话规则。旧来宾[换权回 `mode/token`，动作成功回 204](../internal/server/desktop_ws_test.go)，旧宿主动作回 200。新旧会话相互拒绝对方格式的写入和换权。未配置策略时保留旧权限，配置后旧协议也要逐机明确授权。`{"version":1}` 撤销全部桌面授权，清除守护进程保存的策略路径会恢复旧规则。
- **结果未知。** 只有目标效果回读才报 `verified`，仅派发成功报 `unverified`，有未派发证据才报 `not_delivered`。中断可能留下部分输入。丢响应、回执不完整或协商动作收到旧 204 都按 `outcome_unknown` 处理，禁止自动重放。先核对已知资源和应用效果，不能凭列表认领或盲删。详见[回执与传输故障](API.md#delivery-and-transport-failures)。

## 三端共同执行的规则

### 新平台需要接入什么（设计建议）

| 层次 | 三端共同约定 |
|---|---|
| [api/v1](../api/v1/computer.go)、[Schema](../api/v1/schema.json)、[旧 SDK](../client/computer.go)、[协商 SDK](../client/desktop_strict.go) 和工作台 | 协议模块仅用 Go 标准库。Client 和 Workbench 不引入 `machine`。共用发现、创建、观察、派发、交接和关闭流程。按实际能力选择操作，无需按操作系统分支 |
| 服务 | 新旧创建都进入 [openComputer](../internal/server/computer.go)，与销毁和 Machine 变更共用准入锁。会话索引另行短时加锁，其他机器的慢启动不阻塞接管或有效 `DELETE` 对目标会话的撤权。每机每类一个，全服务八个。桌面从准入起最多 30 分钟，到 `expires_at` 公布的整秒即停止接收输入。协商服务在[登记前复查](../internal/server/desktop_admission.go)授权、运行实例和实际绑定 |
| 公共会话 | [machine 的公开入口](../machine/desktop_session.go)和宿主驱动共用 [desktop.Session](../machine/internal/desktop/session.go)。`Reauthorize` 重读目标策略，`Binding` 检查运行依据。空闲时每秒尝试复查，采集前后、观察写出前及每批发送前复查。对会话建立后的失败也要保留清理错误 |
| 驱动 | [Docker](../machine/desktop.go) 和 [WSLC](../machine/wslc_terminal.go) 继续共用旧 [`ContainerBackend.StartDesktop`](../machine/container_runtime.go)。额外的 `DiscoverGuestDesktops`、`StartStrictGuestDesktop` 需提供镜像、Worker 和运行实例证据。原生适配器通过 [Host 入口](../machine/hostdesktop_api.go) 接入。缺证据就不发布候选 |

新平台按 [Driver 接口](../machine/internal/desktop/driver.go)实现 `Binding`、`Screenshot`、`Snapshot`、`Execute`、`Stop`、`Done` 和 `Close`。绑定固定 Machine、运行实例、实际显示映射和获准范围。私有域再固定 `IsolationID`。`View` 随窗口、焦点或控件身份变化，不能只比较标题。动作的每次短发送都经 `Dispatch`，回执在租约锁外等待。`Stop` 必须能重复确认停写并释放输入。永久失效由 `Done` 通知，`Close` 回收该驱动持有的资源。接入例子见[驱动说明](../machine/internal/desktop/README.md)，共同契约用 [Run 和 RunInterrupted](../machine/internal/desktop/desktoptest/contract.go) 验证。

### Docker 私有桌面的实际进程

1. [Docker 驱动](../machine/desktop_guest_docker.go)检查受管 Linux 容器、运行时 `runc`、私有 IPC 和 cgroup、`network=none`、设备、工作卷、临时目录和系统文件变化。它检查 `xvfb-1`、实际镜像内容 ID 与两款编辑器的安装文件。容器 ID、启动时间、进程、网络域、卷和版本参与实例指纹。发现阶段不执行应用。
2. [Go 适配器](../machine/desktop_guest.go)复用受管 PTY，以白名单 `appId`、尺寸和随机数启动[内嵌 Node 启动器](../machine/desktop_guest_worker.go)。独立的 [Python 显示管理进程](../machine/desktop_guest_worker_display.py)启动带 Xauthority 且禁用 TCP 的 Xvfb。每个编辑器有临时 HOME、配置目录和草稿。运行环境需支持 `pidfd_open`、`pidfd_send_signal` 和 `PR_SET_PDEATHSIG`。
3. [X11 检查](../machine/desktop_guest_worker_x11.py)核对进程启动身份、显示连接、XInput 设备、窗口几何、焦点及 X-Resource 的客户端 PID。外来连接、异常弹窗或目标替换会使检查失败。[编辑器进程](../machine/desktop_guest_worker_editor.py)在 Tk 8.6 或受限的 Python 3.11 IDLE `EditorWindow` 中处理输入。点击和单键用 XTEST，文本直接写入已确认的控件并回读。长输入按 UTF-8 边界每批至多 256 字节。保存操作逐字节核对私有草稿。该进程的内部回读没有公开成通用文件或控件 API。
4. 协商来宾正常关闭要等编辑器、私有显示和临时目录回收，再核对[停写、释放和 `reclaimed` 回执](../machine/desktop_guest_protocol.go)、输出 EOF 与 PTY 退出状态。[旧来宾](../machine/desktop.go)核对原协议的成功回执和正常退出，矛盾回执即使退出码为零也报错。工作进程退出、证据丢失、服务关闭、会话到期和容器停止都会触发回收。清理无法确认时报告错误，异常残留的临时文件可能要到容器停止才消失。关闭桌面不会删除 Machine 或持久工作卷。

服务检测到协商创建 `201` 的正文写失败、短写或刷新失败时，只撤销并回收这次新建的会话。即使服务写出成功，下游仍可能丢失回包。创建回执不完整就没有可信句柄。关闭或启动回滚失败时，服务保留清理错误，仍能回包时返回 `503 outcome_unknown`。列表中已无会话不能单独证明回收完成。详见[关闭和创建失败](API.md#closing-and-failed-creation)。

### 传输、观察和接管

直连和[反向隧道](../internal/tunnel/tunnel.go)都须保留方法、完整路径、查询、正文、摘要、控制凭据和[观察响应头](../internal/tunnel/response.go)。摘要不保护路径，不能保证原路径就不发送。禁止重算摘要或自动重试。首版所有协商会话只开放 HTTP，在[直接升级或隧道 `ws_ready` 前](../internal/server/computer_ws.go)拒绝直播。将来开放时，切屏、接管、手动输入和粘贴也要走相同校验，保留[写出前丢弃失效帧](../internal/server/desktop_ws_input.go)的检查。

**只读会话不建写租约，每个可写会话只用一份 [control.Lease](../machine/internal/control/lease.go)。** Host 将原有租约、操作门和事件通知传给公共层。来宾也在 `machine` 内复用控制逻辑，通过 `control.Operation` 和 `InheritRequest` 让排队与执行都能随请求取消。[服务](../internal/server/desktop_http.go)直接发起接管，不在服务锁和[来宾命令锁](../machine/desktop.go)后等待整段输入完成。

Browser 保留 `/browsers` 的页面操作和事件。它与旧 Host 使用的 `Transfer` 遇到同一控制者直接返回，换人时先换代并取消，清理失败也保留新控制者。初始状态不要求观察，`AcknowledgeLocked` 只确认 Agent 的观察。协商桌面在同一个租约内增加[观察与一次性派发](../machine/internal/control/strict_operation.go)和[撤权、停写与重领](../machine/internal/control/strict_transfer.go)。

[旧来宾](../machine/internal/control/legacy_guest.go)每次显式换权都轮换令牌。先撤权，确认停写和输入释放，再核实 Machine。两步共用 5 秒期限。检测到手动动作在途中断或手动令牌回包失败，会撤销同代排队动作，释放后保持 `manual` 且令牌为空。获准使用旧协议的调用方可显式重领或交还，无需操作者签名。普通列表能返回有效旧来宾令牌，扩展发现会清空它。

以下规则适用于协商会话。

1. **每次写入前都要观察。** Agent 和手动端均凭当前令牌取得整帧或控件快照。`observationId` 绑定实例、会话、控制者、代次、显示几何及相关窗口和控件。直播、裁切、另屏或换代前的在途观察均无效。提交动作时原子核对 `control_token`、`expectedEpoch`、`bound` 和参数，消费一次观察号。零坐标和空文本要与缺参区分。出队及每批派发前再查权限、代次、目标和坐标映射。
2. **协商驱动提供归属证据，公共层统一复核。** [Cua 的弹窗案例](https://github.com/trycua/cua/pull/9277)中，Windows 对话框有独立窗口 ID，控件却在父窗 UIA 树里，macOS 示例是窗内浮层，Linux 对话框有独立快照。无法确认进程、目标窗口、弹窗和控件的归属即拒绝，过期引用返回 `element_stale`。锁屏废弃在途帧和旧引用，解锁后重新核验并观察。驱动确认撤权或显示映射变化时终止会话，禁止调用[旧端的首屏回退](../machine/hostdesktop/host_desktop_observe.go)。[SDK](../client/desktop_strict.go)固定显示 ID 和帧尺寸，逐项保留会话首次证实的原点、DPI 和缩放。可选字段省略不能重置已有证据。顶层交互显示列表不能补充私有显示的映射。
3. **换权必须授权并核对当前代次。** 目标 GAM 验证操作者的 Ed25519 签名，在租约锁内核对 `expectedEpoch`。[隧道会替换 Bearer](../internal/tunnel/tunnel.go#L495-L518)，仅凭它或写令牌无法证明人工授权。交还给 Agent 还须验证当前手动令牌。检测到在途手动请求断线时，按令牌和代次撤权，释放输入后换代，保持 `manual` 且不发新令牌。携带当前凭据的重领或交还被拒后回包失败也适用。迟到的断线不会撤销新一代。普通 HTTP 完成或空闲离线不会自动触发释放。只有 `shared` 允许本机物理接管。丢失令牌或本机接管后，先用原句柄复核状态，再经操作者签名重领手动令牌并换代，禁止自动交还。
4. **确认旧派发停止才发新令牌。** 换权先撤销旧令牌和排队资格，取消在途操作，释放按键和按钮。来宾长输入分批并由工作进程确认停止。公共层的换权期限为 5 秒。无法确认停止或释放时冻结输入，报告结果未知，关闭会话。取消请求或[关闭 PTY](../machine/desktop.go)都不能证明输入没有生效。

## 落地顺序和验收

最初的顺序是先用[服务替身](../internal/server/desktop_ws_test.go)固定兼容和拒绝行为，再沿[草稿回读](../machine/desktop_test.go)和[服务集成测试](../integration/computer_test.go)贯通 Docker 私有 Xvfb 和 Tk。现已加入 IDLE、中文文本回读和签名换权。[原生定向操作](../machine/hostdesktop/strict_action.go)有离线覆盖，应用仍可能自行激活。后续按 [M7 的 GAM-24、25、27、29](PLAN.md#102-工作项)推进通用语义能力。WSLC、独占节点和 VM 需分别验收。

下表保留调研提出的**通过条件**。已测范围和缺口分别见[并行与输入法实测](DESKTOP_PARALLEL_ACCEPTANCE.md)、[远程验证](DESKTOP_REMOTE.md)与[验收总表](DESKTOP_ACCEPTANCE.md)。

**任务完成和宿主未受干扰要同时通过。** [Cua Driver Bench v2 外部记录，2026-11-11](https://huggingface.co/datasets/earakely-scale/CuaDriverBench-AgentEnv/blob/ca3d569ef93c1987f75bf00663e3114c0ed601ac/README.md#L6881-L6892)中，macOS 上 Aside 1.26.1111.1046 配合 Sonnet 5.5 完成全部 40 次后台任务，其中 3 次窗口盖住用户，完整通过 37 次。这个样本说明两项要分别计分，不能据此估算 GAM 的通过率。

[该基准每秒采样 20 次](https://huggingface.co/datasets/earakely-scale/CuaDriverBench-AgentEnv/blob/ca3d569ef93c1987f75bf00663e3114c0ed601ac/README.md#L7633-L7662)，间隔约 50 毫秒。上文 Agent Screen 记录的约 30 毫秒闪窗可能落在两次采样之间。GAM 应同时记录测试窗口的焦点和层级变化事件。失焦可从 [Windows 前台及焦点事件](https://learn.microsoft.com/en-us/windows/win32/winauto/event-constants)、[macOS 焦点窗口通知](https://developer.apple.com/documentation/applicationservices/kaxfocusedwindowchangednotification)、[X11 FocusOut](https://www.x.org/releases/current/doc/libX11/libX11/libX11.html#Input_Focus_Events) 或 [Wayland 键盘离开事件](https://wayland.freedesktop.org/docs/html/apa.html#protocol-spec-wl_keyboard-event-leave)等信号交叉核实。

| 三端共用的验收用例 | 通过条件 |
|---|---|
| 直连和隧道各测新旧两端。发现后切到已开启宿主控制的旧服务。向新端发送空体、缺 `require`、缺摘要、跨候选拼接的请求，再模拟传输中删去一个动作但保留原摘要 | 发现不匹配时零创建。上述协商请求零启动，旧入口调用数为零。合法旧请求保留原回执。协商会话拒绝旧写入，列表不泄露协商令牌，直播在握手前拒绝 |
| 只读列窗、按 `windowId` 读树，再模拟读树失败。用新旧客户端尝试输入和换权，互换只读与可写请求的动作列表 | 错配请求零启动。只读会话无写令牌、热键或键鼠监听，拒绝输入和换权，不升级、不回退到整屏截图 |
| 去掉宿主授权后请求 `targeted`。在私有环境中复制文本、发通知、播放音频，再撤销独占凭据、模拟外部登录、重定向或应用转交已有实例 | 未授权时宿主检查与启动均为零。私有会话不调用宿主监听、激活或输入接口。宿主剪贴板无变化、无来宾通知或声音。证据失效即停写并回收，无跨域回退 |
| 专用测试机上让宿主窗口 A 持续输入带序号文本、中文组词和拖选。先单跑，再让私有 B 同时点击、输入另一标记、保存并触发弹窗。按单调时钟连续记录从启动到关闭的事件 | A 无额外失焦、遮挡、串字、丢字、指针跳动或粘键，剪贴板、输入法、工作区和屏幕布局无意外变化。B 回读精确，每个标记仅一次，画面无 A 标记。故意制造一次失焦，检测必须报错 |
| 排队或长输入中接管，覆盖无权限、旧代次、手动断线、错误交还凭据、手动端重领令牌、释放失败和本机紧急接管 | 拒绝无权和过期请求。接管确认后旧代次新增派发为零，按键已释放。释放失败不发令牌，交还后未观察不能写。记录从请求到停写、释放完成的最坏耗时 |
| 模拟缺 `bound`、丢观察头、重复观察号、锁屏、缩放、拔屏、同名窗口替换、弹窗归属不明、实例重启、派发后断线和清理失败 | 绑定或观察异常时零输入，无失效帧外发、跨窗回退或重放。清理错误可查。共用控制逻辑的改动还须通过 [Browser 上下文](../machine/browser/browser_control_test.go#L145-L167)与[宿主期限和取消](../machine/hostdesktop/host_desktop_test.go#L660-L677)回归测试 |

分别记录 Windows、Linux、macOS 原生宿主版本、架构、镜像摘要、应用版本、试验次数、首帧耗时、动作到画面变化的 p95 及峰值内存。缺少交互环境或观察权限记为未验证，交叉构建与跳过的用例不能计入通过。
