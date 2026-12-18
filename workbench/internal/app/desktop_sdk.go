package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"log"
	"strings"
	"time"
	"unicode"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

func (j *desktopJob) run(ctx context.Context, authorization string) error {
	switch j.cmd.Kind {
	case "discover":
		return j.discover(ctx)
	case "open":
		return j.open(ctx)
	case "refresh":
		return j.refresh(ctx)
	case "manual", "agent":
		return j.transfer(ctx, authorization)
	case "action":
		return j.apply(ctx)
	case "close", "forget":
		handle := j.lease.handle
		j.lease = desktopLease{}
		j.state = DesktopState{Generation: j.state.Generation}
		if j.cmd.Kind == "forget" {
			j.state.Action.Message = "已停止管理此会话，远端可能仍在运行，请查询确认"
			return nil
		}
		j.state.Action.Message = "桌面会话已关闭"
		return closeDesktop(handle)
	default:
		return j.observe(ctx)
	}
}

func (j *desktopJob) fail(err error) {
	j.state.clearObservation()
	a := requestFailure(err)
	if errors.Is(err, client.ErrDesktopOutcomeUnknown) {
		a = mutationFailure(err)
		a.Error = "桌面请求结果未知，请先查询状态"
		if j.cmd.Kind == "manual" || j.cmd.Kind == "agent" {
			j.lease.token, j.lease.uncertain = "", true
		}
	} else if errors.Is(err, v1.ErrCapabilityUnavailable) {
		a.Error = "该策略或显示当前不可用，请重新查询"
	}
	if j.cmd.Kind == "action" {
		if errors.Is(err, client.ErrDesktopOutcomeUnknown) {
			a.Error, a.Details = "动作结果未知，请核对实际效果，勿重放", v1.CodeOutcomeUnknown
		} else {
			a.Error, a.Details = "动作已拒绝，未送达，请刷新会话状态", v1.DesktopDeliveryNotDelivered
		}
	}
	if j.lease.handle == nil {
		j.state = DesktopState{Generation: j.state.Generation}
	} else {
		j.state.NeedsRefresh = true
	}
	j.state.Action = a
}

func (j *desktopJob) discover(ctx context.Context) error {
	listing, err := j.api.DiscoverDesktops(ctx, j.cmd.Target.MachineID)
	if err != nil {
		return err
	}
	if len(listing.Capabilities) > maxRows || len(listing.Displays) > maxRows || len(listing.Desktops) > maxRows {
		return errors.New("desktop listing exceeds view limits")
	}
	for i := range listing.Capabilities {
		if id := listing.Capabilities[i].AppID; id != j.text(id) {
			return errors.New("unsafe desktop application ID")
		}
	}
	for i := range listing.Displays {
		d := &listing.Displays[i]
		if d.ID != j.text(d.ID) {
			return errors.New("unsafe desktop display ID")
		}
		d.Name = j.text(d.Name)
	}
	s := DesktopState{Generation: j.state.Generation, Loaded: true, Capabilities: listing.Capabilities, Displays: listing.Displays}
	for _, entry := range listing.Desktops {
		if entry.Bound != nil {
			s.Sessions = append(s.Sessions, j.info(entry))
		}
	}
	s.Action.Message = "已查询此机器的桌面能力和协商会话"
	j.state = s
	return nil
}

func (j *desktopJob) open(ctx context.Context) error {
	handle, receipt, err := j.api.OpenStrictDesktop(ctx, j.cmd.Target.MachineID, j.request)
	if err != nil {
		return err
	}
	// The SDK verifies against its fresh discovery. Also match the geometry
	// originally displayed to the user before accepting the new handle.
	if err := j.state.discovery().ValidateBound(j.request, receipt); err != nil {
		return errors.Join(err, closeDesktop(handle))
	}
	j.lease = desktopLease{handle: handle, token: receipt.Control.Token}
	j.state = DesktopState{Generation: j.state.Generation, Active: j.info(receipt)}
	j.state.Action.Message = "已核对绑定，按需选择观察方式"
	return nil
}

