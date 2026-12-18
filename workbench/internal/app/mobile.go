package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

type mobileManager struct {
	*Controller
	next    uint64
	lease   mobileLease
	cancel  context.CancelFunc
	reading bool
	discard bool
	expiry  *time.Timer
	workers sync.WaitGroup
}

type mobileLease struct {
	handle      *client.StrictMobile
	token       string
	observation string
	uncertain   bool
	hasFrame    bool
}

type mobileJob struct {
	cmd     MobileCommand
	api     *client.Client
	session *session
	state   MobileState
	lease   mobileLease
	request v1.MobileStrictCreate
	action  v1.MobileStrictAction
}

func (m *mobileManager) prepareLocked(cmd MobileCommand, signed bool, input *MobileInput) (*mobileJob, error) {
	if m.closed || m.session == nil || m.session.ctx.Err() != nil || !m.state.MobileEligible() {
		return nil, errors.New("请在环境页选择运行中的 Android 机器")
	}
	provider, ok := m.session.api.(desktopProvider)
	if !ok {
		return nil, errors.New("此连接未提供移动设备接口")
	}
	s := m.state.Mobile
	if cmd.Target != m.state.Target() || cmd.Generation != s.Generation || s.Action.Busy || s.Previewing && cmd.Kind != "preview" {
		return nil, errors.New("移动设备请求进行中或目标已变化，请核对当前状态")
	}
	j := &mobileJob{cmd: cmd, api: provider.Desktops(), session: m.session, state: s, lease: m.lease}
	if err := j.validate(signed, input); err != nil {
		return nil, err
	}
	return j, nil
}

func (j *mobileJob) validate(signed bool, input *MobileInput) error {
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
		return errors.New("只能操作本次协商成功的移动设备会话")
	}
	if cmd.Kind == "action" {
		return j.prepareInput(input)
	}
	return s.validateCommand(cmd, signed)
}

func (s MobileState) validateCommand(cmd MobileCommand, signed bool) error {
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
		return errors.New("请核对移动设备控制状态和本次操作的外部签名")
	default:
		if s.permitsObservation(cmd) {
			return nil
		}
	}
	return errors.New("当前移动设备会话不支持此操作，请刷新会话状态")
}

func (s MobileState) permitsObservation(cmd MobileCommand) bool {
	if cmd.Kind == "preview" {
		if s.Previewing {
			return s.CanPreview() && cmd.FrameVersion != 0 && cmd.FrameVersion == s.FrameVersion
		}
		return s.CanPreview() && cmd.FrameVersion == 0
	}
	if !s.CanObserve() || !s.Active.Bound.Observes(cmd.Kind) {
		return false
	}
	if cmd.Kind == v1.MobileObservationTree {
		return cmd.WindowID != "" && slices.ContainsFunc(s.Windows, func(window MobileWindow) bool { return window.ID == cmd.WindowID })
	}
	return cmd.WindowID == ""
}

func (m *mobileManager) submit(cmd MobileCommand, authorization string, input *MobileInput) error {
	m.mu.Lock()
	j, err := m.prepareLocked(cmd, authorization != "", input)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	ctx, cancel := context.WithTimeout(m.selectionCtx, 30*time.Second)
	m.cancel = cancel
	m.reading, m.discard = cmd.Kind == "preview" || j.state.Active.Bound.Observes(cmd.Kind), false
	m.lease.observation, j.lease.observation = "", ""
	m.lease.hasFrame, j.lease.hasFrame = false, false
	m.next++
	j.state.Generation = m.next
	if !j.state.Previewing {
		j.state.clearObservation()
	}
	j.state.Previewing = cmd.Kind == "preview"
	j.state.Action = ActionState{Busy: true, Message: "正在请求移动设备服务…"}
	m.state.Mobile = j.state
	m.workers.Add(1)
	snapshot := m.changedLocked()
	m.mu.Unlock()
	m.publish(snapshot)
	go func() {
		defer m.workers.Done()
		defer cancel()
		err := j.run(ctx, authorization)
		m.finish(j, err)
	}()
	return nil
}

func (m *mobileManager) finish(j *mobileJob, err error) {
	m.mu.Lock()
	if m.closed || m.session != j.session || m.state.Mobile.Generation != j.state.Generation {
		m.mu.Unlock()
		j.retire(err)
		return
	}
	m.cancel, m.reading = nil, false
	if m.discard {
		j.state = m.state.Mobile
		j.lease.observation, j.lease.hasFrame = "", false
		if err != nil && j.state.Active.Owner == "manual" {
			j.lease.token = ""
			j.state.NeedsRefresh = true
			j.state.Action.Message = "手动观察已中断，请刷新会话状态并重新签名接管"
		}
	} else if err != nil {
		j.fail(err)
	}
	if j.lease.handle != m.lease.handle {
		m.setExpiryLocked(j.lease.handle, j.state.Active.Expires)
	}
	m.lease = j.lease
	j.state.Action.Busy = false
	j.state.HasLease = m.lease.token != ""
	if j.lease.handle != nil && m.state.MachineError != "" {
		j.state.NeedsRefresh = true
	}
	m.state.Mobile = j.state
	snapshot := m.changedLocked()
	m.mu.Unlock()
	m.publish(snapshot)
}

func (m *mobileManager) setExpiryLocked(handle *client.StrictMobile, expires time.Time) {
	if m.expiry != nil {
		m.expiry.Stop()
		m.expiry = nil
	}
	if handle == nil {
		return
	}
	m.expiry = time.AfterFunc(time.Until(expires), func() {
		m.mu.Lock()
		if m.lease.handle != handle {
			m.mu.Unlock()
			return
		}
		m.lease = mobileLease{}
		m.resetLocked()
		m.state.Mobile.Action.Message = "会话已到期，请重新查询移动设备能力"
		snapshot := m.changedLocked()
		m.mu.Unlock()
		m.publish(snapshot)
	})
}

func (m *mobileManager) resetLocked() {
	m.setExpiryLocked(nil, time.Time{})
	if m.cancel != nil {
		m.cancel()
	} else if m.lease.handle != nil {
		m.workers.Go(m.lease.dispose)
	}
	m.cancel, m.reading, m.lease = nil, false, mobileLease{}
	m.state.Mobile = MobileState{}
}

func (m *mobileManager) checkMachineLocked() {
	s := &m.state.Mobile
	if s.Generation == 0 || m.state.MobileEligible() {
		return
	}
	if m.state.MachineError == "" {
		m.resetLocked()
		return
	}
	if m.lease.handle != nil {
		m.clearReadLocked()
		s.NeedsRefresh = true
	} else if s.Loaded && !s.Action.Busy {
		*s = MobileState{}
	}
}

func (m *mobileManager) hide() {
	m.mu.Lock()
	s := &m.state.Mobile
	if m.closed || !m.reading && s.ObservedAt.IsZero() {
		m.mu.Unlock()
		return
	}
	m.clearReadLocked()
	s.Action = ActionState{Busy: m.reading, Message: "已清除移动设备观察内容"}
	snapshot := m.changedLocked()
	m.mu.Unlock()
	m.publish(snapshot)
}

func (m *mobileManager) clearReadLocked() {
	if m.reading {
		m.discard = true
		m.cancel()
	}
	m.lease.observation, m.lease.hasFrame = "", false
	m.state.Mobile.clearObservation()
}

func (c *Controller) WaitMobile() { c.mobile.workers.Wait() }
