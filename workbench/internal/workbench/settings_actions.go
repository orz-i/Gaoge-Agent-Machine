package workbench

import (
	"context"
	"slices"
	"sync"

	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

type settingsController interface {
	Actions
	SetRefreshSeconds(int) error
	DiscoverLocalAt(string)
	RediscoverLocalAt(string)
}

// The draft belongs to the window, so switching pages during a save preserves
// the result. Only the three non-sensitive preference values reach the writer.
type settingsActions struct {
	settingsController
	ctx     context.Context
	window  *ui.Context
	cleanup *sync.WaitGroup
	write   func(app.Preferences) error

	loading  bool // UI thread only
	onLoad   func(app.Preferences)
	interval *ui.Signal[int]
	auto     *ui.Signal[bool]
	dir      *ui.Signal[string]
	busy     *ui.Signal[bool]
	info     *ui.Signal[string]
	problem  *ui.Signal[string]
}

var refreshChoices = []int{0, 2, 5, 10, 30, 60}

func newSettingsActions(ctx context.Context, cleanup *sync.WaitGroup, controller settingsController) *settingsActions {
	p := app.DefaultPreferences()
	return &settingsActions{
		settingsController: controller,
		ctx:                ctx,
		window:             ui.Current(),
		cleanup:            cleanup,
		write:              app.SavePreferences,
		interval:           ui.NewSignal(slices.Index(refreshChoices, p.RefreshSeconds)),
		auto:               ui.NewSignal(p.AutoDiscover),
		dir:                ui.NewSignal(p.StateDir),
		busy:               ui.NewSignal(false),
		info:               ui.NewSignal(""),
		problem:            ui.NewSignal(""),
	}
}

// Keep file I/O off the event loop. Only one read or write can be pending,
// and shutdown drains writes without waiting on the UI thread.
func (a *settingsActions) run(message string, work func() func()) {
	a.busy.Set(true)
	a.problem.Set("")
	a.info.Set(message)
	a.cleanup.Go(func() {
		finish := work()
		a.window.Post(func() {
			if a.ctx.Err() == nil {
				a.busy.Set(false)
				a.info.Set("")
				finish()
			}
		})
	})
}

func (a *settingsActions) load(read func() (app.Preferences, error)) {
	if a.ctx.Err() != nil {
		return
	}
	a.loading = true
	a.onLoad = func(p app.Preferences) {
		if p.AutoDiscover {
			a.DiscoverLocalAt(p.StateDir)
		}
	}
	a.run("正在读取本地偏好…", func() func() {
		p, err := read()
		return func() {
			a.loading = false
			if err != nil {
				a.report(err.Error())
			}
			a.apply(p)
			if a.onLoad != nil {
				a.onLoad(p)
				a.onLoad = nil
			}
		}
	})
}

func (a *settingsActions) apply(p app.Preferences) {
	a.interval.Set(slices.Index(refreshChoices, p.RefreshSeconds))
	a.auto.Set(p.AutoDiscover)
	a.dir.Set(p.StateDir)
	if err := a.SetRefreshSeconds(p.RefreshSeconds); err != nil {
		a.report("未能应用刷新间隔，请重新保存偏好")
	}
}

func (a *settingsActions) draft() app.Preferences {
	return app.Preferences{RefreshSeconds: refreshChoices[a.interval.Peek()], AutoDiscover: a.auto.Peek(), StateDir: a.dir.Peek()}
}

func (a *settingsActions) report(message string) {
	a.problem.Set(message)
	a.window.AddToast(ui.Toast{ID: "preferences", Title: message, Type: "error"})
}

func (a *settingsActions) edited() {
	a.window.CloseToast("preferences")
	a.problem.Set("")
	a.info.Set("更改尚未保存")
}

func (a *settingsActions) save(p app.Preferences, success string) {
	if a.busy.Peek() || a.ctx.Err() != nil {
		return
	}
	if err := p.Validate(); err != nil {
		a.problem.Set(err.Error())
		return
	}
	a.window.CloseToast("preferences")
	a.run("正在保存本地偏好…", func() func() {
		err := a.write(p)
		return func() {
			if err != nil {
				a.report(err.Error())
				return
			}
			a.apply(p)
			a.info.Set(success)
		}
	})
}

// A late startup read must never start discovery over a manual operation.
func (a *settingsActions) ConnectAsync(p app.Profile, done func(error)) {
	a.onLoad = nil
	a.settingsController.ConnectAsync(p, done)
}

func (a *settingsActions) Disconnect() {
	a.onLoad = nil
	a.settingsController.Disconnect()
}

func (a *settingsActions) RediscoverLocal() {
	// The environment and monitor shortcuts are usable during the initial
	// read. Honour the saved directory even if auto-discovery is off.
	if a.loading {
		a.onLoad = func(p app.Preferences) { a.RediscoverLocalAt(p.StateDir) }
		a.window.Toast("读取本地偏好后将重新发现本机 GAM…")
		return
	}
	p := a.draft()
	if err := p.Validate(); err != nil {
		a.report(err.Error())
		return
	}
	a.RediscoverLocalAt(p.StateDir)
}