func reconcileRefreshedEpoch(prevEpoch, nextEpoch uint64, token *string, uncertain *bool, okMessage string) (bool, string) {
	if nextEpoch != prevEpoch {
		*token, *uncertain = "", false
	}
	if *uncertain {
		return true, "换权结果未确认，尚未查询到新的控制代次"
	}
	return false, okMessage
}

func controlTransferRequest(owner string, epoch uint64, token string) v1.DesktopStrictControl {
	request := v1.DesktopStrictControl{Owner: owner, ExpectedEpoch: epoch}
	if request.Owner == "agent" {
		request.ControlToken = token
	}
	return request
}

func recheckInterruptedRefresh(refresh func(context.Context) error, closeFn func(context.Context) error, logUnconfirmed func()) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if refresh(ctx) != nil || closeFn(ctx) != nil {
		logUnconfirmed()
	}
}

func (j *desktopJob) refresh(ctx context.Context) error {
	current, err := j.lease.handle.Refresh(ctx)
	if err != nil {
		return err
	}
	active := j.info(current)
	needsRefresh, message := reconcileRefreshedEpoch(j.state.Active.Epoch, active.Epoch, &j.lease.token, &j.lease.uncertain, "已核对当前会话状态")
	j.state.Active, j.state.NeedsRefresh, j.state.Action.Message = active, needsRefresh, message
	return nil
}

func (j *desktopJob) transfer(ctx context.Context, authorization string) error {
	s := &j.state.Active
	result, err := j.lease.handle.Control(ctx, controlTransferRequest(j.cmd.Kind, s.Epoch, j.lease.token), authorization)
	if err != nil {
		return err
	}
	s.Owner, s.Epoch, s.NeedsObservation = result.ControlOwner, result.ControlEpoch, result.ObservationNeeded
	j.lease.token = result.Token
	j.state.Action.Message = "控制权已更新，请重新观察"
	return nil
}

func (j *desktopJob) prepareInput(input *DesktopInput) error {
	s := j.state
	if input == nil || !s.CanApply() || j.cmd.FrameVersion != s.FrameVersion || j.lease.observation == "" {
		return errors.New("需要本轮手动接管后的最新私有桌面单帧")
	}
	a := v1.DesktopStrictAction{
		Kind: input.Kind, Key: input.Key, ControlToken: j.lease.token,
		ExpectedEpoch: s.Active.Epoch, ObservationID: j.lease.observation,
	}
	if input.Pixel != nil {
		a.X, a.Y = new(input.Pixel.X), new(input.Pixel.Y)
		a.CoordSpace, a.Button = "frame", "left"
	}
	if input.Text != "" {
		a.Text = new(input.Text)
	}
	if a.ValidateFor(s.Active.Bound, s.Active.Width, s.Active.Height) != nil {
		return errors.New("请核对绑定动作、帧像素、文本长度或单键名称")
	}
	j.action = a
	return nil
}

func (j *desktopJob) apply(ctx context.Context) error {
	result, err := j.lease.handle.Action(ctx, j.action)
	if err != nil {
		return err
	}
	// StrictDesktop validates the delivery, method, epoch and geometry. Never
	// publish the rest of a receipt or infer verification from HTTP success.
	j.state.Action.Details = result.Delivery
	if result.Delivery == v1.DesktopDeliveryVerified {
		j.state.Action.Message = "动作效果已回读，请重新取帧"
	} else {
		j.state.Action.Message = "动作已派发，效果未核实，请重新取帧核对"
	}
	return nil
}

func (j *desktopJob) observe(ctx context.Context) error {
	s := &j.state
	if s.Previewing || j.cmd.Kind == v1.DesktopObservationScreenshot {
		shot, err := j.lease.handle.Screenshot(ctx, j.lease.token)
		if err != nil {
			return err
		}
		s.Frame, err = png.Decode(bytes.NewReader(shot.PNG))
		if err != nil {
			return err
		}
		s.FrameVersion = s.Generation
		s.Action.Message = "已取得所选显示的单帧预览"
		if s.Previewing {
			s.Action.Message = "正在连续预览，仅供查看"
		} else if s.manualPrivate() {
			j.lease.observation = shot.ObservationID
		}
	} else {
		query := v1.DesktopElementQuery{IncludeTree: j.cmd.Kind == v1.DesktopObservationTree, WindowID: j.cmd.WindowID}
		result, err := j.lease.handle.Snapshot(ctx, j.lease.token, query)
		if err != nil {
			return err
		}
		j.showSnapshot(result)
	}
	s.ObservedAt, s.Active.NeedsObservation = time.Now(), false
	return nil
}

