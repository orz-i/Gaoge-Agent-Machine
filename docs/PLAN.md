# Gaoge Agent Machine (GAM) 建设规划

状态：M0～M4 已在既定能力范围内收口；GAM-12 已完成 Windows / WSL2 → macOS 真实双物理设备 A～F 验收，含专用服务重启后的 Operation 恢复。已验收服务端版本为 v0.3.0-rc.2，下一候选源码基线为 v0.3.0-rc.3。M5 GAS / GAR 集成尚未实施，不属于本轮范围。
规划起始：2026-11-29。
目标：独立交付可编程计算环境，不依赖 Gaoge、GAS、GAR 的版本、服务或数据库。

## 1. 目标与边界

GAM 是计算环境基础设施，而非 Agent 执行框架。对外提供 Machine 生命周期、Workspace、文件、进程、终端及后续浏览器/桌面能力。GAS 负责选择 Machine、业务授权和 Agent Tool 接线；GAR 负责推理、Agent 执行与恢复。GAM 负责物理操作的实际结果、资源隔离、取消和查询，不能凭上层请求断开推断操作已取消，也不自行重放结果不明的操作。

首期部署：单机个人/自托管服务。Linux 容器为默认隔离环境，macOS/Linux 原生执行为显式信任模式。暂不承诺公共多租户、Windows、微虚拟机、分布式调度或透明迁移。不同部署形式消费同一 Core，不增加 Agent Loop、Tool Schema、模型路由、业务记忆、审批工作流或 Agent Session。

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

GAM-03/04 与 05 在最小类型冻结后可并行；06 与 07 可并行；10/11/12 各自可独立推进。M1/M2 先后只为压低公共接口猜测成本，不要求一次完成所有平台。

## 6. 版本出口

v0.1（M1+M2）：在真实本机和容器环境中独立执行、持久化工作区、查询/取消物理操作。默认不暴露远程命令接口。
v0.2（M3）：单机长期运行的 Machine Server，SDK/CLI/HTTP 同契约，带可验证的授权及重连。
v0.3（M4）：浏览器、桌面、远程 Machine。
M5：仅负责集成验收，不作为 v0.1–v0.3 的交付前置。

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

2026-11-29（双设备验收准备）：Windows / WSL2 Linux 环境已核对，增加可指定外部节点的三阶段 opt-in 验收入口，入口本机回归及 Linux 测试通过，修复 Windows 检出 shell 脚本为 CRLF 的问题。准备时尚缺 macOS 节点配置，真实双设备 A～F 未执行。见[操作手册](REMOTE_ACCEPTANCE.md)及[验收记录](REMOTE_ACCEPTANCE_RECORD.md)。

2026-11-29（真实双设备核心验收）：WSL2 Linux/amd64 Client 通过已授权私有网络连接独立 macOS/arm64 GAM Server，A～E 已实际通过，包括 TLS 1.3/mTLS/Token 正反鉴权、文件、真实执行回执、去重与冲突、取消、双流 SSE 续接及 WebSocket PTY 回收。F 阶段待独立后台 Operation 和操作者重启专用服务；GAM-12 / M4 仍待 F 通过后收口。

2026-11-29（M4 收口）：F 独立 Operation 实际运行后，macOS 操作者执行并确认专用服务重启；原 ID 查询保持 running，AcceptedAt / Generation 一致，重复提交去重、双流 SSE 偏移续接、failed/7 原始回执和副作用一次均通过。A～F 全部完成，GAM-12 及 M4 在原初始能力范围内收口。本轮没有发现新的产品执行缺陷，未扩展协议、Backend 或 M5；可选反向拓扑未执行。详见[验收记录](REMOTE_ACCEPTANCE_RECORD.md)。

v0.3.0-rc.3：准备 M4 收口后的候选源码基线；保留现有 Core、Server 和 Client 契约，包含外部双设备验收入口及脱敏完成记录。WSL2 下版本输出、全包测试（含真实本机服务与重启 fixture）、go vet 及 shell 语法检查通过。真实跨设备被测 Server 仍为 v0.3.0-rc.2；未将新版本交叉构建计为 macOS 原生复测。候选分支不等于合并 main、版本标签或正式 Release。
