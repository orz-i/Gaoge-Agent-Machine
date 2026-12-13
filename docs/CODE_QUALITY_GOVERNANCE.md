# 代码质量治理调研与建议

调研日期：2026-12-02。源码基线：`206ab52`。本文保留调研时的实测结果与建议方案；文中的配置当时为候选配置，尚未接入仓库门禁。

实施进度另见 [质量检查指南](QUALITY.md) 和 [治理验收记录](archive/QUALITY_ACCEPTANCE.md)。下文保留调研时的原始数据与候选方案，便于比较治理前后变化。

## 1. 建议结论

建议采用 **golangci-lint v2 + gofumpt/goimports + jscpd + 原生多平台测试 + 脚本专项检查**，先建立可复现的质量基线，再逐批清理历史问题，最终让严格规则全量通过。

当前最需要治理的是构建工具链与依赖漏洞、错误处理、复杂函数和自动化验收。生产 Go 代码在本次重复检测参数下没有命中重复片段，基础 Go 排版在统一换行后也全部符合 gofmt。去重和排版治理应先建立防退化机制，把重构投入放在风险更高的位置。

严格治理应具备三个条件：新增未豁免问题阻断合并；已有问题按位置与规则登记并持续减少；例外有具体理由、范围和复核机制。不要采用全开规则、全局关闭测试检查或只比较告警总数的方式。

## 2. 仓库与实测基线

仓库是单 Go module，`go.mod` 声明 Go 1.25.0，无前端工程。包含 CLI、HTTP Server、Client、Machine Core、平台原语，以及 Windows/Linux/macOS 实现。另有 8 个 Shell 脚本、10 个 PowerShell 脚本、两个 Dockerfile。

现有 `scripts/verify-v01.*`、`verify-v02.*` 已执行 vet、测试及部分交叉编译，后续版本脚本覆盖 Docker、Browser、Desktop、远程节点等能力。仓库未发现 `.golangci.*`、`.editorconfig`、重复检测配置或已跟踪的 CI workflow。没有发现仓库级统一质量入口。

| 项目 | 本次结果 | 解释 |
| --- | --- | --- |
| Go 文件 | 108 个，16,227 行 | 已跟踪文件的物理行，包含空行、注释及全部平台 |
| 生产 Go 代码 | 56 个文件，8,227 行 | 排除 `*_test.go` |
| Go 测试 | 52 个文件，8,000 行 | 测试规模较大，仍需结合实际执行范围判断 |
| 工作区 gofmt | 67 个文件被报告 | 这些文件工作区为 CRLF，Git 索引为 LF |
| 统一 LF 后 gofmt | 108 个文件全部通过 | 使用仓库外的源码副本验证，未重写源码 |
| Windows race 测试 | 通过 | 87 个顶层测试通过，含子测试共 496 个通过事件，0 失败 |
| 跳过测试 | 21 个 | 19 个外部能力/验收入口，2 个辅助进程入口 |
| 本次语句覆盖率 | 39.0% | Windows 默认环境、包内插桩口径，未启用外部验收 |
| 跨目标 vet | 通过 | Linux/amd64、Darwin/arm64、Windows/arm64；交叉静态检查不代表原生运行 |
| 默认 golangci-lint | Windows 237 条 | 231 条 errcheck、6 条 staticcheck，包含测试 |
| 扩展 golangci-lint | Windows 653 条；Linux 438 条 | 启用下文列出的额外规则；两平台结果有大量重叠 |
| 两平台扩展告警去重 | 683 条 | 按规则、文件、行列和消息去重，不能把两平台数字直接相加 |
| 严格候选配置 | Windows 475 条 | 包含显式丢弃错误、断言检查和更严格格式检查，见第 5 节 |
| 生产 Go 重复检测 | jscpd 报告 0.00%，0 个克隆 | 参数为至少 100 tokens、10 行，忽略注释 |
| 全部 Go 重复检测 | jscpd 报告 0.62%，5 个克隆 | 命中均在测试文件；工具报告重复行数 100 |
| dupl 结构重复 | 生产代码 0 组；测试 1 组 | 生产阈值 100/150 均无命中；测试阈值 150，双向报告同一组 |
| 生产函数圈复杂度 | 21 个函数 > 15，最大 42 | gocyclo 解析全部平台文件，排除测试 |
| govulncheck | 报告 15 项静态可达漏洞 | 当前 Go 标准库 12 项，3 个第三方模块各 1 项 |
| 模块完整性 | `go mod verify` 通过 | 不等于依赖没有漏洞 |
| 模块整洁性 | `go mod tidy -diff` 非零 | 本次差异仅为 go.sum 的 CRLF→LF，未发现依赖条目差异 |

