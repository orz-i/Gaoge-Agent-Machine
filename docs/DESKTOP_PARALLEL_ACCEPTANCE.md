# 桌面并行操作专项复验

`TestDockerDesktopIsolationParallel` 在自建 Linux Docker 容器里用两个 Xvfb 验证持续输入和私有应用能否并行。A 模拟用户席位，B 通过实际 `Docker.StartStrictGuestDesktop`、`StrictDesktopSession`、受管 PTY 和 `xvfb-1` 操作编辑器。覆盖范围到机器层为止。服务授权、SDK 和传输另见 [服务集成用例](../integration/desktop_strict_test.go)。

**双 X11 结果仅适用于所测环境。** 拖选试验用按键映射输入汉字。[拼音专项](#ime-专项复验)另用 IBus 和 libpinyin 真实组词。物理席位及其输入法、宿主工作区、声音、系统通知和各平台转发通道仍需按[现场步骤](#物理专用席位复验)验收。相关服务与回收证据见[验收总表](DESKTOP_ACCEPTANCE.md)。

## 复现双 X11

从仓库根目录运行。Linux Docker Engine 需提供 cgroup v2 `memory.peak`，并允许 `pidfd_open`、`pidfd_send_signal` 和 `PR_SET_PDEATHSIG`。在同一引擎按 [Dockerfile.desktop](../Dockerfile.desktop) 预载镜像，可用 `sh scripts/build-desktop.sh gam-parallel:desktop` 构建。按实际环境替换下方镜像名和套接字。race 使用仓库工具链和可用的 C 编译器。

```sh
set -eu
report=$(mktemp -d)
export GAM_DOCKER_HOST="unix://$HOME/.docker/run/docker.sock"
export GAM_DOCKER_DESKTOP_IMAGE=gam-parallel:desktop
GAM_DESKTOP_PARALLEL=1 GAM_DESKTOP_PARALLEL_EVIDENCE_DIR="$report" \
  GOWORK=off GOFLAGS=-mod=readonly CGO_ENABLED=1 \
  go test -race -count=1 -timeout=180s -json \
  -run '^TestDockerDesktopIsolationParallel$' ./machine >"$report/go-test.jsonl"
python3 -I -B machine/testdata/desktop_isolation/verify.py "$report"
```

- 未设置 `GAM_DESKTOP_PARALLEL` 时顶层测试跳过。非空值只接受 `1`。显式启用后缺少 Docker 地址、镜像、运行条件、动作效果或观测证据会失败。只看到包级 `PASS` 不够。
- `GAM_DESKTOP_PARALLEL_EVIDENCE_DIR` 可选。导出时使用新建的绝对目录，每个子项独占一个新子目录。每次重复用新的目录和 `-count=1`。只用 [verify.py](../machine/testdata/desktop_isolation/verify.py) 就能离线复核，无需 Docker 和图形会话。它要求 `github.com/orz-i/Gaoge-Agent-Machine/machine`、顶层测试和下列四个子项各一次通过，拒绝 skip、缺项和重复结果，并重新读取原始记录计算结论。
- 每个子项从 `newWorkerGuest` 获得随机命名的独立容器及卷。仅清理该次创建返回的容器 ID 和工作区卷，日志中有精确标识。使用 `network=none` 和容器内私有 `/tmp`。不需要宿主桌面许可。`seat.py`、`draft.py` 仅由测试在来宾内启动。保留镜像和指定的证据目录。

## 如何读证据

| 子项 | 实际动作 | 通过条件 |
| --- | --- | --- |
| `baseline` | A 单独输入 48 个编号，逐行拖选、取消选区并回车 | 每个按键和按钮的按下、释放、移动轨迹、选区、编辑器最终全文与预期一致，窗口和设备无额外变化 |
| `focus_restore` | 第六轮把 A 的另一窗口抬到前台并抢焦，约 2 ms 后还原。中间不读取事件 | 最终状态和全文一致，但常规干扰检查必须拒绝这次运行。同一轮实际收到 `FocusOut`、`FocusIn` 和部分遮挡、恢复可见的事件。扰动耗时须小于 50 ms |
| `gam.fixture.editor` | A 持续运行，B 启动 Tk 编辑器、左击文本区，执行 8 轮编号输入、保存、打开 About、Escape 关闭，最后关闭会话 | A 无干扰，B 每个前缀精确保存一次，输入和弹窗的画面变化符合预期，关闭后只余 A，随后资源回收 |
| `org.python.idle` | 用受限 Python IDLE `EditorWindow` 重复同一流程 | 与 Tk 相同，两款应用单独计量 |

1. 在 `seat.jsonl` 检查初始窗口 ID、剪贴板所有者、RandR 和键盘映射。A 为 `:99`、800×600。XTEST 产生 `a00001中文z` 起的连续按键和鼠标事件。两枚空闲键码在测量前映射为汉字。Tk 通过正常按键绑定接收字符，拖选结果应为 `a00001中文`。逐轮检查完整事件顺序、根坐标、按钮掩码、查询到的指针位置、按键位图、修饰键、按钮映射和实际选区。最后读取整个 Tk 文本逐字比对。相邻轮次的回包间隔超过一秒会失败。
2. A 以独立 X 连接订阅焦点、可见性、窗口层级和结构、进出编辑区、根属性、RandR、键盘映射及 XFixes `CLIPBOARD` 所有者事件。每轮额外读取 X 和 Tk 焦点、可见窗口栈、剪贴板内容与所有者、根窗口和 CRTC 布局、键盘状态及左上角 16×16 洋红标记。负对照中 `flash` 是来宾单调时钟实测的扰动区间，`changes[].at` 是稍后取出事件的时间，不能用两个取出时间之差计算失焦时长。
3. `draft.jsonl` 的首行来自单独的 Linux 观察进程。通过 X 锁文件、进程可执行文件和命令行核对两个显示号与不同的 Xvfb PID。观察进程不连接 B 的显示。每次保存后直接读取唯一私有草稿 `note.txt`，`data` 解码后必须等于从 `b00001私有\n` 到该轮的全部 UTF-8 字节。`inotify` 同时订阅 `OPEN` 和 `CLOSE_WRITE`，使两次独立保存之间的打开操作也被记录。每轮只能有一次写关闭，队列溢出即失败。最后关闭编辑器固定持有的写描述符另有一次关闭。会话 `Close` 后最多再等两秒，使用预先取得的 `pidfd` 确认 B 退出、目录消失，A 仍能继续输入。
4. B 每次动作前使用上一帧的新观察号和有效令牌。每款应用导出 34 张 640×480 PNG。逐帧排查 A 的洋红标记。检查 `frame-00.png` 初始编辑器、`frame-02.png` 第一条编号、`frame-32.png` 最后一个弹窗和 `frame-33.png` 恢复后的八行全文。输入在编辑区至少改变 120 个像素，弹窗开关在中央 288×128 区域至少改变 2,000 个像素，关闭后与弹出前差异最多 100 个像素。保存以文件证据判定。色块和像素检查只覆盖所采集画面，抽查文字仍有价值。
5. `intervals.json` 统一使用测试进程单调时钟，单位为相对 B 启动调用的纳秒。A 从 B 发现前一直运行到 B 关闭后。对于 B 的输入、保存、弹出、关闭弹窗每一类动作，至少一个完整 A 轮次须夹在对应的 `Start` 和 `Applied` 之间，等待截图的时间单独统计。可据此核对操作时段重合，精度到调用区间。首帧从 `StartStrictGuestDesktop` 调用到返回经验证的第一张截图。p95 按最近秩计算，从动作开始到下一张经验证且实际变化的截图到达，计入 8 次输入和 16 次弹窗变化。`memory.peak` 包含 A、B、两个 Xvfb、观察进程及同一容器其他开销。

## 双 X11 实测记录

2026-12-15 在 Linux `7.0.12-linuxkit`、`aarch64` 上执行上述 race 命令并离线复核。使用 `gam-h1:desktop-xvfb-1`，内容 ID 为 `sha256:04ae3717a5273187ccff0544b4f09b16172d68731e01a0c24d7750e5b9a44fca`。A 在 `:99`，B 在 `:100`。下表记录引入独立显示管理进程前的一轮试验，每个子项各运行一次。四项全过，无跳过，顶层耗时 73.38 秒。按创建记录核对的 4 个容器和 4 个卷均已移除。

| B | A 总轮数 | A 在 B 输入 / 保存 / 弹窗 / 关闭弹窗调用内完成的轮数 | B 首帧 | 动作到变化帧 p95（24 次） | 容器峰值（字节） |
| --- | ---: | --- | ---: | ---: | ---: |
| Tk 8.6.13 | 1,098 | 139 / 133 / 134 / 134 | 1,069.84 ms | 980.88 ms | 138,178,560 |
| Python IDLE 3.11.2 | 1,107 | 137 / 136 / 134 / 135 | 1,096.69 ms | 965.67 ms | 146,239,488 |

A 单跑和负对照各 48 轮，均回读 672 字节。负对照在 2.641 ms 内完成抬窗、抢焦、恢复，捕获到层级和可见性变化、失焦和复焦。两个并行用例中每个 B 动作调用内至少完成 16 轮 A 输入和拖选。B 各保存 8 次，最终各 104 字节。B 的 `Close` 返回后，观察进程等待 Xvfb 退出并核对显示锁分别耗时约 8.98 和 9.72 ms。此处记录的是带 race 插桩与观察开销的一次测试结果。物理席位部分尚未执行。

**改用独立显示管理进程后的复验**沿用相同镜像和计量方法。四个子项均通过且无跳过，顶层耗时 72.61 秒。两次 48 轮对照均回读 672 字节，检测到 2.610 ms 的抢焦与遮挡。两款 B 各保存 8 次，草稿各 104 字节。两轮的 `go-test.jsonl`、事件、草稿、时间线和截图均通过 `verify.py` 复核。

| B | A 总轮数 | A 在 B 输入 / 保存 / 弹窗 / 关闭弹窗调用内完成的轮数 | B 首帧 | 动作到变化帧 p95（24 次） | 容器峰值（字节） |
| --- | ---: | --- | ---: | ---: | ---: |
| Tk 8.6.13 | 1,073 | 133 / 130 / 129 / 133 | 1,044.82 ms | 1,056.00 ms | 137,437,184 |
| Python IDLE 3.11.2 | 1,108 | 138 / 133 / 145 / 135 | 1,093.67 ms | 1,088.24 ms | 144,703,488 |

复验中每次 B 动作调用内，Tk 组至少完成 16 轮 A 输入和拖选，IDLE 组至少完成 15 轮。`Close` 返回后两次检查分别耗时约 144 和 170 微秒。[观察进程](../machine/testdata/desktop_isolation/draft.py)从收到 `finish` 后才开始计时，包含等待退出、读取事件和核对剩余路径，不含命令往返。此用例允许等待两秒，只能证明最终回收。另用 [TestDockerDesktopStrictCloseFence](../machine/desktop_guest_docker_test.go) 在关闭前固定四个进程的 `pidfd`，返回后立即以零超时检查退出和路径清理，验证关闭回执的时机。

## IME 专项复验

`TestDockerDesktopIsolationIME` 在专用 Linux 虚拟席位 A 上用 GTK 3、IBus 和 libpinyin 进行真实中文组词。B 沿用上面的 `StartStrictGuestDesktop`、两款编辑器、保存与弹窗检查。两个 Xvfb 位于同一临时容器。A 在 `:99` 运行自己的 D-Bus 会话，B 从空环境启动，使用独立的显示和输入域。此项只覆盖所测 X11 环境和机器层。物理宿主输入法、桌面候选窗口的绘制和遮挡、Wayland、WSLC、Windows、macOS 均须另验。

### 运行 IME 专项

从仓库根目录运行。准备上文的桌面基础镜像和 Linux Docker Engine，需要 `pidfd_open`、`pidfd_send_signal`、`PR_SET_PDEATHSIG` 和 cgroup v2 `memory.peak`。按实际 Engine 修改套接字和 `BASE_IMAGE`。[Dockerfile.ime](../machine/testdata/desktop_isolation/Dockerfile.ime) 只在构建临时测试镜像时从基础镜像的 Debian Bookworm 软件源安装依赖，测试容器运行时使用 `network=none`。建议复制整个代码块到独立 shell 执行。

```sh
(
  set -eu
  report=$(mktemp -d)
  export GAM_DOCKER_HOST="unix://$HOME/.docker/run/docker.sock"
  image="gam-ime:trial-$(basename "$report")"
  echo "IME evidence in $report"
  docker --host "$GAM_DOCKER_HOST" build --build-arg BASE_IMAGE=gam-parallel:desktop \
    -t "$image" - < machine/testdata/desktop_isolation/Dockerfile.ime
  trap 'docker --host "$GAM_DOCKER_HOST" image rm "$image"' EXIT
  GAM_DESKTOP_IME=1 GAM_DOCKER_DESKTOP_IMAGE="$image" GAM_DESKTOP_PARALLEL_EVIDENCE_DIR="$report" \
    GOWORK=off GOFLAGS=-mod=readonly CGO_ENABLED=1 \
    go test -race -count=1 -timeout=180s -json \
    -run '^TestDockerDesktopIsolationIME$' ./machine >"$report/go-test.jsonl"
  python3 -I -B machine/testdata/desktop_isolation/ime_verify.py "$report"
)
```

`GAM_DESKTOP_IME` 为空时跳过，非空只接受 `1`。显式启用后缺 Engine、镜像、图形组件、组合事件或有效时间交叠均失败。每次使用独立报告目录，子目录名与上文双 X11 试验有重合。保留 `go-test.jsonl` 和全部子目录即可用 [ime_verify.py](../machine/testdata/desktop_isolation/ime_verify.py) 离线复核。脚本核对完整包名、顶层用例和四个子项各一次通过，拒绝跳过、失败、重复和缺项。失败时先查 `go-test.jsonl` 中对应子项的 `Output` 和 `ime.jsonl` 末行。容器与卷由测试按创建时的 ID 和名称回收。

### IME 证据判定

1. [ime_seat.py](../machine/testdata/desktop_isolation/ime_seat.py) 先检查容器、显示号、X11 本地套接字对端 PID、Xvfb 可执行文件和锁。`ime.jsonl` 首行记录实际引擎、软件包版本、PID、焦点窗口和按键映射。XTEST 每行只发送五位递增编号、`zhongwen`、空格和回车。XI2 在 GTK 窗口取得按下和释放事件，拒绝失焦、修饰键干扰、按键残留和引擎变化。每轮采样 A 的洋红色标记，B 的截图中不得出现该颜色。
2. 每个字母都有 IBus `pinyin` 辅助拼音、`lookup` 候选表与游标、`GtkTextView` 的 `preedit`。测试面板只接收引擎信号。逐键比较实际拼音与已发字母，允许 libpinyin 把 `zhon` 提前补全为 `zhong`。最终 `zhong wen` 的首选词和 GTK 预编辑均须为“中文”。按空格后核对 `IBusIMContext` 的一次 `commit`、`GtkTextBuffer` 的一次 `insert` 和预编辑清空。回车后继续下一行，结束时从 GTK 回读 `00001中文\n` 起的全部编号行。预期汉字只参与结果校验。
3. `baseline` 和 `cancel_retype` 各 16 行。负对照第六行在完整组词后按 Escape，要求清空预编辑且没有提交，重输后只提交一次。即使最终全文与基线一致，普通检查也必须从提交前的清空事件发现这次中断。
4. `gam.fixture.editor` 和 `org.python.idle` 各自执行上文 B 的 8 轮流程，复用 `draft.jsonl`、`intervals.json` 和 34 张截图。`ime.jsonl` 每行的 `start`、`end` 和事件 `at` 为容器单调时钟纳秒。按行对应 `intervals.json` 的 `Seat`，由同一 Go 单调时钟记录 A 每行发送请求到收到完整回包，以及 B 的动作调用起止。A 从 B 启动前持续到关闭后，相邻回包间隔不超过一秒。B 的输入、保存、打开和关闭弹窗各类调用都须覆盖至少一整行 A 的组词和提交。仅等待截图时重合不计，时间精度到调用区间。

### IME 实测记录

2026-12-15 在 Linux `7.0.12-linuxkit`、`aarch64` 上运行 Go 1.27.4 race 和离线复核。以上文双 X11 实测的镜像为基础，临时镜像 ID 为 `sha256:a6869d6dcd97f1642f531ce96e12e02c0eb1785fbdfd2757da20b07b7740d1cf`。软件包为 `ibus` 和 `ibus-gtk3` 1.5.27-5、`ibus-libpinyin` 1.15.1-1、`libgtk-3-0` 3.24.38-2~deb12u3。四个子项各通过一次、无跳过，顶层耗时 95.96 秒。按创建记录核对的 4 个容器及 4 个卷已移除。

| B | A 完整输入行数 | A 在 B 输入 / 保存 / 弹窗 / 关闭弹窗调用内完成的行数 | B 首帧 | 动作到变化帧 p95（24 次） | 容器峰值（字节） |
| --- | ---: | --- | ---: | ---: | ---: |
| Tk | 427 | 48 / 48 / 48 / 48 | 1,444.83 ms | 1,262.16 ms | 188,743,680 |
| Python IDLE | 438 | 54 / 48 / 52 / 48 | 1,534.86 ms | 1,472.16 ms | 197,144,576 |

基线和负对照全文均为 192 字节。第六行取消后第二次选词才产生“中文”提交，常规检查拒绝了第一次组合被打断的序列。并行两组共记录 6,920 次拼音、候选和对应预编辑更新，865 次中文提交，GTK 回读共 10,380 字节。每个 B 动作调用内至少完整完成 5 行组词和提交。B 每组保存 8 次，最终草稿各 104 字节，每组开关弹窗 8 次。以上为单次带采集开销的专用虚拟席位记录。

## 物理专用席位复验

**仅在获准、无人日常使用的独立测试机上进行。** 逐个平台记录 OS 构建、架构、桌面或合成器版本、显示器与缩放布局、输入法版本、容器运行时、镜像内容 ID、应用版本、试验次数及采集权限。使用全新测试账号及无敏感信息的测试文本。Windows、macOS、Linux X11 和 Wayland 的结果各自记录。

1. 在实体屏幕打开专门的文本窗口 A，另放一扇可短暂遮挡它的测试窗口。独立记录器用单调时间保存 A 的焦点、前台窗口、层级和遮挡、按键及释放、鼠标轨迹及拖选、输入源、输入法组合与提交、系统剪贴板序号或所有者和测试内容摘要、工作区及显示布局。同步录制该专用显示，记录独立音频回环和通知历史。先用已知测试音、通知、剪贴板变化和抬窗验证采集确实工作。
2. Windows 可对照前台和焦点 WinEvent、窗口位置与显示事件、`GetClipboardSequenceNumber`、`QueryDisplayConfig` 和测试控件的 IME 事件。macOS 可对照 AX 焦点通知、活动应用和空间切换通知、窗口顺序、`NSPasteboard.changeCount`、屏幕重配置回调和控件 `markedText`。Linux X11 可对照 `FocusOut`、`VisibilityNotify`、XFixes、RandR、输入法框架与窗口管理器事件。Wayland 需要受信合成器或测试席位记录器配合，单个客户端只能看到部分事件。缺少任何通道的证据，把相应项记为未验证。
3. 先在没有 B 的情况下，用实体键鼠连续输入 `a00001中文z` 到 `a00048中文z`，每行通过实际拼音组词、候选选择、拖选至 `文`、点回行尾、回车完成。对照按键、组合、提交、拖选位置及另存的 UTF-8 文件。在单独一轮让第二扇测试窗口抬起并抢焦约 5–30 ms，随即还原。要求事件记录器在最终状态正常时仍报失焦和遮挡，漏报则本次采集无效。
4. 在同机预先安排第二个操作者通过独立控制终端启动上面的完整双 X11 命令，避免使用 A 席位切换终端。A 从启动前持续输入到 B 关闭后，序号超过 48 时继续递增。建议用同一记录器同步写入进程开始、两个应用开始和结束标记。以 `go-test.jsonl` 的运行区间和 `intervals.json` 的相对时间交叉核对两款应用的并发区间，留出时钟误差。再用部署中实际采用的服务入口重复。跨节点需记录同步误差，无法确定重合时重新采集。
5. 在目标环境另行产生可识别的来宾剪贴板文本、通知和声音，在客体侧证明实际产生，并检查宿主无同步、阻塞、通知或音频。当前两款编辑器的严格动作集未提供这些主动操作，缺少客体侧证据时不能将安静的宿主记为通过。再覆盖锁屏、接管、断连及恢复，记录旧输入停止与释放、新令牌颁发、失效观察拒绝和资源回收。
6. 归档 A 的实际文件、组合和提交记录、轨迹与窗口事件、客体帧和逐轮草稿、时间线、采集缺口及负对照。逐条比对序号和内容，检查窗口闪现、指针跳动、选区改变、粘键、剪贴板变化、输入法异常提交、工作区或布局变更。任何非预期变化、误投、丢字、重复保存、遗留写入、负对照漏检或重叠时段证据不足均不可签为通过。缺少环境和跳过项单列。
