# 代码质量治理验收记录

日期：2026-12-02。起点：`206ab5262900e3ed50f7aec5e96c35c82a357d33`。
以下“本地验证”表记录本次分段提交前工作树的实测，原始报告包含源码树内容哈希；
提交后重新运行的结果见“续接本地补验”。
本地验收收尾时，改动已按领域分段提交，尚未推送；未发布制品或修改 GitHub 保护分支设置。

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

## 续接本地补验（2026-12-02，`e9c14ec`）

接续时实际状态与交接一致：`main`、工作区干净，HEAD 为
`e9c14ec4b72ee5f9d4c1cfb42855c06504f3c841`，领先本地 `origin/main` 10 个提交。
本节 Windows 完整 `check`、Docker 专项、Linux 服务和 Linux 安全扫描均针对这一干净提交完成；
之后才更新本文和安全记录；截至该次本地补验结束，未推送、发布、部署或修改远端设置。

| 补验 | 实测结果 |
| --- | --- |
| Windows 完整统一入口 | 显式 `QUALITY_BASE_REF=206ab5262900e3ed50f7aec5e96c35c82a357d33 go run ./tools/quality check`，退出码 **0**；严格 lint、脚本、race、覆盖率比较、六目标构建、重复、模块和原生源码/二进制安全检查全部完成。 |
| Windows 测试与覆盖率 | **156 顶层 pass、764 pass 事件、0 fail、21 skip**；产品覆盖率 **2289/3936（58.2%）**。本轮重测原始基准为 **1462/3715（39.4%）**，精确比例比较通过。 |
| Linux 原生严格 lint | Rocky/WSL2、实际 Go 1.27.4 构建的 golangci-lint 2.14.0；配置校验和全仓检查均退出 **0**，**0 issues**，补齐上一轮原生报告中工具临时告警的成功结果。 |
| Linux 真实服务 | `go run ./tools/quality acceptance` 退出 **0**；`TestServerProcess`、`TestRemoteService`、`TestRemoteAcceptanceFixture` 三个指定顶层测试均为 **exact pass，0 fail、0 skip**。保留带覆盖率插桩服务及独立 counters。 |
| Linux 浏览器与服务 | 复用本轮重建服务及原生 Chrome **145.0.7632.159**，`go test -race -count=1 -timeout=240s -json -run='^(TestBrowserAcceptance\|TestBrowserService)$' ./machine ./integration` 退出 **0**，两个指定顶层测试均为 **exact pass，0 fail、0 skip**。 |
| Linux 原生源码漏洞扫描 | 实际 Go 1.27.4 驱动、同版本构建的 govulncheck 1.10.0；直连仍因官方数据库 TLS 超时退出 **1**，随后仅通过已有进程级代理复验，**8 个根包、32 个模块及 Go 1.27.4 标准库均完成分析，零发现、退出 0**。TLS 校验保持开启，失败与成功分目录保存，见安全记录。 |
| Docker/guest/desktop/本机远程节点专项 | 正常启动现有 Docker Desktop 后，原生 Windows race 的 **11 个指定顶层测试、13 个 pass 事件全部通过，0 fail、0 skip、0 缺失**；包括 9 项 machine Docker 能力、`TestDesktopService` 和 `TestRemoteDockerNode`。三组真实验收子进程均退出 **0**。 |
| 完整统一能力入口 | `go run ./tools/quality capabilities` 退出 **0**；重建独立 guest/desktop 镜像、真实服务及 Edge **158.0.4370.45** 组合验收，**17 个指定顶层入口全部 exact pass**。同时通过脚本中的容器内 Linux 服务集成和宿主强制终止/重启去重验收。 |

本轮覆盖率基准比上一轮 `1461/3715` 多覆盖 1 条语句；两份原始 profile 的代码块集合
和语句数完全相同，唯一覆盖差异为原始 `operation_worker_windows.go:210.4,211.1`
的等待时长裁剪分支。本轮结果未覆盖旧报告，也未刷新基线或使用舍入百分比放行。
快速测试中的 21 项 skip 仍完整列出，未算作能力验收通过；服务/浏览器专项没有 skip。
本轮新建六目标制品均再次核对 SHA-256 与 Go 1.27.4 构建信息；本轮统一安全入口
复扫的是新原生制品，上轮六目标逐一 binary 扫描证据仍独立保留。

