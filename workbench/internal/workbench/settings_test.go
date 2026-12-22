package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

type settingsTestController struct {
	workflowViewActions
	intervals         []int
	automatic, manual []string
	profiles          []app.ProfileInfo
	disconnected      int
	connectErr        error
}

func (c *settingsTestController) ConnectAsync(p app.Profile, done func(error)) {
	c.profiles = append(c.profiles, p.Info())
	done(c.connectErr)
}

func (c *settingsTestController) Disconnect() { c.disconnected++ }

func (c *settingsTestController) SetRefreshSeconds(seconds int) error {
	c.intervals = append(c.intervals, seconds)
	return nil
}

func (c *settingsTestController) DiscoverLocalAt(dir string) {
	c.automatic = append(c.automatic, dir)
}

func (c *settingsTestController) RediscoverLocalAt(dir string) {
	c.manual = append(c.manual, dir)
}

func (c *settingsTestController) RediscoverLocal() { c.RediscoverLocalAt("") }

func settingsTester(t *testing.T, model app.Snapshot, read func() (app.Preferences, error)) (*ui.Tester, *settingsActions, *settingsTestController, *ui.Signal[app.Snapshot]) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var jobs sync.WaitGroup
	var actions *settingsActions
	state := ui.NewSignalFunc(model, nil)
	controller := &settingsTestController{}
	tt := ui.NewTester(func() {
		actions = newSettingsActions(ctx, &jobs, controller)
		actions.write = func(app.Preferences) error { return errors.New("无法保存本地偏好") }
		if read != nil {
			actions.load(read)
		}
		render(state, actions)
	}, 900, 640)
	t.Cleanup(func() {
		cancel()
		tt.Close()
		jobs.Wait()
	})
	return tt, actions, controller, state
}

func TestSettingsStartupRespectsManualActions(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name      string
		auto      bool
		automatic []string
		manual    []string
	}{
		{name: "automatic", auto: true, automatic: []string{dir}},
		{name: "disabled"},
		{name: "disconnect", auto: true},
		{name: "editing", auto: true},
		{name: "rediscover", manual: []string{dir}},
		{name: "connect", auto: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := make(chan struct{})
			release := sync.OnceFunc(func() { close(ready) })
			defer release()
			p := app.Preferences{RefreshSeconds: 10, AutoDiscover: tc.auto, StateDir: dir}
			tt, actions, c, _ := settingsTester(t, app.InitialSnapshot(), func() (app.Preferences, error) {
				<-ready
				return p, nil
			})
			switch tc.name {
			case "disconnect":
				actions.Disconnect()
			case "editing", "connect":
				viewClick(t, tt, "连接")
				if save, ok := tt.AccessNamed("保存偏好"); !ok || !save.Disabled || !tt.HasText("正在读取本地偏好") {
					t.Fatal("preferences editable before loading")
				}
				viewFill(t, tt, "API 基础地址", "https://manual.example")
				if tc.name == "connect" {
					viewFill(t, tt, "Bearer 令牌", "test-secret")
					viewClick(t, tt, "应用连接")
					if len(c.profiles) != 1 || c.profiles[0].Endpoint != "https://manual.example" {
						t.Fatal("manual connection blocked by startup")
					}
				}
			case "rediscover":
				viewClick(t, tt, "重新发现本机 GAM")
			}
			release()
			actions.cleanup.Wait()
			tt.Frame()
			if actions.draft() != p || !slices.Equal(c.intervals, []int{10}) || !slices.Equal(c.automatic, tc.automatic) || !slices.Equal(c.manual, tc.manual) {
				t.Fatalf("loaded %+v, intervals %v, automatic %v, manual %v", actions.draft(), c.intervals, c.automatic, c.manual)
			}
		})
	}
}

