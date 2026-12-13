# 代码质量检查

本地和 CI 使用 `go run ./tools/quality <command>`。工具版本统一记录在
`.quality-tools.json`，不依赖开发者全局安装的最新版。发布编译器固定为
Go 1.27.4；模块最低声明为 Go 1.26.0，最低受支持分支的兼容性任务使用已修补的
Go 1.26.11。OTel 1.47 和 gobwas/ws 1.5 要求 Go 1.26。

## 本地入口

从仓库根目录运行，工具安装需要 PowerShell 7.4+。Linux/macOS 也使用 `pwsh`。
安装器只安装所选的固定版本；Go 工具和下载的原生程序放在 `.cache/quality/bin`，
PSScriptAnalyzer 使用固定模块版本。

```sh
pwsh -NoProfile -File scripts/install-quality-tools.ps1
go run ./tools/quality check
```

| 命令 | 检查内容 |
| --- | --- |
| `fmt` | 统一受治理源码和配置的 CRLF 为 LF，执行 gofumpt/goimports |
| `lint` | LF、配置校验、全平台文件格式、当前平台严格 Go lint、actionlint |
| `scripts` | POSIX ShellCheck、shfmt、PSScriptAnalyzer |
| `test` | 固定能力集的原生 race 测试、产品覆盖率、测试与 skip 清单 |
| `acceptance` | 构建真实服务并执行跨进程 PTy、mTLS、本机远程 fixture；指定入口缺失或 skip 即失败 |
| `capabilities` | 复用真实 Docker/Browser/Desktop/远程节点验收，并核对指定顶层测试确实通过 |
| `build` | Linux/macOS/Windows × amd64/arm64 六目标构建、编译器核对、SHA-256 |
| `dup` | 全平台生产 Go 重复率为 0；测试、Shell、PowerShell 分别输出观察报告 |
| `security` | `go mod verify`、`go mod tidy -diff`、当前平台源扫描及重新构建制品的 govulncheck 二进制扫描 |
| `versions` | 校验实际 Go 工具和 jscpd 版本 |
| `check` | 顺序执行 lint/scripts/test/build/dup/security，任一步失败即返回非零；真实服务/外部能力验收单独运行 |

`fmt` 会修改文件，其他检查不会自动修复或刷新债务。脚本格式化使用
`shfmt -i 2 -ci`，自动格式化 Go 后仍需检查脚本。PowerShell 构建入口继续兼容
Windows PowerShell 5.1；治理工具入口需要 PowerShell 7.4+。

报告默认写入 `.cache/quality/reports`，可用 `QUALITY_REPORT_DIR` 指定其他目录。
报告包含源码 Git SHA、工作区状态、源码树内容哈希、工具版本和 lint 配置哈希。
六目标制品有独立的构建信息及哈希清单；交叉构建不能代替目标系统原生验收。

## 核心规则与例外

`.golangci.yml` 显式启用正确性和生命周期规则，包括 `errcheck` 的显式丢弃错误、
类型断言检查，以及 `gocyclo` 的生产函数复杂度上限 15。测试代码仍检查错误返回值、
编译、类型和其他正确性问题，仅不应用生产函数复杂度门槛。当前核心规则没有按告警
总数放行的历史基线；必须全量通过。

重要写入、同步和发布错误应向调用方返回或合并。失败路径的资源回收、已经消费完的
只读句柄关闭、诊断输出等如需保留 best effort，使用窄范围的
`//nolint:<规则> // 具体原因`。`nolintlint` 强制指定规则、给出解释并拒绝无效豁免。
不能用 `_ = f()` 或排除整个测试目录代替错误处理。

扩展规则（例如 gosec 的信任边界、认知复杂度、导出 API 文档和 SDK 枚举穷尽性）
需要按原调研报告继续分诊，不把所有命中自动当作已确认缺陷或核心检查通过的前提。
新增阻断规则时必须记录实际适用范围与必要例外。生产 jscpd 使用原调研相同的
100 tokens、10 行、weak 模式，扫描完整源码集合，包含所有平台；不通过增大分母
或只扫描修改文件隐藏克隆。
扫描覆盖新增加的顶层源码目录；对超出显式 10 MiB/100000 行限制的生产文件，
预检直接失败，不允许 jscpd 静默跳过它们。

## 测试和覆盖率口径

