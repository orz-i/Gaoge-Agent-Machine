# GAM-12 / GAM-20 双物理设备验收

本入口消费现有 Go Client、HTTP v1、SSE 和 WebSocket；不创建节点、不远程
重启服务，也不增加执行协议。测试默认跳过，必须显式配置第二台设备。
本机 fixture 或 Docker 节点通过只证明验收入口可运行，不能完成 GAM-12。

## 拓扑与边界

优先使用 Windows / WSL2 Linux Go Client → 已授权私有网络 → macOS GAM
Server → 专用 Local Machine 工作区。服务端也可选择已有的专用 GAM Container
Machine；配置中必须选择其完整 Machine ID 和实际 Linux 架构。

两侧操作者应确认是两台物理设备，并在受保护的本地记录中保留网络归属、
构建 Commit、系统/架构及服务重启证据。不同操作系统或非回环地址本身不能
证明物理设备不同。测试输出中的 `remote=...` 来自远端 `uname -s` / `uname -m`
的严格比对；Windows 使用 PowerShell 输出 `Windows` 与实际
`PROCESSOR_ARCHITECTURE`。不读取设备名称。

仅访问操作者提供的字面私有 IP 和端口；不发现设备、不开放公网端口，
不修改防火墙、WSL 网络模式或 TLS 校验。WSL2 mirrored 模式可作为拓扑 B
的候选，但反向可达性必须另行核对，不能从网络模式推断。

本轮不需要 Browser、Desktop 或 Docker，Local Machine 足以验证远程链路。
所有测试命令以服务用户身份在专用工作区运行，不提供进程沙箱。

GAM-20 的后续双设备补验使用同一 A～F 契约，方向为另一台物理设备上的 Client
→ 原生 Windows Server。2026-12-02 用户确认本轮没有第二台设备，此补验不阻塞
本轮单机原生验收收口。旧的 Windows / WSL2 → macOS 结果只属于 GAM-12；同一台
Windows 机器中的 WSL2、Docker Desktop 或回环服务均不能充当第二台设备。
`expected_os` 设为 `windows`，`expected_arch` 使用被测 Windows 的实际架构。
Windows 命令由验收入口选择 PowerShell，取消回执为 `cancelled/-1`，`Signal`
为空；取消任务和断开 PTY 的进程 PID 都会核查，不能只依据文件未写入判定回收。

Windows Server 的 Token、状态和证书应放在仓库外的受保护目录：DACL 只允许
当前用户、SYSTEM、Administrators。创建方法见 README 的 Windows quick start；
不要把 Unix 的 `chmod` 权限位当作 Windows ACL。服务使用同一套 `gam serve`
TLS、Token、工作区与状态参数，监听经操作者批准的私有地址，保持 mTLS 校验。
收到 F PREPARED 后仅停止并重新启动该专用服务，保留独立 Operation worker、
状态目录、Machine 和 endpoint；不要关闭整个设备或终止所有 `gam.exe`。

## 凭据准备与交接

以下目录均由操作者在仓库外选择，权限为 0700；文件权限为 0600。
不要通过对话、公开日志或 Git 传递真实地址、Token、私钥或运行时回执。
两侧各生成自己的 CA 和私钥，私钥始终留在生成它的设备。示例证书有效期
两天，过期后为新的验收轮次重新签发。

WSL2 客户端先准备凭据；如果已存在本轮文件，直接复用，不覆盖：

```sh
umask 077
export GAM_ACCEPTANCE_CLIENT="$HOME/.local/state/gam-remote-acceptance/client"
mkdir -p "$(dirname "$GAM_ACCEPTANCE_CLIENT")"
mkdir -m 700 "$GAM_ACCEPTANCE_CLIENT"
cd "$GAM_ACCEPTANCE_CLIENT"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
  -keyout client-ca.key -out client-ca.pem -days 2 \
  -subj '/CN=GAM acceptance client CA' \
  -addext 'basicConstraints=critical,CA:TRUE' \
  -addext 'keyUsage=critical,keyCertSign,cRLSign'
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
  -keyout client.key -out client.csr -subj '/CN=GAM acceptance client'
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=clientAuth\n' > client.ext
openssl x509 -req -in client.csr -CA client-ca.pem -CAkey client-ca.key \
  -CAcreateserial -out client.pem -days 2 -extfile client.ext
openssl verify -CAfile client-ca.pem -purpose sslclient client.pem
```

macOS 操作者使用 Go 1.25 或更新版本以及支持 `-addext` 的 OpenSSL（例如
OpenSSL 3；必要时将以下 `openssl` 替换为其可执行文件）。拉取并核对公开
仓库的约定 Server Commit，构建稳定二进制。客户端仅增加验收测试时，
服务端可以使用相同 Core 的原基线；记录两侧各自的 Commit。

