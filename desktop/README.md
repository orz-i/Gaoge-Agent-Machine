# GAM MyGo 工作台（便携验证版）

独立 Go module 原生 Windows 工作台：用 GAM 现有认证 client 和 PTY WebSocket
连接远端/本地运行中的机器。终端不会运行工作台本机 shell，也不会启动 GAM 服务。
profile 和令牌仅保存在当前进程内存；切换 profile/机器、断开连接或关闭窗口都会
关闭旧 PTY，不自动重连、不重放输入。durable operations 不受终端生命周期影响。

## 版本和依赖

- MyGo 固定 `github.com/egoist/mygo v1.0.0-beta.9`；插件 `Options.Conn` 提供
  `io.ReadWriteCloser` 和 `Resize(cols, rows int)`。
- `desktop/go.mod` 需要 Go 1.27.3+（本机验证 Go 1.27.4）；根 GAM module 的
  `go 1.26.0` / `toolchain go1.27.4` 不变。
- Ghostty terminal renderer 为 MyGo beta.9 依赖。MyGo CLI 从插件 manifest 按
  Windows GOARCH 下载发布库并核对 SHA-256，然后将 `ghostty-vt.dll` 放入
  `PathResources`；不复制机器上随机找到的 DLL，也不安装系统依赖。SHA 和来源见
  [`resources/licenses/PROVENANCE.txt`](resources/licenses/PROVENANCE.txt)；两份
  MIT 许可证随包交付。
- `desktop/mygo.json` 为 native-only 配置，列出和 `gam.exe` 的资源映射。

## 本地测试和开发构建

从仓库根目录：

```powershell
cd desktop
go test ./...
go vet ./...
go test -race ./internal/app ./internal/workbench
go build -trimpath -o bin/gam-workbench.exe ./cmd/gam-workbench
```

插件原生库测试可通过 MyGo 测试验证其发布 manifest 的下载和 SHA-256；测试库缺失或
不匹配时会报错，不能忽略错误：

```powershell
cd desktop
go test github.com/egoist/mygo/plugins/terminal -run 'TestKeys|TestPaint' -count=1
```

## Windows 便携发布包

从仓库根目录执行（只构建本地文件；不发布、不安装 GUI、不安装 service、不生成
NSIS installer）：

```powershell
.\scripts\build-workbench.ps1 -Arch amd64
# Windows ARM64:
.\scripts\build-workbench.ps1 -Arch arm64
```

也可运行 `sh scripts/build-workbench.sh [amd64|arm64]`。脚本依次：

1. `go build -mod=readonly -trimpath -o desktop/bin/gam.exe ./cmd/gam`，构建与此
   checkout 匹配的 root GAM CLI。
2. 在 `desktop/` 执行
   `go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.9 build -platform windows/amd64 -skip-installer -o bin/portable`
   （ARM64 时使用 `windows/arm64`）。CLI 从依赖插件的已校验 manifest 取得 DLL，
   生产构建 `gam-workbench.exe` 并复制配置资源。
3. `go run ./cmd/portable -arch amd64`（ARM64 相应更换）核对模块版本、目标架构、
   两个 exe 的 Go build info、Ghostty DLL SHA、许可和来源，再写入 `BUNDLE.json`
   与 ZIP。

直接执行上述命令时先进入 `desktop/`，并按所选架构在 `desktop/bin/gam.exe` 准备
匹配的 GAM：

```powershell
cd desktop
go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.9 build -platform windows/amd64 -skip-installer -o bin/portable
go run ./cmd/portable -arch amd64
```

输出位于 `desktop/bin/portable/windows-amd64/`，归档为
`desktop/bin/portable/gam-workbench-windows-amd64.zip`。解压整个 ZIP，保留
`gam-workbench.exe`、`gam.exe`、`ghostty-vt.dll`、`licenses/`、`PORTABLE.txt` 和
`BUNDLE.json` 在同一目录。便携包不含安装程序或更新机制；当前本地构建未签名。

## 终端行为和限制

- 只对快照中 `running` 且 GAM 报告 `terminal` capability 的选中机器启用“打开终端”。
- 空 `machine.Command{}` 让 GAM 选择该机器 shell。输入、输出及列/行 resize 均通过
  GAM 认证 WebSocket；MyGo 列/行顺序会转换为 GAM 行/列。尺寸范围为 1–65535。
- 读操作按需拉取 WebSocket 输出，不创建无界输出队列；UTF-8 和控制字节不做转换。
  GAM `ProcessResult` 单独呈现；EOF、socket 错误和用户关闭不会伪造正常或取消的
  process result。意外断开显示“连接已断开”。
- 网络及终端插件创建/关闭在 worker goroutine 中；UI 回调使用 MyGo UI context
  `Post`，并通过 session generation 拒绝过期 open/poll 结果。
- 基础 UI 控件测试不载入 Ghostty；native terminal 测试用真实 beta.9 库和内存
  MyGo tester 验证输出、键盘、resize 和退出，不启动 GUI 或 shell；缺库/ABI 错误会
  使测试失败。WebSocket 和 controller 生命周期也有自动化测试。IME、DPI、多显示器、
  真实 GUI、生产签名/分发尚未人工验证。
- `/v1/management/status` 仍是暂定 wire reader；状态 schema 将由后续集成提交对齐，
  本次未改动它。

工作台无全局注册、服务安装、browser shell 或本地 terminal process。所有生成的
`bin/`、`build/`、`dist/` 和 MyGo Windows staging 文件由 `.gitignore` 排除。
