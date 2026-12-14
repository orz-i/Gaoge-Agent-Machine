# Gaoge Agent Machine (GAM) 建设规划

M0～M4 已在既定能力范围内收口。GAM-12 已完成 Windows / WSL2 → macOS 真实双物理设备 A～F 验收，含专用服务重启后的 Operation 恢复。M5 GAS / GAR 集成尚未实施，不属于本轮范围。M6 Windows 原生支持（v0.4，第 9 节）的 GAM-14～20 主体功能及单机验收已完成。GAM-21 评估、TLS 私钥私有性校验和 Operation 边界补测已完成。2026-12-02 用户确认没有第二台设备，Windows 作为 Server 的双物理设备验证调整为后续补充，不阻塞 GAM-20 或 v0.4 收口。

v0.4.0 本地发布准备见[发布说明](releases/v0.4.0.md)。`cmd/gam` 版本号仍为 `0.4.0`，尚无 `v0.4.0` Git tag，已打标预发布为 `v0.1.0-rc.1`～`v0.3.0-rc.3`。后续增量包括 Go `api/v1` 纯协议解耦与 JSON Schema 导出、Windows WSLC 容器后端（第 12 节，`backend = "wslc"`，Windows 11 `wslc 3.0.5.0` 零 Docker Desktop `-race` 真机验收与独立复核修复已完成）以及按需启用的宿主桌面。`web/` 独立 TypeScript 浏览器 WASM 包已于 2026-12-06 依 Gaoge ADR-0129 永久退役（第 11 节）。