func TestSettingsDraftDiscoveryAndLiveSave(t *testing.T) {
	model := app.InitialSnapshot()
	model.Configured = true
	model.Profile = app.ProfileInfo{Name: "remote", Endpoint: "https://remote.example"}
	tt, actions, c, state := settingsTester(t, model, nil)
	viewClick(t, tt, "设置连接")
	viewFill(t, tt, "本机 GAM 状态目录", "relative")
	viewClick(t, tt, "保存偏好")
	if !tt.HasText("绝对路径") || actions.busy.Peek() {
		t.Fatal("did not validate directory before saving")
	}
	viewClick(t, tt, "重新发现本机 GAM")
	if len(c.manual) != 0 {
		t.Fatal("rediscovery accepted invalid directory")
	}
	dir := filepath.Join(t.TempDir(), "custom")
	viewFill(t, tt, "本机 GAM 状态目录", dir)
	viewClick(t, tt, "重新发现本机 GAM")
	if !slices.Equal(c.manual, []string{dir}) {
		t.Fatalf("rediscovery dirs: %v", c.manual)
	}
	model.Discovering, model.DiscoveryMessage = true, "正在检查本机 GAM 状态…"
	state.Set(model)
	tt.Frame()
	if button, ok := tt.AccessNamed("重新发现本机 GAM"); !ok || !button.Disabled || !tt.HasText(model.DiscoveryMessage) {
		t.Fatal("missing discovery progress or duplicate action still enabled")
	}
	model.Discovering, model.DiscoveryMessage = false, "未能验证本机 GAM，请检查服务与状态目录"
	state.Set(model)
	tt.Frame()
	if !tt.HasText(model.DiscoveryMessage) || !tt.HasText("当前配置：remote") {
		t.Fatal("discovery failure hid current profile")
	}
	model.DiscoveryMessage = "已发现并连接本机 GAM"
	state.Set(model)
	tt.Frame()
	if button, ok := tt.AccessNamed("重新发现本机 GAM"); !ok || button.Disabled || !tt.HasText(model.DiscoveryMessage) {
		t.Fatal("discovery result or retry unavailable")
	}
	viewClick(t, tt, "启动时在后台自动发现本机 GAM")
	viewClick(t, tt, "仅手动")
	viewClick(t, tt, "保存偏好")
	actions.cleanup.Wait()
	tt.Frame()
	if len(c.intervals) != 0 || !tt.HasText("无法保存本地偏好") {
		t.Fatal("failed save changed active interval or hid error")
	}
	var writes []app.Preferences
	ready := make(chan struct{})
	release := sync.OnceFunc(func() { close(ready) })
	defer release()
	actions.write = func(p app.Preferences) error {
		<-ready
		writes = append(writes, p)
		return nil
	}
	viewClick(t, tt, "保存偏好")
	if reset, ok := tt.AccessNamed("恢复默认"); !ok || !reset.Disabled || !tt.HasText("正在保存本地偏好") {
		t.Fatal("write in progress was not visible")
	}
	viewClick(t, tt, "环境")
	release()
	actions.cleanup.Wait()
	tt.Frame()
	viewClick(t, tt, "连接")
	if !tt.HasText("偏好已保存") || !slices.Equal(c.intervals, []int{0}) || !slices.Equal(writes, []app.Preferences{{StateDir: dir}}) {
		t.Fatalf("save: intervals %v, writes %+v", c.intervals, writes)
	}
	viewClick(t, tt, "恢复默认")
	actions.cleanup.Wait()
	tt.Frame()
	if !tt.HasText("已恢复并保存默认偏好") || actions.draft() != app.DefaultPreferences() || len(writes) != 2 || writes[1] != app.DefaultPreferences() || !slices.Equal(c.intervals, []int{0, 5}) {
		t.Fatalf("reset: intervals %v, writes %+v", c.intervals, writes)
	}
	if len(c.profiles) != 0 || c.disconnected != 0 || len(c.manual) != 1 || len(c.automatic) != 0 {
		t.Fatal("saving settings disturbed the connection")
	}
}

func settingsTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(key, home)
	}
	base, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(base, home) {
		t.Fatalf("user config dir not isolated: %q, %v", base, err)
	}
	return base
}

