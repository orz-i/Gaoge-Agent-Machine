package workbench

import (
	"context"
	"fmt"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

type terminalBinding struct {
	term  *ui.Signal[*terminal.Terminal]
	error *ui.Signal[string]
}

// The binding outlives navigation/tab remounts. All emulator construction,
// library loading and disposal run on workers; only signal writes use Post.
func bindTerminal(state *ui.Signal[app.Snapshot], actions Actions) *terminalBinding {
	b := &terminalBinding{term: ui.NewSignal[*terminal.Terminal](nil), error: ui.NewSignal("")}
	uictx := ui.Current()
	alive, generation := true, uint64(0) // UI thread only
	ui.Watch(func() *app.TerminalConn { return state.Get().Terminal.Conn }, func(conn, _ *app.TerminalConn) {
		lifetime, cancel := context.WithCancel(context.Background())
		ui.OnCleanup(cancel)
		generation++
		current := generation
		if old := b.term.Peek(); old != nil {
			b.term.Set(nil)
			go old.Close() //nolint:errcheck // The emulator closes an already-cancelled socket during replacement.
		}
		b.error.Set("")
		if conn == nil {
			return
		}
		go func() {
			term, err := terminal.New(terminal.Options{
				Conn: conn, NoExitMessage: true, Scrollback: 4 << 20,
			})
			if err != nil {
				_ = conn.Close() //nolint:errcheck // Failed emulator creation still disposes its socket, which may already be closed.
			}
			if term != nil {
				// Dispose even if the window closes before it can execute Post.
				go func() {
					<-lifetime.Done()
					_ = term.Close() //nolint:errcheck // Emulator disposal closes the cancelled socket and can race replacement cleanup.
				}()
			}
			uictx.Post(func() {
				if !alive || generation != current || state.Peek().Terminal.Conn != conn || !actions.TerminalCurrent(conn) {
					if term != nil {
						cancel()
					}
					return
				}
				if err != nil {
					// Library errors contain actionable paths and ABI details,
					// never endpoint credentials. Do not silently hide them.
					b.error.Set("原生终端加载失败：" + err.Error())
					return
				}
				b.term.Set(term)
			})
		}()
	})
	ui.OnCleanup(func() {
		alive = false
		generation++
		if term := b.term.Peek(); term != nil {
			go term.Close() //nolint:errcheck // Window disposal closes an already-cancelled terminal socket.
		}
	})
	return b
}

func terminalEligible(snapshot app.Snapshot, id string) bool {
	if !snapshot.Configured {
		return false
	}
	for _, m := range snapshot.Machines {
		if m.ID == id {
			return m.State == "running" && m.Terminal
		}
	}
	return false
}

func terminalStatus(state app.TerminalState) string {
	switch {
	case state.Error != "":
		return state.Error
	case state.Opening:
		return "正在连接终端…"
	case state.Outcome.Result != nil:
		r := state.Outcome.Result
		text := fmt.Sprintf("进程已退出 · 退出码 %d", r.ExitCode)
		if r.Signal != "" {
			text += " · 信号 " + r.Signal
		}
		if r.Cancelled {
			text += " · GAM 报告已取消"
		}
		return text
	case state.Outcome.Err != nil:
		return "连接已断开"
	case state.Outcome.Closed:
		return "终端已关闭（未观察到进程退出）"
	case state.Conn != nil:
		return "终端已连接 · " + state.MachineID
	default:
		return "请选择支持终端的运行中机器，然后打开终端"
	}
}

func terminalPanel(state *ui.Signal[app.Snapshot], selected *ui.Signal[string], actions Actions, binding *terminalBinding) {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8), s.MinHeight(0)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Shrink(0)).Children(func() {
			ui.Button("打开终端").Disabled(func() bool {
				snapshot := state.Get()
				return !terminalEligible(snapshot, selected.Get()) || snapshot.Terminal.Opening || snapshot.Terminal.Conn != nil
			}).OnClick(func() {
				binding.error.Set("")
				if err := actions.OpenTerminal(80, 24); err != nil {
					binding.error.Set(err.Error())
				}
			})
			ui.Button("关闭终端").Disabled(func() bool {
				st := state.Get().Terminal
				return !st.Opening && st.Conn == nil
			}).OnClick(actions.CloseTerminal)
			ui.Text(func() string { return terminalStatus(state.Get().Terminal) }).Style(muted)
		})
		ui.Text(binding.error).Style(s.TextColor(s.Palette.Danger), s.Shrink(0))
		ui.DynamicOn(binding.term.Get, func(term *terminal.Terminal) {
			if term != nil {
				terminal.View(term).Label("GAM 机器终端").Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Focus()
			}
		})
	})
}