func (j *desktopJob) showSnapshot(result v1.DesktopSnapshot) {
	s := &j.state
	s.Action.Message = fmt.Sprintf("共 %d 个窗口", len(result.Windows))
	for _, w := range result.Windows[:min(len(result.Windows), maxRows)] {
		if w.ID != j.text(w.ID) || len(w.ID) > 128 {
			w.ID = ""
		}
		s.Windows = append(s.Windows, DesktopWindow{ID: w.ID, Process: j.text(w.ProcessName), Title: j.text(w.Title)})
	}
	if len(result.Windows) > maxRows {
		s.Action.Message += "，仅显示前 1000 个"
	}
	if j.cmd.WindowID == "" {
		return
	}
	s.TreeWindow = j.cmd.WindowID
	s.Action.Message = fmt.Sprintf("已读取 %d 个控件", len(result.Elements))
	if result.ElementsTruncated {
		s.Action.Message += "，结果已截断"
	}
	for _, e := range result.Elements {
		line := "密码控件（已隐藏）"
		if !e.Password {
			line = j.text(e.Role) + "  " + j.text(e.Name)
		}
		s.Elements = append(s.Elements, strings.Repeat("  ", min(max(e.Depth, 0), 12))+line)
	}
}

func (j *desktopJob) info(s v1.DesktopSession) DesktopInfo {
	// The SDK has validated expiry, policy and control fields. Do not copy
	// Control, ActiveWindow or any other free-form session data to the view.
	expires, err := v1.ParseDesktopExpiry(s.ExpiresAt)
	if err != nil {
		expires = time.Time{}
	}
	bound := *s.Bound
	bound.AppID = j.text(bound.AppID)
	return DesktopInfo{
		ID: j.text(s.ID), DisplayID: j.text(s.DisplayID), Width: s.Width, Height: s.Height,
		Bound: bound, Owner: s.ControlOwner, Epoch: s.ControlEpoch, NeedsObservation: s.ObservationNeeded,
		Locked: s.DesktopLocked, Expires: expires,
	}
}

func (j *desktopJob) text(raw string) string {
	return redactSessionText(j.session.redact, j.lease.token, raw)
}

func closeDesktop(h *client.StrictDesktop) error {
	return closeWithTimeout(h)
}

func closeWithTimeout(h interface{ Close(context.Context) error }) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return h.Close(ctx)
}

func redactSessionText(redact func(string) string, token, raw string) string {
	text := redact(raw)
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, boundedText(text, 256))
}

func cleanupUnconfirmed() {
	log.Print("桌面会话结果未确认，请重新连接查询状态")
}

func retireStrictSession(kind string, err error, unknown bool, uncertain bool, expires time.Time, refresh, closeFn func(context.Context) error, dispose, logUnconfirmed func()) {
	if unknown {
		logUnconfirmed()
		// Only an interrupted action still has a confirmed handle to close.
		if kind != "action" {
			return
		}
	}
	if kind == "refresh" && errors.Is(err, context.Canceled) && !uncertain && time.Now().Before(expires) {
		// The SDK blocks Close after a failed Refresh. Recheck the original
		// binding once with a cleanup deadline independent of the selection.
		recheckInterruptedRefresh(refresh, closeFn, logUnconfirmed)
		return
	}
	dispose()
}

func (j *desktopJob) retire(err error) {
	h := j.lease.handle
	retireStrictSession(j.cmd.Kind, err, errors.Is(err, client.ErrDesktopOutcomeUnknown), j.lease.uncertain, j.state.Active.Expires,
		func(ctx context.Context) error { _, e := h.Refresh(ctx); return e }, func(ctx context.Context) error { return h.Close(ctx) }, j.lease.dispose, cleanupUnconfirmed)
}

func (l desktopLease) dispose() {
	if l.uncertain || l.handle != nil && closeDesktop(l.handle) != nil {
		cleanupUnconfirmed()
	}
}
