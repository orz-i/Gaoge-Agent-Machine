# 桌面会话验收记录

**2026-12-15，`quality capabilities` 全量复验通过，98/98 条必过路径各通过一次。** SDK 通过 macOS arm64 上的真实 GAM 服务，在 Docker Linux arm64 来宾中操作受管 Tk 和受限 IDLE，三种传输的 6 份草稿均逐字节回读一致。两个专用 Xvfb 通过并行输入和拖选试验，真实拼音组词在独立专项中通过。物理宿主无干扰、双设备和生产 Hub 仍[待实测](#仍需外部环境)。

[部署与 Go 示例](COMPUTER.md#run-a-private-desktop) · [协议和回执](API.md#negotiated-desktops) · [平台矩阵](COMPUTER.md#desktop-support-and-evidence) · [双显示与输入法](DESKTOP_PARALLEL_ACCEPTANCE.md) · [远端验收](DESKTOP_REMOTE.md) · [复现命令](#复现与判定)

## 版本与证据范围

本轮能力验收和[质量分项](#质量分项)使用同一份工作树，含基线 [`a60289a`](https://github.com/orz-i/Gaoge-Agent-Machine/commit/a60289ade64b6f088df8bc135f6a11e1f249dfe3) 之后的修改。补记本文前，530 个文件的 `sourceTreeSHA256` 为 `0d6c40cc543ec74c1f1460a5462c630d38b5f42c07d136da24ce1ebd8af7e035`。`gam version` 仍为 `0.4.0`。

| 环境 | 实际使用与可验证范围 |
|---|---|
| 服务与 SDK | macOS 27.2.1 arm64，Go 1.27.4。macOS 测试进程启用 `-race`，脚本用 `go build -trimpath` 重编当前 CLI。回环 HTTP、反向隧道和回环 mTLS 均调用独立进程。隧道使用真实 `gam connect` 与测试 Hub |
| 受管应用 | Docker Engine 29.8.0，Linux `7.0.12-linuxkit`，aarch64。`xvfb-1`，Tk 8.6.13 `gam.fixture.editor` 和 Python 3.11.2 IDLE `EditorWindow` `org.python.idle`。临时容器使用私有工作卷、私有临时目录及 `network=none` |
| 本轮镜像 | 桌面镜像 `sha256:ae8b6815c8740f6bcf6b67ceff47ef71969fe3ee81cf869f121e705725c6d816`，标准来宾 `sha256:562ee350e5110ff75b56fcfcd52ee74b23e490760f45185444aa7f387e17c15f`。两者内置 `gam` 的 SHA-256 均与本轮 Linux arm64 构建产物一致 |
| 并行席位 | 每个子项新建临时 Linux 容器。A 在 `:99` 用 XTEST 驱动真实图形应用，B 在另一 Xvfb `:100` 上由机器层会话控制。A 模拟宿主用户，未连接物理键鼠或宿主显示 |

**部署时须重编服务并重建所用来宾镜像，替换旧实例。** 启动器和显示管理代码嵌在服务里，文件操作回执由镜像内的 CLI 生成。本轮先用[桌面构建脚本](../scripts/build-desktop.sh)构建镜像，再由[验收脚本](../scripts/verify-v02.sh)重编服务和[标准来宾](../scripts/build-guest.sh)。两个临时镜像标签均已移除，按标识核对的 43 个容器和 34 个卷均无残留。

## 全量能力验收

`go run ./tools/quality capabilities` 用时约 425 秒。按[主流程](../tools/quality/capabilities.go)与[专用桌面](../tools/quality/desktop.go)清单逐项核对同一目录的原始事件和汇总，41 个顶层、57 个固定子项均有唯一的运行和通过记录。六份日志共 2,031 个通过事件（594 个顶层、1,437 个子项），零失败。计数按完整包名和测试名，不含包级事件。指纹取原始 JSONL 的 SHA-256 前 12 位。

| 日志与指纹 | 必过路径 | 实测内容 |
|---|---:|---|
| `capabilities-tests.jsonl` `bc3f93a23fa0` | 23/23 | Docker、Chrome for Testing 159、真实服务、旧来宾接管与四种编辑器故障。全包阶段通过 572 个顶层、1,384 个子项 |
| `desktop-machine.jsonl` `c8b3fa1f91ac` | 51/51 | 工作进程、严格驱动、停写、撤权、故障与回收 |
| `desktop-service.jsonl` `4757ab699ecc` | 13/13 | 两款应用各走三种传输。真实 `a60289a` 旧服务在直连、隧道均拒绝协商，零误建 |
| `desktop-remote.jsonl` `d6f5838a39df` | 4/4 | 独立回环 mTLS 服务轮换操作者公钥，旧动作派发前返回 `403`。两款应用各回读 369 字节 |
| `go-test.jsonl` `04c64267145e` | 5/5 | 双 Xvfb 单跑、短暂失焦后恢复、Tk 和 IDLE 并行 |
| `remote-node-tests.jsonl` `3f605cc12055` | 2/2 | Docker bridge 跨网络 mTLS 节点的 `local` 对两种隔离请求均返回 `409`，零会话 |

全包唯一跳过的测试是 `TestDockerDesktopIsolationIME`，需单独启用 `GAM_DESKTOP_IME=1` 和带 GTK、IBus、libpinyin 的镜像。此前[拼音专项](#同机双显示与中文输入法)通过，`ime_verify.py` 离线复核了 427 和 438 行真实组词提交。外部设备用例由脚本排除。

Linux arm64 容器内另跑的 `integration` 通过 6 个顶层、9 个子项。该进程只配置服务二进制，缺少浏览器和桌面镜像配置而跳过 `TestBrowserService`、`TestDesktopService`，两项均在 macOS 全包阶段通过。

上轮全量验收因 [TestDockerGuestFiles](../machine/docker_files_test.go) 失败而中止。主干基线 `a60289a` 也能复现。来宾 CLI 在冲突 JSON 后追加退出诊断，致使客户端无法识别 `ErrConflict`。[修复](../cmd/gam/file_coding.go)后只在清理失败时合并错误。重建来宾后，新旧客户端均通过原测试，本轮全量验收也通过了该项。

### 本轮计时与并行证据

冷启动仅计已运行容器中新建桌面会话至首帧，不含构建、启动服务或容器。下表每款应用、每条路径各测一次。前三行从 SDK 发现到校验完 800×600 PNG。双显示从机器层 `StartStrictGuestDesktop` 到收到 640×480 PNG，发现和随后像素检查不计时。

| 路径 | Tk 首帧 | IDLE 首帧 | 每款应用的回读 |
|---|---:|---:|---|
| 直连 | 1,836.36 ms | 1,886.54 ms | 188 字节 |
| 反向隧道 | 1,844.03 ms | 1,875.13 ms | 217 字节，丢回包的额外一行仅写入一次 |
| 回环 mTLS | 1,878.01 ms | 1,919.15 ms | 188 字节 |
| 双显示并行 | 1,044.21 ms | 1,078.06 ms | 各保存 8 次，最终各 104 字节 |

- **SDK 输入延迟**合并三种传输的 40 次已验证 `type`，含长输入中断后的 4 次标记输入。从动作调用到下一张已校验且字节变化的 PNG，按最近秩取第 38 个，p95 为 1,235.75 ms。服务试验共用一个容器，重启前 cgroup 内存峰值为 118,370,304 字节，含检查进程。
- **双显示并行**的两组试验中，B 依次运行 Tk、IDLE，A 分别完成 1,064、1,074 轮输入和拖选。B 各取 8 次输入、8 次弹出和 8 次关闭弹窗，从机器层动作调用到收到变化帧，p95 取各 24 次中的第 23 个，分别为 929.22、1,074.15 ms。每组独用一个容器，内存峰值分别为 143,523,840、151,293,952 字节，含两套显示、应用和记录器。
- **离线复核**确认清单中 151 个文件的 SHA-256 全部吻合。[verify.py](../machine/testdata/desktop_isolation/verify.py) 在同一 `capabilities-*` 目录复核了双显示事件、时间线、逐次保存和每款应用的 34 帧。两组并行均未检出 A 受干扰，负对照虽恢复原状，仍检出 3.240 ms 的失焦和遮挡。
- **IDLE 接管**在直连、隧道各测一次。从签名完成后调用 `Control` 到收到新令牌分别为 173.61、171.28 ms，4,096 字节仅落盘前 1,024、1,280 字节。另各取消一次在途手动请求，到 `Refresh` 观察到换代分别为 196.47、198.03 ms，含查询，两次均只留下 1,280 字节。
- **机器层接管**在首批写入 PTY 后触发，每个场景一次。协商 IDLE 从 `Control` 到确认停写和释放为 12.21 ms，到新令牌为 178.96 ms。旧 Tk 从 `Transfer` 到新令牌为 258.15 ms，另一次取消手动请求后等到动作结束且令牌撤销为 262.36 ms。三次均只保存原输入的首批 256/4,096 字节和一次后缀。

## 质量分项

以下为本轮 Go 1.27.4 的[分项检查](QUALITY.md#本地入口)。**未运行漏洞扫描，也未运行包含它的 `quality security` 和 `quality check`，组合检查没有通过结论。**

| 分项 | 结果 |
|---|---|
| `lint`、`test` | 根模块和独立 `api` lint 各零问题。API race 通过 26 个顶层、35 个子项，无跳过。根模块 race 通过 554 个顶层、1,378 个子项。快速测试关闭外部开关，因服务、浏览器、镜像、远端设备和桌面专项条件跳过 47 项（43 个顶层、4 个子项） |
| [产品语句覆盖率](QUALITY.md#测试和覆盖率口径) | 根模块 10,786/13,739（78.5064%），同轮 `a60289a` 基准 7,603/10,225（74.3570%），提升 4.1495 个百分点。基准有 18 项条件跳过。API、服务和工作台的独立结果不并入 |
| `acceptance` | 重新构建带覆盖插桩的 CLI，`TestServerProcess`、`TestRemoteService`、`TestRemoteAcceptanceFixture` 各通过一次。服务未链接 `./client/...`，SDK 在根模块 race 另有 39 个顶层、152 个子项通过 |
| `build`、`dup` | Linux、Darwin、Windows 各 amd64 和 arm64 共 6 个 `CGO_ENABLED=0` CLI 制品，目标、编译器和 SHA-256 均核实。生产 Go 代码 223 个文件、42,492 行，零克隆。测试 198 个文件有 7 处共 123 行重复（0.2585%） |

首次 `test` 仅基准的 `TestOperationCommandResultOutputBounds/over_limit` 失败。Go 覆盖率元数据重命名失败的诊断进入子进程 stderr，导致精确比对失败。源码、参数和门槛不变，完整重跑 `QUALITY_BASE_REF=a60289a go run ./tools/quality test` 通过。上表采用重跑结果，候选树两轮均通过，覆盖计数一致。

Go 1.26.11 在本轮只编译根模块测试，14 个包成功，另 3 个包无测试文件。来宾回执修复前已通过 `versions`、`scripts`（9 个 Shell、14 个 PowerShell 文件）、根模块和 API 的 `go mod verify` 与 `go mod tidy -diff`，以及 Go 1.26.11 独立 API 的 61 个通过事件。其后脚本、模块清单与 API 源码均未变化。[工作台](#远端与工作台)和[两轮故障复验](#离线故障复验)另计。

## 历次专项记录

以下各轮使用不同时间的工作树，首次服务联调早于显示回收、旧来宾断线和 SDK 映射修复。早期桌面镜像为 `sha256:04ae3717a5273187ccff0544b4f09b16172d68731e01a0c24d7750e5b9a44fca`，拼音另建[带 GTK 和 IBus 的镜像](DESKTOP_PARALLEL_ACCEPTANCE.md#ime-实测记录)。历史数字不并入本轮。原始试验目录和临时 Go `-overlay` 用例未随源码分发，复现入口指向仓库保留的回归测试。

### 协议与旧端互拒

| 核对方法 | 观察到的结果 |
|---|---|
| [独立协议模块](../api/v1/desktop_schema_test.go)与[摘要向量](../api/v1/desktop_json_test.go) | Go 1.26.11 和 1.27.4 各通过 26 个顶层、35 个子项。四种策略共用 `DesktopProfile`，单一候选覆盖全部要求，`bound` 与 `require` 等价。拒绝缺参、混合策略、歧义 JSON 和错误摘要。重新提取文档的 3 组报文，逐字节复算摘要一致。[Go 示例](COMPUTER.md#go-operator-example)可在 `CGO_ENABLED=0` 下编译 |
| [真实旧服务](../integration/desktop_legacy_test.go)的直连与隧道 | 新 SDK 发现零候选，停止创建。即使绕开发现提交带正确摘要的 `POST /strict`，旧服务也返回 `405`。列表为空，来宾无桌面残留。显式调用旧入口可开关 Tk，SDK 扩展发现清空旧令牌 |
| 当前 SDK 的旧方法和原生 HTTP 调用[新服务](../integration/desktop_strict_test.go)，直连与隧道 | 临时授权新旧两种入口。原生 HTTP 验证旧创建拒绝协商正文，协商创建拒绝缺失或错误摘要，旧会话拒绝协商动作和换权。当前 SDK 用旧方法向协商会话发送动作和换权请求，均被拒绝。在旧会话上保存的全文为 `legacy`。协商会话拒绝直播，直连在升级前返回 `409`，隧道在 `ws_ready` 前返回 `ws_close` |
| [真实隧道与无候选服务](../internal/tunnel/desktop_transport_test.go) | SDK 只发一次发现，零创建。直接发送有效正文得到 `409`。空正文、缺 `require`、缺摘要、重复摘要、删除动作或追加 LF 但保留原摘要共六种情况均为 `400` |
| [传输故障替身](../internal/tunnel/desktop_fault_test.go)与[服务准入替身](../internal/server/desktop_admission_test.go) | 发现后切旧端、重定向、跨候选拼接、缺 `bound` 或丢回包均不改投旧创建。未授权或要求不匹配时用计数器检查零启动。已绑定实例被替换后零派发并关闭一次 |
| [只读和定向替身](../internal/server/desktop_http_test.go) | `read_only` 没有写租约、监听或热键，拒绝输入、换权和升级。`targeted` 先列窗再用 `windowId` 读树，凭新 `ref` 派发一次辅助功能动作，旧引用被拒。树读取失败时截图次数为零。以上均为合成窗口 |

**历史 SDK 调用新服务的单独补验通过，不计入 98 条必过路径。** 用 `git archive a60289a` 中的 `client` 和 `api/v1` 独立编译调用程序。`TestHistoricalCaller` 日志指纹为 `4be122063ae1`。回环 HTTP 直连和经测试 Hub 的 `gam connect` 反向隧道各有 28 次旧 SDK 请求，隧道逐阶段核对了对应的 28 条流。两组均使用上文的早期桌面镜像 `04ae3717a527`，只测同机 Docker 内的 Tk。文件均经直连管理接口独立回读。此次未测发布包、mTLS 或生产 Hub。

- **旧会话在显式授权后创建成功。** 仅授权协商应用时，旧 SDK 创建返回 `403`，列表为空。将目标加入 `legacyMachines` 后创建返回 `201`，截图、点击、输入 ASCII 和回车、手动接管和交还均成功。每次换权后，用上一枚令牌输入均返回 `403`。直连和隧道分别逐字节回读 33 和 34 字节。另用原生 HTTP 发送协商动作和换权请求，均返回 `400`，旧 SDK 再次保存后全文不变。
- **协商会话由当前 SDK 创建。** 旧 SDK 尝试写入两次，一次带有效协商令牌，一次不带令牌，另用 `mode` 和 `owner` 各请求一次换权。每条路径的四次调用均得到 `400 invalid_request`。原始 HTTP 响应另含 `delivery=not_delivered` 和 `retry=false`，旧 SDK 的错误类型没有这两个字段。列表未泄露协商令牌，控制者和代次不变。当前 SDK 沿用原观察号和令牌续写中文成功，两份草稿仅含预期前后缀，分别为 27 和 28 字节。派发判断依据为响应、状态和回读，未对服务内部插桩。

**读回执要先确认创建入口。** 旧来宾换权返回 `200` 和 `mode`、`token`，动作成功返回空 `204`。旧宿主动作返回 `200` 和派发状态。协商动作要求完整的 `200` 回执，只有效果回读成功才是 `verified`。仅派发为 `unverified`，已确认未派发为 `not_delivered`。协商动作遇到旧 `204`、丢响应、矛盾回执或已派发后中断时按 `outcome_unknown` 处理，禁止自动重放。两种桌面的成功关闭均为 `204`。

### 真实服务与私有应用

首次联调的 race 报告 `83789fea58d8` 含 `TestDesktopService`、`TestStrictDesktopLegacyServer` 和 `TestStrictDesktopService`，3 个顶层、11 个子项通过，包耗时 144.875 秒。以下每格对应一款应用的一次常规编辑流程。首帧从 SDK 开始发现至收到并校验整帧 PNG。最后由同一 Machine 上的[独立只读命令](../integration/desktop_guest_test.go)读取唯一 `note.txt`，与带序号的全部 UTF-8 字节比较。

| 路径 | Tk 首帧 | IDLE 首帧 | 每款应用实际保存的内容 |
|---|---:|---:|---|
| 直连 | 1,787.00 ms | 1,809.76 ms | 188 字节，6 个编号各一次 |
| [反向隧道](../integration/desktop_tunnel_test.go) | 1,806.10 ms | 1,843.24 ms | 217 字节，增加一条故意丢失回包的输入，7 个编号各一次 |
| 回环 mTLS | 1,837.48 ms | 1,869.44 ms | 188 字节，6 个编号各一次 |

- 每组包括编辑区左击、编号中英文输入、打开 About、拒绝向弹窗后方输入或保存、Escape 关闭、签名接管、手动输入和单键、签名交还与保存。两种列表均无协商令牌。直连与隧道还核对了旧令牌、旧签名、已消费观察号和换权后未观察的拒绝。Hub 在真实应用收到第七行后丢弃响应，SDK 报结果未知，动作请求只增加一次。
- 服务试验共 40 个 `type` 成功样本，包含长输入试验中另行提交的标记。从动作调用到下一张已校验且 PNG 字节变化的帧，合并三条路径按最近秩取第 38 个，p95 为 984.30 ms，最大 1,122.67 ms。容器重启前的 cgroup 内存峰值为 114,040,832 字节，含检查命令。带 race、采集和回读开销的单次试验不能用于承诺响应时间。
- 直连和隧道各做两次独立的 IDLE 长输入，分别在途中接管和取消手动 HTTP 请求。两条路径从发起签名换权调用到收到新令牌分别为 180.58、185.69 ms。从取消手动请求到 `Refresh` 看到代次增加分别为 209.01、214.63 ms，含状态查询。四次 4,096 字节输入均只留下前 1,280 字节。重领、交还及再次保存后，前缀未增长，后缀各一次。这里没有单独测量工作进程停写时刻。
- 撤销空闲会话策略后 317.19 ms 观察到来宾清理，旧动作返回 `404`。停止仍持有会话的 `connect` 后用回环 mTLS `serve` 接入同一容器，旧会话不可用。再停止并重启容器，重新创建的会话 ID、令牌和观察号都已变化。服务试验允许在来宾内等待最多 7 秒确认进程与路径消失。
- 另一次 `CGO_ENABLED=0` 服务运行通过协商主流程，1 个顶层、9 个子项。最终的直播握手拒绝断言在上述 race 服务中核对。

### 停写、断线与回收

#### 协商来宾

[机器层和工作进程](../machine/desktop_guest_docker_test.go)报告 `bb38608ba581` 含 18 个 Docker 顶层和 34 个子项，另有 18 个离线顶层和 81 个子项。两款编辑器均逐字节保存了跨批 CRLF、组合字符和补充平面汉字。实测首批写入 PTY 后取消或断开传输，均只派发一批，旧帧失效，动作结果未知，关闭保留异常。另测[焦点移走后恢复、外来连接、按键未释放、按钮映射改变、保存失败及工作进程异常](../machine/desktop_guest_worker_test.go)。

| 场景 | 实际证据 |
|---|---|
| 长输入在首批派发后接管 | 在首批写入真实 PTY 后暂停调用方，从机器层 `Control` 调用计时。两轮的停写及释放确认分别为 12.16、13.25 ms，返回新令牌分别为 179.10、176.94 ms。每轮只保存旧输入前 256 字节及一个手动后缀。第二轮报告 `6d0611b15530` |
| `TestDockerDesktopStrictCloseFence` | 修复前 `Close` 已返回，仍能看到存活的 Xvfb、锁及套接字。引入[显示管理进程](../machine/desktop_guest_worker_display.py)后，关闭前固定编辑器、Node、显示管理进程和 Xvfb 的 `pidfd`，返回后用零超时检查四进程均已退出，临时 HOME、授权目录、锁和套接字均消失。两轮 `Close` 分别为 26.61、27.70 ms |
| `TestDockerDesktopStrictCloseFaults` | 替换目录或锁均报错。挂起 Xvfb、显示管理进程或 Node 分别在 3.51、2.83、4.01 秒后报错。成功条件包括匹配的 `stopped`、`released`、`reclaimed`，随后输出 EOF 和正常 PTY 退出。这些是内部回执，HTTP 调用方只收到关闭结果 |

#### 旧来宾

[旧 Tk 机器层](../machine/desktop_legacy_docker_test.go)首轮接管用时 261.70 ms。修复断线和慢速 Machine 检查后，报告 `98dc7463f75b` 的 4 个顶层和 4 个子项通过，含原 Tk 用例、长输入接管、手动断线及编辑器退出、挂起、Node 中断、按键未释放。另用新编译的 race 服务通过 [TestDesktopService](../integration/computer_test.go)，核对 PNG、换权、旧令牌拒绝、左击、文本、单键、关闭和停止重启。

- 首批写入真实 PTY 后接管，307.04 ms 返回新令牌。另一次在首批后取消手动请求上下文，取消后等待 261.43 ms 确认动作结束且令牌已撤销。两次均只保存 4,096 字节中的首批 256 字节和一次新令牌写入的后缀。断线在机器层注入，HTTP 排队和回包故障由[服务替身](../internal/server/desktop_legacy_guest_test.go)覆盖。
- 服务按本地索引校验目标和许可，换权先撤销旧令牌和排队资格，再等停写和释放，最后核实 Machine。停止和检查共用 5 秒期限。超时、身份不符或无法确认释放时不发令牌，冻结并回收会话。旧版关闭只接受匹配请求的成功回执和正常退出。混入错误字段时，即使退出码为零，重复调用机器层 `Close` 也保留首次错误。

#### 现场遇到断线或清理错误时

1. 先核对最后一次可确认的应用效果。正常 HTTP 结束或客户端空闲离线不会换权。检测到与当前手动凭据匹配的在途请求断开或回包失败，会撤销同代资格并释放输入。排队动作失去资格，迟到的断线无法撤销新令牌。已派发的内容可能只写入前缀。
2. 确认释放后两种来宾都保持 `manual` 且不发令牌。旧来宾凭旧协议许可显式重领或交还，普通列表仍可能给出有效旧令牌。协商会话换代，用原句柄 `Refresh` 后按当前代次[签名重领](API.md#signed-control-and-recovery)。交还另需签名和当前手动令牌。换权结果未知且代次未推进时保持暂停。协商列表无法恢复令牌。
3. 只关闭有完整创建回执的已核验会话。有效 `DELETE` 在等待其他启动完成之前就撤权，服务按原会话实例销毁一次。启动回滚或关闭失败时保留清理错误，有条件回包时返回 `503 outcome_unknown` 和 `retry:false`。服务检测到协商 `201` 写失败、短写或刷新失败会回收本次会话。成功写出后下游仍可能丢包。此时查列表、工作进程和实际资源，不按列表猜测归属，不重发创建或关闭。桌面关闭保留 Machine 和工作卷，异常临时文件可能留到容器停止。

### 同机双显示与中文输入法

三组试验各有 1 个顶层、4 个子项通过，包含单跑、故意制造干扰的负对照、Tk 和 IDLE。每款 B 应用都完成编辑区左击、8 轮编号输入、8 次独立保存、8 次打开和关闭弹窗。每轮由独立进程用文件事件和完整草稿核对一次写入，最终各 104 字节。每组 34 帧中都未检出 A 的洋红标记。A 从 B 启动前持续操作到关闭后。在 B 输入、保存、打开和关闭弹窗这四类调用中，每类都记录到完整的 A 操作，等待截图不计入重合区间。

| 试验与报告指纹 | B 为 Tk 时的 A 操作 | B 为 IDLE 时的 A 操作 | 负对照与结论 |
|---|---:|---:|---|
| 双 X11 首轮 `da4b0897b606` | 1,098 轮 | 1,107 轮 | A 单跑 48 轮。另一次人为抬窗、失焦和恢复只用 2.641 ms，事件检查仍判为干扰。关闭后另等约 9 ms 才完成退出检查 |
| 显示回收修复后 `9ebc1601cc44` | 1,073 轮 | 1,108 轮 | 识别 2.610 ms 抢焦和遮挡。两款应用并行时，A 的按键、全文、拖选、指针、焦点、窗口栈、剪贴板和 RandR 布局均符合预期 |
| GTK 3、IBus 与 libpinyin `aca27e9904d1` | 427 行 | 438 行 | 实际键入 `zhongwen`，共 865 次中文提交。负对照中途取消组词再重输，最终全文正确，检查仍发现预编辑中断 |

拖选试验用 X11 键码映射输入汉字。拼音试验另测预编辑、候选信号、选词、提交和 GTK 文本回读。两者的 A 都是专用虚拟席位。B 的 `type` 直接写入已确认的编辑控件，不借用 A 的输入法。每款应用的首帧、24 样本 p95 和容器峰值见[双 X11 实测记录](DESKTOP_PARALLEL_ACCEPTANCE.md#双-x11-实测记录)与[拼音实测记录](DESKTOP_PARALLEL_ACCEPTANCE.md#ime-实测记录)。计时从机器层启动或动作调用开始。p95 包含输入和弹窗变化，不含保存。峰值含两套显示、应用和记录器，不能与服务联调的单容器数据直接比较。

### 远端与工作台

| 验收 | 结果和限制 |
|---|---|
| [跨网络 mTLS](DESKTOP_REMOTE.md#本地复现与实测范围) | 在 Docker bridge 内运行独立 Linux arm64 GAM，宿主只发布回环端口。首次搭建测试节点时凭据目录权限设置失败。改由节点内创建私有目录和文件后通过。对远端 `local` 直发两种隔离请求均为 `409 capability_unavailable`、`not_delivered`、`retry:false`，两种列表均零会话 |
| [回环 mTLS 与真实应用](../integration/desktop_remote_test.go) | 保持授权范围不变，替换操作者公钥。旧会话用有效观察提交输入，派发前返回 `403` 并回收。新会话从 Machine 核验到首帧分别为 2.196 和 2.259 秒，Tk 和 IDLE 各精确回读 369 字节。与跨网络节点及两项[离线拒绝回归](../integration/desktop_remote_guard_test.go)合跑，报告 `2393a2e52e5a` 为 4 个顶层、13 个子项通过，包耗时 25.890 秒 |
| [工作台控制器与真实 CLI](../workbench/README.md#私有桌面真实验收) | 普通和 race 各通过 85 个顶层、105 个子项，含桌面 22 个顶层、22 个子项。两轮均在 Docker Tk 核对 46 字节草稿。全模块语句覆盖率 82.1%，两包 `desktop*.go` 生产文件 587 / 642，约 91.4%。已加载校验过的 Ghostty 原生库，终端测试使用内存界面和回环 WebSocket 替身 |
| [工作台临时补测](../workbench/README.md#本次复核记录) | MyGo 内存界面连接真实 CLI 和应用。900×640、1.25 倍缩放下，Tk、IDLE 各回读 44 字节。修复后，中断在途手动预览须刷新并重新签名，刷新时切换机器会核实后回收原会话，隐藏或过期会清空待确认操作。代理丢弃接管、输入和关闭回执，均报未知，未重发，草稿 43 字节。清理记录中的 9 个容器及 6 个工作卷均无残留。这些临时用例另计 |

独立 `workbench` 模块的 vet、lint、27 个生产文件零克隆检查及 Windows 双架构交叉编译通过。另核对了工作台及便携构建工具的构建信息。

### 离线故障复验

`machine/hostdesktop` 测试包通过 Darwin、Linux、Windows 各 amd64 和 arm64 的纯 Go 编译。[Windows 专属 UIA 用例](../machine/hostdesktop/strict_windows_test.go)只编译，未运行。交叉编译只说明构建兼容。

下表使用真实协议、租约和会话代码，辅以合成时钟、虚拟 PTY、HTTP 响应替身或原生驱动替身。零派发只指对应注入点的计数器。已派发一批后才发生故障时，要求后续批次为零，先前的效果仍要核对。

| 风险 | 修复与可复查的断言 |
|---|---|
| 重复观察与接管排队 | [24 个请求争用同一观察号](../machine/internal/control/strict_test.go)，仅一次派发成功。[换权](../machine/internal/control/strict_transfer_test.go)先撤权再等待操作结束，停止或释放不明确时不发新令牌。另一台 Machine 的慢启动不会挡住接管。Browser 与旧 Host 同时回归了请求期限与取消 |
| 手动回包与到期 | [协商请求](../internal/server/desktop_lifecycle_test.go)携带有效令牌和代次重领或交还，签名被拒且响应 `Flush` 失败时撤销同代资格。拒绝回包正常送达则保留原令牌。[旧来宾](../internal/server/desktop_legacy_guest_test.go)首项在派发后断开，队列中的点击从原来的 `204` 改为 `403`，零点击。慢速 `Inspect` 期间不再把 16 批发完。桌面期限与公布的 `expires_at` 整秒一致，消除不足一秒的额外写入窗口 |
| 准入、关闭与错误保留 | [关闭与创建故障](../internal/server/desktop_lifecycle_test.go)覆盖 `DELETE` 等待无关启动、错误目标、旧 Host 启动回滚失败、`201` 正文零字节写失败、短写、刷新失败及迟到失败。新会话不受旧失败影响。[旧来宾回执替身](../machine/desktop_legacy_test.go)覆盖关闭矛盾回执、手动排队和释放确认失败 |
| 锁屏、撤权和旧帧 | [驱动替身](../machine/hostdesktop/strict_fault_test.go)在最后一次目标核对时模拟锁屏、监听丢失、权限丢失或几何改变，输入派发次数为零。批间锁屏时停止后续输入，解锁重验后仍须重新观察。权限、实例或映射失效会终止会话。[观察写出前](../machine/internal/desktop/observe.go)重验目标和授权。[换权期间授权过期](../internal/server/desktop_grant_integration_review_test.go)返回 `503`，无新令牌，清理一次，恢复策略也不能恢复旧动作 |
| 原生目标和本地接管 | [排队和首次焦点检查](../machine/hostdesktop/strict_takeover_test.go)分别对 Agent 和远程手动端模拟本地活动，四种情况均撤销旧令牌，未派发输入。邻屏遮挡、重复标识、进程或窗口替换均有拒绝用例。另在 Darwin 运行 [Retina、焦点对象寿命和 AX 归属](../machine/hostdesktop/strict_darwin_test.go)三个 race 测试，通过合成对象核对同名同路径控件替换及撤权，未对真实窗口输入 |
| 显示映射 | [SDK 映射替身](../client/desktop_mapping_test.go)复现私有创建回执省略 `displays` 后，同 ID 同尺寸的原点从 0 改到 200、缩放从 1 改到 2 仍被接受。修复后拒绝冲突帧和列表，旧观察失效。保留已核实的原点、DPI 和缩放，缺项不覆盖，零坐标有效。交互显示列表不能为私有显示补证。内置服务创建时提供所选显示，未在真实来宾观察到此类错投 |

第一轮独立复验中，原始反例 17 个顶层、19 个子项通过。仓库回归 100 个顶层、210 个子项及另两项补测也通过。追加检查复现 11 个失败顶层。服务和机器层修复后，原 9 个失败用例均通过，另有六包离线 race 150 个顶层、290 个子项通过。SDK 两个映射反例和相关回归共 12 个顶层，按 `-race -count=5` 各通过五次，报告 `383d657a5e67`。

第二轮独立复验逐项重跑了原始 17 项和追加的 11 项，全部通过。连同仓库回归、真实 CLI、工作台和旧来宾，共 447 个通过事件（177 个顶层、270 个子项），无失败、跳过或 race 报告。工作台取消在途预览后服务端代次从 2 升到 3，切换后原会话数为零，丢回执仍仅保存 43 字节。两轮有重叠，不累加。

## 复现与判定

从仓库根目录运行，准备仓库固定的 Go 工具链、模块缓存及 race 所需的 C 编译器。以下命令覆盖仓库保留的主要回归。`api` 和 `workbench` 各有自己的 `go.mod`。

```sh
set -eu
export GOWORK=off GOFLAGS=-mod=readonly CGO_ENABLED=1
go run ./tools/quality api
go test -race -count=1 -timeout=180s ./machine/internal/control ./machine/internal/desktop ./internal/desktopauth ./client/...
go test -race -count=1 -timeout=180s -v \
  -run '^Test(StrictDesktop.*|LegacyGuest.*|ManagedGrantExpiresDuringDesktopHandoff|DesktopLegacy.*|DesktopSDK.*|DesktopTunnel.*|GuestDesktop.*)$' \
  ./internal/server ./internal/tunnel ./machine
go test -race -count=1 -timeout=60s -v \
  -run '^Test(StrictHost.*|StrictDarwin.*|StrictWindows.*|HostDesktopOperationKeepsCallerDeadlineAndCancellation|BrowserOperationKeepsExecutorAndHonorsCallerCancellation|BrowserTakeoverDoesNotWaitForGate|BrowserQueuedInputRechecksOwnerAndEpoch)$' \
  ./machine/hostdesktop ./machine/browser
```

原生驱动替身按当前平台运行。六目标编译使用 `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go test -c -o /dev/null ./machine/hostdesktop`，在 Unix 构建机上分别将 `GOOS` 换为 `darwin`、`linux`、`windows`，`GOARCH` 换为 `amd64`、`arm64`。

真实验收需专用 Linux Docker Engine、`runc`、私有命名空间和工作卷、资源限制、`pidfd_open`、`pidfd_send_signal`、`PR_SET_PDEATHSIG` 及 cgroup v2 `memory.peak`。在同一引擎预载[桌面镜像](../Dockerfile.desktop)。构建会用到 Node 24 Bookworm 基础镜像及 Debian 软件源。测试在临时范围内授权，生产部署仍需由目标管理员核对镜像、应用、运行实例和策略。

要复现 macOS 上的 98 条路径，按[全量验收](QUALITY.md#ci-与验收)配置 `GAM_BROWSER_EXECUTABLE`、`GAM_DOCKER_HOST` 和新建的 `GAM_DOCKER_DESKTOP_IMAGE`，并从 `a60289a` 构建[旧服务](QUALITY.md#独立复验专用桌面)。未指定旧服务时不运行旧端的 3 条路径，不能计作 98/98。以下命令使用同一份新报告离线复核双显示证据。

```sh
set -eu
test -x "$GAM_STRICT_DESKTOP_LEGACY_BINARY"
QUALITY_REPORT_DIR=$(mktemp -d)
export QUALITY_REPORT_DIR GAM_STRICT_DESKTOP_LEGACY_BINARY
go run ./tools/quality capabilities
python3 -I -B machine/testdata/desktop_isolation/verify.py "$QUALITY_REPORT_DIR"/capabilities-*/
```

只复验专用桌面时，另用新的 `QUALITY_REPORT_DIR` 执行 `go run ./tools/quality desktop`，再用 `python3 -I -B machine/testdata/desktop_isolation/verify.py "$QUALITY_REPORT_DIR"/desktop-*/` 复核。该入口重编 race 服务，运行机器层、服务、回环 mTLS 和双显示四组。

单独复现旧来宾及新旧服务合跑时，沿用上述引擎、镜像和旧服务变量，另用新目录构建当前服务。该命令与专用桌面复验有重叠。

```sh
set -eu
test -n "$GAM_DOCKER_HOST"
test -n "$GAM_DOCKER_DESKTOP_IMAGE"
test -x "$GAM_STRICT_DESKTOP_LEGACY_BINARY"
trial=$(mktemp -d)
printf '%s\n' "$trial"
go build -race -o "$trial/gam" ./cmd/gam
go test -race -count=1 -timeout=180s -json \
  -run '^TestDockerDesktop(LegacyManualDisconnect|LegacyTextTakeover|LegacyIdleEditorLoss|Fixture)$' \
  ./machine > "$trial/legacy-guest.jsonl"
GAM_STRICT_DESKTOP=1 GAM_SERVER_BINARY="$trial/gam" \
  go test -race -count=1 -timeout=300s -json \
  -run '^Test(StrictDesktopService|StrictDesktopLegacyServer|DesktopService)$' \
  ./integration > "$trial/service.jsonl"
rm "$trial/gam"
```

[拼音试验](DESKTOP_PARALLEL_ACCEPTANCE.md#运行-ime-专项)单独构建测试镜像，设置 `GAM_DESKTOP_IME=1` 并用 `ime_verify.py` 复核。与双显示拖选试验使用不同证据目录。跨网络节点用[远端专项](DESKTOP_REMOTE.md#本地复现与实测范围)。工作台用[独立模块命令](../workbench/README.md#私有桌面真实验收)，全模块另需匹配平台的 Ghostty 动态库。

保存运行环境、二进制与镜像身份、完整命令、`go test -json` 原始输出、子项及事件证据。只看包级通过可能漏掉条件跳过。一次未启用真实环境的对照运行 `c1f0d10547ea` 有 21 个顶层和 4 个子项跳过，旧编辑器故障组的父项仍显示通过。检查每个必需子项、应用回读、停止确认和资源回收后才能判定对应场景。

## 仍需外部环境

- **物理并行未测。** 按[专用席位步骤](DESKTOP_PARALLEL_ACCEPTANCE.md#物理专用席位复验)分别采集 Windows、macOS、Linux X11 和 Wayland 实体键鼠、候选窗绘制与遮挡、焦点和层级、剪贴板、工作区、显示布局、通知及音频。要同时取得客体侧一次送达和宿主侧无干扰证据。锁屏、权限变更及紧急接管也需原生复验。
- **远端部署未测。** 生产 Hub、双物理机、外部已部署的 Docker 节点和工作台经隧道操作未覆盖。[外部验收入口](DESKTOP_REMOTE.md#在已配置的专用目标上执行)需指定已批准的私网 mTLS 目标、凭据和独立测试容器。历史文件与终端的双设备验收不覆盖本次桌面协议。
- **平台边界。** 未运行 Windows 原生工作台 GUI 或便携包，未验证 Windows 服务和原生 Linux 服务在各自宿主上的整套私有应用流程。WSLC 只验证了[证据不足时不发布候选并拒绝启动](../machine/desktop_guest_evidence_test.go)。Windows 和 macOS 原生应用隔离、专用 VM 及独占登录仍缺[运行时排他与重定向证明](DESKTOP_REMOTE.md#原生独占节点和-vm-的接入条件)。同一登录会话的扩展屏、UIA 和 AX 不能提供这项保证。