本次使用 Windows/amd64、Go 1.26.7、golangci-lint 2.14.0、jscpd 5.4.3、dupl 1.1.0、gocyclo 0.6.0、govulncheck 1.10.0。没有用 Go 1.25 工具链重新验证最低版本兼容性，也没有重跑真实 Docker、浏览器、桌面及双设备验收。

### 2.1 扩展 lint 告警构成

下面是 Windows 本次扫描结果。它们是规则命中数，包含误报、可接受设计和同一问题的重复诊断，并非已确认缺陷数量。

| 规则 | 总数 | 生产 | 测试 | 治理方向 |
| --- | ---: | ---: | ---: | --- |
| errcheck | 231 | 78 | 153 | 区分数据写入失败、释放资源失败、诊断输出失败 |
| gosec | 190 | 61 | 129 | 逐项核实文件、命令、unsafe 和整数转换的信任边界 |
| revive | 136 | 118 | 18 | 以导出 API 注释、Context 参数位置为主 |
| funlen | 45 | 17 | 28 | 默认阈值下的长函数，先治理生产热点 |
| gocognit | 23 | 8 | 15 | 默认阈值下的认知复杂度 |
| noctx | 11 | 3 | 8 | 核实 HTTP/网络调用的取消与超时 |
| staticcheck | 6 | 5 | 1 | 包含无效循环、废弃 API、错误文本风格等 |
| errorlint | 5 | 1 | 4 | 错误包装和错误比较 |
| forcetypeassert | 2 | 2 | 0 | 核实类型断言的不变量 |
| gocritic | 2 | 2 | 0 | 核实退出清理和 slice 所有权 |
| exhaustive | 1 | 1 | 0 | 本次命中为 SDK 枚举的安全拒绝分支 |
| nilerr | 1 | 1 | 0 | 本次命中为非控制台输出的正常降级 |

revive 中有 113 条 `exported`、14 条 `context-as-argument`。gosec 中有 105 条 G104，与错误处理检查重叠较多；不能把它们全部计为独立安全漏洞。

## 3. 应优先核实和处理的位置

### 3.1 构建工具链与依赖：优先级最高

govulncheck 在当前工具链及依赖组合下报告以下静态可达项：

| 来源 | 当前版本 | 数据库给出的修复版本/方向 |
| --- | --- | --- |
| Go 标准库，12 项 | Go 1.26.7 | 本次所报项目在 1.26 分支最晚修复于 1.26.11；选择仍受支持、已修补的构建版本 |
| `go.opentelemetry.io/otel/trace`，GO-2026-6974 | v1.35.0 | v1.47.0；应协调 OTel 模块版本及上游 SDK 兼容性 |
| `github.com/gobwas/ws`，GO-2026-6940 | v1.4.0 | v1.5.0；核实 chromedp 依赖链的兼容升级 |
| `github.com/gorilla/websocket`，GO-2026-6278 | v1.5.3 | 数据库标记修复起点为 `v1.5.4-0.20240701034025-d67f41855da4`；选取包含修复的适用版本 |

