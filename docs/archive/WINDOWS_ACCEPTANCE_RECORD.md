# GAM-20 Windows 原生验收记录

日期：2026-12-02。验收分支：`m6/gam-20-acceptance`，起始提交 `241b318`。
结论：GAM-20 在本轮单机原生范围内验收通过。
本记录区分原生 Windows、本机 Linux Guest、WSL2 回归和真实双物理设备。
2026-12-02 用户确认没有第二台设备，本轮收口范围调整为 Windows 原生完整
端到端、本机 mTLS A～F 与计划任务实际启停及恢复；双物理设备验证列为后续
补充，不阻塞 GAM-20。本轮不创建 v0.4 标签或正式 Release。

## 环境与证据

| 项目 | 本轮环境 |
|---|---|
| Windows | 原生 Windows 11，build 26200，amd64 |
| Go | Go 1.26.7 windows/amd64 |
| PowerShell | 7.6.10；验收脚本要求 7.4 或更新版本 |
| Race detector | `CGO_ENABLED=1`，LLVM-MinGW |
| Docker | Docker Desktop，Linux/amd64 Engine 29.9.2 |
| 镜像基线 | 预先存在的 `node:24-bookworm-slim`、`postgres:16-alpine`；测试 Guest 从本轮源码构建 |
| Browser | 本机 Edge / Chrome，专用临时 profile |

完整测试日志和环境记录保留在仓库外的本轮验收目录，不提交 Token、私钥、
真实私有 endpoint、Operation checkpoint 或含本地路径的回执。

## 验收矩阵

| 检查 | 当前事实 |
|---|---|
| Windows `go vet ./...` | 通过 |
| Windows `go test -race -count=1 ./...` | 通过；本次基础运行未配置服务或 Docker/Browser 测试入口，不计为完整能力验收 |
| Windows Server 本机 A～F 夹具 | 设置稳定 `GAM_SERVER_BINARY` 后，以 `-race` 实际通过 |
| 原生 Windows v0.1～v0.3 PowerShell 等价入口 | `verify-v01.ps1` 与 `verify-v03.ps1`（包含 v0.2 和 remote-node）全部实际通过；已配置原生稳定服务二进制、Docker 镜像、Edge 和 Desktop Guest，全包 race 通过 |
| Chrome 定向回归 | SDK Browser、HTTP Browser Service、owner 强杀回收及控制台关闭清理均以 `-race` 通过；控制台关闭后服务 73ms 退出 |
| 计划任务实际宿主 | 25 项检查全部通过：真实注册、手动启动、停止、重启、Operation 恢复、stdout 偏移续读、去重和取消进程树；登录触发器仅核对定义，不注销或重新登录用户 |
| Linux / WSL2 与交叉编译回归 | Rocky Linux 9.7 的 vet、全包 race、真实 Linux 服务/mTLS/A～F 夹具通过；darwin/linux amd64/arm64、windows/arm64 的 vet、服务构建和全包测试编译链接通过，交叉产物未执行 |
| 独立物理 Client → Windows Server A～F | 未执行；按本轮范围调整列为后续补充，不计为已通过，也不阻塞收口 |

本机 A～F 的实际覆盖：TLS 1.3、mTLS 与 Bearer Token 正反认证，Machine /
Workspace 发现，文件读写和清理，Windows/amd64 执行环境，failed/7 原始回执，
稳定 ID 去重与 409 冲突，stdout/stderr 双偏移 SSE 续接，副作用一次，取消
cancelled/-1，PTY 输入、resize、退出和断开后进程回收，以及专用服务重启后
原 Operation 的 AcceptedAt / generation 不变。`2d77e66` 补齐 Windows PTY
实际 PID 的记录和回收核查，不再只检查延迟文件未产生。

PowerShell 等价入口的实际覆盖：本机 CLI 跨进程提交/查询/取消/输出，副作用
一次与冲突拒绝，Docker 容器 Machine 生命周期、持久卷、文件及持久 Operation，
本机与 Guest PTY，Windows 原生 `gam serve` 的服务重启恢复、SSE 双流续接，
真实 Edge 页面操作及 profile 回收，Linux Desktop Guest 的 PNG、click/type/key、
控制权转移和令牌失效，私有 Docker 节点的 mTLS、文件、PTY 与 Linux Operation。
另以 `Stop-Process` 实际强杀服务，重启后原 Operation 继续，原接收时间不变、
输出完整、去重且副作用一次。Windows 全量能力验收使用 `-race`；容器内 Linux
编译测试未配置的 Browser/Desktop/Docker 能力按环境跳过，不记作该容器的通过项。

