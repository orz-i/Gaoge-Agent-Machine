# 代码质量治理验收记录

日期：2026-12-02。起点：`206ab5262900e3ed50f7aec5e96c35c82a357d33`。
以下结果记录本次分段提交前工作树的实测，原始报告包含源码树内容哈希。
改动现已按领域分段提交；未推送、发布制品或修改 GitHub 保护分支设置。

## 已实施

- 工具链与依赖：最低声明升至 Go 1.26.0，发布与质量检查固定 Go 1.27.4；
  修补 OTel、两条 WebSocket 依赖链以及配套 x/net/x/sys/x/term。
- 治理设施：固定工具清单及校验和安装器、LF/EditorConfig、严格 lint 配置、
  gofumpt/goimports、脚本规则、jscpd 配置和跨平台 Go 统一入口。
- 核心 lint：处理生产与测试的关键错误、I/O 和资源关闭错误，保留有具体理由的
  局部设计例外；不按历史告警总数或新增差异放行核心规则。
- 热点：拆分全部 21 个复杂度超过 15 的生产函数；worker reservation、持久化、
  锁接管和执行按职责拆分，保留接管前后 token 校验、unknown 不重放与取消行为。
- CI：PR/main/merge queue/手动/每周检查，三平台原生 race、六目标构建、
  最低 Go 分支编译、源码与制品漏洞扫描、脚本与重复检查、真实服务及能力验收。
- 覆盖率：固定快速测试能力集、产品包共同插桩、记录跳过入口，同平台同工具链
  重测 PR 基准；直接比较 profile 语句计数比例，拒绝依赖舍入后的百分比。

## 本地验证

| 项目 | 结果与口径 |
| --- | --- |
| 固定工具安装 | 默认安装命令实测成功；下载资产 SHA-256、工具版本、子进程失败和环境恢复均验证。 |
| 严格 Go lint | Windows 全仓及 Linux/amd64、Darwin/arm64 交叉全仓均 **0 issues**，格式与配置校验通过；测试未整体排除。 |
| 复杂度 | 全平台生产源码（含治理工具）**0 个函数 >15**；原始最大值为 42。 |
| 脚本 | **8 个 Shell、13 个 PowerShell** 文件通过 ShellCheck/shfmt/PSScriptAnalyzer；构建脚本保留 PowerShell 5.1 兼容。 |
| 重复检测 | 生产 Go **0 clones、0.00%**；测试单独报告 5 组、100 重复行。Shell/PowerShell 无克隆。 |
| 快速测试 | Windows 原生 `-race` 通过：**764 pass 事件、0 fail、21 skip**，包含外部能力和辅助进程入口，完整清单写入报告。 |
| Linux 原生 | Rocky/WSL、实际 Go 1.27.4 的统一快速 race 通过：**90 顶层 pass、676 pass 事件、0 fail、17 skip**，产品覆盖率 **51.1%（1694/3313）**。 |
| 覆盖率 | Windows 最终原始 profile 产品语句计数 **58.2%（2289/3936）**，同命令重测治理前 `206ab52` 基准 **39.3%（1461/3715）**；不同于调研时包内插桩 39.0%。 |
| 真实服务入口 | `go run ./tools/quality acceptance` 通过，三个指定顶层测试均实际 pass，另存服务进程覆盖数据。 |
| Edge + service | Edge 158.0.4370.45 与重建服务执行全仓 race：**142 顶层 pass、730 pass 事件、0 fail、14 skip**。见安全记录。 |
| 模块完整性/整洁性 | `go mod verify`、`go mod tidy -diff` 通过。 |
| 漏洞 | Go 1.27.4 下 Windows 全仓源码与新构建原生制品均 **0 发现**；Linux/Darwin 交叉源扫描及代表制品扫描也通过。 |
| 制品 | Linux/macOS/Windows × amd64/arm64 六目标重新构建通过，编译器均为 Go 1.27.4，保存构建信息与 SHA-256；六个制品逐一 binary 漏洞扫描均为 0 发现。 |
| 门禁失效场景 | 子进程非零、空/损坏测试流、缺失/skip 指定验收、工具版本错误和校验和错误均阻断；能力环境缺失也返回非零。 |
| 行为审查 | 独立复核锁、token、receipt 发布顺序、unknown、终端帧/排空/lease、HTTP 断连和退出清理，未发现可确认的相对基准回归。 |
| 完整统一入口 | `QUALITY_BASE_REF=HEAD go run ./tools/quality check`（当时 HEAD 为 `206ab52`）最终退出码 **0**；涵盖严格 lint、脚本、精确覆盖率比较、六目标构建、重复、模块与源码/制品安全检查。 |