尤其是 [GO-2026-6604](https://pkg.go.dev/vuln/GO-2026-6604)：Windows 上 `os.Root.Mkdir(All)` 在末级路径为特定 junction 时可能在 root 外创建目录。扫描指出 `machine/file.go:76` 的 `Local.MkdirAll` 调用了受影响入口；这与本项目文件边界直接相关。数据库列出的修复版本为 Go 1.26.9 / 1.27.2。

另有 [GO-2026-6859](https://pkg.go.dev/vuln/GO-2026-6859)，涉及 HTTP/1 的 MaxBytesReader 并发 header 操作，数据库列出 Go 1.26.11 / 1.27.4 修复。项目确实使用 MaxBytesReader，但具体利用条件仍要结合处理器并发行为核实。

完整标准库 ID：`GO-2026-6859`、`GO-2026-6809`、`GO-2026-6617`、`GO-2026-6613`、`GO-2026-6612`、`GO-2026-6611`、`GO-2026-6610`、`GO-2026-6608`、`GO-2026-6607`、`GO-2026-6605`、`GO-2026-6604`、`GO-2026-6603`。

这里的“静态可达”不等于逐项验证了可利用性，也不自动代表 `dist/` 中已有制品的构建版本。本次还报告 3 项已导入包级、2 项模块级但未发现符号调用的漏洞，应与可达项分开记录。标准库修复需要用修补后的工具链重新构建和验证制品，仅改 go.mod 的 `go` 声明不会替换既有二进制。

### 3.2 错误处理与低风险清理

| 位置 | 发现 | 建议 |
| --- | --- | --- |
| `machine/desktop.go:347` | `waitResult` 的 for 循环每条路径都返回，SA4004 | 去掉多余循环，保留协议校验及错误行为 |
| `machine/docker.go:37` | WithAPIVersionNegotiation 已废弃 | 按当前 Moby SDK 默认行为清理，验证协商行为 |
| `cmd/gam/main.go:23` | main 中 os.Exit 跳过 defer stop，gocritic 命中 | 核实清理需求；若采用返回退出码的入口，确保清理先完成 |
| `internal/server/server.go:198` | JSON 响应 Encode 错误被显式忽略 | 定义断连后的处理和日志策略，避免重复写响应 |
| `cmd/gam/terminal_windows.go:79` | Flush 和恢复控制台模式的错误被忽略 | 区分输出数据丢失与 best-effort 恢复，保护主错误 |
| `machine/docker_terminal.go:59` | err 以 `%v` 输出，errorlint 提示 | 明确是否只暴露 ErrOutcomeUnknown，审查错误链后决定是否增加 `%w` |

严格候选配置将 `errcheck.check-blank` 和类型断言检查打开后，errcheck 从 231 条增加到 331 条。这表明把调用改成 `_ = f()` 不能作为严格治理的完成标准。写入、同步、发布回执等关键错误应处理或合并；读取后关闭响应体、失败后的清理等场景可以保留有理由的局部例外。

测试中的错误也应检查。忽略 fixture 创建、进程启动或文件写入的错误，可能使测试在错误前提下执行，降低验收可信度。

### 3.3 不宜机械修复的规则命中

| 位置 | 命中 | 需要保留的语义 |
| --- | --- | --- |
| `machine/docker_scope.go:64` | exhaustive | default 当前拒绝未知/不允许的挂载类型，应保持默认拒绝 |
| `cmd/gam/terminal_windows.go:67` | nilerr | GetConsoleMode 失败可能意味着输出被重定向，返回原 writer 是已有正常路径 |
| `machine/operation.go:128` | Linux unused | operationWorkerReady 被 Windows worker 使用，不能依据 Linux 单平台结果删除 |
| `machine/process.go:44` | Linux unused | platform 字段与 Windows Job 状态相关，需跨平台判断 |
| `machine/operation.go:684` | Context 生命周期 | durable worker 有意脱离请求生命周期，不能为满足规则一律继承请求取消 |
| Windows 平台文件 | gosec unsafe/句柄转换 | 需要边界检查和平台测试，逐处审查与解释 |

局部豁免应引用规则和设计原因；真实历史债务再关联 issue、负责人和目标清理时间。不要以整目录排除的方式绕过这些问题。

### 3.4 复杂度热点

| 函数 | 圈复杂度 | 位置 |
| --- | ---: | --- |
| RunGuestTerminal | 42 | `machine/guest_terminal.go:28` |
| runContainer | 38 | `cmd/gam/docker.go:16` |
| runOperationWorker | 37 | `machine/operation.go:595` |
| run | 34 | `cmd/gam/main.go:38` |
| Server.terminal | 33 | `internal/server/terminal.go:22` |
| Docker.Run | 31 | `machine/docker_exec.go:31` |
| Operations.Submit | 24 | `machine/operation.go:335` |
| runOperation | 24 | `cmd/gam/operation.go:50` |

CLI 可按子命令拆分参数解析和处理；终端协议可按帧类型拆分；Operation 可围绕预留、持久化、派发、锁交接和最终回执划定函数边界。重构必须保持锁持有区间、发布顺序、unknown 语义和取消行为，配套针对这些行为的现有验收。只为降低数字创建大量小包装函数，收益有限。

## 4. 工具选型

| 领域 | 推荐 | 使用方式与取舍 |
| --- | --- | --- |
| Go 静态检查 | golangci-lint v2 | 一个固定版本汇总规则；显式白名单，配置校验后执行 |
| Go 风格 | gofumpt + goimports | 统一基础排版和导入分组；由同一套配置服务编辑器、本地和 CI |
| Go 结构重复 | golangci-lint 的 dupl | AST 结构检测可发现改名后的相似片段，命中后人工判断 |
| 重复率与趋势 | jscpd | 固定参数产生 JSON，按生产/测试/脚本分开统计，新增克隆门禁 |
| 复杂度 | gocyclo + gocognit | 圈复杂度为主门槛，认知复杂度用于排序与复核，避免堆叠等价检查 |
| Shell | ShellCheck + shfmt | 针对现有 `/bin/sh` 使用 POSIX 规则，不把脚本默认当 Bash |
| PowerShell | PSScriptAnalyzer | 分别匹配 5.1 兼容构建脚本和 Requires 7.4 的验收脚本 |
| 漏洞与依赖 | govulncheck + mod verify/tidy | 区分可达漏洞、依赖完整性和模块文件差异 |
| 后续 workflow | actionlint | 新增 CI 后检查表达式、任务和动作配置 |
| 文档、Dockerfile | markdownlint、Hadolint 按需 | 第二阶段接入，优先有效规则，避免排版历史记录引起大量无效改动 |

jscpd 5 提供独立原生二进制，可固定版本用于纯 Go 项目的 CI，无须为此给产品添加 JavaScript 工程。它的多语言检测也不能比较 Shell 和 PowerShell 实现的语义等价，两套验收脚本的行为一致性仍要靠实际验收检查。

当前代码规模适合先用这些独立工具完成治理。如果后续需要跨仓库趋势、集中分派、权限和统一质量看板，再评估 SonarQube/托管分析平台。平台展示不能代替本地可重现的检查命令。

## 5. 严格 lint 与风格方案

### 5.1 第一批规则

建议第一批覆盖正确性和资源生命周期：`govet`、`staticcheck`、`unused`、`ineffassign`、`errcheck`、`bodyclose`、`durationcheck`、`errorlint`、`copyloopvar`、`nilerr`、`nilnesserr`、`predeclared`、`nolintlint`、`gocheckcompilerdirectives`。

以下候选配置已在本次 golangci-lint 2.14.0 下通过 `config verify`，并实际扫描仓库。Windows 结果为 475 条：errcheck 331、errorlint 5、nilerr 1、staticcheck 6、gofumpt 71、goimports 61。格式告警也受当前 CRLF 检出状态影响，不能全解释为编码风格问题。

```yaml
version: "2"

run:
  timeout: 5m
  tests: true
  modules-download-mode: readonly
  relative-path-mode: gomod

linters:
  default: none
  enable:
    - govet
    - staticcheck
    - unused
    - ineffassign
    - errcheck
    - bodyclose
    - durationcheck
    - errorlint
    - copyloopvar
    - nilerr
    - nilnesserr
    - predeclared
    - nolintlint
    - gocheckcompilerdirectives
  settings:
    errcheck:
      check-blank: true
      check-type-assertions: true
    nolintlint:
      require-explanation: true
      require-specific: true
      allow-unused: false
  exclusions:
    generated: strict
    warn-unused: true
    presets: []

formatters:
  enable:
    - gofumpt
    - goimports
  settings:
    goimports:
      local-prefixes:
        - github.com/orz-i/Gaoge-Agent-Machine

issues:
  max-issues-per-linter: 0
  max-same-issues: 0
  uniq-by-line: false
```

迁移期先对新问题阻断，同时全量输出并登记债务。清理完成后，第一批规则应全量零未豁免问题。候选配置不包含本次已发现的平台专用 unused、nilerr 降级场景的最终豁免，需要落地时逐项审查。

### 5.2 第二批规则和阈值

| 维度 | 建议门槛 | 历史处理 |
| --- | --- | --- |
| 圈复杂度 | 新函数 ≤ 15 | 现有 21 个超标函数登记基线，禁止增加复杂度，按风险逐个下降 |
| 认知复杂度 | 新函数 ≤ 20，先观察 | 首先评估生产热点，不与圈复杂度重复制造整改任务 |
| 函数长度 | 生产函数 > 100 行或 > 50 语句触发复核 | 可作为第二阶段门禁；测试函数单独配置 |
| 重复结构 | dupl threshold 150 | 生产代码新增未豁免克隆为 0，测试保留独立报告 |
| 导出 API | revive 的 exported、package-comments 等精选规则 | 先补公共 Client/Machine API，避免空泛注释 |
| 状态枚举 | exhaustive 只针对自有状态类型或显式标注位置 | SDK 枚举的默认拒绝分支保留设计豁免 |
| 包依赖 | depguard 维护层次边界 | 以当前依赖图为基础，不借质量治理改写整体架构 |

在本次核对的 golangci-lint 2.14.0 实现中，gocyclo 使用 `min-complexity: 15` 报告 > 15 的函数，gocognit 使用 `min-complexity: 20` 报告 > 20 的函数。funlen 的行数/语句口径应固定，不能直接把本次默认阈值的命中数当作候选阈值结果。

测试可以豁免函数长度、复杂度和重复率的生产阈值，但仍执行编译、类型、关键错误处理和正确性检查。不要全局开启 `paralleltest`：本项目测试涉及进程、环境变量、句柄与控制台状态，需要逐项证明可并行。

初期不建议全局强制 `err113`、`wrapcheck`、`exhaustruct`、`gochecknoglobals`、`varnamelen`、`mnd`、`lll`、`containedctx`。它们与零值、sentinel、平台绑定、长命令及生命周期对象等现有设计容易冲突，只有团队确立具体约定后才值得接入。

gosec 应单独报告并完成分诊，再阻断新增未核实的相关问题。可先用 errcheck 负责重复的 G104 检查；若在 gosec 中关闭 G104，应明确替代覆盖。不要关闭整个测试目录或所有变量路径/命令规则。

### 5.3 换行与开发体验

首先扩展 `.gitattributes`，让 Go 源码、go.mod、go.sum、Shell、PowerShell 和治理配置按明确 LF 约定检出；配合 `.editorconfig` 固定缩进、尾部空格及末尾换行。仓库规则应覆盖不同开发者的 `core.autocrlf` 差异。

Go 使用 UTF-8 和 Tab，Shell/PowerShell 使用团队统一的空格缩进。PowerShell 5.1 脚本若引入非 ASCII 字符，还需明确兼容的编码约定，避免统一删除 BOM 后破坏解析。首次 gofumpt/import 分组格式化单独提交，后续行为修复另行提交，可用 `.git-blame-ignore-revs` 降低历史噪音。

编辑器保存时格式化和本地 hook 提前反馈；最终约束由 CI 和受保护分支执行。本地与 CI 必须调用相同配置、相同工具版本。

## 6. 重复率治理口径

本次 jscpd 参数：版本 5.4.3、`format=go`、`mode=weak`、`minTokens=100`、`minLines=10`；排除 `.git`、`dist`、`.claude`，生产扫描另排除 `*_test.go`。扫描包含全部平台源码，不依赖当前 GOOS。

生产扫描实际分析 50 个达到分析条件的文件、8,135 行；全 Go 扫描分析 95 个文件、16,015 行。小于最低 token 条件的文件不进入工具统计分母，因此这些数字与已跟踪文件的物理行统计不同。

5 个克隆为：Windows TLS 私钥 ACL 测试 helper 1 组、Unix/Windows Operation 测试 3 组、Unix/Windows Process 测试 1 组。工具报告的全 Go 重复行比例为 0.62%、重复 token 比例为 0.68%。这个结果说明当前参数下长片段复制较少，不代表不存在短片段、改写后的逻辑重复或行为重复。

建议采用以下约束：

1. 生产、测试、Shell、PowerShell 分开报告；生产与测试不要混成一个排行榜。
2. 生产新增未豁免克隆数为 0，同时记录绝对重复行数及重复率，避免新增无关代码稀释比例。
3. 测试重复先观察；跨平台行为测试可以保留清晰的独立步骤。不要只为消除一组 helper 重复引入通用测试框架。
4. 长期复用同一工具版本和参数，参数调整要新建可比较基线，不能通过扩大忽略范围制造改善。
5. 复用稳定业务概念和协议不变量；对仅外观相似、错误语义不同的代码，优先保留清楚的实现。

jscpd 支持按 Git ref 构建基线并阻断新增克隆。可在完整扫描范围上使用：

```sh
jscpd . --config .jscpd.json \
  --baseline-from-ref origin/main --fail-on-new-clones 0 --fail-on-empty
```

这是一条落地后的命令示例，仓库当前尚无 `.jscpd.json`。必须获取基准 ref。不能只扫描 PR 修改文件来计算重复率，否则会漏掉新文件复制未改文件的情况。dupl 的 AST 节点序列阈值和 jscpd 的 token 阈值不是同一尺度，结果应互补解释，不直接比较数值。

## 7. 覆盖率、平台与 CI

### 7.1 覆盖率先建立可信口径

本次包内插桩结果：

| 包 | 语句覆盖率 |
| --- | ---: |
| api/v1 | 0.0% |
| client | 3.1% |
| cmd/gam | 35.6% |
| internal/platform | 73.7% |
| internal/server | 5.6% |
| machine | 55.6% |
| integration | 无生产语句 |

本次没有配置 GAM_SERVER_BINARY、Docker/Browser/Desktop 等验收入口，且默认 `-coverprofile` 不汇总其他包和独立服务进程的完整执行。因此这组结果只能用作当前测试配置的基线。Client/Server 的低覆盖率需要补充独立单元测试和正确采集验收覆盖率两方面治理。

建议区分三条数据线：常规快速测试覆盖率、真实能力集成覆盖率、平台专项执行结果。包间插桩可使用 `-coverpkg=./...`；跨进程 Server/CLI 使用 `go build -cover`、`GOCOVERDIR`、`go tool covdata`，并为 guest/worker 显式传递与回收覆盖数据。强制终止进程可能丢失未写出的 counters，不能把被 kill 的测试直接计为完整覆盖。

建议先要求同平台、同工具链、同测试入口下覆盖率不下降；口径稳定后，将新增可测试逻辑的覆盖率 ≥ 80% 作为候选门槛。关键场景必须列出行为断言：去重与冲突、迟到 worker、unknown 不重放、进程树取消、路径边界、TLS/ACL、终端断连与资源回收。不能用一组高覆盖的简单函数弥补这些路径缺失。

对于指定验收任务，缺少环境必须失败。常规测试允许 capability skip，但应输出跳过清单。Windows 当前验收 helper 在 race 不可用时会回退普通测试；CI 中必须显式要求 race，不能因缺编译器静默降低验证等级。

### 7.2 建议流水线

| 任务 | 运行范围 | 阻断要求 |
| --- | --- | --- |
| 格式/配置/脚本 | 每个 PR | LF、格式化、配置 schema、ShellCheck、shfmt、PSScriptAnalyzer |
| Go lint | 每个 PR，至少 Windows + Linux | 迁移期新增问题为 0；收敛后核心规则全量通过 |
| 原生快速测试 | 每个 PR，Windows/Linux/macOS | 原生测试、适用平台 race，记录实际执行与 skip |
| 交叉构建 | 每个 PR | 三种 OS × amd64/arm64 六个目标；不冒充运行验收 |
| 漏洞扫描 | 每个 PR + 定时任务 | 可达漏洞分诊和修复；依赖未变化也需要定时更新数据库结果 |
| Docker/Browser/Desktop/本机服务 | 主分支及相关模块 PR，具备环境的 runner | 真实入口、环境预检、资源清理、禁止意外 skip |
| 物理双设备验收 | 发版前、相关协议重大变更 | 沿用现有显式入口，保存实际设备与版本记录 |

固定 Go 构建版本、golangci-lint 版本、脚本工具版本及 Action revision。Go 最低声明版本和实际发布编译器分开管理；最低版本兼容性由专门任务验证。Go 版本升级时确认 lint 二进制支持目标 Go 版本。

lint 差异门禁可使用 `--new-from-merge-base origin/main`，并获取正确的基准历史。不要在 CI 依赖裸 `--new`，其行为受工作区未跟踪/未提交文件影响。新增格式化或生成文件不应改变实际被审查的 diff 范围。

完整报告仍需保存：JSON/SARIF、测试 JSON、覆盖率、跳过清单、工具与配置版本、源码 SHA。只给 severity 设为 warning 不会自动让 golangci-lint 变成非阻断检查；观察项和阻断项应明确分任务执行。

受保护分支应要求真实检查结果，覆盖 pull_request 和主分支 push；若使用 merge queue，还需覆盖对应合并检查事件，避免队列绕过。门禁任务要正确传播子进程退出码，不用 `continue-on-error` 抹掉核心失败。

## 8. 建议实施拆分

| 批次 | 交付 | 完成标准 |
| --- | --- | --- |
| A：安全基线 | 工具链修补、三条依赖链升级与回归 | 更新后的实际制品可追溯，漏洞重新扫描，关键能力验收通过 |
| B：治理设施 | 固定工具、LF/EditorConfig、独立格式化提交、统一 check/fmt 入口、CI | Windows 与 Unix 均可复现；配置合法；检查失败正确阻断 |
| C：核心 lint | 错误处理、SA 类问题、平台差异豁免、公共 API 文档 | 第一批规则全量零未豁免问题；测试不被整体排除 |
| D：热点整改 | 21 个复杂函数、必要的测试 fixture 整理、依赖方向规则 | 保持锁与协议语义，复杂函数基线减少，新增克隆为 0 |
| E：长期收紧 | 可靠覆盖率、变更覆盖率、漏洞/复杂度/重复趋势 | 基线按位置收敛，定时任务发现回归，每项例外可解释 |

统一入口建议采用跨平台脚本或小型 Go 工具，对外提供相同的 `fmt`、`lint`、`test`、`dup`、`security`、`check` 语义；Shell/PowerShell 包装层保持简短。已有验收脚本继续承担真实能力验证，不把全部 Docker/浏览器初始化塞进日常 lint。

历史债务按“规则 + 文件 + 符号 + 稳定内容指纹”登记，不仅记录总数；路径、行号变化和同一片段第三次复制也需要识别。禁止 CI 失败后自动更新基线。设计例外可长期保留，但需窄范围和复核；可清理的债务应有负责人及期限。

## 9. 复现与资料

本次没有修改产品代码、模块文件、全局 Git 设置或现有验收脚本。工具输出和候选配置位于调研时创建的仓库外临时目录。核心复现命令如下；执行前应固定为本文记录的工具版本，并提供仓库外报告路径。

```sh
# 本次测试基线；未设置外部能力环境变量。
go test -race -count=1 -timeout 180s -coverprofile=<report-dir>/coverage.out -json ./...
go tool cover -func=<report-dir>/coverage.out

# 默认 lint 基线，关闭显示截断。
golangci-lint run --no-config --timeout 5m \
  --max-issues-per-linter 0 --max-same-issues 0 --uniq-by-line=false ./...

# 扩展扫描：在默认规则上叠加本次研究的规则。
golangci-lint run --no-config --timeout 5m \
  --max-issues-per-linter 0 --max-same-issues 0 --uniq-by-line=false \
  --enable bodyclose,durationcheck,errorlint,copyloopvar,nilerr,nilnesserr,noctx,exhaustive,forcetypeassert,unconvert,unparam,revive,nolintlint,gocritic,gocognit,funlen,gosec ./...

# 全平台 Go 源码重复率；生产口径再添加 **/*_test.go 忽略项。
jscpd . --format go --min-tokens 100 --min-lines 10 --mode weak \
  --ignore '**/.git/**,**/dist/**,**/.claude/**' \
  --reporters json,console --output <report-dir>/jscpd

gocyclo -over 15 -ignore '_test.go' .
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
go mod tidy -diff
go mod verify
```

Windows PowerShell 使用相同参数与显式环境变量设置，不直接复制 Shell 的续行符。交叉 vet 与 Linux lint 本次分别在对应 GOOS/GOARCH、CGO_ENABLED=0 下执行。

govulncheck 的文本模式会因可达漏洞返回失败，`go run` 另包一层进程退出状态。本次日志包含 `exit status 3`。官方文档说明 JSON/SARIF 输出模式即使发现漏洞也可能成功退出；流水线选择机器报告格式时必须另外判定 finding，避免只检查退出码而误放行。

官方/上游资料，查阅于 2026-12-02：

- [golangci-lint v2 配置、排除、差异检查和报告](https://golangci-lint.run/docs/configuration/file/)
- [golangci-lint 规则参数](https://golangci-lint.run/docs/linters/configuration/)，以及 [2.14.0 gocyclo 阈值实现](https://github.com/golangci/golangci-lint/blob/v2.14.0/pkg/golinters/gocyclo/gocyclo.go)、[gocognit 阈值实现](https://github.com/golangci/golangci-lint/blob/v2.14.0/pkg/golinters/gocognit/gocognit.go)
- [gofumpt/goimports 等格式化配置](https://golangci-lint.run/docs/formatters/configuration/)
- [dupl 的 AST 算法与误报说明](https://github.com/mibk/dupl)
- [jscpd v5.4.3 参数、基线、统计和退出行为](https://github.com/kucherenko/jscpd/blob/v5.4.3/docs/rust.md)
- [govulncheck 的构建配置、局限和退出状态](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck)
- [Go 跨进程与集成测试覆盖率](https://go.dev/doc/build-cover)
- [Go 漏洞数据库](https://vuln.go.dev/)
- [PSScriptAnalyzer](https://github.com/PowerShell/PSScriptAnalyzer)