```sh
umask 077
export GAM_ACCEPTANCE_SERVER=$(mktemp -d "$HOME/.gam-remote-acceptance.XXXXXXXX")
mkdir -m 700 "$GAM_ACCEPTANCE_SERVER/credentials" \
  "$GAM_ACCEPTANCE_SERVER/workspace" "$GAM_ACCEPTANCE_SERVER/state"
# 在核对过的 GAM checkout 根目录执行：
go build -trimpath -o "$GAM_ACCEPTANCE_SERVER/gam" ./cmd/gam
cd "$GAM_ACCEPTANCE_SERVER/credentials"
# 在本地终端输入已授权的服务端私有 IP，不要粘贴到对话。
read -r GAM_ACCEPTANCE_IP
export GAM_ACCEPTANCE_IP
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
  -keyout server-ca.key -out server-ca.pem -days 2 \
  -subj '/CN=GAM acceptance server CA' \
  -addext 'basicConstraints=critical,CA:TRUE' \
  -addext 'keyUsage=critical,keyCertSign,cRLSign'
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
  -keyout server.key -out server.csr -subj '/CN=GAM acceptance server'
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=IP:%s\n' "$GAM_ACCEPTANCE_IP" > server.ext
openssl x509 -req -in server.csr -CA server-ca.pem -CAkey server-ca.key \
  -CAcreateserial -out server.pem -days 2 -extfile server.ext
openssl rand -hex 32 > token
```

通过已有、已授权且保密的文件传输渠道交接：

| 方向 | 文件 | 目标位置 |
|---|---|---|
| WSL2 → macOS | `client-ca.pem` | Server `credentials/` |
| macOS → WSL2 | `server-ca.pem`、`token` | Client 凭据目录 |

不传输任何 `.key` 文件。交接后两侧对接收文件执行 `chmod 600`。
服务端证书 SAN 必须等于客户端实际连接的私有 IP，不使用跳过验证选项。

## 启动专用 macOS 服务

以下函数在同一个专用服务终端保留变量和子进程身份。端口示例为 8787；
如果该端口已有服务，应为本轮选择其他端口，不能替换已有服务。

```sh
start_gam_acceptance() {
  "$GAM_ACCEPTANCE_SERVER/gam" serve \
    --listen "${GAM_ACCEPTANCE_IP}:8787" \
    --tls-cert "$GAM_ACCEPTANCE_SERVER/credentials/server.pem" \
    --tls-key "$GAM_ACCEPTANCE_SERVER/credentials/server.key" \
    --client-ca "$GAM_ACCEPTANCE_SERVER/credentials/client-ca.pem" \
    --token-file "$GAM_ACCEPTANCE_SERVER/credentials/token" \
    --workspace "$GAM_ACCEPTANCE_SERVER/workspace" \
    --state-dir "$GAM_ACCEPTANCE_SERVER/state" \
    >> "$GAM_ACCEPTANCE_SERVER/server.log" 2>&1 &
  GAM_ACCEPTANCE_PID=$!
  printf '%s\n' "$GAM_ACCEPTANCE_PID" > "$GAM_ACCEPTANCE_SERVER/server.pid"
}
start_gam_acceptance
```

保持该终端开启。IPv6 监听参数使用 `[地址]:端口`；配置中的 HTTPS URL
同样使用方括号。服务准备是否成功由真实客户端连接确认，启动 shell 子进程
本身不代表服务已就绪。

## 客户端配置与三阶段执行

在 WSL2 凭据目录生成 `config.json`（绝对文件路径只写入本地配置）：

```sh
umask 077
export GAM_ACCEPTANCE_CLIENT="$HOME/.local/state/gam-remote-acceptance/client"
# 输入完整 HTTPS URL；第二个输入为远端实际 Go 架构 arm64 或 amd64。
read -r GAM_ACCEPTANCE_URL
read -r GAM_ACCEPTANCE_ARCH
export GAM_ACCEPTANCE_URL GAM_ACCEPTANCE_ARCH
python3 - <<'PY'
import json, os, secrets
from pathlib import Path
root = Path(os.environ['GAM_ACCEPTANCE_CLIENT'])
config = dict(base_url=os.environ['GAM_ACCEPTANCE_URL'],
    token_file=str(root/'token'), server_ca_file=str(root/'server-ca.pem'),
    certificate_file=str(root/'client.pem'), private_key_file=str(root/'client.key'),
    machine_id='local', expected_os='darwin',
    expected_arch=os.environ['GAM_ACCEPTANCE_ARCH'], run_id=secrets.token_hex(8))
with (root/'config.json').open('x') as f:
    json.dump(config, f, indent=2)
    f.write('\n')
PY
export GAM_REMOTE_ACCEPTANCE_CONFIG="$GAM_ACCEPTANCE_CLIENT/config.json"
# 回到 GAM checkout 根目录执行：
sh scripts/verify-remote-acceptance.sh core
sh scripts/verify-remote-acceptance.sh prepare-restart
```