Windows 默认报告在 `.cache/quality/reports`。依赖与 Edge/真实服务专项证据保存在
`C:/Users/mouta/AppData/Local/Temp/opencode/gam-dependency-security-20261202`；
脚本工具与发布入口验证证据在
`C:/Users/mouta/AppData/Local/Temp/opencode/gam-governance-tools`。
报告中的 SHA 仍为起点提交，`vcs.modified=true`；源码树哈希用于区分未提交改动。
Linux 独立报告在 `/root/.cache/gam-security-linux-20261202-product`。
主线收尾后 Linux/Darwin 交叉 lint 均通过（包括治理工具），报告为
`.cache/quality/reports/lint-linux.json`、`lint-darwin.json`。
服务入口收尾后的独立报告在 `.cache/quality/final-service-reports`：三个指定顶层测试
均通过，0 fail、0 skip；保留带插桩服务的覆盖数据。

## 分段提交

| 提交 | 范围 |
| --- | --- |
| `0e4c4a7` | LF、EditorConfig 和纯 Go 格式化；登记到 `.git-blame-ignore-revs`。 |
| `e4de4ee` | 修补 Go 工具链及依赖。 |
| `6145f25` | Operation、文件、进程及平台资源生命周期。 |
| `1830894` | Guest 终端协议及 Windows ConPTY 生命周期。 |
| `03259c9` | Docker、浏览器及桌面能力。 |
| `9735d95` | HTTP 服务、客户端、流协议及集成测试夹具。 |
| `ce03fb4` | CLI 命令拆分、退出码及清理错误。 |
| `200bc9f` | 固定工具安装器、Shell/PowerShell 门禁和构建脚本。 |
| `51f5083` | 统一 Go 质量入口、严格配置、覆盖率比较及 CI。 |

文档和验收记录在上述代码提交之后单独提交。前七段代码均从暂存区导出的独立源码
快照完成相应编译或 race 检查；脚本与质量工具段也分别从暂存快照通过门禁及工具测试。
原始报告保留提交前的 SHA 与 `vcs.modified=true`，后续运行按实际提交重新生成元数据。

## 必须保留的边界

Docker Desktop Linux Engine 当前未运行，真实 Docker/guest/desktop 验收尚未在本机
完成；也没有第二台物理设备。macOS 原生运行需由 CI/对应设备完成。
Linux 原生漏洞数据库补扫遇到官方数据库 TLS 超时并返回失败，未将该次运行记为
零漏洞；Windows 发起的 Linux/Darwin 交叉源码扫描成功结果另行保存。
这些都不能用交叉构建或 capability skip 代替。CI 配置已写入仓库，尚未在 GitHub
远端执行；管理员需将 `Quality / gate` 设置为 required check。

扩展 gosec/revive 等规则的分诊、新增逻辑 80% 变更覆盖率、跨进程 worker/guest 完整
覆盖数据回收尚未作为阻断门禁。当前阻断范围及必要例外见 [质量检查指南](QUALITY.md)，
依赖版本、扫描限制及专项验收见 [安全基线](DEPENDENCY_SECURITY.md)。
