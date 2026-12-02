# GAM-21：Windows 应用桌面评估

**评估日期：** 2026-12-02
**状态：** 评估完成；只形成结论，不实现 UIA 或 Windows Guest 后端。
**核对方式：** 评估当日实时查阅本文列出的 Microsoft Learn 官方页面；Sandbox CLI 的多实例与生命周期结论按官方页面的当前文字保留差异，不作未经验证的统一推断。

## 1. 结论

1. **长期产品方向建议采用 Hyper-V VM 作为 Windows Guest 后端。** 它更适合 GAM 的 Machine 生命周期、隔离的 Windows 桌面、可管理的 Guest 状态及后续 Operation 恢复契约。成本显著高于容器和本机执行，Windows Guest 的许可、镜像分发和更新责任必须单独解决。
2. **新 Windows Sandbox CLI 可作为受限原型路线，不应再描述为“没有 Guest 生命周期控制能力”。** 官方 CLI 已列出创建/启动、列举、停止、执行命令和共享文件夹等能力。但现有官方资料同时保留“仅一个 Sandbox 实例”的 FAQ 说明；CLI 文档不承诺多实例并发或崩溃恢复，也未给出 GAM 所需的进程 I/O。故原型必须按 Windows build、Store app 版本和 `wsb --help` 探测能力，且不得把 CLI 中的 ID 当作并发或持久性保证。
3. **UIA 作为 Guest 内语义控制层可行，但不是所有 Windows 应用都能完整语义化。** UIA worker 必须运行在能访问目标 UI 的 Guest 用户会话。服务 Session 0、不同用户/完整性级别、UAC secure desktop、自绘控件、以及依赖真实键鼠/截图的动作都会构成边界。
4. **维持 GAM 的既有操作语义：结果不确定时报告 `unknown`，不得自动重放。** Guest 或 Sandbox 意外终止不能被解释为操作未执行；使用同一 Machine generation 和 Operation ID 查询已有事实，不能据此启动一次新的副作用。

## 2. 项目范围与评估边界

仓库现状是 Windows 原生 Server 和 Local Machine 可用；Docker Desktop 提供 Linux Engine，现有 Desktop Guest 是私有 X 显示的 Linux Guest，Browser 使用独立 Chromium profile。Windows 应用桌面尚不在已交付范围内（`README.md`、`docs/PLAN.md` 第 9 与第 10 节、`docs/COMPUTER.md`）。GAM 的原则是仅操作自有隔离资源，不接管宿主用户的日常桌面；Machine 是资源身份，Operation 记录已观察到的操作事实。

本评估比较的是 Windows 11 宿主上的 **Windows Sandbox / Hyper-V VM + Guest 内 UIA worker**，不建议把宿主桌面 UIA 作为普通 Machine 能力，也不建议把模型或 Agent 编排职责放进 GAM。Hyper-V/WSB 的管理员控制面仍属于受信任宿主边界；虚拟化不等于对宿主管理员的隔离。

## 3. Sandbox CLI 的实时核对与文档差异