已经准备好的配置应在本地编辑 `base_url` 和架构，不重新生成或更换进行中
验收的 `run_id`。四个凭据文件、配置文件及其父目录均检查私有权限和仓库外
位置。配置不支持环境变量展开；Python 示例负责产生真实绝对路径。

`core` 覆盖 A～E：TLS 1.3/mTLS/Token 正反鉴权、Machine/Workspace 发现、
文件往返、真实远端 OS/架构、稳定 Operation ID、409 冲突、非零退出回执、
新 Client 按 stdout/stderr 两个偏移续接、单次副作用、实际取消、PTY 输入/
resize/退出、断开后的 PID 不再存在及延迟副作用未发生。文件和终端验收复用
原集成测试函数。所有文件置于本轮独有子目录，成功后逐项删除。

`prepare-restart` 提交另一个后台 Operation，等待其 stdout/stderr 均实际
产生，再将原始回执和已消费偏移写入配置旁的私有 `.checkpoint` 文件。
命令最多等待十分钟，不要求操作者在固定的几秒内完成重启。

收到 PREPARED 后，由 macOS 操作者仅重启该专用服务：

```sh
# 同一个服务终端；先核对该 PID 确实是刚才启动的专用 GAM 服务。
cp "$GAM_ACCEPTANCE_SERVER/server.pid" "$GAM_ACCEPTANCE_SERVER/server-before.pid"
kill -TERM "$GAM_ACCEPTANCE_PID"
wait "$GAM_ACCEPTANCE_PID"
start_gam_acceptance
```

保留前后 PID、旧服务实际退出和新服务启动记录，只在本地核对。不要重启
设备、容器、工作区或其他服务，不改变二进制位置、Machine、工作区和状态目录。
service manager 同样必须保留独立 Operation worker（例如 systemd 的
`KillMode=process`）。操作者确认重启后，客户端执行：

```sh
GAM_REMOTE_RESTART_CONFIRMED=1 sh scripts/verify-remote-acceptance.sh verify-restart
```

`verify-restart` 先查询原 ID，核对 AcceptedAt、Generation、Machine 和运行
事实，再验证重复提交去重、两个输出偏移续接、ExitCode=7 和副作用次数为一。
API 不提供 Server 进程身份，因此真实服务重启由操作者的本地证据确认；
该环境变量不是自动测得的重启证明。最终回执保留在 `.checkpoint.receipt`。

测试输出可能包含私有地址或 Generation 中的宿主路径，脚本将完整 Go 输出
保存到配置旁权限为 0600 的 `acceptance-阶段.*` 日志，只输出固定的通过/失败
摘要。不要公开这些原始日志或 checkpoint。失败时先在本地查看日志和同一 ID
的原始回执；unknown 必须保持 unknown，不改 ID 重放，不以脚本重跑替代恢复。
如果尚有运行中的本轮 Operation，使用现有 CancelOperation 显式取消后再清理。

## 复核、清理与记录

入口自身的本机回归不需要第二台设备：将稳定的原生 GAM 二进制绝对路径写入
`GAM_SERVER_BINARY`，运行 `go test -count=1 -run '^TestRemoteAcceptanceFixture$'
./integration`。该测试会真正重启本机专用服务，仍然不能列入双设备通过项。
常规 `go test ./...` 中外部节点入口默认跳过。

各阶段成功后删除各自创建的工作区文件与空目录，保留 Operation 回执。
失败现场不递归清理、不删除状态、不自动重派。全部验收结束后由各设备操作者
停止专用 GAM 服务，核对无活动 Operation，再删除本轮精确指定的工作区、
状态、二进制、凭据和私有日志；不要对父目录运行通用递归清理命令。

拓扑 B 可在已确认的 WSL2 私有监听地址上启动同样的 Linux GAM Server，
macOS 使用同一入口并将 `expected_os` 改为 `linux`、架构改为实际值。重新
准备该方向的专用证书，不移动已有私钥，不为了反向可达性调整 Windows 安全
策略。反向验收失败或不可达时单独记录，不替代拓扑 A 的实际结果。

脱敏记录应至少包含两侧平台/架构、WSL 网络模式、Client/Server Commit、
物理分离确认、A～F 每项结果、关键回执比较结果、重启证据核对结果、清理状态
及阻断。G 可选。仅在两台物理设备的 A～F 完整通过后更新 GAM-12 和 M4。