Docker 启动前 `docker version/info` 均因缺少 `dockerDesktopLinuxEngine` 管道退出 **1**；
`docker desktop start --timeout 120` 退出 **0**，随后 version/info/status 均退出 **0**。
实测 Docker Desktop **4.98.0 (245422)**、CLI/Engine **29.9.2**，Linux/amd64。
专项使用当前源码和独立临时镜像，无镜像拉取；结束后无容器，原有 **15 个镜像和
10 个卷**保留，临时标签已清理，Docker Desktop 保持运行。
专项临时证据包装器曾因 `VoidTaskResult` 污染聚合值误报退出 1，原文件保留；
保存的实际子进程退出码全部为 0，独立复核原始 JSON 和清理边界亦退出 0，
最终 `FINAL-RESULT.json` 为 `passed=true`，不以原包装器的误报聚合值替代真实结果。

完整 `capabilities` 于 18:05:40–18:08:38（UTC+8）执行；启动时只有本文和安全记录
两份文档修改，metadata 如实记录 dirty，产品代码、模块和质量配置未变。
宿主全仓 race 为 **173 顶层 pass、783 pass 事件、0 fail、4 skip**；skip 分别为
物理设备入口 `TestRemoteAcceptance`、两个 Windows 辅助进程入口，以及宿主阶段
未配置的 `TestRemoteDockerNode`。最后一项随后在独立远程 Docker 节点入口
**实际 pass（1 顶层 pass、0 fail、0 skip）**，因此不是用 skip 满足指定能力要求。
容器内 Linux 集成步骤使用 CGO 关闭的测试二进制，其成功不另记为原生 race。
完整入口的容器、镜像和卷前后快照均一致，临时验收资源已清理。

补验证据目录：

- Windows：`.cache/quality/resume-20261202-windows-check-175746`，含统一入口日志、
  `validation-summary.json`、原始 profile 和 `historical-base-profile-comparison.json`。
- Linux 服务/浏览器：`/root/.cache/gam-quality-resume-20261202-linux-service-175517`，
  含原始测试 JSON、exact pass 复核结果、构建信息、退出码和独立服务 counters。
- Linux 原生 lint：`/root/.cache/gam-quality-resume-20261202-linux-lint-175655`。
- Linux 原生安全：`/root/.cache/gam-quality-resume-20261202-095447-sOxkkT/security`，
  含两次扫描、工具链预检、数据库 metadata 和证据校验清单。
- Docker 专项：`C:/Users/mouta/AppData/Local/Temp/opencode/gam-quality-resume-20261202-docker-20261202-175504`，
  含 `REPORT.md`、`FINAL-RESULT.json`、真实命令/退出码、三组原始事件和资源保留清单。
- 完整能力入口：`.cache/quality/resume-20261202-capabilities-180539`，含完整日志、
  `main-verification-summary.json`、资源前后快照和 `capabilities-349284545/` 下两组
  原始 JSON/汇总；独立复核了全部 17 项 exact pass 及资源保留边界。

## 必须保留的边界

本机 Docker/guest/desktop、本机远程 Docker 节点专项及完整统一能力入口已经完成；仍没有第二台物理
设备，本机容器不能替代物理双设备验收。macOS 原生运行需由 CI/对应设备完成。
Linux 原生漏洞数据库直连仍超时，历史及本轮直连失败均保留；本轮通过已有代理取得
完整原生扫描成功结果，复现依赖该代理或其他已验证通路，不能将直连记为通过。
这些都不能用交叉构建或 capability skip 代替。CI 配置已写入仓库，尚未在 GitHub
远端执行；管理员需将 `Quality / gate` 设置为 required check。
macOS 原生运行、第二台物理设备，以及正式制品/镜像和实际部署后的重新验收仍未完成；
本轮仅产生临时验收制品，没有替换 `dist/` 或既有部署。正式发布、部署和远端保护设置
继续等待后续明确指令；提交与推送状态以 Git 记录为准。

扩展 gosec/revive 等规则的分诊、新增逻辑 80% 变更覆盖率、跨进程 worker/guest 完整
覆盖数据回收尚未作为阻断门禁。当前阻断范围及必要例外见 [质量检查指南](QUALITY.md)，
依赖版本、扫描限制及专项验收见 [安全基线](DEPENDENCY_SECURITY.md)。

本地补验结束时的交接快照（文档提交/推送前）：HEAD 为 `e9c14ec`，相对本地 `origin/main` 领先 10 个提交；
仅本文与 `docs/DEPENDENCY_SECURITY.md` 有未提交的验收记录更新，没有产品代码修改。
本轮两个子 agent 和所有验收子进程均已结束，Docker Desktop 有意保持运行。
macOS 原生/物理设备证据仍待补齐；CI 结果以远端实际运行记录为准，required check 设置及正式发版事项按后续指令执行。