func TestSettingsStartupWarningPersistsUntilCorrected(t *testing.T) {
	base := settingsTestHome(t)
	if err := app.SavePreferences(app.DefaultPreferences()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "gam-workbench", "preferences.json"), []byte(`{"token":"hidden-example"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tt, actions, c, _ := settingsTester(t, app.InitialSnapshot(), app.LoadPreferences)
	actions.cleanup.Wait()
	tt.Frame()
	if !tt.HasText("已使用默认设置") || tt.HasText("hidden-example") || !slices.Equal(c.automatic, []string{""}) || !slices.Equal(c.intervals, []int{5}) {
		t.Fatal("invalid startup preferences were not safely reported on the initial page")
	}
	tt.Advance(5 * time.Second)
	viewClick(t, tt, "连接")
	if !tt.HasText("已使用默认设置") || tt.HasText("hidden-example") {
		t.Fatal("missing or unsafe inline warning")
	}
	actions.write = app.SavePreferences
	viewClick(t, tt, "恢复默认")
	actions.cleanup.Wait()
	tt.Frame()
	if got, err := app.LoadPreferences(); err != nil || got != app.DefaultPreferences() || !tt.HasText("已恢复并保存默认偏好") {
		t.Fatalf("could not replace invalid preferences: %+v, %v", got, err)
	}
}

func TestSettingsViewPersistsOnlyPreferencesAndFitsWindow(t *testing.T) {
	base := settingsTestHome(t)
	p := app.Preferences{RefreshSeconds: 60, StateDir: filepath.Join(base, "本机 GAM")}
	if err := app.SavePreferences(p); err != nil {
		t.Fatal(err)
	}
	var jobs sync.WaitGroup
	t.Cleanup(jobs.Wait)
	tt := ui.NewTester(View(t.Context(), &jobs), 1180, 780)
	t.Cleanup(tt.Close)
	jobs.Wait()
	tt.Frame()
	viewClick(t, tt, "连接")
	if interval, found := tt.AccessByRole(ui.RoleRadio, "60 秒"); !found || !interval.Checked {
		t.Fatal("stored interval not restored")
	}
	if auto, found := tt.AccessByRole(ui.RoleCheckBox, "启动时在后台自动发现本机 GAM"); !found || auto.Checked {
		t.Fatal("startup discovery opt-out not restored")
	}
	if directory, found := tt.AccessByRole(ui.RoleTextField, "本机 GAM 状态目录"); !found || directory.Value != p.StateDir {
		t.Fatal("state directory not restored")
	}
	for _, size := range [][2]float32{{1180, 780}, {900, 640}} {
		tt.Resize(size[0], size[1])
		for _, scale := range []float32{1, 1.25, 1.5, 2} {
			tt.SetScale(scale)
			for _, label := range []string{"本机 GAM 状态目录", "选择目录…", "重新发现本机 GAM", "保存偏好", "恢复默认", "仅手动", "2 秒", "5 秒", "10 秒", "30 秒", "60 秒", "连接名称", "API 基础地址", "Bearer 令牌", "应用连接", "清除输入"} {
				box, ok := tt.Find(label)
				info, found := tt.AccessNamed(label)
				if !ok || !found || info.Offscreen || info.Bounds.Empty() || box.W > info.Bounds.W+1 || box.H > info.Bounds.H+1 {
					t.Fatalf("%v scale %g clipped %s: box %+v, visible %+v", size, scale, label, box, info.Bounds)
				}
			}
		}
	}
	viewFill(t, tt, "连接名称", "private-profile")
	viewFill(t, tt, "API 基础地址", "https://private.example")
	viewFill(t, tt, "Bearer 令牌", "private-secret")
	viewClick(t, tt, "2 秒")
	viewClick(t, tt, "保存偏好")
	jobs.Wait()
	tt.Frame()
	p.RefreshSeconds = 2
	if got, err := app.LoadPreferences(); err != nil || got != p || !tt.HasText("偏好已保存") {
		t.Fatalf("on-disk preferences: %+v, %v", got, err)
	}
	data, err := os.ReadFile(filepath.Join(base, "gam-workbench", "preferences.json"))
	if err != nil || strings.Contains(string(data), "private-") || strings.Contains(string(data), "private.example") || tt.HasText("private-secret") {
		t.Fatal("session leaked into preferences or UI")
	}
}

func TestSettingsManualFormClearsSecretAndWorksWithoutPreferences(t *testing.T) {
	state := ui.NewSignalFunc(app.InitialSnapshot(), nil)
	controller := &settingsTestController{}
	token, page := ui.NewSignal(""), ui.NewSignal("connections")
	tt := ui.NewTester(func() {
		ui.DynamicOn(page.Get, func(current string) {
			if current == "connections" {
				connectionForm(state, controller, ui.NewSignal("local"), ui.NewSignal("https://example.com"), token, ui.NewSignal(""), page, ui.NewSignal(""))
			}
		})
	}, 744, 550)
	t.Cleanup(tt.Close)
	viewFill(t, tt, "Bearer 令牌", "test-secret")
	if field, ok := tt.AccessByRole(ui.RoleTextField, "Bearer 令牌"); !ok || !field.Password || strings.Contains(field.Value, token.Peek()) || tt.HasText("test-secret") {
		t.Fatal("unmasked password input")
	}
	tt.Key(0, ui.KeyBackspace)
	viewClick(t, tt, "清除输入")
	if err := tt.Focus("Bearer 令牌"); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Cmd, ui.KeyZ)
	if token.Peek() != "" {
		t.Fatal("cleared token recovered by undo")
	}
	viewFill(t, tt, "Bearer 令牌", "test-secret")
	viewClick(t, tt, "重新发现本机 GAM")
	if token.Peek() != "" || !slices.Equal(controller.manual, []string{""}) {
		t.Fatal("legacy rediscovery failed or retained token")
	}
	viewFill(t, tt, "Bearer 令牌", "test-secret")
	controller.connectErr = errors.New("test-secret")
	viewClick(t, tt, "应用连接")
	if !tt.HasText("无法应用连接") || tt.HasText("test-secret") || token.Peek() != "" {
		t.Fatal("unsafe manual failure")
	}
	controller.connectErr = v1.ErrOperationRevision
	viewFill(t, tt, "Bearer 令牌", "test-secret")
	viewClick(t, tt, "应用连接")
	if !tt.HasText("操作协议修订不兼容") || page.Peek() != "connections" || token.Peek() != "" {
		t.Fatal("incompatible session did not leave a safe actionable diagnosis")
	}
	controller.connectErr = nil
	viewFill(t, tt, "Bearer 令牌", "test-secret")
	page.Set("machines")
	tt.Frame()
	if token.Peek() != "" {
		t.Fatal("page change retained token")
	}
	page.Set("connections")
	tt.Frame()
	viewFill(t, tt, "Bearer 令牌", "test-secret")
	viewClick(t, tt, "应用连接")
	if token.Peek() != "" || page.Peek() != "machines" || len(controller.profiles) != 3 || !tt.HasText("已应用连接") {
		t.Fatal("manual connection failed or retained token")
	}
}