原生入口可重现为（PowerShell 7.4+，先准备所需的可信基础镜像和本机浏览器）：

```powershell
pwsh -NoProfile -File .\scripts\verify-v01.ps1
$env:GAM_BROWSER_EXECUTABLE = "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
pwsh -NoProfile -File .\scripts\verify-v03.ps1
```

验收源码包含 `2d77e66`（PTY 进程回收）、`0a7c41d`（浏览器清理修正和终端回归
测试）及 `56c76c9`（PowerShell 验收脚本修正）。跨平台检查期间未提交的同一批
源码保持一致，随后提交；不把更换提交引用解释为又执行了一轮原生平台测试。

## 本轮修正

- Windows 浏览器 owner 被强杀后，profile 删除可能暂时返回 `Access is denied`；
  将其纳入现有两秒有界重试，持续错误仍返回失败。
- 浏览器 owner 清理测试改用 JSON 传递 PID 和含空格的 profile 路径，避免 `%s`
  截断路径后错误地通过清理检查；增加超时及错误路径回收。
- 终端回归补齐 Ctrl+C 初始状态、失败、panic、并发恢复及分块 VT 输入过滤；
  Edge 浏览器和关键终端场景的 `-race -count=3` 通过。
- 验收脚本复用既有 Guest 构建函数，原始 stdin 使用字节流而非 PowerShell 数字行，
  Token 使用密码学随机数，并正确传播子进程失败、恢复环境变量和清理专用资源。

## 未执行范围与清理

Windows 10、Windows/arm64 实机、macOS 原生及真实注销再登录仍未执行。
GAM-20 原始验收未覆盖外层 Job 约束；本轮后续只补测下述两种 Job 配置，不能
推广为对所有 Job 嵌套/脱离组合的结论。arm64 和 macOS 的交叉编译不计作原生运行。
本记录冻结于 GAM-20 验收时；当时 TLS 私钥 ACL 与 GAM-21 尚未覆盖。后续 M6
收口补上 TLS 私钥私有性检查及正反测试，并实测 Windows Operation 迟到 worker
与同 ID 新预留、普通/nested Job 关闭的观察结果，详见[规划收口记录](../PLAN.md)。
GAM-21 只读评估见[Windows 桌面评估](WINDOWS_DESKTOP_EVALUATION.md)。ReFS 128 位
文件身份等平台补测仍未完成，不属于本轮 GAM-20 阻塞项。

本轮 PowerShell 入口创建的临时 Guest 标签、容器、卷和临时状态按各自 finally
清理；既有 `gam-w19:guest` / `gam-w19:desktop` 镜像不属于本轮资源，予以保留。
收尾独立检查确认三个本轮镜像标签均已移除、没有剩余容器、测试计划任务已注销，
五个 PowerShell 验收脚本解析和 `git diff --check` 通过。

计划任务在独立临时注册项中执行，原宿主退出后 worker 仍存活，同一任务重启后
原 Operation 保持 running，AcceptedAt 不变，完成后启动和副作用计数均为 1。
实际取消返回 cancelled/-1，父子进程均退出，心跳停止，再次取消保持原终态。
服务和 worker 的 `IsProcessInJob` 均为 1；该计划任务宿主上的实际停止不会杀死
已脱离的 worker，不推断所有外层 Job 都允许脱离。M6 收尾另测当前 Job 不允许
breakaway 及 inner 允许 / outer 禁止的 nested Job；两者都可接受 Operation，关闭
Job 后查询为 `unknown`，重复提交不重放。测试任务、进程、监听和运行时
文件均已清理，独立复查通过。没有重新登录、重启设备或改动其他用户任务。

## 后续双设备补验

本轮没有第二台物理设备，未执行独立 Client → Windows Server 验证，不作为本轮
收口前置。未来具备设备时，可按[双设备手册](REMOTE_ACCEPTANCE.md)使用
`expected_os=windows`、实际架构、新的 `run_id` 和有效凭据执行三阶段补验。
2026-11-29 的 [GAM-12 记录](REMOTE_ACCEPTANCE_RECORD.md)验证的是 macOS
Server；本轮 WSL2、Docker 和回环 mTLS 的结果均保留其实际拓扑，不记为双设备。
