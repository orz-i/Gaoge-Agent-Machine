# 浏览器宿主 WASM Machine 评估

**评估日期：** 2026-12-02
**状态：** 评估完成，且阶段 0～3 单浏览器基线与 Go `api/v1` 纯协议解耦/JSON Schema 导出已落地（详见 [docs/PLAN.md](PLAN.md#11-browser-machinein-browser-local-wasm2026-12-02-基线)）；Firefox/Safari 跨浏览器实测与完整 Linux 内核镜像压测留作后续补验。
**目标范围：** 仅 **In-Browser Local Machine**（浏览器页面内直连消费，不引入远端反向隧道或端口监听），覆盖三层级浏览器内计算负载（Tier 1 轻 WASI/脚本、Tier 2 轻 POSIX/Node、Tier 3 完整 Linux VM）。
**核对方式：** 基于当前仓库源码与本机 Go 1.27.4 工具链执行只读交叉编译探针和标准库源码核查，并结合评估当日（2026-12-02）对 Web 标准（OPFS、Web Locks、COOP/COEP、SharedWorker）及主流浏览器 WASM 沙箱运行时公开文档的实时核对。

## 1. 核心结论

1. **浏览器作为宿主运行 GAM Machine 在技术上可行，且与 GAM 领域模型高度契合。** 现代浏览器原语（OPFS + Dedicated Web Worker + Web Locks API + 原生 JIT WebAssembly）能够自然承载 GAM 的 Workspace、文件边界、硬取消（`worker.terminate()`）以及 Durable Operation 存活探测与 `unknown` 不重放语义。
2. **不应将现有 Go `machine/` 编译为 `GOOS=js GOARCH=wasm` 作为浏览器宿主后端，也不应引入 WASM-in-WASM。** 实测 Go 1.27.4 的 `js/wasm` 文件系统原语强依赖 Node.js `globalThis.fs`，在浏览器中不可用；且浏览器本身即原生 JIT WebAssembly 运行时。Browser Machine 应作为**独立的浏览器原生实现（TypeScript/JS 宿主管控层 + 浏览器原生 `WebAssembly` 执行负载）**，对齐 GAM v1 领域契约，而非 Go 仓库六平台构建矩阵的附带目标。
3. **三层级计算负载应采用“统一浏览器底座 + 可插拔执行后端”架构，不强迫各层声明相同能力。** 三层共享 OPFS Workspace（带跨层排他写锁）、OPFS Operation Store 与 Web Locks 存活模型；但在 `terminal`、COOP/COEP 跨源隔离要求、内存预算与商业许可边界上按真实能力分别声明。
4. **Tier 2（Node/轻 POSIX）与 Tier 3（完整 Linux VM）存在明确的“纯开源可控 vs 商业授权体验”分叉，必须在立项前拍板。** Tier 1（WASI P1 + Pyodide / QuickJS）已具备成熟纯开源方案；Tier 2 的 WebContainers / BrowserPod 与 Tier 3 的 CheerpX 在生产商用及自托管场景下均受商业许可约束；纯开源路线可由 Wasmer JS（WASIX）+ `v86` / `container2wasm` 承接，但需实测性能、包体与内存上限。
5. **维持 GAM 的诚实生命周期与 `unknown` 原则。** 浏览器不允许关闭所有同源标签页后继续在后台运行长计算任务（Service Worker 会被系统随时挂起/回收）。首期应明确按单 Tab 生命周期契约设计：Tab 刷新或关闭会终止运行中的 Worker，再次查询时因锁已释放且无终态回执而严格报告 `unknown`，绝不自动重放。

## 2. 评估范围与路线澄清

仓库当前已收口 macOS / Linux / Windows 六个 `CGO_ENABLED=0` 原生构建目标（`tools/quality/build.go`），支持 Local 受信任原生后端、Docker Linux 容器后端、Browser（独立 Chromium profile）、Desktop（Linux Xvfb Guest）与 mTLS 远程节点（`docs/PLAN.md`、`docs/API.md`、`docs/COMPUTER.md`）。

在 GAM 语境下，“WASM 支持”原本对应三条不同路线：

| 路线 | 含义 | 本轮定位 |
|---|---|---|
| 路线 A：宿主嵌入 WASI 后端 | 在 macOS/Linux/Windows 宿主内通过 `wazero` 等运行时提供无 Docker 轻量沙箱 | 仅作背景对照；不属于本轮选定目标 |
| 路线 B：Go 代码交叉编译到 `wasip1/wasm` 或 `js/wasm` | 将 `cmd/gam`、`internal/server`、`machine`、`client` 编为 `.wasm` 产物 | **明确不纳入主发布矩阵**；仅保留 `api/v1` 纯协议类型解耦作为可选前置卫生改造 |
| **路线 C：浏览器作为宿主（Browser Machine）** | 浏览器本身作为算力宿主，供同浏览器内前端 Agent 直接消费（In-Browser Local Machine） | **本评估核心目标**，覆盖 Tier 1 / Tier 2 / Tier 3 三层级负载 |

本评估明确**不包括**：
- 将 `wasm` 加入 `cmd/gam` 的 6 平台发布目标，或试图在浏览器内运行 `gam serve` 端口监听；
- 浏览器到远端/本机后端的反向 WebSocket/WebTransport 控制隧道与自动注册（维持 `docs/COMPUTER.md` 既有边界）；
- 为了浏览器直连本机 `gam serve` 而开放 CORS 或弱化 Bearer Token / mTLS 安全校验；
- 浏览器内自动化跨源第三方网页（受同源策略约束，不等同于桌面无头 Chromium CDP 能力）。

## 3. 现有 Go 代码库的 WASM 只读探针与标准库核查

2026-12-02 在干净工作树上，使用仓库固定工具链 `go1.27.4`（`CGO_ENABLED=0`）对 `GOOS=wasip1 GOARCH=wasm` 与 `GOOS=js GOARCH=wasm` 执行了只读编译探测，并核对了标准库源码：

### 3.1 包级交叉编译探针结果

六个目标包（`./api/v1`、`./client`、`./internal/platform`、`./machine`、`./internal/server`、`./cmd/gam`）在 `wasip1/wasm` 与 `js/wasm` 下均以退出码 `1` 失败，直接阻塞点集中于两处：

1. `internal/platform/private_file.go` 调用的 `CheckPrivateFile` 仅定义了 `darwin || linux` 与 `windows` 实现，WASM 目标下未定义；
2. `api/v1/types.go` 直接导入整个 `machine` 包，导致即便仅编译协议定义或 `client`，也会传递拉入 `github.com/moby/moby/client`（经 `github.com/docker/go-connections/sockets` 引用未定义的 `syscall.RawSockaddrUnix`）与 `chromedp`。

### 3.2 Go 1.27.4 标准库与 Client 协议限制核查

| 检查项 | 源码/协议事实 | 对浏览器宿主/客户端的影响 |
|---|---|---|
| `src/syscall/fs_js.go` | `js/wasm` 文件系统直接绑定 Node.js 的 `globalThis.fs`、`process`、`path` | 浏览器环境无 Node `fs`，Go `os` 文件读写与目录操作在浏览器内不可用 |
| `src/os/root_noopenat.go`、`root_js.go` | `wasip1` 走 `root_openat.go`；`js/wasm` 无 `openat`，回退到路径检查且存在符号链接 TOCTOU 竞态 | 即使外部垫片模拟 `fs`，也不具备原生 `os.Root` 原子目录句柄隔离语义 |
| `src/net/http/transport_default_wasm.go` | `(js && wasm) || wasip1` 下 `defaultTransportDialContext` 返回 `nil` | 标准 Go `wasip1` 不支持出站 TCP；`js/wasm` 仅通过 `roundtrip_js.go` 走浏览器 `fetch()` |
| `client/client.go` 与 `internal/server/server.go` | 服务端显式声明无浏览器 Origin 支持（`docs/API.md`），校验 Bearer 先于路由且无 CORS 头；`Download` 依赖 HTTP Trailer `Gam-Error` | 浏览器 Fetch 跨域预检被拒，且 Fetch API 不暴露 HTTP Trailer |
| `client/remote.go` 与 `client/terminal.go` | `NewRemote` 依赖本地私钥与自定义 `tls.Config`；`OpenTerminal` 使用 `gorilla/websocket` 底层 TCP Dialer | 浏览器不支持脚本配置 mTLS；原生 `window.WebSocket` 也不允许在握手阶段附加 `Authorization: Bearer` 请求头 |

**结论与可选收益：** 不应把 Go `machine/` 或 `client/` 强行移植到浏览器；但可将 `api/v1` 使用的纯值类型（`State`、`Command`、`Entry`、`OperationRequest`、`OperationReceipt`、`OutputChunk`、`ProcessResult` 等）从 `machine` 宿主依赖中解耦（约 1–2 人日），以便导出语言无关的 JSON Schema 与 Browser Machine TypeScript SDK 保持契约同步，同时减薄 Go 上层调用方（GAS/GAR）的传递依赖。

## 4. Browser Machine 总体架构与原语映射

### 4.1 逻辑分层

```text
+-------------------------------------------------------------------+
|  前端调用方（Web 版 GAS / GAR / 应用页面）                           |
|  消费统一的 TypeScript GAM SDK（对齐 GAM v1 领域语义与错误码）        |
+---------------------------------+---------------------------------+
                                  |
+---------------------------------v---------------------------------+
|  Browser Machine Core（统一控制面与共享底座）                        |
|  - Capability Probe：只读探测 COI / SAB / OPFS / WebLocks / 内存    |
|  - Workspace Manager：OPFS 路径沙箱、跨层排他写锁、导入导出           |
|  - Operation Store：OPFS 预落盘 request/receipt/output + WebLocks  |
|  - Bundle Cache：WASM/镜像 SHA-256 校验与 OPFS/CacheStorage 缓存    |
+-----------+---------------------+----------------------+----------+
            |                     |                      |
   +--------v--------+   +--------v---------+   +--------v---------+
   | Tier 1 Backend  |   | Tier 2 Backend   |   | Tier 3 Backend   |
   | browser-wasi    |   | browser-posix    |   | browser-linux    |
   | WASI P1 +       |   | Node/npm 或      |   | 完整 Linux VM    |
   | Pyodide/QuickJS |   | WASIX 轻 POSIX   |   | v86 / c2w /      |
   | (Dedicated      |   | (Worker + SAB +  |   | CheerpX(可选商用) |
   |  Worker)        |   |  VFS同步 + PTY)  |   | (9pfs/块设备+PTY) |
   +-----------------+   +------------------+   +------------------+
```

### 4.2 GAM 领域模型到浏览器原语的映射

| GAM 领域原语 | 现有 Unix / Windows 实现 | Browser Machine 对应原语 | 能力与契约边界 |
|---|---|---|---|
| Machine 生命周期 | 逻辑绑定（Local）或 Docker 容器生命周期 | 内存控制器 + OPFS 元数据，显式区分 `creating/running/stopped/deleting/deleted/error` | `generation` 绑定当前实例/页面会话；页面重载后不伪装旧运行态仍存活 |
| Workspace | `os.Root` 宿主目录 / Docker 命名卷 | **OPFS**（`/gam-workspaces/<id>`）；可选 Chromium `showDirectoryPicker` 导入导出 | 全主流桌面/移动浏览器支持 OPFS；销毁 Machine 不删除 Workspace；无硬磁盘配额，需调用 `navigator.storage.persist()` 降低驱逐风险 |
| 文件边界与限制 | 相对路径校验、256 MiB 上传上限（`machine/file.go`） | 纯相对路径规范化、拒绝 `..` 与非法名、256 MiB 单次上传上限 | OPFS 同步高速句柄 `FileSystemSyncAccessHandle` 仅限 Dedicated Worker 且同文件排他打开，需经统一 Storage Coordinator 调度避免 `NoModificationAllowedError` |
| 进程隔离与取消 | 进程组 `SIGKILL` / Job Object `TerminateJobObject` | 独占 **Dedicated Web Worker** + **`worker.terminate()`** | 浏览器内核级硬终止，可立即打断 WASM/JS 死循环并回收线性内存 |
| Operation 存活锁 | `flock` / `LockFileEx` | **Web Locks API（`navigator.locks`）** | 全浏览器 Baseline 支持；Worker 崩溃、被终止或页面关闭时浏览器自动释放锁，`Query` 以 `ifAvailable: true` 无阻塞探锁 |
| Operation 持久化与恢复 | 私有状态目录（Workspace 之外）+ `worker_token` | OPFS `/gam-state/operations/<id>`（Workspace 之外）+ `worker_token` + 8 MiB/stream 输出截断 | 无终态回执且锁空闲 ⇒ 严格报 `unknown`，绝不自动重放；关闭全部同源页面后进行中的任务必然进入 `unknown` |
| 交互式 PTY | `creack/pty` / ConPTY | `xterm.js` + `SharedArrayBuffer` / `Atomics.wait` 行规程仿真 | 强依赖 COOP/COEP；仅 Tier 2/3 声明 `terminal: true`，Tier 1 如实声明 `terminal: false` |
| 网络策略 | 默认 `none`，可选 `bridge` | 默认完全离线（`none`）；受控外联仅限 `fetch()` | 浏览器无法建立原始 TCP/UDP 套接字，`fetch()` 受目标站点 CORS 约束 |
| Browser / Desktop | 独立 Chromium profile / Linux Xvfb Guest | 不提供（`browser: false`、`desktop: false`） | 浏览器 Tab 受同源策略约束，不越权充当宿主浏览器自动化后端 |

### 4.3 跨层共享 Workspace 的一致性规则

- Tier 1 可在 Dedicated Worker 中**直接读写 OPFS**；Tier 2（内存 VFS）与 Tier 3（9pfs / 虚拟块设备）往往持有引擎内部文件系统缓存。
- 底座必须通过 `navigator.locks` 对 `gam-ws-<id>` 施加**跨层排他写锁**：同一 Workspace 同一时刻只能由一个处于运行态的可写 Machine 挂载。
- 在不同层级间切换操作同一 Workspace（例如先由 Tier 3 编译产物，再交由 Tier 1 Python 分析）时，前序 Machine 必须显式执行 `flush/sync` 落盘 OPFS 并释放写锁，后序 Machine 方可挂载。

### 4.4 单 Tab 生命周期 vs `SharedWorker` 的权衡

- **首期推荐单 Tab 生命周期**：结构清晰，Chrome/Edge/Firefox/Safari 行为完全一致；明确声明刷新或关闭当前 Tab 将中断运行中的任务并在重进后报告 `unknown`。
- **不采用 Service Worker 运行计算任务**：规范与各浏览器均允许在空闲或超时（数十秒至数分钟）后强制终止 Service Worker，违背长耗时计算前提。
- **`SharedWorker` 留作后续可选增强**：虽可在存在其他同源 Tab 时维持控制面存活，但规范明确禁止在 `SharedWorker` 内直接调用 OPFS `createSyncAccessHandle()`，且 Android Chrome 历史兼容性存在差异；只有在验证明确需要“单页刷新不中断”时再评估以 `SharedWorker` 作为协调层并代理 Dedicated Worker 的复杂度。

## 5. 三层级执行后端选型与许可边界

| 维度 | Tier 1：`browser-wasi`（轻 WASI / 脚本） | Tier 2：`browser-posix`（Node / 轻 POSIX） | Tier 3：`browser-linux`（完整 Linux VM） |
|---|---|---|---|
| 目标负载 | Python（含科学计算栈）、JS/TS、SQLite、编译为 WASI 的数据处理/CLI 工具 | Node.js / npm 前端构建，或需要 `fork`/`exec` 的轻量 POSIX Shell | 完整 Alpine/Debian Linux、真实 Bash、未修改的 Linux 二进制与编译链 |
| 开源可控路线 | 薄层自研 TS WASI P1 宿主（或 MIT `browser_wasi_shim`）+ **Pyodide / CPython-WASI** + **QuickJS-WASI** + WASI coreutils/jq/sqlite | **Wasmer JS（WASIX）**（MIT/Apache）；若纯开源路线需运行 Node.js，建议**复用 Tier 3 轻量 Alpine+Node 镜像**而非自造 Node 垫片 | **`v86`**（BSD-2，x86 VM + 9pfs 挂载）或 **`container2wasm`**（Apache-2.0，可直接将 OCI 镜像转为 Wasm） |
| 商业闭源路线（备选） | 无需商业方案 | **StackBlitz WebContainers** / **BrowserPod**（前端构建体验最佳，但生产商用与自托管需商业授权） | **CheerpX / WebVM**（两级 x86→Wasm JIT 性能显著优于 v86/c2w，但 Community 版禁止商用、自托管与再分发，团队/商用需购买商业许可） |
| Workspace 挂载 | Dedicated Worker 直连 OPFS（零同步拷贝） | 内存 VFS ↔ OPFS 显式同步桥（启动载入，写后/结束回写） | 9pfs（v86）或虚拟 ext2/块设备映射 OPFS，需显式 flush |
| COOP / COEP 依赖 | **可选**（单线程异步模式无需 COI，部署兼容性最好） | **强依赖**（需要 `SharedArrayBuffer` 与多线程/同步 IPC） | **强依赖**（需要 `SharedArrayBuffer`、同步串口与线程） |
| `Machine.Terminal` | `false` | `true`（`xterm.js` + SAB 行规程） | `true`（虚拟串口 → `xterm.js`） |
| 启动延迟与内存参考 | 约 10ms–1.5s / 20–150 MB | 约 0.5–3s / 256 MB–1 GB | 约 2–10s / 512 MB–2 GB（需 OPFS 缓存镜像） |
| 移动端浏览器适用性 | 较好 | 受内存与 COI 限制，一般不推荐 | 不建议移动端运行（高 OOM 风险） |

**许可与路线决策建议：**
- **纯开源、零厂商锁定路线**：Tier 1（WASI + Pyodide/QuickJS）承担高频轻任务；Tier 2 用 Wasmer JS（WASIX）承接轻 POSIX；Tier 3 用 `v86` / `container2wasm` 承接完整 Linux 与开源 Node 镜像。
- **性能/前端构建优先且接受商业预算路线**：仍由同一套 Browser Machine 底座统一抽象，在 Tier 2 / Tier 3 以独立适配器接入 WebContainers / CheerpX 商业授权版，避免底座与特定商业 SDK 耦合。

## 6. 关键技术与部署约束

1. **COOP / COEP 跨源隔离的顶级页面约束：** 按 HTML 规范，`window.crossOriginIsolated` 要求**顶级文档本身**下发 `Cross-Origin-Opener-Policy: same-origin` 与 `Cross-Origin-Embedder-Policy: require-corp`（或 `credentialless`），不能仅靠嵌套子 iframe 单独开启 `SharedArrayBuffer`。若宿主站点因第三方资源兼容原因暂未开启跨源隔离，Capability Probe 必须如实禁用 Tier 2/3 并返回明确错误码，同时保证 Tier 1 单线程模式可用。Chromium/Firefox 场景可优先评估 `COEP: credentialless` 降低第三方无 CORP 静态资源的改造成本，但需按目标浏览器矩阵单独核对 Safari 行为。
2. **只读能力探测清单：** 启动前只读检测并记录：`crossOriginIsolated`、`typeof SharedArrayBuffer`、`navigator.storage?.getDirectory`、Dedicated Worker 内 `createSyncAccessHandle` 可用性、`navigator.locks`、`SharedWorker`、WebAssembly Shared Memory/SIMD/Exception Handling 及 `navigator.deviceMemory`。不得在缺少能力时静默降级或伪造成功。
3. **大制品分发与完整性校验：** Pyodide（~15–30 MB）、WASI 工具包（~5–20 MB）及 Linux 镜像（~30–150 MB）需按显式白名单清单配置，下载时执行 **SHA-256 完整性校验**（对齐 GAM 镜像 content ID 固定策略），并缓存于 OPFS / Cache Storage，带版本号失效清理，避免每次刷新重复拉取。
4. **后台节流、内存回收与清缓存风险：** 长时间置于后台的浏览器标签页会被系统节流定时器甚至丢弃渲染进程内存，必须将此类中断视为不可控崩溃并走 `unknown` 恢复路径；用户清理浏览器站点数据会删除 OPFS，产品层面需提供显式 Workspace 导出/备份入口。

## 7. 工程分期与工作量预算（规划估算，非实测/报价）

以 1 名熟悉 TypeScript、WebAssembly、Web Worker 与浏览器存储的工程师为单位，**1 人周 = 5 工程日**。建议放在独立前端工作区或独立包（如 `web/` 或 `@gaoge/agent-machine-browser`），不污染 Go 的 `go.mod` 与 6 平台构建。

| 阶段 | 工作范围 | 工程估算 | 说明 |
|---|---|---:|---|
| 阶段 0：共享底座与契约基线 | Capability Probe、OPFS Workspace（路径安全/排他锁/256 MiB 限制/导入导出）、Operation Store（Web Locks/8 MiB 截断/offset 流/`unknown` 恢复）、Bundle SHA-256 缓存、Playwright 浏览器测试框架 | **2–3 人周** | 建立三层共用的 GAM 契约测试基线 |
| 阶段 1：Tier 1（`browser-wasi`） | Dedicated Worker 执行器与 `worker.terminate()` 硬取消、WASI P1 ↔ OPFS 同步桥接、集成 QuickJS-WASI + Pyodide + 核心 WASI CLI 工具 | **2–3 人周** | 无 COI 环境可用，优先验证高频轻沙箱价值 |
| 阶段 2：Tier 3（`browser-linux` 开源基准） | 接入 `v86`（Alpine + 9pfs）或 `container2wasm`、OPFS 镜像缓存、Workspace 挂载与显式 flush、`xterm.js` 串口 PTY、性能/内存基准测试 | **3–5 人周** | 产出开源 Linux VM 的真实耗时与 OOM 数据，作为是否采购 CheerpX 的量化依据 |
| 阶段 3：Tier 2（`browser-posix`） | 按许可决策接入 Wasmer JS（WASIX）或商业适配器（WebContainers/BrowserPod）、OPFS ↔ 内存 VFS 同步桥、PTY 对齐 | **2–4 人周** | 若纯开源且由 Tier 3 承接 Node，可压缩范围 |
| 可选配套：Go `api/v1` 解耦 | 将纯协议数据结构从 `machine` 宿主依赖拆出并导出 JSON Schema | **1–2 人日** | 保障 Go 端与浏览器 TS 端契约零漂移 |

**浏览器资源规划起点（非实测保证，需按实际负载测量）：**
- **Tier 1（桌面/移动）：** 预留 64–256 MB 内存预算、50–200 MB OPFS 缓存；
- **Tier 2 / Tier 3（桌面浏览器为主）：** 建议宿主设备至少 8–16 GB RAM，单浏览器标签页按 512 MB–2 GB 工作集与 200 MB–1 GB OPFS 镜像/工作区缓存规划，并限制同页同时只运行 1 个重型 Tier 2/3 实例。

## 8. 建议原型验收门槛

进入全面产品化前，建议至少用真实浏览器（Playwright 驱动 Chromium、Firefox、Safari，不用 Node.js 替代）完成以下 6 项硬门槛验收：

1. **能力探测与降级：** 在开启与未开启 COOP/COEP 两种 HTTP 响应头下，验证探测结果准确；无 COI 时 Tier 2/3 返回结构化不支持错误，Tier 1 仍可正常创建与执行。
2. **Workspace 边界与跨层锁：** 验证相对路径穿越（`..`、绝对路径、非法字符）与超 256 MiB 上传被拒；验证同一 Workspace 被一个可写 Machine 持有时，第二个 Machine 挂载被排他锁拒绝；释放后不同层级可接力读写同一产物文件。
3. **硬取消与 Operation 语义：** 在 Tier 1 中注入 WASM 死循环并通过 `Cancel` 验证 `worker.terminate()` 在可控延迟内终止并记录 `cancelled`；验证相同 ID 相同请求去重、不同请求返回冲突、双流超过 8 MiB 截断与 offset 分片续读。
4. **异常中断与 `unknown` 不重放：** 在任务执行中途分别强制杀死 Worker 与刷新页面，验证 Web Lock 自动释放、再次 `Query` 返回 `unknown`、且不会自动重放产生二次副作用。
5. **Tier 2/3 真实负载与性能基线：** 实测真实 Linux Shell / Node 构建或脚本负载的首次冷启动（含下载校验）、二次缓存启动、CPU 执行倍率、峰值内存与 OPFS 回写耗时，确认是否满足目标交互体验。
6. **商业许可与部署合规核对：** 在引入 WebContainers、BrowserPod 或 CheerpX 之前，完成授权条款、自托管要求及 CDN/离线分发约束的正式确认。

## 9. 参考资料（评估日实时核对：2026-12-02）

1. [MDN: Origin Private File System (OPFS)](https://developer.mozilla.org/en-US/docs/Web/API/File_System_API/Origin_private_file_system) — OPFS 沙箱模型与存储持久化。
2. [MDN: FileSystemSyncAccessHandle](https://developer.mozilla.org/en-US/docs/Web/API/FileSystemSyncAccessHandle) — 同步读写句柄与 Dedicated Web Worker 独占限制。
3. [MDN: Web Locks API](https://developer.mozilla.org/en-US/docs/Web/API/Web_Locks_API) — 跨上下文排他锁、异常终止自动释放与 `ifAvailable` 探测。
4. [MDN: SharedWorker](https://developer.mozilla.org/en-US/docs/Web/API/SharedWorker) — 同源多 Tab 共享 Worker 边界与浏览器支持状态。
5. [MDN: Cross-Origin-Opener-Policy](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Cross-Origin-Opener-Policy) 与 [Cross-Origin-Embedder-Policy](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Cross-Origin-Embedder-Policy) — 跨源隔离与 `SharedArrayBuffer` 启用前提。
6. [WASI Documentation](https://wasi.dev/) 与 [WebAssembly Component Model](https://component-model.bytecodealliance.org/) — WASI 0.1 / 0.2 / 0.3 能力边界与非 POSIX 进程模型。
7. [Go WebAssembly Wiki](https://go.dev/wiki/WebAssembly) — `js/wasm` 与 `wasip1/wasm` 支持边界（另见本机 Go 1.27.4 标准库 `src/syscall/fs_js.go`、`src/os/root_noopenat.go`、`src/net/http/transport_default_wasm.go`）。
8. [Pyodide Documentation](https://pyodide.org/en/stable/) — 浏览器内 CPython WebAssembly 运行时与 OPFS 集成。
9. [Wasmer JS SDK & WASIX](https://wasix.org/) — 浏览器内 WASIX 轻 POSIX 运行时参考。
10. [StackBlitz WebContainers](https://webcontainers.io/) — 浏览器内 Node.js 运行时、跨源隔离前提与商业授权入口。
11. [Leaning Technologies CheerpX & WebVM](https://cheerpx.io/) — 浏览器内 x86→Wasm 虚拟化引擎与 Community/Commercial 许可区分。
12. [copy/v86](https://github.com/copy/v86) 与 [ktock/container2wasm](https://github.com/ktock/container2wasm) — 开源浏览器 x86 虚拟机与 OCI 容器转 Wasm 工具链。
