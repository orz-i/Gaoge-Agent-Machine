package workbench

import (
	"context"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestWorkbenchNavigationView(t *testing.T) {
	tt := ui.NewTester(View(context.Background()), 1180, 780)
	if !tt.HasText("环境") || !tt.HasText("连接") || !tt.HasText("本地 API：未连接") {
		t.Fatalf("initial native view texts = %q", tt.Texts())
	}
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("连接设置") || !tt.HasText("Bearer 令牌") || !tt.HasText("配置仅保留在本次会话内") {
		t.Fatalf("connection view texts = %q", tt.Texts())
	}
	if tt.HasText("token") || tt.HasText("Bearer token") {
		t.Fatal("connection view rendered a credential-like value")
	}
	tt.Close()
}
