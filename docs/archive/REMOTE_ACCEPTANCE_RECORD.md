# GAM-12 双设备验收记录

日期：2026-11-29。结论：Windows / WSL2 → 独立 macOS 物理设备的 A～F
核心验收全部实际通过，包括操作者执行专用服务重启后的原 Operation 恢复。
GAM-12 已完成，M4 在既定初始能力范围内收口；G 反向验收未执行，不作为出口前置。

## 基线与环境

拉取远端后 `origin/main` 仍为 `6b385f636ff5c25e43966d91f983aa124d9db638`，
与起始基线一致。实际远端被测版本为 v0.3.0-rc.2；M4 收口后的候选源码版本
为 v0.3.0-rc.3，未创建版本标签或发布 Release。
工作分支为 `acceptance/gam12-two-device`。
本轮实际核心验收的 Client Commit 为 `df882a0`，外部节点入口来自 `eabe290`。
重启检查点及恢复验收的 Client Commit 为 `0a33444`，入口代码保持一致。
macOS 操作者核对服务端构建时的干净 checkout 及构建记录，实际被测 Server
Commit 为 `6b385f636ff5c25e43966d91f983aa124d9db638`，版本为 v0.3.0-rc.2。

| 环境 | 本轮核对结果 |
|---|---|
| Windows | Windows 11 Pro，build 26200，amd64 |
| WSL | WSL2，Rocky Linux 9.7，Linux x86_64，mirrored 网络模式 |
| 执行工具链 | WSL Go 1.26.0 linux/amd64，Git 2.47.3，OpenSSL 3.5.1 |
| Windows 工具链 | Go 1.26.7 windows/amd64，Git 2.55.0；不用于原生 Backend 验收 |
| WSL 依赖 | bash、curl、Python 3、Docker CLI 可用；未验证 Docker Engine/镜像 |
| CGO | gcc 缺失，CGO_ENABLED=0；本轮没有执行 race detector |
| 私有链路 | 使用操作者提供的非回环私有地址，目标与 connection.json 一致；WSL2 实际连通 macOS 专用服务 |
| macOS | 独立物理设备；macOS 27.2.1、Darwin / arm64、Go 1.27.1 |

实际拓扑 A：Windows / WSL2 Linux Go Client → 已授权私有网络 → macOS GAM
Server → 专用 Local Machine 工作区。两端位于独立物理设备；服务端 CA 和
Token 通过操作者的 LocalSend 渠道接收，客户端仅回传 CA 公共证书，各端
私钥留在生成设备。未启动反向 WSL2 监听服务。

## 验收矩阵

以下本机回归列保留入口准备阶段的验证事实；双设备列来自本轮外部节点
`core`、`prepare-restart`、`verify-restart` 实际执行及其后的只读回执/输出核对。

| 项目 | 入口本机回归 | 真实双设备状态 |
|---|---|---|
| A 连接与认证 | TLS 1.3、受信客户端、错误 Token、错误客户端 CA、错误服务端 CA 均按预期 | 通过：真实私有连接，TLS 1.3 与 SAN 校验，mTLS，错误 Token 返回 401，不可信客户端/服务端证书均拒绝 |
| B Machine / Workspace / File | 能力与工作区发现、建目录、上传下载一致、查询及清理通过 | 通过：专用 Local Machine 的能力/工作区发现、目录、上传下载一致、查询和测试文件清理 |
| C Durable Operation | 远端 Linux/amd64；ExitCode=7；重复提交去重；冲突 409；取消 ExitCode=-1；原回执保持一致 | 通过：远端 darwin/arm64，failed/7，相同请求去重，不同请求 409，cancelled/-1，完整原始回执一致，副作用一次 |
| D SSE 断线恢复 | stdout/stderr 均在断开前产生；新 Client 使用两个已消费偏移续接；完整输出一致；副作用一次 | 通过：新 Client 使用 stdout/stderr 两个消费偏移续接，完整输出无丢失/重复，Operation 未重新派发 |
| E WebSocket PTY | 输入、resize 到 31×91、真实退出码；断开后的测试 PID 不存在，延迟文件未生成 | 通过：交互输入、31×91 尺寸、exit=0，断开后 PID 已不存在，取消及 PTY 均无延迟副作用 |
| F Server 重启恢复 | 独立 Operation 实际运行后重启专用本机服务；AcceptedAt/Generation 保持；双偏移续接；副作用一次 | 通过：操作者确认 Mac 专用服务已重启；查询原 ID 仍为 running，AcceptedAt/Generation 一致；去重、双偏移续接、failed/7 和副作用一次均通过 |
| G 可选反向 | 未执行 | 未确认 macOS → WSL2 私有地址可达性 |

真实核心验收没有发现新的产品执行缺陷。没有修改 Core、Server、Client 协议
或 Windows 构建约束；GAM-12 / M4 完成状态依据本轮真实双物理设备证据更新。

## 已提交修改及验证

- `585850e`：固定 shell 脚本以 LF 检出，并区分 Docker 节点与双设备入口。
  实际复现了 Windows `core.autocrlf=true` 检出 CRLF 后，WSL `sh -n`
  对现有验收脚本报语法错误。加入 `.gitattributes`，当前 shell 文件全部为 LF，
  源码逻辑保持不变。
