# 远端 GAM 的私有桌面部署与验收

**把 SDK 指向已授权节点上的指定 Docker Machine，要求 `managed` + `isolated`。**
当前可用的交互域是每个会话独立的 Linux Xvfb，支持 `gam.fixture.editor` 和
`org.python.idle` 的私有草稿。节点可以部署在另一台机器或 VM 中。mTLS 校验通信双方身份，
目标 GAM 负责核对运行实例、应用、显示和输入归属。远端 `local` 仍表示该节点自己的宿主桌面。

| 要验证的内容 | 入口 | 本轮证据 |
|---|---|---|
| 跨网络 Linux GAM 拒绝把 `local` 当作独占桌面 | `TestRemoteDockerNode/local_rejects_isolated` | Docker bridge 实测，宿主仅发布回环端口 |
| 通过 mTLS 操作受管容器，策略变更使旧会话失效 | `TestRemoteDesktopAcceptanceFixture` | 回环上的独立 GAM 进程，Docker 中真实 Tk、IDLE 和 Xvfb |
| 指定外部节点或 VM 上已获准的 Docker Machine | `TestRemoteDesktopAcceptance` | 可复用入口，未连接外部部署 |
| 原生 VM 登录桌面或专用节点整个交互会话的独占性 | 仍需可信管理器和目标端驱动 | 未发布该能力 |

## 在已配置的专用目标上执行

### 目标端

