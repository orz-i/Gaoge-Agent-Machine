# GAM-12 双设备验收准备记录

日期：2026-11-29。结论：Windows / WSL2 本地准备和验收入口回归完成；
尚未获得 macOS 节点配置，真实双物理设备 A～F 未执行，GAM-12 / M4 仍待收口。

## 基线与环境

拉取远端后 `origin/main` 仍为 `6b385f636ff5c25e43966d91f983aa124d9db638`，
与起始基线一致。版本保持 v0.3.0-rc.2，未准备新的候选版本或 Release。
工作分支为 `acceptance/gam12-two-device`。

| 环境 | 本轮核对结果 |
|---|---|
| Windows | Windows 11 Pro，build 26200，amd64 |
| WSL | WSL2，Rocky Linux 9.7，Linux x86_64，mirrored 网络模式 |
| 执行工具链 | WSL Go 1.26.0 linux/amd64，Git 2.47.3，OpenSSL 3.5.1 |
| Windows 工具链 | Go 1.26.7 windows/amd64，Git 2.55.0；不用于原生 Backend 验收 |
| WSL 依赖 | bash、curl、Python 3、Docker CLI 可用；未验证 Docker Engine/镜像 |
| CGO | gcc 缺失，CGO_ENABLED=0；本轮没有执行 race detector |
| 私有链路 | 本地存在活动的 VPN/虚拟网络适配器；目标节点地址、归属和可达性尚未确认 |
| macOS | 尚未接入；实际版本、架构、Server Commit 和服务归属待操作者核对 |

拟使用拓扑 A：WSL2 Linux Go Client → 已授权私有网络 → macOS GAM Server
→ 专用 Local Machine 工作区。实际已运行的仅是 WSL2 内本机 Client/Server
fixture，没有建立跨物理设备连接。未启动反向 WSL2 监听服务。

## 验收矩阵

以下本机回归列仅验证入口实现，不构成双设备通过证据。

| 项目 | 入口本机回归 | 真实双设备状态 |
|---|---|---|
| A 连接与认证 | TLS 1.3、受信客户端、错误 Token、错误客户端 CA、错误服务端 CA 均按预期 | 待执行 |
| B Machine / Workspace / File | 能力与工作区发现、建目录、上传下载一致、查询及清理通过 | 待执行 |
| C Durable Operation | 远端 Linux/amd64；ExitCode=7；重复提交去重；冲突 409；取消 ExitCode=-1；原回执保持一致 | 待执行 |
| D SSE 断线恢复 | stdout/stderr 均在断开前产生；新 Client 使用两个已消费偏移续接；完整输出一致；副作用一次 | 待执行 |
| E WebSocket PTY | 输入、resize 到 31×91、真实退出码；断开后的测试 PID 不存在，延迟文件未生成 | 待执行 |
| F Server 重启恢复 | 独立 Operation 实际运行后重启专用本机服务；AcceptedAt/Generation 保持；双偏移续接；副作用一次 | 待 macOS 操作者执行真实专用服务重启 |
| G 可选反向 | 未执行 | 未确认 macOS → WSL2 私有地址可达性 |

本轮没有从真实远端观察到产品执行缺陷，也没有据本机回归更改 GAM-12 / M4
完成状态。没有修改 Core、Server、Client 协议或 Windows 构建约束。

## 已提交修改及验证

- `585850e`：固定 shell 脚本以 LF 检出，并区分 Docker 节点与双设备入口。
  实际复现了 Windows `core.autocrlf=true` 检出 CRLF 后，WSL `sh -n`
  对现有验收脚本报语法错误。加入 `.gitattributes`，当前 shell 文件全部为 LF，
  源码逻辑保持不变。
- `eabe290`：增加 opt-in 外部节点验收、三阶段脚本和操作手册；复用原文件/
  PTY/SSE 测试函数。运行时配置、凭据、checkpoint 和完整日志位于仓库外。
  准备阶段仅输出 PREPARED，服务重启由远端操作者执行并确认。

已通过 WSL2 `CGO_ENABLED=0 go test -count=1 -timeout 180s ./...`，并设置
`GAM_SERVER_BINARY` 为仓库外稳定二进制，实际运行原有跨进程服务、mTLS
及新入口 fixture。新增的完整终态回执相等性检查另经 fixture 回归通过。
`go vet ./...`、所有 shell 脚本语法/LF 检查及 darwin/arm64 集成测试编译通过。
darwin 编译不等于原生 macOS 执行。未运行 `verify-v03.sh` 的真实 Browser、
Desktop、Docker 环境验收，未将默认跳过的测试列为能力通过。

未设置完整外部配置时，脚本失败并将详细日志保留在私有配置目录，没有发起
未知目标连接。新提交使用 GitHub noreply 身份；提交前检查新增 diff 中的
本地身份、绝对工作路径、真实私有地址、私钥材料和常见凭据形式，未发现泄漏。

## 资源与下一步

本机 fixture 创建的服务、PTY、Operation 和临时目录已回收，未留下本轮 GAM
服务进程；本轮临时 Linux 二进制和 darwin 测试编译产物已删除。验收准备使用的 Client CA、Client 私钥/证书、配置草稿和私有日志
保留在 WSL2 仓库外的 0700 目录中，文件权限 0600；临时证书有效期两天。
没有修改 Windows 安全策略、防火墙或 WSL 配置，没有开放公网端口。
没有推送分支、合并 main、创建标签或发布 Release。

具体阻断是缺少已授权 macOS 服务的私有 HTTPS URL、服务端 CA、专用 Token，
以及远端操作者的设备归属和专用服务重启协作。本地配置的 `base_url` 留空；
预填的 macOS 架构仅为草稿，必须按远端实际情况核对。

按[双设备操作手册](REMOTE_ACCEPTANCE.md)继续：

1. 将客户端 `client-ca.pem` 经授权渠道交给 macOS 操作者，私钥留在 WSL2。
2. macOS 在专用目录构建并启动现有 GAM Server，SAN 匹配实际私有地址。
3. 将 `server-ca.pem` 和 `token` 经保密渠道放入 WSL2 私有 Client 目录，
   在本地配置填写 URL、实际 OS/架构和所选 Machine；不在对话中传递凭据。
4. 执行 `core`、`prepare-restart`，由 macOS 操作者核对并重启专用服务，
   然后执行 `verify-restart`；原始重启及执行证据留在两侧受保护目录。
5. A～F 全部真实通过后补记双方环境和结果，再更新 GAM-12 / M4；如果查询
   结果为 unknown，保留原 ID 和事实，不自动重放。