- `eabe290`：增加 opt-in 外部节点验收、三阶段脚本和操作手册；复用原文件/
  PTY/SSE 测试函数。运行时配置、凭据、checkpoint 和完整日志位于仓库外。
  准备阶段仅输出 PREPARED，服务重启由远端操作者执行并确认。
- `0a33444`：记录真实 Windows / WSL2 → macOS 的 A～E 核心验收结果。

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

F 阶段使用独立 Operation，在观察到真实 stdout/stderr 和 running 回执后
保存 checkpoint 并停止执行。操作者确认专用 Mac 服务重启后，先只读查询原 ID，
确认 Machine、AcceptedAt 和 Generation 未变且仍为 running，再显式执行
`GAM_REMOTE_RESTART_CONFIRMED=1 sh scripts/verify-remote-acceptance.sh verify-restart`。
重复提交相同请求返回原身份，按两个已消费偏移续接完整输出，最终为 failed/7，
`count` 副作用文件内容仍仅一个 `x`。测试随后逐项删除本轮文件及空目录。
额外只读核对确认保存的终态回执与服务端原回执完全一致，两个输出均完整，
四个本轮 Operation 全部终态，整个验收子目录已不存在。

收口候选 v0.3.0-rc.3 另外通过 WSL2 版本输出、CGO_ENABLED=0 全包测试
（设置原生稳定 GAM_SERVER_BINARY，实际运行本机服务及重启 fixture）、
go vet 和所有 shell 语法检查。未重新执行已通过的远端有副作用验收，
也未将本机 fixture 视为新增跨设备证据。race / Browser / Desktop / Docker
环境限制保持上述记录，不宣称本轮覆盖了未执行项。

远端服务于 2026-11-29 14:09:42 UTC 完成重启。macOS 操作者核对专用
Server 进程身份，仅发送 SIGTERM 并重新启动，确认进程身份变化及监听恢复；
工作区、Operation 状态和证书保持不变，未向独立 Worker 发送终止信号。
客户端使用重启后的原始执行事实完成恢复验证。v1 API 本身不提供 Server PID，
未宣称由客户端自动测得进程身份变化。没有自动重放 unknown Operation，
也未从客户端发起服务重启、设备重启或其他业务服务操作。

未设置完整外部配置时，脚本失败并将详细日志保留在私有配置目录，没有发起
未知目标连接。新提交使用 GitHub noreply 身份；提交前检查新增 diff 中的
本地身份、绝对工作路径、真实私有地址、私钥材料和常见凭据形式，未发现泄漏。

## RC3 合并准入复核

macOS 原生回归发现 Chromium 退出后的临时 Profile 删除竞争，修复提交
`736ea6e`：空闲浏览器优先正常退出，活跃操作仍可取消，并对短暂目录删除
冲突作有界重试，保留持续清理失败。真实 Chromium SDK 与 HTTP Service 各
连续 5 轮 Race 测试通过。另修复 Linux 已编译集成测试的工作目录（`6f5153b`），
使新增凭据路径检查在容器 fixture 中保持原语义。

修复后完整 `scripts/verify-v03.sh` 通过：macOS ARM64 全包 Race 测试、Go Vet、
真实 Chromium 与 Docker Desktop、Linux ARM64 服务/重启 fixture、跨网络节点
验收。此次 RC3 本地回归不重复先前 RC2 的真实双物理设备有副作用验收。

## 资源与下一步

本机 fixture 创建的服务、PTY、Operation 和临时目录已回收，未留下本轮本机 GAM
服务进程；本轮临时 Linux 二进制和 darwin 测试编译产物已删除。验收准备使用的
Client CA、Client 私钥/证书、配置和私有证据
保留在 WSL2 仓库外的 0700 目录中，文件权限 0600；临时证书有效期两天。
没有修改 Windows 安全策略、防火墙或 WSL 配置，没有开放公网端口。
准备阶段的三个提交已推送至本验收分支；没有合并 main、创建标签或发布 Release。

macOS 节点配置和凭据已导入既定私有目录，config.json 已按 connection.json
更新，保持原 run_id。连接目标和远端 darwin/arm64 已实测核对，A～F 无剩余阻断。
Mac 操作者在退役前确认四个 Operation 全部终态（failed 2、succeeded 1、
cancelled 1），没有活跃 Worker，专用工作区为空。随后正常停止专用 Server，
核对监听关闭，清理本轮专用工作区、状态目录、二进制、临时证书和私钥、Token、
日志及匹配的客户端 CA 接收副本。客户端凭据和私有证据由 Windows 操作者管理，
保留状态不影响本轮执行事实的验收结论。

后续交接：

1. v0.3.0-rc.3 候选源码在原 Core / Server / Client 基础上增加外部验收入口、
   LF 检出规则和完成记录；保留本轮实际双设备被测 Server v0.3.0-rc.2 的准确归属。
2. 可选拓扑 B、Windows Native Backend、通用桌面 viewer 及 M5 集成均未在
   本轮实施。M4 收口不扩展 Browser/Desktop 的原初始能力承诺。