1. 使用已批准的私网 mTLS 服务和本轮专用的 Docker scope。`gam serve` 的 `--listen`
   使用已批准的私网 IP 和端口，服务端证书的 IP SAN 与客户端目标一致。配置 `--tls-cert`、
   `--tls-key`、`--client-ca` 和 `--token-file`。可参考[凭据准备与交接](archive/REMOTE_ACCEPTANCE.md#凭据准备与交接)。
   只部署受管容器时可以省略 `--workspace`，使用 `--disable-browser`，无需 `--allow-host-desktop`。
2. 在服务端预载与 Linux Engine 架构匹配的[桌面镜像](../Dockerfile.desktop)，通过
   `--docker-host`、`--docker-scope` 和 `--image` 配置服务。由管理员提前创建专用 Workspace，
   用该卷和 `network_mode: none` 创建并启动 Machine。Daemon 连接只供目标 GAM 使用。
   测试节点和来宾均不得挂载宿主 Docker socket、宿主图形会话或输入设备。
3. 通过 `--desktop-policy-file` 指向受信私有文件。可以先用 `{"version":1}` 拒绝桌面访问，
   待管理员核实 `InspectMachine` 的 `id`、`workspace`、`image` 和验收记录后原子替换策略。
   按[授权文件格式](../internal/desktopauth/README.md)填写 `operatorPublicKey`、完整 `machineId`、
   `runtime` 为 `docker`、不可变的 `imageId`、`workerVersion` 为 `xvfb-1`、未来的 `expiresAt`
   和下列 `accepted`。镜像 ID 使用 `sha256:` 加 64 位小写十六进制内容 ID，不能用标签。
   工作卷由下面的客户端配置另外固定。策略和客户端配置使用相同的应用 ID。

```json
{
  "target": "managed",
  "inputPolicy": "isolated",
  "appId": "gam.fixture.editor",
  "observations": ["screenshot"],
  "actions": [{"kind": "click", "coordSpace": "frame", "button": "left"}, {"kind": "type"}]
}
```

只为已验收的应用和动作授权。`legacyMachines` 和 `interactive` 可以省略。
策略限制桌面能力，文件操作和 Operation 仍使用服务凭据。请使用空闲、专用、允许执行草稿回读的测试容器，
测试期间由双方保留该目标。原子替换文件时保留父目录。服务会复核原始授权和当前策略，
新范围无法覆盖绑定、任一授权到期、文件失效或写会话的操作者公钥变化均会使原会话失效。
更新有效期不会延长已准入的原授权。自动化测试不需要人工接管私钥。

### SDK 端

将下列配置和凭据放在仓库外私有目录，使用绝对路径。Unix 目录为 `0700`，文件为 `0600`，
Windows 使用仅限所有者的 ACL。替换示例中的全部占位符。`base_url` 只接受 HTTPS 私网 IP 和端口，
IPv6 地址加方括号。配置不能包含代理、路径、查询参数、重复字段或未知字段。

```json
{
  "base_url": "https://<已批准的私网IP>:<端口>",
  "token_file": "/private/gam-desktop/token",
  "server_ca_file": "/private/gam-desktop/server-ca.pem",
  "certificate_file": "/private/gam-desktop/client.pem",
  "private_key_file": "/private/gam-desktop/client.key",
  "target": {
    "machine_id": "<完整64位小写十六进制容器ID>",
    "workspace": "gam-workspace-<32位小写十六进制卷ID>",
    "image_id": "sha256:<64位小写十六进制镜像内容ID>",
    "app_id": "gam.fixture.editor"
  }
}
```

在仓库根目录仅对本次命令设置开关。`-count=1` 避免复用历史结果。

```sh
GAM_REMOTE_DESKTOP=1 \
GAM_REMOTE_DESKTOP_CONFIG="$HOME/.config/gam-private/desktop.json" \
go test -race -count=1 -timeout=150s -v -run '^TestRemoteDesktopAcceptance$' ./integration
```

未启用时此测试会跳过。启用后缺配置、凭据错误、目标错配、能力不足或回读失败均报错。
应保存该测试的实际 `PASS`、两端版本和架构、镜像内容 ID、应用、首帧时间、回读字节数和 SHA-256。
只在授权覆盖第二个应用时切换 `app_id` 并单独执行。外部测试不创建、重启或删除 Machine、卷、
服务或策略，不访问 `local`。测试关闭自己的已核验会话后，管理员按部署约定回收专用环境。

### 判定依据

1. [验收入口](../integration/desktop_remote_test.go)使用 `client.NewRemote`，按完整 Machine ID
   查询并比对运行状态、Linux `container` 后端、镜像和工作卷。拒绝已有桌面会话、公开交互显示或缺少
   单一匹配候选的目标。`Machine.desktop` 受旧协议许可影响，不能代替能力协商。
2. `OpenStrictDesktop` 再次发现能力，发送带摘要的 `POST /strict`，核验 201 中的实际绑定和初始租约。
   目标 GAM 根据[运行时证据](../machine/desktop_guest_docker.go)和[工作进程绑定](../machine/desktop_guest.go)
   验证隔离。每次操作都使用当前令牌、代次和新的 800×600 整帧 PNG 观察号。
3. 点击编辑区，输入一次随机标记和跨批次的编号中英文，点击保存。编辑区左击预期 `unverified`，
   输入和保存预期 `verified`。再通过同一 Machine 上的[只读检查命令](../integration/desktop_guest_test.go)
   用 `/usr/bin/python3 -IB` 读取唯一的 `/tmp/gam-desktop-*/note.txt`，逐字节比较全部内容，
   捕获重复、缺失和串字。草稿保存在来宾的私有 tmpfs，随会话回收。Operation 的回执和输出遵循现有保留规则。
4. 没有完整创建回执就没有句柄，先由目标管理员核对会话。取得已核验句柄后，验收程序退出时会用它
   关闭一次，成功后再查会话列表。动作结果未知也会执行这次清理，临时草稿可能已消失。保留错误与
   观察记录，不重放写入，不按列表猜测要删除的会话。关闭回执丢失时按[回收规则](API.md#closing-and-failed-creation)核实。

## 本地复现与实测范围

使用已运行的专用 Linux Docker Engine、已预载桌面镜像和 Go 1.27.4。在仓库根目录运行，
将 `GAM_DOCKER_HOST` 设为该引擎的本地 socket 地址，将 `GAM_DOCKER_DESKTOP_IMAGE` 设为已核实的镜像。
下列命令不需要任何外部节点配置。

```sh
set -eu
export GOTOOLCHAIN=go1.27.4
export GAM_DOCKER_HOST="${GAM_DOCKER_HOST:?set the dedicated local socket}"
export GAM_DOCKER_DESKTOP_IMAGE="${GAM_DOCKER_DESKTOP_IMAGE:?set the preloaded test image}"
GAM_REMOTE_DOCKER_IMAGE="$GAM_DOCKER_DESKTOP_IMAGE" sh scripts/verify-remote-node.sh

build_dir=$(mktemp -d)
go build -race -o "$build_dir/gam" ./cmd/gam
GAM_STRICT_DESKTOP=1 GAM_SERVER_BINARY="$build_dir/gam" \
go test -race -count=1 -timeout=150s -v -run '^TestRemoteDesktopAcceptanceFixture$' ./integration
rm "$build_dir/gam"
rmdir "$build_dir"
```

2026-12-15 在 macOS 27.2.1 arm64、Linux arm64 Docker 上执行。镜像为 `gam-h1:desktop-xvfb-1`，
内容 ID 为 `sha256:04ae3717a5273187ccff0544b4f09b16172d68731e01a0c24d7750e5b9a44fca`。

- [跨网络节点](../integration/remote_node_test.go)使用独立 Linux GAM 二进制，节点监听私有 bridge IP，
  宿主只发布到 `127.0.0.1`。即使为测试节点授权 `shared`，发现仍返回空的能力、显示和会话列表。
  SDK 拒绝两种隔离请求。绕过 SDK 发现，直接提交带正确摘要的 `managed` 和 `interactive` 隔离创建，
  均返回 `409 capability_unavailable`、`not_delivered`、`retry:false`。两种列表均无会话。
  [服务端替身回归](../internal/server/desktop_admission_test.go)另以调用计数验证拒绝路径零驱动启动。
- 回环 mTLS 复用了现有 CLI fixture。轮换操作者公钥后，原会话持有效观察提交输入，实测派发前
  `403 not_delivered` 并回收。若空闲复查先移除了会话，用例也接受 `404 not_delivered`。新会话
  Tk 和 IDLE 分别在 2.196 和 2.259 秒取得首帧，计时包括 Machine 核验、两次发现、创建和首帧校验。
  每款应用各精确回读 369 字节。关闭后确认工作进程和临时资源消失。专用容器和卷由 fixture 清理。
- [离线拒绝回归](../integration/desktop_remote_guard_test.go)覆盖配置错误、目标错配、忙碌、
  跨候选拼接和两次发现之间撤权，检查零写请求。与上述两项合跑，4 个顶层 race 测试、
  含子项 17 个通过事件，零失败、零跳过。外部入口另行启用。

本轮没有操作物理宿主桌面。跨网络的拒绝和回环的保存均不能证明双物理机、宿主无干扰、
WSLC 或原生 VM 独占已验收。并行事件检测另见[专用桌面对照验收](DESKTOP_PARALLEL_ACCEPTANCE.md)，
直连、反向隧道和不同首帧口径见[验收总表](DESKTOP_ACCEPTANCE.md)。

## 原生独占节点和 VM 的接入条件

现有[服务准入](../internal/server/desktop_admission.go)将 `local` 限于 `interactive`，
受管候选依赖容器后端的 `strictGuestBackend`。策略 `Target` 目前按容器 ID、运行时、镜像内容 ID、
worker 版本和应用范围授权。WSLC 尚不能核实映射与重定向。给 `local` 配置证书、策略、自报独占标记，
或在同一登录会话增加虚拟显示，都无法补足以下证据。

- 受信虚拟化管理器或调度器签发限时排他凭据，固定 Machine 运行实例、交互登录会话、租用者与有效期，
  可检测重启、第二登录、连接断开、锁屏和撤权。现场核实宿主键鼠、剪贴板、音频、通知和设备重定向均已关闭。
- 需要扩展服务的目标准入与授权标识，接入可信凭据及其失效通知。复用
  [`StrictDesktopDriver`](../machine/internal/desktop/driver.go) 和 [公共会话](../machine/desktop_session.go)，
  由 `Binding` 提供可复查的 `Instance`、`IsolationID`、`View`、实际显示、应用进程和窗口归属。
  每批写入经 `Dispatch`，证据失效时撤下候选、废弃帧并停写，`Stop` 确认释放，`Done` 和 `Close` 回收本会话资源。
- 在专用实机上通过[公共驱动契约](../machine/internal/desktop/desktoptest/contract.go)、失效故障注入、
  应用回读和[并行事件验收](DESKTOP_PARALLEL_ACCEPTANCE.md#物理专用席位复验)。具体平台的登录和授权限制见[原调研](DESKTOP_ISOLATION.md#独立运行应用的候选环境)。
  当前缺少可验证的排他管理器、独立登录会话与重定向状态，未加入原生独占适配器。
