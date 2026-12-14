package workbench

import (
	"context"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestWorkbenchNavigationView(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Keep this view-only test independent of the user's local GAM state.
	var cleanup sync.WaitGroup
	t.Cleanup(cleanup.Wait)
	tt := ui.NewTester(View(ctx, &cleanup), 1180, 780)
	t.Cleanup(tt.Close)
	if !tt.HasText("环境") || !tt.HasText("连接") || !tt.HasText("本地 API：未连接") {
		t.Fatalf("initial native view texts = %q", tt.Texts())
	}
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"连接设置", "Bearer 令牌", "配置仅保留在本次会话内", "重新发现本机 GAM", "后台自动发现本机 GAM", "验证实时状态", "未发现可用服务时，请手动设置连接", "远程节点须手动添加并使用 HTTPS"} {
		if !tt.HasText(text) {
			t.Fatalf("missing setup/discovery wording %q in %q", text, tt.Texts())
		}
	}
	if tt.HasText("test-token") || tt.HasText("Bearer token") {
		t.Fatal("connection view rendered a credential-like value")
	}
}
