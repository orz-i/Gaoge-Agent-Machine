package app

import (
	"context"
	"errors"
	"slices"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

type desktopProvider interface{ Desktops() *client.Client }

func (g *gamAPI) Desktops() *client.Client { return g.client }

type desktopManager struct {
	*Controller
	deviceTasks
	lease desktopLease
}

type desktopLease struct {
	handle      *client.StrictDesktop
	token       string
	observation string
	uncertain   bool
}

// One worker owns the handle until completion. Reset cancels that worker and
// leaves disposal to it, so a close can never race or repeat a pending DELETE.
type desktopJob struct {
	cmd     DesktopCommand
	api     *client.Client
	session *session
	state   DesktopState
	lease   desktopLease
	request v1.DesktopStrictCreate
	action  v1.DesktopStrictAction
}

func (d *desktopManager) prepareLocked(cmd DesktopCommand, signed bool, input *DesktopInput) (*desktopJob, error) {
	if d.closed || d.session == nil || d.session.ctx.Err() != nil || !d.state.DesktopEligible() {
		return nil, errors.New("请在环境页选择运行中的机器")
	}
	provider, ok := d.session.api.(desktopProvider)
	if !ok {
		return nil, errors.New("此连接未提供桌面接口")
	}
	s := d.state.Desktop
	if cmd.Target != d.state.Target() || cmd.Generation != s.Generation || s.Action.Busy || s.Previewing && cmd.Kind != "preview" {
		return nil, errors.New("桌面请求进行中或目标已变化，请核对当前状态")
	}
	j := &desktopJob{cmd: cmd, api: provider.Desktops(), session: d.session, state: s, lease: d.lease}
	if err := j.validate(signed, input); err != nil {
		return nil, err
	}
	return j, nil
}

func (j *desktopJob) validate(signed bool, input *DesktopInput) error {
	s, cmd := j.state, j.cmd
	if j.lease.handle == nil {
		switch cmd.Kind {
		case "discover":
			return nil
		case "open":
			var err error
			j.request, err = s.creation(cmd)
			return err
		}
		return errors.New("只能操作本次协商成功的桌面会话")
	}
	if cmd.Kind == "action" {
		return j.prepareInput(input)
	}
	return s.validateCommand(cmd, signed)
}

func (s DesktopState) validateCommand(cmd DesktopCommand, signed bool) error {
	switch cmd.Kind {
	case "refresh":
		return nil
	case "close":
		if !s.NeedsRefresh {
			return nil
		}
	case "forget":
		if s.NeedsRefresh {
			return nil
		}
	case "manual", "agent":
		if signed && s.CanTransfer(cmd.Kind) {
			return nil
		}
		return errors.New("请核对控制状态和本次操作的外部签名")
	default:
		if s.permitsObservation(cmd) {
			return nil
		}
	}
	return errors.New("当前会话不支持此操作，请刷新会话状态")
}

func (s DesktopState) permitsObservation(cmd DesktopCommand) bool {
	if cmd.Kind == "preview" {
		if s.Previewing {
			return s.CanPreview() && cmd.FrameVersion != 0 && cmd.FrameVersion == s.FrameVersion
		}
		return s.CanPreview() && cmd.FrameVersion == 0
	}
	if !s.CanObserve() || !s.Active.Bound.Observes(cmd.Kind) {
		return false
	}
	if cmd.Kind == v1.DesktopObservationTree {
		return cmd.WindowID != "" && slices.ContainsFunc(s.Windows, func(w DesktopWindow) bool { return w.ID == cmd.WindowID })
	}
	return cmd.WindowID == ""
}

func (d *desktopManager) submit(cmd DesktopCommand, authorization string, input *DesktopInput) error {
	d.mu.Lock()
	j, err := d.prepareLocked(cmd, authorization != "", input)
	if err != nil {
		d.mu.Unlock()
		return err
	}
	generation, launch := d.beginLocked(d.selectionCtx, cmd.Kind == "preview" || j.state.Active.Bound.Observes(cmd.Kind))
	d.lease.observation, j.lease.observation = "", ""
	j.state.Generation = generation
	// A pending live refresh may keep its last image on screen, but it
	// carries no usable observation and the input form is unmounted.
	if !j.state.Previewing {
		j.state.clearObservation()
	}
	j.state.Previewing = cmd.Kind == "preview"
	j.state.Action = ActionState{Busy: true, Message: "正在请求桌面服务…"}
	d.state.Desktop = j.state
	snapshot := d.changedLocked()
	d.mu.Unlock()
	d.publish(snapshot)
	launch(func(ctx context.Context) { d.finish(j, j.run(ctx, authorization)) })
	return nil
}

func (d *desktopManager) finish(j *desktopJob, err error) {
	d.mu.Lock()
	if d.closed || d.session != j.session || d.state.Desktop.Generation != j.state.Generation {
		d.mu.Unlock()
		j.retire(err)
		return
	}
	d.finishedLocked()
	if d.discard {
		j.state = d.state.Desktop
		j.lease.observation = ""
		// A disconnected manual read can revoke the token on the server.
		if err != nil && j.state.Active.Owner == "manual" {
			j.lease.token = ""
			j.state.NeedsRefresh = true
			j.state.Action.Message = "手动观察已中断，请刷新会话状态并重新签名接管"
		}
	} else if err != nil {
		j.fail(err)
	}
	if j.lease.handle != d.lease.handle {
		d.setExpiryLocked(j.lease.handle, j.state.Active.Expires)
	}
	d.lease = j.lease
	j.state.Action.Busy = false
	j.state.HasLease = j.lease.token != ""
	if j.lease.handle != nil && d.state.MachineError != "" {
		j.state.NeedsRefresh = true
	}
	d.state.Desktop = j.state
	snapshot := d.changedLocked()
	d.mu.Unlock()
	d.publish(snapshot)
}

func (d *desktopManager) setExpiryLocked(handle *client.StrictDesktop, expires time.Time) {
	d.stopExpiryLocked()
	if handle == nil {
		return
	}
	d.expiry = time.AfterFunc(time.Until(expires), func() {
		d.mu.Lock()
		if d.lease.handle != handle {
			d.mu.Unlock()
			return
		}
		d.lease = desktopLease{} // Expiry is server-owned. Never delete an expired ID.
		d.resetLocked()
		d.state.Desktop.Action.Message = "会话已到期，请重新查询桌面能力"
		snapshot := d.changedLocked()
		d.mu.Unlock()
		d.publish(snapshot)
	})
}

func (d *desktopManager) resetLocked() {
	var dispose func()
	if d.lease.handle != nil {
		dispose = d.lease.dispose
	}
	d.resetTasksLocked(dispose)
	d.lease = desktopLease{}
	d.state.Desktop = DesktopState{}
}

// A failed machine poll is not evidence that an application stopped. Drop
// observations and require an explicit refresh instead of deleting the app.
func (d *desktopManager) checkMachineLocked() {
	s := &d.state.Desktop
	if s.Generation == 0 || d.state.DesktopEligible() {
		return
	}
	if d.state.MachineError == "" {
		d.resetLocked()
		return
	}
	if d.lease.handle != nil {
		d.clearReadLocked()
		s.NeedsRefresh = true
	} else if s.Loaded && !s.Action.Busy {
		*s = DesktopState{}
	}
}

// Leaving the page discards sensitive observations but retains an opened
// application. Only a read can be cancelled here, never an in-flight transfer.
func (d *desktopManager) hide() {
	d.mu.Lock()
	s := &d.state.Desktop
	if d.closed || !d.reading && s.ObservedAt.IsZero() {
		d.mu.Unlock()
		return
	}
	d.clearReadLocked()
	s.Action = ActionState{Busy: d.reading, Message: "已清除观察内容"}
	snapshot := d.changedLocked()
	d.mu.Unlock()
	d.publish(snapshot)
}

func (d *desktopManager) clearReadLocked() {
	d.discardReadLocked()
	d.lease.observation = ""
	d.state.Desktop.clearObservation()
}

// WaitDesktop is called after Close and outside the UI loop on process exit.
func (c *Controller) WaitDesktop() { c.desktop.workers.Wait() }
