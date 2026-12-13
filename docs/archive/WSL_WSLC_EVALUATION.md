# WSL 与 WSLC（WSL Containers）支持评估

**评估日期：** 2026-12-03
**状态：** 评估与 3 阶段实施均已完成，并在本机真实 `wslc 3.0.5.0` 上通过无 Docker Desktop 端到端验收（见 [docs/PLAN.md](../PLAN.md#12-windows-wslc-容器后端2026-12-03-基线)）。
**实测环境：** Windows 11 amd64（OS `10.0.26200.9974`）、WSL `3.0.5.0`、Linux 内核 `6.18.58.1-1-microsoft-standard-WSL2`、WSLg `1.0.79`、`wslc.exe` `3.0.5.0`（`C:\Program Files\WSL\wslc.exe`，别名 `container.exe`）、`wslcsession.exe`、`wslservice.exe`。
**核对方式：** 基于当前仓库源码（`machine/docker.go`、`machine/docker_policy.go`、`machine/guest_terminal.go`、`docs/PLAN.md`）与本机真实 `wslc 3.0.5.0` 执行无副作用实测探针（实测后已清理全部临时容器、卷、网络、镜像及会话并确认零残留）。

---

## 2026-12-04 安全更正

原记录仅核对 `ulimit -u=128`，未证明进程数实际受到限制。GAM 使用 UID 0，
绕过 `RLIMIT_NPROC`，即使 `--cap-drop ALL` 也不能将其视为 PID 隔离。
现实现默认拒绝创建、启动及执行工作负载；仅显式设置 `AllowUnboundedPids` /
`--wslc-allow-unbounded-pids` 后允许无 PID 上限的兼容模式，且始终拒绝显式 `PidsLimit` 请求。
以下原生观测值是历史记录，不代表本次更正已在 Windows 上重新验收。

## 1. 核心结论

1. **WSL（`wsl.exe` 发行版）：不建议新增“Windows 宿主驱动 WSL 发行版”的独立后端。**
   - GAM 已原生支持在 WSL2 Linux 发行版内部直接运行（本仓库已在 WSL2 Rocky Linux 实测通过全包测试、`gam serve`、mTLS 与 Chrome 验收），Windows 侧可直接通过现有 Remote Machine（M4）协议消费。
   - 若从 Windows 宿主通过 `wsl.exe` 强行托管 WSL2 发行版，因所有 WSL2 发行版共享同一个 Utility VM 的 CPU/内存/网络栈，无法兑现 GAM-06 的单 Machine 资源与断网隔离；且跨 OS 文件系统（9P / DrvFs）与孤儿进程取消问题严重，投入产出比低。
2. **WSLC（`wslc.exe` / WSL Containers）：强烈建议作为 Windows 端免 Docker Desktop 的一等 Linux 容器后端（`backend = "wslc"`）落地。**
   - WSLC 是微软官方内置于 WSL 2.9.3+ / 3.x 的 OCI Linux 容器运行时，无需安装 Docker Desktop / Podman 或承担商业许可成本。
   - 本机实测确认：WSLC 为每用户分配独立 Hyper-V Session Utility VM（`wslcsession.exe`），内部运行标准 `containerd` + `dockerd`，其 `inspect -f json` 与 `image inspect -f json` 输出与 Docker JSON Schema 高度兼容，且支持原生 `--network none`、`--cap-drop ALL`、`--cpus`、`-m`、`--tmpfs`、`--shm-size`、`--ulimit nproc` 与命名卷标签。
3. **WSLC 额外带来 Docker Desktop 所不具备的硬磁盘配额能力（`-d vhd -o SizeBytes=...`）。**
   - 实测 `wslc volume create -d vhd -o SizeBytes=67108864` 会为单个 Workspace 分配独立 `.vhdx` 块设备并挂载为 ext4，在 Windows 上首次为 GAM 持久化 Workspace 提供操作系统级硬磁盘配额。
4. **控制面走 `wslc.exe` CLI + 数据面 100% 复用现有 `gam-guest` 协议是最优接入架构。**
   - 本机实测证实 `wslc.exe exec -i` 对 65,547 字节含 NUL / LF / CRLF / Ctrl-Z（`0x1a`）/ 高位字节的原始二进制流 **SHA-256 100% 字节保真**，且精确透传退出码与分离的 stdout/stderr。
   - 复用 `gam-guest`（经 `wslc.exe exec -i` 通信）可彻底绕开 WSLC 无公开 Docker HTTP Socket、无 `ExecResize` API、杀死 `wslc.exe` 客户端会留孤儿进程等全部短板，且保持 Go 侧 **零 CGO、零 WinRT/C# 混编、零新增第三方依赖**。
5. **必须诚实披露三项内核/参数级安全差异并做对应缓解：**
   - 实测 WSL2 内核 `6.18.58.1-1` 下容器内 `memory.swap.max=max`（不支持 cgroup swap 限制，且会话存在 `swap.vhdx`）与 `pids.max=max`（WSLC CLI 无 `--pids-limit`，UID 0 又不受 `RLIMIT_NPROC` 约束；默认失败关闭，不以 `nproc` 冒充 PID 保护）；
   - `NoNewPrivs` 默认为 `0`（WSLC CLI 无 `--security-opt no-new-privileges`），已通过在 `gam-guest` 启动子进程前显式调用 `prctl(PR_SET_NO_NEW_PRIVS, 1)` 补齐（覆盖所有 Guest 托管路径：持久 Operation、交互式 PTY、Desktop 与全部 `gam serve` HTTP/WebSocket 入口；直连 CLI `WSLC.Run` / `gam container run --runtime wslc` 不经由 `gam-guest`，仍为 `NoNewPrivs=0`）；
   - `wslc create` 无 `--init` 参数，需由容器内极简 init 或 `gam-guest` 负责僵尸进程回收。

---

## 2. 评估对象澄清与本机实测基线

### 2.1 对象边界

| 对象 | 本质 | 现状与定位 |
|---|---|---|
| **WSL（`wsl.exe`）** | Windows 官方 Linux 子系统（共享 Utility VM + 发行版 VHDX） | **已在 WSL2 内部原生可用**（Linux 编译目标）；不新增 Windows -> WSL 驱动后端 |
| **WSLC（`wslc.exe` / `container.exe`）** | WSL 2.9.3+ / 3.x 内置官方 OCI 容器运行时（`wslservice.exe` + `wslcsession.exe`） | **本次评估核心增量目标**：替代 Windows 端对 Docker Desktop 的强制依赖 |

### 2.2 本机架构实测观测

通过 `wslc info` 与 `wslc system session run` 实测确认本机 WSLC `3.0.5.0` 运行形态：
- **宿主组件**：`C:\Program Files\WSL\wslc.exe`（别名 `container.exe`）、`wslservice.exe`、`wslcsession.exe`、`libwsl.dll`。
- **会话与存储布局**：默认创建每用户隔离会话（如 `wslc-cli-<user>`），状态持久化在 `%LOCALAPPDATA%\wslc\sessions\<session>\` 下的 `storage.vhdx` 与 `swap.vhdx`；支持通过 `wslc system session enter <storage-path> --name <name>` 创建独立存储路径的临时会话，并通过全局 `--session` 定向调度。
- **Session VM 内部运行时**：在独立 Hyper-V Session VM 内运行 `/usr/bin/containerd`（PID 130）与 `/usr/bin/dockerd --containerd /run/containerd/containerd.sock`（PID 132）。
- **合规边界**：不建议通过 `wslc system session run` 将 VM 内部 `dockerd` Unix Socket 强行桥接到宿主机，以尊重微软的 `wslservice` / Intune / Defender for Endpoint 管控边界；GAM 应只消费官方公开接口（`wslc.exe` CLI 或 `Microsoft.WSL.Containers` API）。

---

## 3. WSL（`wsl.exe`）支持评估

| 评估维度 | 模式 A：WSL2 内部原生运行 GAM（现状） | 模式 B：Windows 宿主经 `wsl.exe` 托管发行版 |
|---|---|---|
| **隔离模型** | 显式信任模式（与 Linux 原生语义一致） | 全部 WSL2 发行版共享同一 VM 内核、内存、CPU 与网络栈，**无法按单 Machine 施加 cgroup CPU/内存/PIDs、CapDrop 与断网约束** |
| **文件边界与性能** | 原生 Linux ext4 + `os.Root` | 宿主访问 `\\wsl.localhost\<distro>`（9P）或挂载 `/mnt/c`（DrvFs）性能差、缺少原子文件锁且权限/大小写语义与 Linux 割裂 |
| **进程取消与持久恢复** | 原生 Unix 进程组 + `flock` 持久 Operation | 终止 Windows 侧 `wsl.exe` 进程不能可靠终止发行版内子进程树，仍需在发行版内常驻 daemon（退化为模式 A） |
| **已有覆盖** | 已在 WSL2 Rocky Linux 实测通过全部 Go 测试、`gam serve` 与 mTLS 双机验收 | 无不可替代场景（容器隔离应由 WSLC 承接） |

**结论：** 不新增 `wsl` 后端；WSL 场景统一通过 **“WSL2 内运行 Linux 版 `gam` / `gam serve` + Windows 侧经 GAM Remote Machine 消费”** 满足。

---

## 4. WSLC `3.0.5.0` 本机实测探针结果

2026-12-03 在本机 `wslc 3.0.5.0` 上完成了 8 项端到端探针测试（测试结束后已移除全部探针容器、卷、网络、镜像并终止空闲会话，确认零残留）：

### 4.1 镜像拉取、构建与隐式 `VOLUME` 检测
- `wslc pull alpine:3.20` 正常拉取并校验 Digest；`wslc image inspect -f json alpine:3.20` 返回标准 JSON：包含 `"Os":"linux"`、`"Architecture":"amd64"`、内容寻址 `"Id":"sha256:..."` 及 `"Config":{"Volumes":null,...}`。
- 使用两行 Dockerfile（`FROM alpine:3.20` + `VOLUME /data`）执行 `wslc build` 后，`wslc image inspect -f json` 明确返回 `"Config":{"Volumes":{"/data":{}}}`。
- **结论：** 可 100% 复用 GAM 既有的 `image.Os == "linux"`、按镜像内容 ID 固定创建（防 tag 并发篡改）与拒绝隐式 `VOLUME` 镜像的安全校验。

### 4.2 命名卷（`guest` 驱动 vs `vhd` 硬配额驱动）与持久化
- **`-d guest` 命名卷**：`wslc volume create -d guest -l org.gaoge.gam.resource=workspace-v1 <name>` 成功；`wslc volume inspect -f json` 返回完整 `Driver`、`Labels`、`Mountpoint`（`/var/lib/docker/volumes/<name>/_data`）。挂载至容器 `/workspace`（容器内呈现为 `/dev/sdc ext4`），写入文件后销毁容器并用新容器重新挂载，文件内容完整留存。
- **`-d vhd` 独立 VHD 卷**：首次省略大小报错 `缺少必需选项: 'SizeBytes'`；传入 `wslc volume create -d vhd -o SizeBytes=67108864 -l org.gaoge.gam.resource=workspace-v1 <name>` 成功创建 64 MiB 独立 `.vhdx`（`%LOCALAPPDATA%\wslc\sessions\<session>\volumes\<name>.vhdx`），挂载到容器内 `df -h /workspace` 实测为 `54.7M` 可用 ext4。
- **结论：** WSLC 不仅对齐 Docker 命名卷语义，还额外支持 **Workspace 硬磁盘配额**（`vhd` 驱动）。

### 4.3 容器创建、JSON 元数据、cgroup v2 与安全基线实测
使用如下接近 GAM-06 策略的参数创建并启动容器：
```text
wslc create --name gam-probe-c1 -l org.gaoge.gam.resource=machine-v1 \
  --network none --cpus 1 -m 256M --shm-size 64M \
  --tmpfs /tmp:rw,nosuid,nodev,noexec,size=64m,mode=1777 \
  --cap-drop ALL --ulimit nproc=128:128 \
  -v gam-probe-ws-1:/workspace -w /workspace -u 0:0 \
  --entrypoint /bin/sh alpine:3.20 -c "exec sleep infinity"
```

实测观测事实：
1. **重要实现细节（stdout/stderr 分离）**：`wslc create` 会向 **stderr** 输出内核提示 `wsl: Your kernel does not support swap limit capabilities or the cgroup is not mounted. Memory limited without swap.`，同时向 **stdout** 输出 64 位十六进制容器 ID。Go 调用方**严禁使用 `CombinedOutput()`**，必须严格分离 stdout 与 stderr。
2. **`wslc inspect -f json` 结构完整**：直接输出标准 JSON 数组，包含 `Id`、`Image`（`sha256:...`）、`Labels`、`Mounts`（区分 `volume` / `tmpfs` 及 `Destination` / `Source`）、`HostConfig`（`CapDrop`、`Memory`、`NanoCpus`、`NetworkMode`、`Ulimits`）、`NetworkSettings` 与 `State`（`Status`、`Running`、`ExitCode`、`StartedAt`、`FinishedAt`）。
3. **容器内内核与 cgroup 实测值**：

| 探测项 | 容器内实测输出 | 对齐评价 |
|---|---|---|
| `/sys/fs/cgroup/cpu.max` | `100000 100000` | **达标**（1.0 CPU 配额真实生效） |
| `/sys/fs/cgroup/memory.max` | `268435456`（256 MiB） | **达标**（硬内存上限真实生效） |
| `/sys/fs/cgroup/memory.swap.max` | `max` | **差异**：WSL2 内核不支持 cgroup swap 限制 |
| `/sys/fs/cgroup/pids.max` | `max` | **差异**：WSLC CLI 无 `--pids-limit` |
| `ulimit -u` | `128` | **仅数值设置成功**：UID 0 不受 `RLIMIT_NPROC` 约束，不能证明进程数受到限制（2026-12-04 更正） |
| `/proc/self/status` Capabilities | `CapInh/Prm/Eff/Bnd/Amb` 全为 `0000000000000000` | **达标**（`--cap-drop ALL` 完全生效） |
| `/proc/self/status` `Seccomp` | `2`（filter 模式） | **达标**（默认启用 Seccomp 策略） |
| `/proc/self/status` `NoNewPrivs` | `0` | **差异**：无 `--security-opt`，需由 `gam-guest` 进程级补齐 |
| `/tmp` 挂载 | `tmpfs (rw,nosuid,nodev,noexec,relatime,size=65536k)` | **达标** |
| `/dev/shm` 挂载 | `tmpfs (rw,nosuid,nodev,noexec,relatime,size=65536k)` | **达标** |
| 网络接口（`--network none`） | 仅 `1: lo 127.0.0.1/8`，无默认路由 | **达标**（原生支持默认断网） |
| 内部隔离网络（`network create --internal`） | 成功创建 `Internal: true` bridge 网络（`172.19.0.0/16`） | **达标** |

### 4.4 `wslc exec -i` 二进制流保真、退出码透传与客户端断开行为
- **退出码与双流分离**：执行 `/bin/sh -c "printf out-only; printf err-only >&2; exit 7"`，实测 `exit=7`、`stdout=[out-only]`、`stderr=[err-only]`，完全精准。
- **原始二进制流保真**：通过 Node.js 原始管道向 `wslc.exe exec -i <cid> cat` 写入 `65,547` 字节载荷（首部刻意包含 `0x00`、`0x0a`、`0x0d 0x0a`、`0x1a` Ctrl-Z、`0x03`、`0x04`、`0x7f`、`0x80`、`0xfe`、`0xff` 加 64 KiB 随机字节），关闭 stdin 后回收输出：**`code=0, sentLen=65547, gotLen=65547, hashMatch=true, stderr=""`**。证明 `wslc exec -i` 是干净的 8-bit 原始二进制通道，无 CRLF 破坏或 EOF 误截断。
- **客户端被杀后的孤儿进程行为**：启动 `wslc.exe exec <cid> /bin/sh -c "sleep 47"` 后 600ms 强杀 Windows 侧 `wslc.exe` 进程，随后查询容器内 `ps -ef`，**`PID 34: sleep 47` 依然存活**。
- **结论：** 直接把 `wslc.exe exec` 当作 GAM Operation 或取消通道是不安全的（杀死宿主 CLI 无法保证终止容器内任务），**必须复用 `gam-guest`** 在容器内统一管理进程组取消、持久 Operation 回执与 PTY Resize。

---

## 5. 与 GAM Docker 后端的安全与能力对照矩阵

| GAM 契约项 | Docker Backend（现状） | WSLC Backend（拟议） | 处理策略 |
|---|---|---|---|
| Windows 宿主前置条件 | 需安装 Docker Desktop / Engine | 仅需 Windows 11 + WSL `2.9.3+` / `3.x` | 探测 `wslc.exe --version` 与 `wslc info` |
| 控制面依赖 | `github.com/moby/moby/client` | Go 标准库 `os/exec` 调 `wslc.exe`（零新增依赖） | 保持 `CGO_ENABLED=0` 与零漏洞依赖基线 |
| 资源归属隔离 | Label `org.gaoge.gam.resource` + scope | 相同 Label 规范 + 可选隔离会话 | 严格校验 `Labels` 与 `Mounts`，拒绝非 GAM 资源 |
| 持久化 Workspace 磁盘配额 | 暂不支持硬配额 | **支持 `-d vhd -o SizeBytes=...` 硬配额**（可选，默认可兼容 `guest` 或定容 `vhd`） | 需在配置中明确默认大小或 opt-in 开关 |
| CPU / Memory / tmpfs / shm | 完整 cgroup v2 | 完整支持 `--cpus` / `-m` / `--tmpfs` / `--shm-size` | 与 `normalizeContainerConfig` 共享校验 |
| MemorySwap 限制 | `MemorySwap == Memory`（禁 swap） | WSL2 内核 `memory.swap.max=max`（不可限） | **诚实声明边界**：不能假装禁用了 swap；在 `wslc` 后端文档与能力说明中显式标注 |
| PIDs 限制 | cgroup `pids.max` | UID 0 下无有效 PID 上限 | 默认拒绝工作负载执行；仅显式接受 `--wslc-allow-unbounded-pids` 后启用兼容模式，始终拒绝显式 `PidsLimit`；需要 PID 隔离时使用 Docker |
| `NoNewPrivs` 与僵尸回收 | `no-new-privileges:true` + `Init: true` | WSLC CLI 无对应 flag | 由 `gam-guest` 启动子进程前调用 `PR_SET_NO_NEW_PRIVS` + 极简 PID 1 / `gam-guest` 回收子进程 |
| 文件 API / 持久 Operation / PTY / Desktop | `gam-guest` 经 Docker Exec Attach 流 | **`gam-guest` 经 `wslc.exe exec -i` 二进制流** | 100% 复用现有 `gam-guest` 协议与测试契约 |

---

## 6. 推荐接入架构设计

### 6.1 模块边界（遵循 GAM“先实现实际能力、不造巨型接口”原则）

- **构建约束**：`machine/wslc_windows.go`（`//go:build windows`）与 `machine/wslc_other.go`（非 Windows 返回 `ErrUnsupportedPlatform`），不影响 macOS / Linux 原生构建和交叉编译矩阵。
- **共享策略复用**：从 `machine/docker_policy.go` 抽取无 Moby 依赖的 `normalizeContainerConfig`、`validateContainerLimits`、`normalizeContainerScratch` 与 `gam-guest` 协议编解码逻辑，供 `Docker` 与 `WSLC` 两个容器后端复用，避免重复代码（通过 `tools/quality dup` 零克隆门禁）。
- **控制面（`wslc.exe`）**：
  - 统一通过绝对路径或 `exec.LookPath("wslc.exe")` 解析，严格使用参数切片（无 shell 拼接），分离 `stdout` / `stderr` 并施加 `context.Context` 超时。
  - 所有 GAM 管理的容器与卷打上 `org.gaoge.gam.resource=machine-v1|workspace-v1` 及可选 scope 标签；创建容器前先 `wslc image inspect -f json` 校验 `Os == "linux"` 与 `len(Config.Volumes) == 0`，并用内容寻址 `Image.Id` 锁定创建镜像。
  - 禁用任何宿主目录 bind-mount、端口发布（`-p`/`-P`）与 `--gpus`（除非未来显式设计 GPU 策略）。
- **数据面（复用 `gam-guest`）**：
  - 复用 `scripts/build-guest.sh` 构建的现有 Linux Guest 镜像（含 `/usr/local/bin/gam-guest`）。
  - 文件读写、目录列举、持久 Operation（提交/查询/输出偏移/进程组取消）、交互式 PTY（含 `resize`）与 Desktop（Xvfb）全部通过 `wslc.exe exec -i <cid> /usr/local/bin/gam-guest ...` 执行，语义与现有 Docker 后端完全一致。
  - 针对 `NoNewPrivs=0` 差异，在 `gam-guest`（Linux 构建）启动受控子进程时统一施加 `PR_SET_NO_NEW_PRIVS`（`golang.org/x/sys/unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)`）。

### 6.2 会话策略建议（`--session`）

- 实测发现：`wslc` 默认会自动维护一个持久化每用户会话（`wslc-cli-<user>`），而 `wslc system session enter <dir> --name <name>` 创建的是随外壳退出即销毁的**非永久会话**。
- 因此，生产使用建议：
  - **常规持久模式**：使用默认持久化会话（依赖 GAM 自身的 `org.gaoge.gam.resource` + scope 标签实现资源归属隔离，避免破坏重启后的容器与卷留存）；
  - **自动化测试 / 验收隔离**：通过唯一测试标签 + scope 隔离（或按需探索 `wslc` 后续版本对持久化命名会话的支持），确保测试后完整回收容器与卷。

---

## 7. 风险清单与建议实施路线

### 7.1 主要风险与约束

| 风险 | 等级 | 说明与缓解 |
|---|---|---|
| WSLC 版本门槛与 CLI 演进 | 中 | 需 Windows 11 + WSL `2.9.3+` / `3.x`；WSLC 处于快速演进期，JSON 字段或 CLI 提示语可能微调。接入前通过 `wslc --version` 与 `wslc info` 做版本门禁，并用真实 `wslc.exe` 集成测试守护。 |
| `memory.swap.max=max` 与 `pids.max=max` | 中 | 属于 WSL2 内核与 WSLC CLI 当前客观边界；在 `WSLC` 文档与错误/能力说明中诚实披露，不将其包装为等价于原生 Linux cgroup swap/pids 硬限制。 |
| `wslc.exe` 启动冷延迟 | 低 | 每次 `wslc exec` 需经 Windows 进程 -> `wslservice` -> `wslcsession` -> VM `containerd`，单次调用延迟高于直连本机 Unix Socket；在实现阶段实测并记录 P50/P95 延迟。 |
| 镜像导入体验（本地无外部网络时） | 低 | 需在实施阶段实测 `docker save` 导出 `gam-guest` 镜像再 `wslc load` 导入的兼容性，确保离线开发/CI 闭环。 |

### 7.2 建议分段实施路线（若决定立项）

1. **阶段 1（策略与 Guest 协议解耦）**：从 `machine/docker_*.go` 抽离无 Moby 依赖的 `ContainerConfig` 规范化、资源归属校验与通用 `gam-guest` 流传输接口；为 `gam-guest` 补充 `PR_SET_NO_NEW_PRIVS`（Linux）。
2. **阶段 2（WSLC 控制面与 Workspace 实现）**：新增 `machine/wslc_windows.go`（环境探针、Workspace `guest`/`vhd` 卷管理、镜像校验、容器 Create/Start/Stop/Remove/Inspect、严格 stdout/stderr 分离）与完整 mock CLI 单元测试。
3. **阶段 3（`gam-guest` 数据面接线与真机验收）**：打通 `WSLC` 的文件 API、持久 Operation（去重/冲突/取消/服务重启恢复）、交互式 PTY（含 Resize），接入 `cmd/gam` 与 `internal/server`（opt-in 后端选择），并在本机真实 `wslc 3.0.5.0` 上完成完整端到端验收与零残留验证。