**桌面隔离进度。** `a60289a` 之后的工作树已实现[统一桌面协商和控制](#13-统一桌面会话与隔离)，当前私有输入限获准的 Docker Linux 应用。M7 原规划的部分目标已有实现，其余仍在规划中，尚未发布 v0.5。现行调用见[部署与 Go 示例](COMPUTER.md#run-a-private-desktop)。
规划起始：2026-11-29。
目标：独立交付可编程计算环境，不依赖 Gaoge、GAS、GAR 的版本、服务或数据库。

## 1. 目标与边界

GAM 提供计算环境基础设施，包括 Machine 生命周期、Workspace、文件、进程、终端、浏览器和桌面能力。GAS 负责选择 Machine、业务授权和 Agent Tool 接线。GAR 负责推理、Agent 执行与恢复。GAM 负责物理操作的实际结果、资源隔离、取消和查询，不能凭上层请求断开推断操作已取消，也不自行重放结果不明的操作。

首期部署：单机个人/自托管服务。Linux 容器为默认隔离环境，macOS/Linux/Windows 原生执行为显式信任模式（Windows 由 M6 补齐，见第 9 节）。暂不承诺公共多租户、Windows 容器、微虚拟机、分布式调度或透明迁移。不同部署形式消费同一 Core，不增加 Agent Loop、Tool Schema、模型路由、业务记忆、审批工作流或 Agent Session。

## 2. 横向调研与技术选择

| 对象 | 借鉴 | 当前决策 |
|---|---|---|
| Daytona | Sandbox 生命周期、文件与进程 API、持久化、guest daemon | Machine 作为统一资源身份；仅在真正需要时增加轻量 guest runner |
| E2B | 计算环境、命令、PTY、桌面一体化；microVM 隔离 | 对齐消费体验，microVM 延后 |
| OpenHands | Local / Docker / Remote Workspace，同一 API 多种环境 | 同一 Machine API；不复制 Agent Server 或 Agent SDK |
| Docker Engine / OCI | 生命周期、资源与命名空间隔离、镜像、卷 | 优先复用现成 Engine API，避免自行实现 OCI runtime |
| Go os.Root | 路径约束文件 API | 优先标准库；工作目录约束不等于进程沙箱 |
| Playwright | BrowserContext、页面与浏览器会话 | M4 评估接入现有浏览器，不自研浏览器协议 |
| RokBot | 常驻个人计算环境、远程接管 | 产品体验参考，不直接移植其后端 |

参考：
- https://www.daytona.io/docs/en/architecture/
- https://www.daytona.io/docs/en/persistence/
- https://www.daytona.io/docs/en/file-system-operations/
- https://e2b.dev/
- https://github.com/OpenHands/docs/blob/main/sdk/arch/overview.mdx
- https://docs.docker.com/engine/security/
- https://docs.docker.com/engine/containers/resource_constraints
- https://docs.docker.com/engine/storage/bind-mounts/
- https://go.dev/blog/osroot
- https://playwright.dev/docs/browser-contexts

首期使用单 Go Module、Go 标准库优先，建议最低 Go 1.25，结合实际使用的 API 与 CI 确定。Docker 采用官方 Engine API 客户端，PTY 采用成熟轻量库，持久化元数据仅在服务恢复有实际需求时引入单机 SQLite（优先无 CGO 方案，具体依赖待验证）。无 Redis、消息队列、Kubernetes、通用插件框架。采用独立 Git 仓库；项目许可证待确定。

## 3. 最小领域模型

- Machine：稳定 ID、backend、实例 generation、状态、能力、配置及资源限制。后端事实决定实际生命周期；Local 是绑定已有主机的逻辑环境，其停止/销毁不操作主机电源或删除用户目录。
- Workspace：受授权的工作目录或卷。v0 每个 Machine 有一个主工作空间，数据生命周期可独立；只允许明确授权的挂载，不默认为任意宿主路径。
- Operation：需异步执行/查询的物理操作身份，绑定 Machine ID、generation、请求及结果。同步只读文件操作直接返回。
- ResourceSession：PTY、Browser、Desktop 等具有自身生命周期的连接/资源。终端输出流重连与真实进程是否仍存在分开处理。

Machine 生命周期：creating / running / stopped / deleting / deleted / error（按真实支持的能力实现，不假装支持 pause）。
Operation：accepted / running / succeeded / failed / cancelled / unknown。进程正常结束且退出码非零是已观察到的结果，不是调度失败。查询原始退出码、时间、输出引用及错误。
同一调用者、Machine generation 和 Operation ID 绑定相同请求；重复提交同一请求返回已有事实，不同请求冲突。提交前记录必要操作身份；如果外部操作结果无法确认则返回 unknown，不自动重新执行。未知并不等于失败或成功，后续有真实证据可更新。
不要为了理论上的 exactly-once 制造 Agent 级状态机。

## 4. 结构与消费方式

以下为初期目录设想。当前 `machine/` 承载本机和容器后端，`machine/browser`、`machine/hostdesktop` 负责平台实现，`machine/internal` 复用控制与会话逻辑。`api/` 和 `workbench/` 是独立模块，依赖边界见[模块说明](../README.md#go-modules-and-dependencies)。

```text
cmd/gam/                # CLI / serve 子命令
machine/                # 公开 Go API：资源、能力、Operation
internal/local/         # 受信任原生环境
internal/container/     # Docker / OCI 后端
internal/state/         # 单机元数据，按真实需求增加
internal/server/        # HTTP/SSE 接线（M3）
client/                 # Go HTTP Client（M3）
docs/                   # 本规划及必要的接口文档
```

后端按能力组合；不设计巨型万能 Backend 接口。初期仅将已验证存在两个实现的稳定行为抽象。File/Process/Terminal 在本机和容器中共享语义，不强迫不同后端声明相同能力。若 Docker exec 不能提供可靠的单进程退出、取消、输出恢复，则评估最小 in-machine runner，由其记录实际进程结果；CLI 断开不视为进程终止。

SDK 优先于协议。M3 提供 versioned HTTP 命令、Operation 查询、输出流及 PTY 双向连接，默认本机绑定或 Unix socket；远程入口要求身份校验、资源授权和加密通道。服务与 CLI 复用同一 Core。独立 Machine 服务不接受 Agent ID 作为唯一授权依据；不开放 Docker daemon 的透传接口。

## 5. 实施工作项

| ID | 阶段 | 工作项与交付 | 完成条件 | 依赖 |
|---|---|---|---|---|
| GAM-01 | M0 | 独立仓库与工程基线 | Git 根目录为 GAM；Go Module；最小构建/测试命令 | 无 |
| GAM-02 | M1 | Machine + Workspace + Local | 显式绑定临时目录，创建/查询/释放，真实 SDK/CLI 文件及命令操作 | 01 |
| GAM-03 | M1 | 文件与资源边界 | 流式读写、目录、上传/下载；仅访问授权范围，文件权限与大小限制明确 | 01 |
| GAM-04 | M1 | Process + PTY | stdout/stderr、退出码、超时/取消、终端输入输出及关闭；实际 macOS/Linux 验证 | 02 |
| GAM-05 | M2 | Linux 容器 Machine | 真实 OCI 镜像创建/启动/停止/删除；持久化卷；容器内文件与执行 | 02 |
| GAM-06 | M2 | 容器隔离与资源 | 非特权配置、最小挂载、资源限制、网络策略、宿主控制面隔离；实测 | 05 |
| GAM-07 | M2 | Operation 与重连恢复 | 去重、查询、进程实际取消、输出重连、服务重启后恢复可核对结果；无法核对明确 unknown | 04,05 |
| GAM-08 | M3 | 独立 GAM Server + Client | SDK/CLI/HTTP 使用同一 Core；本机认证与授权；流式日志和终端；跨进程集成测试 | 06,07 |
| GAM-09 | M3 | 部署及版本验收 | macOS 本机、Linux 容器及服务真实演示；文档、制品、依赖清单 | 08 |
| GAM-10 | M4 | Browser | 独立浏览器会话、页面与截图；可信本地网页验收 | 08 |
| GAM-11 | M4 | Desktop | 显式能力支持、屏幕与输入、用户接管、会话回收；优先 Linux 容器环境 | 08 |
| GAM-12 | M4 | Remote Machine（已完成） | GAM 原生协议连接受信任节点；资源授权、断线查询、重启恢复及真实双物理设备 A～F 验收通过 | 08 |
| GAM-13 | M5 | GAS / GAR 集成 | GAS 通过 SDK 或 HTTP Adapter 注入物理操作，GAR 消费结果，不改变 GAM Core | 09；GAS/GAR 基线可用 |

M6（GAM-14～21）与 M7（GAM-22～29）的工作项见第 9、10 节。

GAM-03/04 与 05 在最小类型冻结后可并行；06 与 07 可并行；10/11/12 各自可独立推进。M1/M2 先后只为压低公共接口猜测成本，不要求一次完成所有平台。

## 6. 版本出口

- **v0.1（M1+M2）**：在真实本机和容器环境中独立执行、持久化工作区、查询/取消物理操作。默认不暴露远程命令接口（已打标 `v0.1.0-rc.1`）。
- **v0.2（M3）**：单机长期运行的 Machine Server，SDK/CLI/HTTP 同契约，带可验证的授权及重连（已打标 `v0.2.0-rc.1`）。
- **v0.3（M4）**：浏览器、桌面、远程 Machine（已打标 `v0.3.0-rc.1`～`v0.3.0-rc.3`）。
- **v0.4（M6）**：Windows 原生宿主支持（第 9 节），不依赖 M5；当前 `cmd/gam` 版本输出为 `0.4.0`，本地准备记录见[发布说明](releases/v0.4.0.md)，`v0.4.0` tag 尚未创建。
- **v0.4 后 `main` 新增出口（未单独打标）**：
  - **零依赖独立协议模块 `api/`**：`api/go.mod` 独立为纯标准库 Go Module（`github.com/orz-i/Gaoge-Agent-Machine/api`），解耦 `client/` 与 `workbench/` 对 `machine/` 的编译依赖，支持 `wasip1/wasm` 与 `js/wasm`，导出 [`api/v1/schema.json`](../api/v1/schema.json) 与 `v1.SchemaJSON()`。
  - **Windows WSLC 容器后端（第 12 节）**：`backend = "wslc"`，在 Windows 11 上提供零 Docker Desktop 依赖的 Linux OCI 容器与 VHD 硬磁盘配额 Workspace。
  - **Browser 与 Windows/macOS 宿主桌面实时能力**：支持 Browser 多观众 screencast / 快照 / 语义与手势动作；支持纯 Go Windows/macOS 宿主桌面实时画面预览、接管控制、UIA/AX 控件树与平台输入、动态显示拓扑刷新与端到端坐标归一化（详见 [`docs/COMPUTER.md`](COMPUTER.md) 与 [`docs/API.md`](API.md)）。
  - **包边界与工作台收束**：`machine/` 拆出 `machine/browser`、`machine/hostdesktop` 与 `machine/internal` 子包，顶层桌面工作台模块统一命名为 `workbench/`（[`workbench/README.md`](../workbench/README.md)）。
- **M5**：仅负责 GAS/GAR 集成验收，不作为 v0.1–v0.4 的交付前置。
- **v0.5（M7，规划中）** 涵盖 Browser 与 Desktop 的语义操作能力（第 10 节），不依赖 M5。第 13 节记录已有的桌面增量及其验收边界。

每个里程碑必须有真实端到端样例：创建临时 Machine/Workspace，读写文件，运行确定性的任务、读取结果、停止/重启验证工作区，清理资源。针对取消/超时、断线、权限隔离和状态恢复补必要的集成测试。Linux 测试应在 Linux 实际运行，Mac Docker 的 Linux VM 不能代替原生 Linux 服务验收。

## 7. 工程约束

- 先实现实际能力，再抽象公共接口；严格控制依赖、代码和测试增长。
- 原生本机是信任模式，不能向不受信任的调用者承诺 shell 文件隔离；容器也不是强多租户安全边界。
- 工作区数据与临时 Machine 状态区分；删除或清理只影响明确由 GAM 管理的资源。
- 不因网络断开自动重复有副作用的请求；只保留物理操作需要的最小事实。
- M1/M2 采用快速本地验收，CI 保持轻量（格式、构建、核心测试），实际环境验证通过后再扩展。
- 不同时修改 GAR、GAS、Gaoge。GAS 集成前复核其最新版消费接口；旧 Gaoge/agent-server 的 Device 协议可作参考，不作为 GAM 公共合同。

## 8. 版本验收进度

2026-11-29：GAM 已初始化独立 Git 仓库，Go 单 Module。macOS arm64、Docker Desktop Linux/aarch64，Engine 29.8.0。M1 完成独立复核；GAM-05 完成 Docker Machine、独立持久卷、命令执行与 guest 文件 API；GAM-06 完成 cgroup CPU、内存、PIDs、swap、tmpfs、网络与挂载策略；GAM-07 完成本机/容器共用持久 Operation、进程组取消、去重、输出重连和原始回执，独立审查发现的预派发持久化与 generation 绑定问题已修复并通过回归。

v0.1.0-rc.1：使用 scripts/verify-v01.sh 重现 M2 本地验收。持久卷及可写 rootfs 硬磁盘配额暂不支持；执行环境为可信单操作者，Operation 不是对恶意同身份进程防篡改的审计账本。Docker 直接同步 run 保持传输断开即结果未知语义，需要取消、查询和重连时使用持久 Operation。

v0.2.0-rc.1：GAM-08 完成 loopback 单操作者服务、版本化 HTTP/Go Client、Docker scope 归属、SSE 输出续接、本机和容器 Guest WebSocket PTY；GAM-09 完成 scripts/verify-v02.sh 实际跨进程验收、systemd 用户服务示例和四个平台/架构的可重复制品构建。独立源码审查发现的 SSE 终态先于最终输出和 PTY 背压影响租期问题已修复并通过回归。原生 Linux 宿主/systemd、AMD64 实际运行仍需后续验证；本候选版本为本地验收基线，未发布远端。

v0.3.0-rc.1：GAM-10 使用独立本机 Chromium profile，真实本地网页、截图、调用取消及服务关闭验收；GAM-11 使用专用 Linux Guest 私有 Xvfb/Tk 图形会话、PNG、输入、接管令牌及资源回收，未交付通用桌面应用启动器或视频流；GAM-12 复用 v1 API，显式私有地址、双向 TLS 和原 Bearer Token，使用测试证书在本机跨进程验证 HTTP、SSE、PTY 与 Operation 重连，真实跨设备与自动注册尚未验收。使用 scripts/verify-v03.sh 重现初始能力验收。

v0.3.0-rc.2：完成独立源码复核。修复合法零坐标、空文本、JSON 转义帧大小、Desktop 正常清理先于 PTY 取消及关闭错误保留。新增 scripts/verify-remote-node.sh，macOS 原生 Go Client 经过 Docker 私有网络连接独立 Linux 节点，验证 mTLS、文件、PTY、真实 Linux 执行、SSE 续接、重启去重及取消。该验收不等同于双物理设备；真实双设备验收仍待完成。现有初始能力范围不变。

2026-11-29（双设备验收准备）：Windows / WSL2 Linux 环境已核对，增加可指定外部节点的三阶段 opt-in 验收入口，入口本机回归及 Linux 测试通过，修复 Windows 检出 shell 脚本为 CRLF 的问题。准备时尚缺 macOS 节点配置，真实双设备 A～F 未执行。见[操作手册](archive/REMOTE_ACCEPTANCE.md)及[验收记录](archive/REMOTE_ACCEPTANCE_RECORD.md)。

2026-11-29（真实双设备核心验收）：WSL2 Linux/amd64 Client 通过已授权私有网络连接独立 macOS/arm64 GAM Server，A～E 已实际通过，包括 TLS 1.3/mTLS/Token 正反鉴权、文件、真实执行回执、去重与冲突、取消、双流 SSE 续接及 WebSocket PTY 回收。F 阶段待独立后台 Operation 和操作者重启专用服务；GAM-12 / M4 仍待 F 通过后收口。

2026-11-29（M4 收口）：F 独立 Operation 实际运行后，macOS 操作者执行并确认专用服务重启；原 ID 查询保持 running，AcceptedAt / Generation 一致，重复提交去重、双流 SSE 偏移续接、failed/7 原始回执和副作用一次均通过。A～F 全部完成，GAM-12 及 M4 在原初始能力范围内收口。本轮没有发现新的产品执行缺陷，未扩展协议、Backend 或 M5；可选反向拓扑未执行。详见[验收记录](archive/REMOTE_ACCEPTANCE_RECORD.md)。

v0.3.0-rc.3：准备 M4 收口后的候选源码基线；保留现有 Core、Server 和 Client 契约，包含外部双设备验收入口及脱敏完成记录。WSL2 下版本输出、全包测试（含真实本机服务与重启 fixture）、go vet 及 shell 语法检查通过。真实跨设备被测 Server 仍为 v0.3.0-rc.2；未将新版本交叉构建计为 macOS 原生复测。候选分支不等于合并 main、版本标签或正式 Release。

2026-11-30（GAM-14 Windows 构建基线）：共享类型与 Docker、Desktop、Guest PTY 宿主代码移入无构建约束文件；Unix 原语隔离在 `_unix.go`，`_windows.go` 暂返回 `machine.ErrUnsupportedPlatform`，分别留给 GAM-15（私有目录/文件 `internal/platform/private_windows.go`、文件锁 `machine/filelock_windows.go`、文件身份 `machine/fileid_windows.go`）、GAM-16（`machine/process_windows.go`）、GAM-17（`machine/operation_worker_windows.go`、`cmd/gam/operation_worker_windows.go`）和 GAM-18（`machine/terminal_windows.go`、`cmd/gam/terminal_windows.go`）。Windows 11 amd64 原生 `go build`、`go vet`、`go test ./...` 通过（Docker/浏览器集成测试仍按环境变量跳过；本机 Edge 的浏览器验收通过），windows/arm64 仅交叉 vet 与编译；`GOOS=darwin go vet` 通过；WSL2 Rocky Linux 全包测试及真实服务、mTLS、F 阶段 fixture 和 Chrome 测试通过。浏览器在 Windows 上要求存在的普通 `.exe` 文件，profile 删除重试容忍共享冲突与目录非空。制品增加 `gam-windows-amd64.exe` 与 `gam-windows-arm64.exe`。Windows 上本机进程、PTY、持久 Operation 及 `gam serve` 的 Token 校验尚不可用；`TestServiceTokenFile` 改为 Unix 专用。Linux/macOS 行为与 v1 契约未改变；未在 macOS 原生复测。

2026-12-01（GAM-15/16/18 合入 main）：三个分支均基于 GAM-14 基线，以 `--no-ff` 合入。GAM-15：`MkdirAllPrivate` 创建受保护 DACL（仅当前用户、SYSTEM、Administrators，可继承）；`CheckPrivateDir`/`CheckPrivateFile` 校验 owner 为当前用户且 DACL（含继承与可继承 ACE）不授予其他主体，Unix 错误文本不变，Windows 附带原因；`LockFileEx` 文件锁（句柄不可继承）；文件身份为卷序列号 + 64 位 File Index；Windows 目录同步改用 `FlushFileBuffers`；`OpenOperations` 与 `gam serve` Token 校验在 Windows 可用。TLS 私钥未加私有性校验（各平台现状均无，待决定）。GAM-16：本机进程挂起启动、加入 `KILL_ON_JOB_CLOSE` Job 后恢复，取消用 `TerminateJobObject`（退出码 0x47414D21），取消时 `Cancelled` 为真、ExitCode 为 -1、Signal 为空；主进程退出后关闭 Job 会结束残留后代，与 Unix 不同。GAM-18：ConPTY 本机终端（输入、输出、resize、退出、关闭回收）及 `gam tty` 的 Windows 控制台模式、尺寸轮询与输入泵；合并时 PTY 改用 GAM-16 的 Job 创建函数与终止退出码，取消的终端同样报告 `Cancelled` 与 ExitCode -1。合并后 Windows 11 amd64 原生 `go build`、`go vet`、`go test ./...` 通过，Windows 专用测试 `-race -count=5` 通过；`GOOS=darwin`（amd64/arm64）、`GOOS=linux`（amd64/arm64）、windows/arm64 `go vet` 通过；WSL2 Rocky Linux `go vet` 与 `go test ./...` 通过，`-race` 因发行版无 C 编译器未运行。尚未验证：提权（UAC 管理员）进程下 Token 文件 owner 规则、ReFS 128 位 File ID、超过 MAX_PATH 的路径、真实 Windows Terminal/conhost 中的交互按键（留给 GAM-20）、windows/arm64 实际运行、macOS 原生复测。Docker/浏览器集成测试仍按环境变量跳过。GAM-17 尚未实现；已知 Windows 上无法重命名含已打开锁文件的目录，`Submit` 的发布顺序需在 GAM-17 调整。

2026-12-01（M6 评审修正）：ConPTY 终端的 argv0 与 `Run` 一样相对工作区目录解析并按 PATHEXT 补扩展名，不再相对 GAM 自身工作目录；终端取消在持有 Job 锁时记录送达，消除 `Cancelled` 误报为正常退出的竞态；`Submit` 在 Windows 上于暂存预留之前返回 `ErrUnsupportedPlatform`，不再因无法重命名含已打开锁文件的目录而报 I/O 错误；私有性校验在进程令牌默认 owner 为 BUILTIN\Administrators（UAC 提权管理员）时接受该 owner，未提权令牌仍要求 owner 为当前用户。提权规则已用拆分令牌的提权关联令牌核实默认 owner，但尚未在提权进程中端到端运行。

2026-12-01（GAM-17 Windows 持久 Operation）：worker 以 `DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP` 启动，调用方所在 Job 允许时加 `CREATE_BREAKAWAY_FROM_JOB`（静默脱离或不允许时不加；不允许脱离则 worker 随该 Job 结束，查询为 unknown）；仅通过 `PROC_THREAD_ATTRIBUTE_HANDLE_LIST` 继承标准句柄（NUL）和锁句柄，句柄值经环境变量 `GAM_OPERATION_WORKER_LOCK` 传递，worker 读取后删除该变量并设为不可继承。Windows 上无法重命名含已打开文件的目录，锁文件改为操作目录的同级文件 `ROOT\ID.lock`，`Submit` 仍在发布暂存目录之前加锁，request/receipt 的预派发持久化与 generation 绑定不变；Unix 布局与顺序不变。实测 `LockFileEx` 锁属于加锁进程而非句柄，继承的句柄不带锁，提交进程退出即释放，因此交接用两个字节：`Submit` 持有字节 0，worker 取得字节 1 后确认字节 0 仍被持有才运行（否则拒绝，结果为 unknown），`Submit` 等到字节 1 被持有或 worker 退出后才释放字节 0；`Query` 锁整个文件，任一字节被持有即为存活。`MoveFileEx` 在有读者打开目标时替换失败，receipt 替换改用 POSIX 语义重命名（`os.Root.Rename`），读取以 `FILE_SHARE_DELETE` 打开。workload 在 worker 持有的 GAM-16 Job 中运行，取消终止整棵进程树并记录 Cancelled/-1；worker 中断时关闭 Job 结束 workload，查询为 unknown 且不重放。新增 Windows 测试覆盖去重、冲突、新进程查询、输出偏移、取消进程树、worker 被终止后 unknown、未发布暂存与残留锁文件、两字节交接，以及提交进程在允许脱离的 kill-on-close Job 中退出并关闭 Job 后 Operation 仍完成。Windows 11 amd64 原生 `go build`、`go vet`、`go test ./...` 通过，Windows 专用测试 `-race -count=5` 通过；真实 `gam.exe` CLI 提交后退出再查询/输出/冲突/取消，以及 `gam serve` 提交后强制结束服务、重启后查询 running→succeeded、重复提交去重、副作用一次，均实际通过。`GOOS=darwin`/`linux`（amd64/arm64）与 windows/arm64 `go vet` 通过；WSL2 Rocky Linux `go vet`、`go test ./...` 及 `GAM_SERVER_BINARY` 真实服务集成测试通过，`-race` 因无 C 编译器未运行。尚未验证：外层 Job 禁止脱离的嵌套 Job（此时启动失败并记录 failed）、计划任务宿主下的服务重启、windows/arm64 实际运行、macOS 原生复测。

2026-12-01（GAM-17 合入 main，GAM-19 未合入）：GAM-17 以 `--no-ff` 合入，无冲突。GAM-19 分支 `m6/gam-19-serve-docker-browser` 没有提交（未完成的改动只在其工作树中且未提交），合并为空操作，`gam serve`、Docker、浏览器及计划任务部署的 GAM-19 交付仍未完成。合并后 Windows 11 amd64 原生 `go build`、`go vet`、`go test ./...` 通过；`GOOS=darwin`/`linux`（amd64/arm64）与 windows/arm64 `go vet` 通过；WSL2 Rocky Linux `go vet` 与 `go test ./...` 通过，`-race` 因无 C 编译器未运行。用合并后构建的 `gam.exe` 实际验证本机持久 Operation：提交 78ms 返回 accepted，查询 failed/7，stdout 偏移 0 限 5 返回 next_offset 5 后续读完整，stderr 完整，冲突提交被拒，相同请求去重返回原回执；由 PowerShell 父进程提交后父进程退出，新进程查询为 running，随后 succeeded/0，副作用一次；长任务取消为 cancelled/-1 且无残留子进程。预先在 `%TEMP%` 下创建的状态目录继承了一条授予 AppContainer 能力 SID（S-1-15-3-…）的 ACE，按私有性规则被拒绝；由 `gam` 自己创建的状态目录可用。经 Docker Desktop（desktop-linux，Engine 29.9.2）以 `scripts/build-guest.sh` 构建的 Guest 镜像（基础镜像 node:24-bookworm-slim）运行 `go test ./machine -run Docker`（设置 `GAM_DOCKER_GUEST_IMAGE`/`GAM_DOCKER_IMAGE`）通过，`TestDockerDesktopFixture` 与 `TestDockerPolicyRejectImageVolumes` 因未设置对应环境变量跳过；CLI `container op-submit/op-query/op-output/op-cancel` 实际验证 failed/3、双流偏移、冲突拒绝及取消 cancelled/-1/killed。测试创建的容器、卷与镜像已清理。

2026-12-01（GAM-17 评审修正）：`Submit` 在 Windows 上取得字节 0 后同时探测 worker 的字节 1，若操作目录被外部删除而其 worker 仍在运行，则以 `errLockHeld` 拒绝该 ID 且不发布，不再与旧 worker 共用锁（旧实现下新预留显示为存活、旧 worker 把回执写进新目录、新 worker 拒绝运行）。操作 ID 额外要求 `filepath.IsLocal`：Windows 保留的设备名（NUL、CON、PRN、AUX、COM1～9、LPT1～9，不区分大小写）返回 `ErrInvalidOperationID`，服务映射为 400 `invalid_id`，不再因 `ROOT\NUL` 指向 NUL 设备而报 unknown；Unix 上该检查对所有符合模式的 ID 都成立。Windows 文件名不区分大小写而操作 ID 区分，含大写字母的 ID 存为小写形式加点和大写位置的十六进制掩码（`Job1` 为 `ROOT\job1.1`，锁文件 `ROOT\job1.1.lock`），不含大写字母的 ID 名称不变，仅大小写不同的 ID 不再共用预留、互相去重或误报冲突；此前在 Windows 上以含大写字母的 ID 创建的状态不再可见（GAM-17 尚未发布）。Unix 布局不变；macOS 不区分大小写的 APFS 卷上同样的大小写合并问题早已存在，本轮未改。修正后 Windows 11 amd64 原生 `go build`、`go vet`、`go test ./...` 通过，Operation 相关 Windows 测试 `-race -count=5` 通过；`GOOS=darwin`/`linux`（amd64/arm64）与 windows/arm64 `go vet` 通过；WSL2 Rocky Linux `go vet`、`go test ./...` 及 `GAM_SERVER_BINARY` 真实服务集成测试通过。真实 `gam.exe` CLI 上 `build`/`BUILD` 各自成功并分别去重与冲突，`NUL` 返回 invalid operation ID；`gam serve` 上 `NUL` 返回 400 `invalid_id`，`Job1`/`job1` 各自成功。尚未覆盖：Submit 交接超时（30 秒）后才取得锁的迟到 worker 与随后同 ID 新预留之间的竞态。

2026-12-01（GAM-19 合入 main）：先把 main 合入 `m6/gam-19-serve-docker-browser`（无冲突），再复核未完成的 WIP 提交 7cf4d09。保留：集成测试的 Windows 适配（本机命令改用 `cmd /d /v:on /c`，ConPTY 输出去掉 VT 序列后再比较；Token 放在 `platform.MkdirAllPrivate` 创建的目录下；服务以 `CREATE_NEW_PROCESS_GROUP` 启动，用 `CTRL_BREAK_EVENT` 优雅停止；远端节点凭据改为 `docker cp` 后 `chmod -R go-rwx`，不再绑定挂载；Desktop 测试增加 type/key；新增 `TestServeConsoleClose`），以及 PowerShell 构建脚本。删除：GAM-17 合入前遗留的"本机持久 Operation 不支持即跳过"逻辑，`TestServerProcess` 恢复原有流程，在 Windows 上实际运行本机 Operation。`TestRemoteAcceptanceFixture` 在 Windows 上仍跳过（该 harness 在本机 Machine 上执行 POSIX shell，Windows 作为被测 Server 属于 GAM-20）。修复 GAM-17 测试 `TestWindowsInheritedWorkerLock`：它用两个 `*os.File` 包装同一句柄，终结器会再关闭一次，可能关掉后续测试复用的句柄；整包运行时 `TestWindowsReceiptReplaceWhileRead` 曾因此偶发 "The handle is invalid"（来自 `syncDir` 的 `CloseHandle`）。新增文件：`scripts/build-guest.ps1` 与 `build-desktop.ps1` 共用 `scripts/guest-image.ps1`，按 `docker version` 报告的服务端架构交叉编译静态 Linux `gam`，构建上下文只含该二进制；Windows PowerShell 5.1 下 docker 写到 stderr 的进度不再被 `Stop` 当成错误，只看退出码。`.gitattributes` 规定 `Dockerfile*` 为 LF；镜像构建不复制仓库中的其他文件。`deploy/install-gam-task.ps1` 为当前用户注册登录时触发的计划任务：Interactive、非提权主体，无执行时限，失败后重启 3 次，参数按 CommandLineToArgvW 规则加引号；`-WhatIf` 只显示命令、不注册，`-Unregister` 删除任务。README 增加 PowerShell 快速入门。`gam serve` 产品代码没有改动：Token ACL 校验、loopback 监听、mTLS、私有状态目录，以及 Go 把 `CTRL_CLOSE_EVENT` 映射为 `SIGTERM` 的关闭路径在 Windows 上已经可用。

验证（合并后的 main）：Windows 11 amd64 原生 `go build`、`go vet`、`go test ./...` 通过。设置 `GAM_SERVER_BINARY`、`GAM_DOCKER_IMAGE=node:24-bookworm-slim`、`GAM_DOCKER_GUEST_IMAGE`/`GAM_DOCKER_DESKTOP_IMAGE`（由上述 `.ps1` 构建，基础镜像 node:24-bookworm-slim）、`GAM_DOCKER_VOLUME_IMAGE=postgres:16-alpine`、`GAM_BROWSER_EXECUTABLE`（Edge）、`GAM_REMOTE_DOCKER_IMAGE`/`GAM_REMOTE_LINUX_BINARY` 后，`CGO_ENABLED=1`（llvm-mingw）`go test -race ./...` 全部通过，仅 `TestRemoteAcceptance`、`TestRemoteAcceptanceFixture` 和两个 helper 跳过。覆盖范围：`TestServerProcess`（本机文件、ConPTY、持久 Operation 在服务重启后的 SSE 续接、去重、冲突与取消；容器 Machine 生命周期、工作区卷、guest 文件 API、容器 Operation、Guest PTY 及服务重启后恢复）、`TestRemoteService`（mTLS）、`TestBrowserService`、`TestDesktopService`（PNG、click/type/key、控制权转移、旧令牌拒绝、关闭、停止/重启）、`TestServeConsoleClose`（关闭控制台窗口后服务在 90ms 内以 0 退出，浏览器 profile 已回收）、`TestRemoteDockerNode`，以及 machine 包的 Docker/Desktop/Browser 测试（Docker Desktop desktop-linux，Engine 29.9.2）。用户级安装的 Chrome 跑 `TestBrowserService`、`TestServeConsoleClose`、`TestBrowserAcceptance` 通过。在分支上（产品代码与合并后相同），`TestServerProcess` 在不设 Docker 端点（SDK 默认 `npipe:////./pipe/docker_engine`）和设 `GAM_DOCKER_HOST=npipe:////./pipe/dockerDesktopLinuxEngine` 两种情况下都通过。`.ps1` 构建脚本在 PowerShell 5.1 与 7 下运行通过（含 PowerShell 内重定向 stderr 的情况）；构建失败时抛出带退出码的错误，并清理临时目录。计划任务没有在本机注册：`-WhatIf` 在 5.1/7 下输出的命令行引号正确；以非提权用户通过 Task Scheduler COM 的 `TASK_VALIDATE_ONLY` 校验了等价定义（登录触发、Interactive），校验通过且没有留下任务。README 中创建 Token 与运行 `gam serve` 的步骤在临时目录中用 PowerShell 5.1 实际执行通过（`/v1/machines` 返回 local）。`GOOS=darwin`/`linux`（amd64/arm64）与 windows/arm64 `go vet` 通过。WSL2 Rocky Linux `go vet` 与 `go test -race ./...`（gcc 11.5）通过；设置 `GAM_SERVER_BINARY` 与 google-chrome 后 integration `-race` 通过（Desktop 与 RemoteDockerNode 未设镜像，跳过）。尚未验证：计划任务实际注册、登录后启动，`Stop-ScheduledTask` 能否优雅关闭、是否会结束脱离的 Operation worker；真实控制台中的交互式 Ctrl+C（测试使用 `CTRL_BREAK_EVENT` 和关闭窗口）；Windows 作为被测 Server 的远端验收（GAM-20）；windows/arm64 实际运行；macOS 原生复测。本轮创建的容器、卷和镜像（gam-w19r:*）已清理；此前留下的 gam-w19:guest/desktop 镜像，以及 `%TEMP%` 下一个 19:22 创建的 `gam-browser-profile-*` 目录，均非本轮创建，未删除。

2026-12-02（GAM-20 单机原生验收收口）：按用户确认的可用单机范围完成 Windows 11 amd64 v0.1～v0.3 PowerShell 等价验收，`verify-v03.ps1` 包含 v0.2 与 Docker 私有节点验收。配置原生稳定 Server、从本轮源码构建的 Guest/Desktop 镜像和 Edge 后，全包 `-race` 通过；本机 mTLS A～F（含真实 Windows 命令、SSE 双流偏移、取消及 PTY 进程 PID 回收、服务重启恢复）通过。当前用户计划任务实际注册、手动启动、`Stop-ScheduledTask`、原 worker 存活、同任务重启后查询/去重/偏移续读/副作用一次，以及取消整棵进程树，共 25 项检查通过；未注销再登录，只核对登录触发器定义。WSL2 Rocky Linux 的 vet、全包 race 与实际 Linux 服务/mTLS/A～F 通过；darwin/linux amd64/arm64、windows/arm64 的 vet、服务构建和全包测试编译链接通过，交叉产物未执行。修正浏览器强杀后的短暂 Access Denied 清理竞争、含空格 profile 路径的测试回收，以及 PowerShell 验收的原始字节输入、失败传播和环境还原。Windows 作为 Server 的真实双设备 A～F 因没有第二台设备，依本轮范围调整为后续补充，不阻塞本项完成。详见 [Windows 验收记录](archive/WINDOWS_ACCEPTANCE_RECORD.md)。

2026-12-02（M6 收口与 v0.4.0 本地发布准备）：TLS 服务端与 Client 在解析私钥前使用共享平台私有文件校验（Unix mode、Windows owner/DACL），并有正反测试；Windows 真实跨进程 mTLS 正例和私钥负例通过。Operation 每次预留增加随机 worker token；Windows 30 秒 handoff 超时通过内部时长参数测试，真实迟到子 worker 在同 ID 新 reservation 持有锁时不能执行旧/新请求或改写新 receipt，新 worker 成功且副作用一次。token 去重与无 token 历史记录兼容测试通过。Job 边界实测：普通非 breakaway Job 与 outer 禁止/inner 允许的 nested Job 均可先返回 accepted；关闭 Job 后查询为 unknown，重复提交不重放；不是预先认定的启动缺陷。Windows 11 amd64 `go test ./...`、`go vet ./...`、`CGO_ENABLED=1 go test -race ./...` 通过；Rocky Linux/WSL 的全包 race 与 vet 通过。六个 Darwin/Linux/Windows amd64/arm64 目标均成功构建，Windows 原生版本输出为 0.4.0，SHA256SUMS 已逐项复算。GAM-21 的 Sandbox 新 CLI、Hyper-V 与 UIA 结论见[评估文档](archive/WINDOWS_DESKTOP_EVALUATION.md)。Windows 10、Windows/arm64 实机、macOS 原生、真实登录触发和双设备验证仍为后续补测，不属于本次 GAM-20 阻塞项。发布收口改动按 TLS、Operation、文档和 v0.4 准备分段提交并推送至 `main`；该分支推送包含本地发布准备时已有的 42 个领先提交（统计包括 merge/history，不代表独立功能数）。不创建 `v0.4.0` tag 或正式 Release。制品位于被忽略的 `dist/v0.4.0/`，重现及发布检查见[发布说明](releases/v0.4.0.md)。

## 9. M6 Windows 原生支持（v0.4 已收口范围）

规划日期：2026-11-30。背景：M0～M4 在 macOS 上开发，Windows 起初只作为 WSL2 内的 Linux Client 参与验收（见验收记录），没有原生 Backend。规划时的基线中，`go build ./...` 在 windows/amd64 上失败，Process、PTY、Operation、Desktop 和 CLI 终端带 `darwin || linux` 构建约束，依赖进程组信号、`flock`、`Setsid`、Unix 权限位和 `creack/pty`；这些构建限制已由 GAM-14～19 的实现补齐，当前进度见第 8 节。本里程碑把 Windows 10/11（amd64，arm64 尽力）列为与 macOS/Linux 同级的宿主平台，使用真实 Windows 11 环境开发与验收。

### 9.1 范围

- Windows 宿主上原生运行 `gam` CLI 与 Machine Server，Client 不变，v1 协议不变。
- Local Machine：受信任原生执行，语义与 macOS/Linux 一致（工作区约束文件 API，不约束任意进程）。
- Container Machine：经 Docker Desktop（Linux 引擎，`npipe` 端点）运行现有 Linux Guest 与 Desktop Guest。
- Browser：本机 Chrome 或 Edge（Chromium）可执行文件，独立临时 profile。
- M6 当时不包括 Windows 容器和操作 Windows 应用的桌面能力（UIA）。GAM-21 已完成 Windows Sandbox / Hyper-V VM 与 UIA 可行性及成本评估，结论见[评估文档](archive/WINDOWS_DESKTOP_EVALUATION.md)。后续宿主 UIA 已接入，Windows Guest 隔离仍未交付。

### 9.2 平台映射

| 现有 Unix 机制 | Windows 实现 |
|---|---|
| 进程组 `Setpgid` + `kill(-pgid, SIGKILL)` | Job Object（`KILL_ON_JOB_CLOSE`），取消用 `TerminateJobObject` 终止整棵进程树 |
| `Setsid` 脱离的 Operation worker | `DETACHED_PROCESS` + `CREATE_NEW_PROCESS_GROUP`，worker 自建 Job，不继承调用方控制台 |
| `flock` 文件锁 | `LockFileEx` / `UnlockFileEx` |
| `Stat_t` 文件身份 | 卷序列号 + File ID（`GetFileInformationByHandle`） |
| 0700/0600 私有目录与文件 | 校验 owner 为当前用户且 DACL 不授予其他主体（SYSTEM/Administrators 除外）；创建时写入受保护 DACL |
| `creack/pty` | ConPTY（`CreatePseudoConsole`），resize 与关闭回收 |
| `SIGWINCH`、`unix.Poll` 的 CLI 终端 | 控制台模式 + 轮询窗口尺寸；`SIGTERM` 改用 `os.Interrupt` 与控制台关闭事件 |
| 可执行位检查 | 存在、普通文件且扩展名为 `.exe` |
| systemd 用户单元 | 当前用户的计划任务示例（登录时启动），不安装 Windows 服务 |
| `scripts/*.sh` | 等价的 PowerShell 验收入口（`scripts/*.ps1`），sh 版保留 |

退出码沿用 Windows 原始值；被 Job 终止的进程以取消请求是否已送达判定 `Cancelled`，与 Unix 的 SIGKILL 判定对应。不承诺 Unix 信号语义。

### 9.3 工作项

| ID | 工作项与交付 | 完成条件 | 依赖 |
|---|---|---|---|
| GAM-14 | Windows 构建基线 | 平台相关代码拆为 `_unix.go` / `_windows.go`；windows/amd64 与 arm64 全包编译、vet、单元测试通过；制品增加 Windows | 无 |
| GAM-15 | 私有文件与锁 | 状态目录、Token、TLS 私钥的私有性用 ACL 校验并有正反测试；`LockFileEx`；文件身份 | 14 |
| GAM-16 | Process 与取消 | Job Object 进程树终止；stdout/stderr、退出码、超时、取消语义与 Unix 测试一致 | 14 |
| GAM-17 | Durable Operation | 脱离的 worker、去重、查询、取消、输出续接；服务重启后恢复，结果不明时为 unknown | 15,16 |
| GAM-18 | PTY | ConPTY 本机终端（输入、输出、resize、退出、关闭回收）；`gam tty` 在 Windows 控制台可用 | 14 |
| GAM-19 | Server、Docker 与 Computer | Windows 上 `gam serve`；Docker Desktop 容器 Machine、Guest PTY、Desktop Guest；Chrome/Edge Browser；计划任务部署示例 | 15～18 |
| GAM-20 | v0.4 验收（已完成本轮范围） | Windows 11 原生运行 v0.1～v0.3 等价验收（PowerShell 入口），本机 mTLS A～F 与计划任务启停恢复；依 2026-12-02 本轮范围调整，双设备 A～F 留作后续补充，不作为收口前置；见 [记录](archive/WINDOWS_ACCEPTANCE_RECORD.md) | 14～19 |
| GAM-21 | Windows 应用桌面（已评估） | 评估 Windows Sandbox / Hyper-V VM 作为隔离 Windows Guest 及 UIA 语义层的可行性和成本；只出结论，不实现；见[评估文档](archive/WINDOWS_DESKTOP_EVALUATION.md) | 20 |

GAM-16 与 GAM-18 可并行。Windows 原生测试必须在 Windows 上实际运行，WSL2 不能代替原生 Windows 验收；同理 Docker Desktop 的 Linux VM 不能代替原生 Linux 验收。

## 10. M7 语义计算能力（v0.5 规划）

2026-11-30 的规划源于对 [narmi924/slipwing](https://github.com/narmi924/slipwing) 的调研（Apache-2.0，基于 vercel-labs/agent-desktop 与 agent-browser 的 Windows 宿主工具）。原目标是在 GAM 现有隔离环境内（独立 Chromium profile 与 Linux 桌面 Guest）获得与其同等的语义操作能力，macOS、Linux、Windows 宿主均可用（依赖 M6）。原计划底层全部用 Go 实现，不引入其 Rust/Node 代码。

下表记录 M7 最初的取舍。`a60289a` 已支持按需启用的 [Windows 和 macOS 宿主桌面控制](COMPUTER.md#windows-and-macos-host-desktop)。[虚拟屏、输入隔离与统一会话接口调研](DESKTOP_ISOLATION.md)建议先用现有 Linux 桌面 Guest 验证与宿主并行输入，三端共用一套能力协商、接管和验收规则。实际 Worker、接管和隔离边界见[第 13 节](#13-统一桌面会话与隔离)。

### 10.1 取舍

| Slipwing 能力 | GAM 决策 |
|---|---|
| 浏览器可访问性快照、ref、按名字/role/邻近文字/序号定位，iframe 与 shadow DOM | 纳入（GAM-22） |
| select/check/press，动作效果报告（导航、新标签页、对话框），waitText/waitFor/waitIdle | 纳入（GAM-23） |
| 动作送达回执 verified/unverified/not_delivered 与可否重试 | 纳入（GAM-24），与 Operation unknown 语义一致，不自动重放 |
| 桌面控件树读取、按名字设值/点击、控件变化 diff（Windows UIA） | 纳入（GAM-25），Linux Guest 用 AT-SPI 实现；Windows 应用见 GAM-21 评估 |
| 自绘窗口截图 OCR、按画面文字点击、坐标过期检测 | 纳入（GAM-26） |
| 窗口列表、按名字启动应用、文件拖放进应用 | 纳入（GAM-27），应用限镜像声明的白名单 |
| 等待窗口/文字/文件出现（watch） | 纳入（GAM-28），会话内有界等待，不触发后续动作 |
| run 脚本、routines、最终步骤（发送/付款/删除）守卫、模式与偏好、job 原地修复与审批、MCP、skill | 不纳入，属于 GAS/GAR 编排层（第 1 节边界） |
| 连接用户日常 Chrome/profile、宿主用户桌面、Windows 前台保护、输入法、拟人轨迹、琥珀光标 | 原规划只操作自有隔离资源。后续宿主桌面改为显式启用。独立显示还需验证输入域、焦点和共享通道 |

仍不暴露任意 CDP、页面 JavaScript 执行或调试端点；GAM 内部使用 CDP 实现语义操作。语义 API 是物理能力，不是 Agent Tool Schema。

### 10.2 工作项

下表保留原验收目标。当前浏览器已具备快照、引用及部分表单操作。GAM-24 的送达分类已用于协商桌面，GAM-27 的应用白名单已用于私有编辑器。两项的其他目标和 GAM-25 所设想的纯 Go Guest、AT-SPI 树、控件差异仍需单独交付。

| ID | 工作项与交付 | 完成条件 | 依赖 |
|---|---|---|---|
| GAM-22 | Browser 语义快照与定位 | 可访问性快照（role/name/value/状态/ref，含同进程 iframe 与 shadow DOM）；目标按 ref 或 role+name+near+nth 解析；歧义、未找到、过期 ref 有稳定错误码；click/fill 支持语义目标；被部分遮挡的目标点可见部分；真实本地网页验收 | 10 |
| GAM-23 | Browser 动作与等待 | select/check/uncheck/press；每个动作返回效果（URL 变化、新标签页、对话框）；标签页列表与切换；对话框显式接受/拒绝；waitText/waitFor/waitIdle 有界等待 | 22 |
| GAM-24 | 动作送达回执 | Browser/Desktop 动作统一返回 delivery 与 retry；超时或断开的动作不报 not_delivered；客户端可据此决定是否重试 | 22 |
| GAM-25 | Desktop 语义层 | Guest worker 改为 Go 实现（`gam` guest 子命令）；AT-SPI 控件树、按名字设值/点击/勾选、动作前后控件 diff；GTK 夹具应用验收 | 11 |
| GAM-26 | 自绘窗口 OCR | Guest 内 OCR 读取窗口文字与坐标；按文字点击并以画面变化确认；窗口尺寸/内容变化使坐标失效 | 25 |
| GAM-27 | 窗口与应用 | 窗口列表与单窗口截图；按镜像白名单启动应用；文件从 Workspace 拖放进应用 | 25 |
| GAM-28 | 有界等待 | 会话内等待窗口出现/关闭、文字出现/消失、Workspace 文件稳定；可取消，超时返回已观察事实 | 23,25 |
| GAM-29 | v0.5 验收 | scripts/verify-v05 真实浏览器与 Desktop Guest 端到端，macOS、Linux、Windows 宿主各跑一次；API/COMPUTER 文档 | 20,22～28 |

原计划 GAM-22～24 与 GAM-25～27 两条线可并行，也可与 M6 并行开发，GAM-29 需要 M6 完成。跨源 iframe（独立渲染进程）在 GAM-22 中明确不支持，按实际需要再评估。

## 11. Browser Machine（已于 2026-12-06 永久退役）

根据 Gaoge ADR-0129（2026-12-06），产品方向统一为 **Web（含 PWA / WeChat iLink）+ GAS + GAM（服务端 / 宿主 / 容器）**。原 `web/` 独立 TypeScript 浏览器 WASM 包没有产品消费者，已永久退役并移除其源码、测试、npm 配置和专用评估文档；原浏览器矩阵、Linux VM 压测及商业运行时接入均不再作为后续工作。

Go GAM 引擎继续维护：`api/v1` 纯标准库协议包、[`api/v1/schema.json`](../api/v1/schema.json)、`v1.SchemaJSON()` 及 Go Schema 防漂移测试保留；`machine/` 类型别名、`local` / `docker` / `wslc` 后端，以及默认 256 MiB、可配置至 512 MiB 的文件流式传输能力不变。

## 12. Windows WSLC 容器后端（2026-12-03 基线）

评估依据与本机探针实测见 [docs/archive/WSL_WSLC_EVALUATION.md](archive/WSL_WSLC_EVALUATION.md)。定位为 Windows 11 上**零 Docker Desktop 依赖、零 CGO、零新增第三方库**的一等 Linux OCI 容器后端（`backend = "wslc"`）；WSL（`wsl.exe` 发行版）维持既有的“WSL2 内原生运行 Linux 版 `gam` / `gam serve`”方案，不新增跨 OS 发行版驱动后端。

### 12.1 三阶段交付与验收结果

| 阶段 | 交付内容 | 验证结果（2026-12-03） |
|---|---|---|
| 阶段 1：策略与 Guest 传输解耦 | 抽象 `machine.ContainerBackend`、共享 Guest 文件/Operation 助手与 `containerTerminalTransport`；在 Linux Guest Worker（`RunGuestTerminal`、`runOperationWorker`）补齐 `GAM_GUEST_NO_NEW_PRIVS=1` -> `prctl(PR_SET_NO_NEW_PRIVS)` | 全包 `go test ./...`、6 平台 `go vet`、`quality lint` 0 issues、`quality dup` 0 生产克隆 |
| 阶段 2：WSLC 控制面与 Workspace | `machine/wslc.go` / `wslc_windows.go` / `wslc_other.go`：版本门禁（`>= 2.9.3`）、`guest` 与硬磁盘配额 `vhd`（`-o SizeBytes=...`）Workspace 卷、镜像 `Volumes` 拦截与内容 ID 锁定、`--network none`/`--cap-drop ALL`/`--ulimit nproc`、`stdout/stderr` 严格分离与本地化错误映射 | 完整 Mock CLI 单测全绿，非 Windows 返回 `ErrUnsupportedPlatform` |
| 阶段 3：CLI/Server 接线与真机验收 | `cmd/gam` 新增 `container --runtime wslc` 与 `serve --container-runtime wslc` / `--wslc-session` / `--wslc-workspace-vhd-bytes`；`internal/server` 切换消费 `machine.ContainerBackend`；新增 Windows opt-in 集成测试 `machine/wslc_integration_test.go` 与 `integration/wslc_server_test.go` | 本机 Windows 11 + `wslc 3.0.5.0`（零 Docker Desktop）实测 `wslc build` 构建 `gam-guest` 镜像，通过 64 MiB VHD Workspace、8-bit 二进制文件 API、`NoNewPrivs=1` / `CapEff=0` / `Seccomp=2` / `ulimit=128` / `ROUTES=0`、持久 Operation 去重/冲突/进程树取消、交互式 PTY（`31 91`）、`gam serve` 服务重启恢复及 `gam.exe container --runtime wslc` 全套验收，清理零残留 |

### 12.2 诚实标注的内核与能力边界

- WSL2 内核（实测 `6.18.58.1-1`）下容器内 `memory.swap.max=max`，不强制限制 swap；
- 2026-12-04 更正：WSLC CLI 无 `--pids-limit`，且 UID 0 绕过 `RLIMIT_NPROC`；原 `ulimit=128` 观测不构成实际 PID 保护。默认拒绝创建、启动和执行；仅显式接受 `--wslc-allow-unbounded-pids` / `WSLCOptions.AllowUnboundedPids` 后启用无 PID 上限的兼容模式，始终拒绝显式 `PidsLimit` 请求；
- WSLC 无 `--security-opt no-new-privileges` 与 `--init`，由 `GAM_GUEST_NO_NEW_PRIVS=1` 在 Guest Worker 进程级施加 `PR_SET_NO_NEW_PRIVS`（覆盖持久 Operation、交互式 PTY、Desktop 及全部 `gam serve` 接口；直连 `WSLC.Run` 不经由 `gam-guest`，`NoNewPrivs=0`）。
- 独立复核后已修复真实 `wslc 3.0.5` `list --format json` NDJSON 字符串 `Labels` 反序列化缺陷、`wslcProcessTransport` 并发管道关闭竞态、前导 `-` 参数注入校验与非 scoped 卷归属复检，并补齐真机 `ListMachines` / `ListWorkspaces` / WebSocket PTY 与 `-race` 回归验证。
- 上述记录覆盖 WSLC 容器后端。旧桌面复用 `StartDesktop` 传输，专用镜像仍待验收。严格桌面缺少设备和重定向证据，WSLC 不发布隔离候选。

## 13. 统一桌面会话与隔离

2026-12-15 的源码进度以 `a60289a` 为调研基线。该版本已有 Browser 和 Host 公共控制租约、原生宿主交互和旧 Linux Tk 桌面。新增协议仍位于 `/v1`，调用方按选定 Machine 的实时发现结果决定是否创建。旧版本号、旧验收和 `Machine.desktop` 都不能证明可满足隔离要求。

| 阶段 | 已实现 | 验证范围和后续条件 |
|---|---|---|
| P0 统一协议与控制 | [发现、要求和绑定](API.md#negotiated-desktops)共用 `DesktopProfile`。单一候选精确匹配。可写协商会话使用代次、一次性观察、签名接管与交还。旧来宾共用租约和停写确认，保留原有换权和动作回执。HTTP 直连和隧道共用准入与回收 | 新旧会话互拒对方的动作与换权格式。协商会话在 WebSocket 升级前拒绝直播。手动请求在途中断后需显式重领。结果未知不重放 |
| P1 私有图形应用 | Docker Linux 每会话独占 Xvfb。Go 适配器复用受管 PTY，内嵌 Node 启动器和 Python 显示管理、Tk 或受限 IDLE 编辑器。支持整帧 PNG、左击、文本、单键、草稿保存和受控弹窗 | macOS arm64 服务与 Linux arm64 来宾已有真实联调。[双 X11 与拼音输入法](DESKTOP_PARALLEL_ACCEPTANCE.md)使用专用虚拟席位。三端物理宿主、WSLC、通知和音频转发仍需单独实测 |
| P2 原生与远程 | Windows UIA 和 macOS AX 接入 `read_only`、`targeted`、`shared`，按权限和证据发布。Linux `local` 无宿主桌面。[工作台](../workbench/README.md#桌面会话)支持按需查询、单帧与受限连续预览、自建私有应用的签名手动操作及回收 | 原生适配器有离线替身和交叉编译，尚无三端物理席位并行保证。[远程节点](DESKTOP_REMOTE.md)按目标机授权。Windows 和 macOS 原生独立交互、专用 VM 和排他登录需运行时证明及实机验收 |

后续驱动遵循[公共接口和契约测试](DESKTOP_ISOLATION.md#三端共同执行的规则)，同时验证目标收到一次输入及宿主未受干扰。独立协议模块与专用桌面实测入口见[质量指南](QUALITY.md)，各项结果见[验收总表](DESKTOP_ACCEPTANCE.md)。
