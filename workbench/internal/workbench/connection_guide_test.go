package workbench

import (
	"runtime"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func TestConnectionGuideAtMinimumSize(t *testing.T) {
	model := app.InitialSnapshot()
	tt, _, controller, state := settingsTester(t, model, nil)
	shell, command := "含有 gam 的目录打开终端", `./gam connect --local-only --workspace '/path/to/workspace'`
	if runtime.GOOS == "windows" {
		shell, command = "解压目录打开 PowerShell", `.\gam.exe connect --local-only --workspace 'D:\trusted-workspace'`
	}
	for _, hint := range []string{shell, "已有的可信工作区路径", "保持命令窗口打开", "--state-dir", "HTTPS"} {
		if !tt.HasText(hint) {
			t.Fatalf("missing guidance %q in %q", hint, tt.Texts())
		}
	}
	model.DiscoveryMessage = "未能验证本机 GAM，请检查服务与状态目录"
	state.Set(model)
	tt.Frame()
	for _, scale := range []float32{1, 1.25, 1.5, 2} {
		tt.SetScale(scale)
		for _, label := range []string{model.DiscoveryMessage, command, "重新发现本机 GAM", "打开连接设置"} {
			box, ok := tt.Find(label)
			info, found := tt.AccessNamed(label)
			if !ok || !found || info.Offscreen || info.Bounds.Empty() || box.W > info.Bounds.W+1 || box.H > info.Bounds.H+1 {
				t.Fatalf("scale %g clipped %q: box %+v, visible %+v", scale, label, box, info.Bounds)
			}
		}
	}
	viewClick(t, tt, command)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(ui.Cmd, ui.KeyC)
	if got := tt.Clipboard(); got != command {
		t.Fatalf("copied command = %q", got)
	}
	if len(controller.manual)+len(controller.automatic)+len(controller.profiles)+len(controller.taskCalls) != 0 {
		t.Fatal("reading the guide triggered a connection or task")
	}
	viewClick(t, tt, "重新发现本机 GAM")
	if len(controller.manual) != 1 {
		t.Fatal("rediscovery button did not request exactly one attempt")
	}
	viewClick(t, tt, "打开连接设置")
	if !tt.HasText("本机 GAM 状态目录") || !tt.HasText("手动设置连接") {
		t.Fatal("connection settings not reachable from the guide")
	}
}