Microsoft 当前公开的 [Windows Sandbox command line](https://learn.microsoft.com/en-us/windows/security/application-security/application-isolation/windows-sandbox/windows-sandbox-cli) 页面称：从 Windows 11 24H2 起有 CLI，命令包括：

| 官方文档列出的命令 | 页面描述的能力 | 对 GAM 的限制/注意事项 |
|---|---|---|
| `wsb start [--id] [--config]` | 创建并启动 Sandbox；返回 Sandbox ID，可传自定义 ID 与配置 | 文档描述的是启动动作；不代表具有独立、持久的“创建后保留”资源。当前页面中启动命令名是 `start`，未列出独立 `create` 子命令。 |
| `wsb list` | 列出当前用户的 Sandbox 会话，显示 ID、running/stopped 状态和 uptime | 可用于枚举/核对现存会话；页面未列出 `list --id` 参数。不要把参数或输出形式臆测成 API 契约。 |
| `wsb exec --id ... --command ... --run-as ...` | 在 Guest 中运行命令并返回退出码 | 官方明确写明不支持进程 I/O，无法通过此命令读取 stdout/stderr；以当前登录用户运行要求活动用户会话，并应先建立 Remote Desktop 连接。UIA/桌面动作需另行测试。 |
| `wsb stop --id ...` | 停止 Sandbox、释放资源并关闭桌面窗口 | 关闭 Sandbox 会丢弃其 Guest 状态；需先收集结果。 |
| `wsb share --id ... --host-path ... --sandbox-path ... [--allow-write]` | 运行时共享宿主文件夹；写权限通过 `--allow-write` 打开 | 映射目录是跨边界数据通道；写入会影响宿主共享目录。必须使用专用最小目录、最小权限和显式清理策略。 |
| `wsb connect --id ...` / `wsb ip --id ...` | 打开远程桌面会话 / 读取 Sandbox IP 地址 | 可辅助观察和连接，但没有证明服务重启后的 Guest/Operation 恢复语义。 |

### 3.1 多实例差异：不得绝对化

- 同一 CLI 页面说明 `start` 会创建一个 Sandbox、允许使用 ID，`list` 显示 Sandbox 会话并返回 ID；**但它没有承诺多个实例可以并行运行**，也没有说明并发上限或隔离租户模型。
- [Windows Sandbox FAQ](https://learn.microsoft.com/en-us/windows/security/application-security/application-isolation/windows-sandbox/windows-sandbox-faq) 仍明确回答“当前一次只允许启动一个 Sandbox 实例”。Microsoft 2026-11 的 [WinApp CLI Sandbox execution](https://learn.microsoft.com/en-us/windows/apps/dev-tools/winapp-cli/sandbox-execution) 也写明 Windows 允许一次一个 Sandbox，并说明 `--expect-sandbox` 是实例 ID 检查，不提供 owned-session creation 或 boot-identity guarantee。
- 因此这是 **官方文档间未消解的差异/信息不对称**：有 ID 和列举命令，不足以推导多实例能力；FAQ 的单实例说法也不应被不加版本限定地扩展成所有 Store CLI 构建的定论。GAM 需要在支持的真实 Windows build 上实测并记录 Store 包版本、CLI 输出和并发行为。
- versions 页面称新版从 Windows 11 24H2 的 Microsoft Store 分发，CLI 是 early/preview functionality；当前 Sandbox CLI 页面自身日期较早，不能视作 2026 期间所有 Store 包的完整命令参考。版本探测应使用 FAQ 指引的 `Get-AppxPackage -Name WindowsSandbox | Select-Object Version` 与 `wsb --version`，并保存 `wsb --help`、各子命令 help、Windows build 和 package version。若没有 Store 包版本或 `wsb`，应视为旧版/无 CLI，而不是假设命令可用。

### 3.2 WinApp CLI（2026-11）仅作可行性参考

Microsoft 2026-11 的 [Windows App Development CLI](https://learn.microsoft.com/en-us/windows/apps/dev-tools/winapp-cli/)（WinApp CLI）文档标为 **public preview**。其 [Sandbox execution](https://learn.microsoft.com/en-us/windows/apps/dev-tools/winapp-cli/sandbox-execution) 与 [UI Automation](https://learn.microsoft.com/en-us/windows/apps/dev-tools/winapp-cli/ui-automation) 文档表明，它可以在 Sandbox 中部署 Guest agent、运行应用、执行 UIA 操作、传文件、抓图，并要求显式指定 `--on sandbox`。这是对“Sandbox + Guest agent + UIA bridge”技术可行性的公开参考，说明需要的高层工作流已有可运行先例。

该先例不等于 GAM 可直接依赖或满足 GAM 契约：WinApp CLI 是预览工具；其构建仍发生在宿主；它需配置 Guest agent/共享启动目录/防火墙入站规则；真实输入和录屏依赖已连接、非最小化 Sandbox client，部分行为要求宿主会话解锁。官方也说明单个 Sandbox 是多个 app/workflow 共享的桌面、用户、注册表和网络环境。此处仅用于能力与验证设计参考，不扩大 GAM 的产品依赖，也不以其 CLI 的并发、恢复或安全属性替代 GAM 自己的设计。

## 4. 方案评估

| 维度 | Windows Sandbox（含新版 CLI） | Hyper-V VM |
|---|---|---|
| 隔离与生命周期 | Hypervisor 隔离、轻量、可丢弃；适合一次性干净环境。新 CLI 补上运行时 start/list/exec/stop/share 等管理入口。关闭后 Guest 状态丢弃；实例并发官方资料存在差异。 | 独立 Windows Guest，GAM 可管理 VM 与磁盘状态，适合持久 Machine/显式恢复或重置策略。默认更重，需要维护镜像、启动和状态回收。 |
| Guest 命令与结果 | `exec` 有退出码但官方页面说明没有进程 I/O；文件共享可用于有限的输入/输出转运，但其权限与原子性需自行定义。 | PowerShell Direct 可对本机运行中的 Windows Guest 执行命令/脚本并传文件；要求 Hyper-V 管理员、Guest 凭据、VM 已运行并有用户配置。它不是 UIA API。 |
| UIA/交互 | `wsb connect` 和新版 WinApp CLI 给出可行交互路径；桌面 client、交互会话、预览客户端和 Guest agent 状态增加依赖。单 Sandbox 是共享桌面，任务间要做独占调度。 | Guest 内运行专用 UIA worker；VMConnect Enhanced Session 可查看桌面，但剪贴板/磁盘/USB 等重定向应默认关闭。产品 API 应走受 ACL 约束的 Guest 管道，而不是宿主模拟 VMConnect 输入。 |
| 网络/共享风险 | Sandbox 默认网络开启；`share` 提供宿主文件访问，写模式会影响宿主文件。默认策略应关闭不必要网络、避免映射用户目录、只提供按任务创建的只读输入与受限结果目录。 | 可设计专用隔离虚拟交换机和宿主防火墙规则；需避免桥接到不可信网络。Guest 凭据、交换机、剪贴板、驱动器、集成服务都属于显式信任边界。 |
| 平台/运维要求 | Windows 版本、Sandbox optional feature、Store 更新和 CLI 版本均影响能力；Store 分发导致版本/命令漂移测试必需。 | Windows 11 Pro/Enterprise 可启用 Hyper-V；要求 SLAT、CPU 虚拟化与 BIOS/UEFI 设置、足够内存；启用功能可能需管理员及重启。Windows Home 不支持 Hyper-V 角色。 |
| 适用结论 | 受限原型、一次性单会话测试；暂不作默认生产后端。 | 推荐长期后端候选；在完成 Guest 桌面、许可、重启恢复、安全与运维验证前，不承诺为已交付能力。 |

## 5. UIA 的适用范围与实现约束

### 5.1 可行性

Microsoft 将 UI Automation 定义为可访问桌面 UI 元素的自动化/辅助技术框架，客户端可以获取 UI 元素并通过控件模式操作。Microsoft WinApp CLI 公开展示了对 Win32、WPF、WinForms、Electron、WinUI 等应用使用 UIA 的接口，因此 UIA 是 GAM Windows Guest 语义层的合理首选。

但“框架支持”不等于“所有应用都完整支持”。UIA 由应用控件的 provider 提供语义；缺失或质量不足的 Name/AutomationId/控件模式、画布/自绘控件、远程渲染窗口、弹窗/多进程 app 都可能造成树不完整、定位不稳定或无法执行。需按目标应用建立覆盖矩阵；不能语义化的部分保留截图/OCR 与坐标 fallback，并把坐标过期和动作送达状态报告给调用方。

### 5.2 用户会话、完整性和 secure desktop

- UIA worker 必须运行在与目标窗口对应的 Guest 交互用户会话中。Microsoft 文档指出服务不能直接与用户交互；UI Automation 也不能跨越由不同用户通过 **Run as** 启动的进程进行通信。因此不要把 UIA client 放在 GAM Windows Service 的 Session 0 中；若以后把控制面作为服务运行，应由 Guest 登录会话中的轻量 worker 暴露本地 ACL IPC，再由服务转发经过授权的请求。
- 普通中完整性进程不能自动访问更高完整性 UI。`uiAccess` 需满足辅助技术用途、Authenticode 签名、安全安装位置和管理员启动条件；它不能突破 System IL。UAC consent/LogonUI secure desktop 应视为不可控或需人工处理的边界，而非提升 worker 权限的理由。
- UIA 控件模式动作与注入真实键鼠/触摸不同。前者可能在锁屏/非前台情况下工作；真实输入和部分截图依赖可交互、未锁定的桌面。具体 API 的动作模式要逐项声明与测试，不能用“支持 UIA”推导全 headless。

### 5.3 COM、线程、超时与 Go 桥接

UIA 的 Windows API 为 COM。Microsoft UIA threading guidance 建议桌面客户端的 UIA 调用与自身 UI 分离；在相关情形使用无窗口的 COM MTA 线程，事件处理也需注意 MTA 和注册/移除线程一致性。`IUIAutomation2` 暴露 provider connection/transaction timeout，但超时不能替代恢复隔离。

建议评估独立 Guest 内 Go UIA worker 进程，而不是让请求 goroutine 直接持有 COM proxy：

- 在专用 OS thread 上初始化 COM apartment，并通过 worker 队列串行/有界地访问 UIA；需验证 Go COM 桥的 apartment、对象生命周期和 x86/x64 进程兼容性。
- 对每次查询、动作、等待设定 RPC deadline、UIA provider timeout 和操作级上限；到期返回明确超时/结果未知，不无限阻塞控制线程。
- 对 provider 卡死、COM 代理失效或 Guest worker 崩溃使用进程级隔离和 watchdog；不能假设 context cancel 会中断任意 COM 调用。
- UIA 语义动作与注入输入分开授权。对可能副作用的动作保留调用前目标快照、送达回执、调用后可观察事实；动作超时不得自动重试。

## 6. Operation 生命周期、恢复与数据边界

以下为评估建议，需在设计/原型阶段落实：

1. **Machine identity 与 generation：** Sandbox/VM 的宿主 ID、Guest ID、boot identity 与 GAM Machine generation 分开记录。单纯的 `wsb --id` 不能证明它是同一 Guest boot；WinApp 文档也说明 sandbox ID 检查不提供 boot-identity guarantee。
2. **恢复策略：** Hyper-V 需明确持久磁盘、检查点/还原、Guest 重启、服务重启分别表示什么。恢复 VM 不得悄悄恢复旧 UI 树/窗口句柄；启动后重新发现窗口和元素。Sandbox 关闭或系统回收后按新 generation 处理，不假设原桌面状态存在。
3. **unknown / no replay：** 如果服务或 Guest 在动作发送与结果回执之间崩溃，记录 `unknown`，允许客户端查询已存事实；不得根据断线、超时或 VM 重启自动再次点击、提交或输入。收到已确认的 terminal receipt 才能报告终态。
4. **共享目录与权限：** 每个 Machine 使用宿主私有 ACL 目录，映射范围只覆盖明确的输入/输出目录。默认输入只读；结果目录单独授权写入；不映射 repo、用户 Profile、凭据、GAM token、TLS 私钥或 Docker socket。对符号链接、路径穿越、重解析点、文件替换/扫描及输出大小设置约束。Sandbox CLI 写共享必须显式选择 `--allow-write`；即使只读也需确认映射目录本身泄露的数据范围。
5. **网络与桌面集成：** Sandbox 官方默认网络开启，配置时除非目标任务确实需要外网，默认关闭；限定 egress 和目标地址。Hyper-V 使用专用虚拟交换机/宿主防火墙。剪贴板、驱动器、USB、麦克风、摄像头及其他 Enhanced Session 重定向默认禁用，逐项按场景启用。
6. **单会话调度：** Sandbox 多实例尚未确认，Sandbox 桌面内的 app 共享用户/桌面/注册表/网络；先按每宿主一个活动交互会话设计串行化。通过版本化实测确认并发后才能调整，不允许两个工作流同时控制同一桌面。

## 7. 工程与资源预算（规划估算，非实测/报价）

以下以一名熟悉 Windows/Go 的工程师为单位，**1 人周 = 5 工程日**。假设沿用现有 Machine/Operation/Computer 边界，不实现 Agent 编排、不对所有第三方应用承诺控件覆盖；范围和目标 app 数量会显著影响工期。两个后端的 UIA 桥接工作可复用，表内总量不可简单相加。

| 交付路线 | 工程估算 | 工作范围 |
|---|---:|---|
| Sandbox CLI 可行性 Spike | **2–4 人周** | Windows build/Store app/CLI 版本探测；CLI 帮助与 start/list/exec/share/stop 差异测试；一个目标 app 的 UIA 验证；Guest 异常退出/host 重启/unknown 行为记录。仅实验，不形成生产 API 承诺。 |
| Go UIA Guest worker（可复用于两后端） | **4–7 人周** | Windows COM/UIA 桥接、MTA worker、窗口/控件树与语义动作、deadline/错误码、事件和资源释放、Guest 登录任务/IPC、典型控件夹具与实机测试。自绘 fallback 不包括完整 OCR 产品化。 |
| Sandbox 产品化适配（在 Spike 与 UIA worker 后） | **额外 5–9 人周** | GAM lifecycle/状态机、版本能力探测、并发锁、受限共享目录、网络策略、Guest agent 更新、Operation 记录/恢复与验收。需进一步确认 Store CLI 能否满足持续运行、无人值守与服务部署。 |
| Hyper-V 产品化后端 | **12–20 人周总量** | Hyper-V VM create/start/stop/cleanup、Golden image/更新、私有控制通道、Guest worker 与登录会话、Workspace 传输、Machine/Operation 恢复、权限/网络策略、自动化及 Windows 实机验收；含前述 UIA worker 的基线工作。 |

估算资源（**规划起点，必须按实际应用测量**）：

- **Sandbox Spike：** Microsoft Sandbox 安装文档列出宿主最低 4 GB RAM、推荐 8 GB，至少 2 CPU cores、推荐 4 cores with hyper-threading、至少 1 GB 可用磁盘。建议测试机至少 16 GB 总 RAM、留给单个 Sandbox 原型约 2–4 GB Guest memory / 10–20 GB 可用盘作为预算区间；其依据是官方配置中不足时最低会自动提高至 2 GB、默认 Sandbox 内存能力上限为 4 GB，以及原型需安装应用/收集日志。额外 10–20 GB 是估算，不是 Microsoft 的最低值或实测结果。
- **单个 Hyper-V 桌面 Guest：** 预算可从 2–4 vCPU、6–8 GB Guest RAM、64–100 GB 动态 VHDX 开始，宿主建议有 16–32 GB RAM 与至少 100 GB 空闲 SSD。以上是开发/验收规划值，不是 Hyper-V 官方保证、磁盘实占测量或特定应用性能承诺；并发 Guest 近似按实际驻留内存与磁盘工作集线性增加。
- **平台容量与许可：** Hyper-V 官方列有 SLAT、CPU 虚拟化和内存等宿主要求；Sandbox/Hyper-V 可用 SKU 与 Windows Guest 使用权需分别核实。启用 Hyper-V 本身不代表 Windows Guest 免费；不作任何“包含/免费”承诺，也不在此给出报价或法律意见。

## 8. 建议原型验收门槛

建议先做 Sandbox CLI Spike，决定是否继续投入前至少验证：

1. 在受支持 Windows 11 Pro/Enterprise 实机按只读版本探测记录 Windows build、Sandbox package version、`wsb --version` 与各项命令帮助；不具备功能时不得自动启用组件或安装 Store 包。
2. 运行 start/list/exec/stop/share 并检查退出码、I/O 缺失、`--run-as` 会话要求、ID 冲突和失败模式；经 FAQ/CLI 差异确认的每个 SKU/build 都单独记录。并发验证须确认 CLI 版本、ID、两个 Sandbox 实际 Guest 的同时状态、桌面隔离与互相干扰；未测即视为不支持 GAM 并发承诺。
3. 用只读/写入分开的专用测试目录验证共享访问控制、写入持久性、Guest 关闭后的文件留存、网络默认状态和 Guest 无权读取凭据。不得映射真实用户 Profile 或仓库目录。
4. 让 UIA worker 在 Guest 交互用户会话启动，覆盖 Win32/WPF/WinUI 等代表性测试 app；分别测试 UIA pattern 与键鼠注入、锁屏/注销、窗口最小化、UAC/secure desktop、自绘画布和 provider 卡死。每条 API 明确是否需要桌面活动。
5. 在动作发送后分别注入 Guest worker 崩溃、Sandbox 终止、GAM Server 重启和传输断开。证明状态恢复遵循相同 Operation ID 可查询、无法证明结果时为 `unknown`、不自动 replay；新 Guest generation 不复用旧 HWND/PID/UIA element。
6. 确认 Guest 镜像更新、用户/凭据/激活、重启后的交互登录、桌面清理、服务权限及目标 Windows 版本/许可方案，再决定生产形态。

## 9. 本机只读检查记录

评估环境只做了读取型 PowerShell 查询，没有启用 Windows 功能、安装 Store app、重启或更改系统配置。当前执行上下文报告 Windows 11 Pro build `26200`；`Get-AppxPackage -Name WindowsSandbox` 与 `Get-Command wsb` 未返回当前用户可见的 Sandbox 包/命令。`Get-WindowsOptionalFeature -Online` 查询因需要提升权限而未取得状态；环境报告 Hypervisor 存在，但不能据此确认底层物理机 BIOS/UEFI 能力。故**本次没有本机 `wsb` CLI 实测**，CLI 结论来自下列实时查阅的官方页面；是否可用必须在实际部署宿主上以只读探测与获批的独立验收确认。

## 10. 官方资料（评估日实时核对：2026-12-02）

1. [Windows Sandbox command line](https://learn.microsoft.com/en-us/windows/security/application-security/application-isolation/windows-sandbox/windows-sandbox-cli) — `start/list/exec/stop/share/connect/ip`、ID、exec I/O 与活动会话说明。
2. [Windows Sandbox FAQ](https://learn.microsoft.com/en-us/windows/security/application-security/application-isolation/windows-sandbox/windows-sandbox-faq) — 单实例说法、Store 版本检查、旧版/新版识别与临时状态。
3. [Windows Sandbox versions](https://learn.microsoft.com/en-us/windows/security/application-security/application-isolation/windows-sandbox/windows-sandbox-versions) — Windows 11 24H2 Store 版、更新机制和 CLI preview 描述。
4. [Windows Sandbox overview](https://learn.microsoft.com/en-us/windows/security/application-security/application-isolation/windows-sandbox/) — Hypervisor 隔离、可丢弃状态、支持 SKU 与许可入口。
5. [Use and configure Windows Sandbox](https://learn.microsoft.com/en-us/windows/security/application-security/application-isolation/windows-sandbox/windows-sandbox-configure-using-wsb-file) — `.wsb` 配置、默认网络/剪贴板、映射目录和 `LogonCommand`。
6. [Install Windows Sandbox](https://learn.microsoft.com/en-us/windows/security/application-security/application-isolation/windows-sandbox/windows-sandbox-install) — host edition、虚拟化、内存/CPU/磁盘要求和安装前提。
7. [WinApp CLI overview](https://learn.microsoft.com/en-us/windows/apps/dev-tools/winapp-cli/) — 2026-11 文档的 public preview 状态与工具定位。
8. [WinApp CLI Sandbox execution](https://learn.microsoft.com/en-us/windows/apps/dev-tools/winapp-cli/sandbox-execution) — Guest agent、Sandbox 运行、共享、UI、实例 ID 保证和交互要求。
9. [WinApp CLI UI Automation](https://learn.microsoft.com/en-us/windows/apps/dev-tools/winapp-cli/ui-automation) — UIA verbs、控件选择、输入动作与交互桌面差别。
10. [UI Automation overview](https://learn.microsoft.com/en-us/windows/win32/winauto/uiauto-uiautomationoverview) — UIA client/provider 模型、桌面元素树和覆盖范围概述。
11. [Security considerations for assistive technologies](https://learn.microsoft.com/en-us/windows/win32/winauto/uiauto-securityoverview) — UIAccess、完整性级别、受保护 UI 和签名/安装条件。
12. [UI Automation threading issues](https://learn.microsoft.com/en-us/windows/win32/winauto/uiauto-threading) — UIA COM MTA、事件处理及线程规则。
13. [IUIAutomation2 interface](https://learn.microsoft.com/en-us/windows/win32/api/uiautomationclient/nn-uiautomationclient-iuiautomation2) — UIA provider connection/transaction timeout 属性。
14. [Interactive services](https://learn.microsoft.com/en-us/windows/win32/services/interactive-services) — 服务与用户交互桌面的隔离及 IPC 模式。
15. [PowerShell Direct](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/powershell-direct) — Hyper-V Host/Guest 命令与文件传输条件。
16. [Hyper-V Enhanced Session Mode](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/enhanced-session-mode) — RDP 连接、剪贴板、驱动器及设备重定向。
17. [Install Hyper-V in Windows](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/get-started/install-hyper-v) 与 [Hyper-V host hardware requirements](https://learn.microsoft.com/en-us/windows-server/virtualization/hyper-v/host-hardware-requirements) — Windows SKU 与 Hyper-V 宿主硬件前提。
18. [Windows Commercial Licensing overview](https://learn.microsoft.com/en-us/windows/whats-new/windows-licensing) — Windows commercial licensing/use rights 入口；具体 Guest 权利需按部署模式进一步核实。
