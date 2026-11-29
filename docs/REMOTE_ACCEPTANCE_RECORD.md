# GAM-12 双设备验收记录

日期：2026-11-29。结论：Windows / WSL2 → 独立 macOS 物理设备的 A～E
核心验收已实际通过。F 阶段待提交独立后台 Operation，并协调专用服务重启；
GAM-12 / M4 仍待 F 通过后收口。

## 基线与环境

拉取远端后 `origin/main` 仍为 `6b385f636ff5c25e43966d91f983aa124d9db638`，
与起始基线一致。版本保持 v0.3.0-rc.2，未准备新的候选版本或 Release。
工作分支为 `acceptance/gam12-two-device`。
本轮实际核心验收的 Client Commit 为 `df882a0`，外部节点入口来自 `eabe290`。
macOS 操作者报告 Server 版本为 v0.3.0-rc.2；Server 精确 Commit 待补记，
不根据版本字符串推断其 SHA。

| 环境 | 本轮核对结果 |
|---|---|
| Windows | Windows 11 Pro，build 26200，amd64 |
| WSL | WSL2，Rocky Linux 9.7，Linux x86_64，mirrored 网络模式 |
| 执行工具链 | WSL Go 1.26.0 linux/amd64，Git 2.47.3，OpenSSL 3.5.1 |
| Windows 工具链 | Go 1.26.7 windows/amd64，Git 2.55.0；不用于原生 Backend 验收 |
| WSL 依赖 | bash、curl、Python 3、Docker CLI 可用；未验证 Docker Engine/镜像 |
| CGO | gcc 缺失，CGO_ENABLED=0；本轮没有执行 race detector |
| 私有链路 | 使用操作者提供的非回环私有地址，目标与 connection.json 一致；WSL2 实际连通 macOS 专用服务 |
| macOS | 独立物理设备由操作者确认；远端 uname 实测 Darwin / arm64；系统具体版本和 Server Commit 待补记 |

实际拓扑 A：Windows / WSL2 Linux Go Client → 已授权私有网络 → macOS GAM
Server → 专用 Local Machine 工作区。两端位于独立物理设备；服务端 CA 和
Token 通过操作者的 LocalSend 渠道接收，客户端仅回传 CA 公共证书，各端
私钥留在生成设备。未启动反向 WSL2 监听服务。

## 验收矩阵

以下本机回归列保留入口准备阶段的验证事实；双设备列来自本轮外部节点
`core` 实际执行及其后的只读回执/输出核对。

| 项目 | 入口本机回归 | 真实双设备状态 |
|---|---|---|
| A 连接与认证 | TLS 1.3、受信客户端、错误 Token、错误客户端 CA、错误服务端 CA 均按预期 | 通过：真实私有连接，TLS 1.3 与 SAN 校验，mTLS，错误 Token 返回 401，不可信客户端/服务端证书均拒绝 |
| B Machine / Workspace / File | 能力与工作区发现、建目录、上传下载一致、查询及清理通过 | 通过：专用 Local Machine 的能力/工作区发现、目录、上传下载一致、查询和测试文件清理 |
| C Durable Operation | 远端 Linux/amd64；ExitCode=7；重复提交去重；冲突 409；取消 ExitCode=-1；原回执保持一致 | 通过：远端 darwin/arm64，failed/7，相同请求去重，不同请求 409，cancelled/-1，完整原始回执一致，副作用一次 |
| D SSE 断线恢复 | stdout/stderr 均在断开前产生；新 Client 使用两个已消费偏移续接；完整输出一致；副作用一次 | 通过：新 Client 使用 stdout/stderr 两个消费偏移续接，完整输出无丢失/重复，Operation 未重新派发 |
| E WebSocket PTY | 输入、resize 到 31×91、真实退出码；断开后的测试 PID 不存在，延迟文件未生成 | 通过：交互输入、31×91 尺寸、exit=0，断开后 PID 已不存在，取消及 PTY 均无延迟副作用 |
| F Server 重启恢复 | 独立 Operation 实际运行后重启专用本机服务；AcceptedAt/Generation 保持；双偏移续接；副作用一次 | 待提交后台 Operation，再由 macOS 操作者重启专用服务 |
| G 可选反向 | 未执行 | 未确认 macOS → WSL2 私有地址可达性 |

真实核心验收没有发现新的产品执行缺陷。没有修改 Core、Server、Client 协议
或 Windows 构建约束；GAM-12 / M4 尚未标记完成。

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

本轮通过 `sh scripts/verify-remote-acceptance.sh core` 实际执行外部节点测试。
随后使用同一 mTLS / Token 只读核对原始回执，确认普通测试为 failed/7、
取消测试为 cancelled/-1、进程回收核对为 succeeded/0。stdout 完整内容为
`Darwin\narm64\nout-beforeout-after`，stderr 为 `err-beforeerr-after`，
两个保留输出均完整；专用核心测试目录已删除。原始回执、连接证据和完整
测试输出仅保存在仓库外受保护目录，公开记录不含端点、Generation 或凭据。

未设置完整外部配置时，脚本失败并将详细日志保留在私有配置目录，没有发起
未知目标连接。新提交使用 GitHub noreply 身份；提交前检查新增 diff 中的
本地身份、绝对工作路径、真实私有地址、私钥材料和常见凭据形式，未发现泄漏。

## 资源与下一步

本机 fixture 创建的服务、PTY、Operation 和临时目录已回收，未留下本轮 GAM
服务进程；本轮临时 Linux 二进制和 darwin 测试编译产物已删除。验收准备使用的 Client CA、Client 私钥/证书、配置草稿和私有日志
保留在 WSL2 仓库外的 0700 目录中，文件权限 0600；临时证书有效期两天。
没有修改 Windows 安全策略、防火墙或 WSL 配置，没有开放公网端口。
准备阶段的三个提交已推送至本验收分支；没有合并 main、创建标签或发布 Release。

macOS 节点配置和凭据已导入既定私有目录，config.json 已按 connection.json
更新，保持原 run_id。连接目标和远端 darwin/arm64 已实测核对，A～E 无阻断。
剩余核心步骤为 F：提交运行中后台 Operation 并保存双流偏移 checkpoint，
停在检查点等待操作者只重启专用 GAM 服务，确认后继续验证恢复。

按[双设备操作手册](REMOTE_ACCEPTANCE.md)继续：

1. 执行 `prepare-restart`，保留独立 Operation 的原始身份和已消费双流偏移。
2. 到达检查点后停止执行，通知 macOS 操作者仅重启该专用服务，保持 Machine、
   工作区、状态目录和 worker 不变；重启记录保存在 Mac 受保护目录。
3. 操作者确认重启完成后执行 `verify-restart`，核对原始回执、双偏移续接及
   副作用一次；未确认前不释放待恢复命令、不提前验证 F 通过。
4. A～F 全部真实通过后补记双方环境和结果，再更新 GAM-12 / M4；如果查询
   结果为 unknown，保留原 ID 和事实，不自动重放。
