# GAM MyGo 工作台（Beta 验证版）

这是 GAM Phase 2 的独立 Windows-first 原生桌面壳。它是一个单独的 Go
module，不改变仓库根模块的 Go 版本或工具链，也不包含网页资源、前端构建
或生产就绪承诺。

## 版本与构建

- MyGo **固定为** `github.com/egoist/mygo v1.0.0-beta.9`，没有使用 latest 或
  beta.10。
- `desktop/go.mod` 要求 Go 1.27.3，开发构建使用 `go1.27.4`。这与 MyGo
  Beta.9 的模块声明一致。
- `desktop/go.mod` 通过 `replace ... => ../` 使用当前 checkout 的 GAM
  `client` 包；这是本地开发替换，不是新的根模块依赖边界。没有 `go.work`。
- 直接构建：

  ```powershell
  cd desktop
  go test ./...
  go build ./cmd/gam-workbench
  ```

  或从仓库根目录运行 `scripts/build-workbench.ps1` /
  `scripts/build-workbench.sh`。脚本不会安装 Go、MyGo 或其他依赖；缺少依赖
  时会让 Go 直接报告错误。

## 当前壳的范围

原生 MyGo UI 提供：

- 顶部工具栏：设置连接、刷新、断开；
- 左侧导航：环境、工作区、任务、连接；
- 主区域：机器表格、机器详情 / 连接状态 / 终端标签页；
- 底部：服务/进程、本地 API、隧道、刷新时间；
- 连接表单：地址、名称和 Bearer 令牌仅存在本次进程会话，令牌始终使用
  MyGo 的密码输入控件，不写入 UI 文本、日志或配置文件。

本阶段没有自动读取配置文件：Windows 私有配置文件的格式、ACL、备份与
密钥轮换协议尚未确定，因此采用显式设置表单而不是猜测文件权限。

## API 边界

`internal/app` 只持有连接 profile、轮询控制器和无凭据的 UI snapshot。
GAM adapter 调用现有的 `client.New` 与 `ListMachines`，不读取 tunnel
credentials、不启动 `gam`、不复制 host business logic。

管理状态通过单独的 transport compatibility reader 请求：

```text
GET /v1/management/status
Authorization: Bearer <profile token>
```

`internal/management` 的 decoder 是临时、可扩展的 wire reader，不是对后端
最终 schema 的冻结。状态模型把 service/process、local API、tunnel、last
error/time 分开。机器列表 HTTP 成功不会推断隧道或本地 API 已连接；状态接口
缺失、失败或未知字段会显示“状态接口不可用”或“未连接/未知”。轮询和请求
取消在 `Controller` 中运行，不在 UI callback 里执行网络 I/O。

远程连接已经留有 profile kind 和 API 工厂 seam，但当前仍复用同一认证 API
adapter；远程端点必须 HTTPS，回环 HTTP 仅用于本机 IP。

## Windows-first 验证清单（尚未宣称已验证）

在 Beta 验证阶段需要在真实 Windows 机器上逐项检查：

- 中文输入法：连接名、地址和其他文本框的组合输入、候选确认与退格；
- 原生终端输入与快捷键（终端尚未在本壳中启用）；
- 125%、150%、200% DPI 下的工具栏、表格和详情布局；
- 多显示器移动、缩放与窗口最小尺寸；
- 机器表格与详情区域的滚动、键盘导航和选中状态；
- 复制/粘贴与密码字段不泄露令牌；
- Ctrl+R 刷新、Tab 导航和其他预期快捷键；
- 若启用 MyGo terminal plugin，发布包中 `ghostty-vt.dll` 的版本、架构、SHA
  与加载路径，并确认没有隐藏 DLL 加载失败。

当前仓库只验证了无窗口 MyGo tester、模块测试和本机编译；以上清单没有被
本次工作当作已通过。

## 仍需 Beta 风险

- `/v1/management/status` 的后端 schema 尚在 finalize；decoder 需要与最终
  contract 对齐，并补充契约测试。
- 真实 Windows GPU、DPI、IME、多屏和发布资源尚未验证。
- 终端没有接入 GAM terminal API，也没有打包 `ghostty-vt.dll`；当前终端页
  明确是占位，不会启动本地 shell。
- 尚未决定安全的 Windows profile 持久化方案，因此没有持久化凭据能力。