快速测试固定使用 Go 1.27.4、`-race -count=1 -covermode=atomic`，每包超时 180 秒。
它清空继承的 `GAM_*` 能力开关，强制 `CGO_ENABLED=1`，缺少 C 编译器直接失败，
不回退普通测试。产品包通过 `-coverpkg` 共同插桩，治理工具代码不计入产品覆盖率，
但其测试仍执行。完整事件保存在 `tests.jsonl`，通过/失败计数和每个跳过入口保存在
`tests-summary.json`。这与调研报告中的包内插桩 39.0% 不是同一口径。

PR 和 merge queue 在同一 runner 上以同一个已修补编译器、相同命令重新测试基准提交，
要求快速测试总覆盖率不下降。比较直接使用 profile 的已覆盖/总语句数，合并同一代码块的
多包计数，并以精确比例判断；50.00% 降到 49.99% 也不能因显示舍入而放行。可本地复现：

```sh
QUALITY_BASE_REF=origin/main go run ./tools/quality test
```

```powershell
$env:QUALITY_BASE_REF = 'origin/main'
go run ./tools/quality test
Remove-Item Env:QUALITY_BASE_REF
```

入口创建临时 detached worktree，读取基准，不修改当前分支。基准 ref 无法解析、测试
失败、覆盖率缺失或损坏都会阻断；不会自动建立一个较低的新基线。对比报告以 `base-`
开头。无基准的主分支/定时运行保留实际结果。

覆盖率总数不能替代关键行为断言。worker 锁交接、去重冲突、unknown 不重放、进程树
取消、路径边界、TLS/ACL 和终端断连仍由专项测试验证。新增逻辑的 80% 变更覆盖率
暂不作为门禁；跨进程与 guest/worker 的计数回收稳定前，不将其与快速测试数据混合。

## CI 与验收

`.github/workflows/quality.yml` 覆盖 pull request、main push、merge group、手动和每周
定时运行。所有第三方 Action 固定到 commit；依赖和 Action 更新由 Dependabot 提交
供审查。CI 保存 lint JSON、测试事件、skip 清单、覆盖率、扫描文本及构建信息。

Windows/Linux 执行严格 lint、脚本、重复检查和漏洞扫描；Windows/Linux/macOS 执行
原生 race；另有 Go 1.26 兼容性检查和六目标构建。服务任务构建带覆盖率插桩的真实
CLI，运行跨进程 WebSocket/PTy、mTLS 和本机远程 fixture，独立保留 `GOCOVERDIR`。
强制终止的子进程可能没有完整写出 counters，该数据不并入快速测试门槛。

各类 CI 事件还会在具备 Docker 和浏览器的 Linux runner 运行现有
`verify-v03.sh`，预检真实浏览器与桌面镜像，复用 Docker/Browser/Desktop/远程节点
验收。保存原始测试 JSON，并要求每个指定顶层测试的 pass 事件；缺失、skip 或能力
环境缺失即失败。常规测试允许报告 capability skip；物理双设备验收
继续使用[双设备验收手册](archive/REMOTE_ACCEPTANCE.md)的显式设备流程，发版前保存实际结果。

合并汇总检查 `Quality / gate` 对失败、取消和非预期 skipped 都返回失败。
仓库管理员应将它设为受保护分支和 merge queue 的 required check。workflow 文件
无法自行开启 GitHub 分支保护；本次代码改动不修改远端仓库设置。

govulncheck 使用文本模式：可达 finding 和加载/网络错误都会返回失败。不能换成只看
JSON/SARIF 进程状态的实现，因为机器报告模式可能在发现漏洞时返回 0。漏洞数据库
随时间更新，每周扫描即使依赖未变也会重新验收。

入口解析固定工具链的实际 GOROOT，并把其 bin 放在所有子进程 PATH 的首位。
这是为了避免分析器以 `GO111MODULE=off` 探测版本时绕过模块工具链选择，拿较旧的
PATH Go 分析新版标准库。成功设置 `GOTOOLCHAIN` 不能替代实际驱动版本的一致性。
每次检查先在关闭模块工具链选择的模式核对实际 Go 版本，结果保存为
`go-driver-version.txt`，版本不符即失败。

## 实施记录

初始数据及规则取舍保留在 [调研报告](CODE_QUALITY_GOVERNANCE.md)，依赖修复与专项
验收见 [安全基线记录](DEPENDENCY_SECURITY.md)。本轮最终检查结果及分段提交记录见
[治理验收记录](archive/QUALITY_ACCEPTANCE.md)。纯格式化提交 `0e4c4a7` 已登记到
`.git-blame-ignore-revs`；可用 `git blame --ignore-revs-file .git-blame-ignore-revs <path>`
查看跳过该提交的行历史。依赖、各核心模块、脚本工具和 CI 分别提交，便于独立审阅。
