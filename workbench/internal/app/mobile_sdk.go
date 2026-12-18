package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"log"
	"slices"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

func (j *mobileJob) run(ctx context.Context, authorization string) error {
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
		j.lease = mobileLease{}
		j.state = MobileState{Generation: j.state.Generation}
		if j.cmd.Kind == "forget" {
			j.state.Action.Message = "已停止管理此移动设备会话，远端可能仍在运行，请查询确认"
			return nil
		}
		j.state.Action.Message = "移动设备会话已关闭"
		return closeWithTimeout(handle)
	default:
		return j.observe(ctx)
	}
}

func (j *mobileJob) applySoftFailure(err error, code string) (ActionState, bool) {
	s := &j.state
	switch {
	case errors.Is(err, v1.ErrSecureWindowBlocked) || code == v1.CodeSecureWindowBlocked:
		s.SecureBlocked = true
		return ActionState{Message: "当前画面包含受保护窗口（FLAG_SECURE），已拦截截屏"}, true
	case errors.Is(err, v1.ErrOrientationChanged) || code == v1.CodeOrientationChanged:
		s.OrientationChanged = true
		return ActionState{Message: "屏幕方向或尺寸已变化，请重新取帧"}, true
	case errors.Is(err, v1.ErrMobileLocked) || code == v1.CodeMobileLocked:
		s.Active.Locked = true
		return ActionState{Message: "设备已锁定，请解锁后刷新状态"}, true
	case errors.Is(err, v1.ErrElementStale) || code == v1.CodeElementStale:
		return ActionState{Message: "界面已变化，请重新观察"}, true
	default:
		return ActionState{}, false
	}
}

func (j *mobileJob) fail(err error) {
	s := &j.state
	s.clearObservation()
	code := mobileErrorCode(err)
	if soft, ok := j.applySoftFailure(err, code); ok {
		s.Action = soft
		return
	}
	unknown := errors.Is(err, client.ErrMobileOutcomeUnknown) || code == v1.CodeOutcomeUnknown
	a := requestFailure(err)
	switch {
	case unknown:
		a = mutationFailure(err)
		a.Error = "移动设备请求结果未知，请先查询状态"
		if j.cmd.Kind == "manual" || j.cmd.Kind == "agent" {
			j.lease.token, j.lease.uncertain = "", true
		}
	case errors.Is(err, v1.ErrCapabilityUnavailable) || code == v1.CodeCapabilityUnavailable:
		a.Error = "该策略或移动设备能力当前不可用，请重新查询"
	}
	if j.cmd.Kind == "action" {
		if unknown {
			a.Error, a.Details = "动作结果未知，请核对实际效果，勿重放", v1.CodeOutcomeUnknown
		} else {
			a.Error, a.Details = "动作已拒绝，未送达，请刷新会话状态", v1.DesktopDeliveryNotDelivered
		}
	}
	if j.lease.handle == nil {
		j.state = MobileState{Generation: j.state.Generation}
	} else {
		j.state.NeedsRefresh = true
	}
	j.state.Action = a
}

func mobileErrorCode(err error) string {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Detail.Code
	}
	return ""
}

func (j *mobileJob) discover(ctx context.Context) error {
	listing, err := j.api.DiscoverMobiles(ctx, j.cmd.Target.MachineID)
	if err != nil {
		return err
	}
	if len(listing.Capabilities) > maxRows || len(listing.Displays) > maxRows || len(listing.Mobiles) > maxRows {
		return errors.New("mobile listing exceeds view limits")
	}
	for i := range listing.Capabilities {
		listing.Capabilities[i] = j.profile(listing.Capabilities[i])
	}
	for i := range listing.Displays {
		listing.Displays[i].ID = j.text(listing.Displays[i].ID)
		listing.Displays[i].Name = j.text(listing.Displays[i].Name)
	}
	s := MobileState{
		Generation: j.state.Generation, Loaded: true, Capabilities: listing.Capabilities,
		Displays: listing.Displays,
	}
	if listing.Device != nil {
		device := *listing.Device
		device.Platform = j.text(device.Platform)
		device.Model = j.text(device.Model)
		device.OSVersion = j.text(device.OSVersion)
		device.Transport = j.text(device.Transport)
		device.SerialSuffix = j.text(device.SerialSuffix)
		s.Device = &device
	}
	for _, entry := range listing.Mobiles {
		if entry.Bound != nil {
			s.Sessions = append(s.Sessions, j.info(entry))
		}
	}
	s.Action.Message = "已查询此机器的移动设备能力和协商会话"
	j.state = s
	return nil
}

func (j *mobileJob) open(ctx context.Context) error {
	handle, receipt, err := j.api.OpenStrictMobile(ctx, j.cmd.Target.MachineID, j.request)
	if err != nil {
		return err
	}
	if err := j.state.discovery().ValidateBound(j.request, receipt); err != nil {
		return errors.Join(err, closeWithTimeout(handle))
	}
	j.lease = mobileLease{handle: handle, token: receipt.Control.Token}
	j.state = MobileState{Generation: j.state.Generation, Device: j.state.Device, Active: j.info(receipt)}
	j.state.Action.Message = "已核对绑定，按需选择观察方式"
	return nil
}

func (j *mobileJob) refresh(ctx context.Context) error {
	current, err := j.lease.handle.Refresh(ctx)
	if err != nil {
		return err
	}
	active := j.info(current)
	needsRefresh, message := reconcileRefreshedEpoch(j.state.Active.Epoch, active.Epoch, &j.lease.token, &j.lease.uncertain, "已核对当前移动设备会话状态")
	j.state.Active, j.state.NeedsRefresh, j.state.Action.Message = active, needsRefresh, message
	j.state.SecureBlocked, j.state.OrientationChanged = false, false
	return nil
}

func (j *mobileJob) transfer(ctx context.Context, authorization string) error {
	s := &j.state.Active
	result, err := j.lease.handle.Control(ctx, controlTransferRequest(j.cmd.Kind, s.Epoch, j.lease.token), authorization)
	if err != nil {
		return err
	}
	s.Owner, s.Epoch, s.NeedsObservation = result.ControlOwner, result.ControlEpoch, result.ObservationNeeded
	j.lease.token, j.lease.uncertain = result.Token, false
	j.state.SecureBlocked, j.state.OrientationChanged = false, false
	j.state.Action.Message = "移动设备控制权已更新，请重新观察"
	return nil
}

func buildMobileAction(input *MobileInput, token string, epoch uint64, observation string) v1.MobileStrictAction {
	a := v1.MobileStrictAction{
		Kind: input.Kind, TextChannel: input.TextChannel, Key: input.Key, PackageName: input.PackageName,
		Namespace: input.Namespace, SettingKey: input.SettingKey, WindowID: input.WindowID, Ref: input.Ref,
		ControlToken: token, ExpectedEpoch: epoch, ObservationID: observation,
	}
	if input.Kind == "invoke" || input.Kind == "set_value" {
		a.Mode = "accessibility"
	}
	if input.Pixel != nil {
		a.CoordSpace = "frame"
		if input.Kind == "swipe" {
			a.StartX, a.StartY = new(input.Pixel.X), new(input.Pixel.Y)
		} else {
			a.X, a.Y = new(input.Pixel.X), new(input.Pixel.Y)
		}
	}
	if input.EndPixel != nil {
		a.EndX, a.EndY, a.CoordSpace = new(input.EndPixel.X), new(input.EndPixel.Y), "frame"
	}
	if input.DurationMS != 0 {
		a.DurationMS = new(input.DurationMS)
	}
	if input.Kind == "type" || input.Kind == "set_value" {
		a.Text = new(input.Text)
	}
	if input.Kind == "settings_put" {
		a.SettingValue = new(input.SettingValue)
	}
	return a
}

func (j *mobileJob) prepareInput(input *MobileInput) error {
	s := j.state
	if input == nil || !s.CanApply() || j.lease.observation == "" {
		return errors.New("需要本轮手动接管后的最新移动设备观察")
	}
	coordinate := input.Kind == "tap" || input.Kind == "long_press" || input.Kind == "swipe"
	if coordinate && (!j.lease.hasFrame || s.Frame == nil || j.cmd.FrameVersion != s.FrameVersion) {
		return errors.New("坐标动作需要本轮最新移动设备帧")
	}
	a := buildMobileAction(input, j.lease.token, s.Active.Epoch, j.lease.observation)
	if err := a.ValidateFor(s.Active.Bound, s.Active.Width, s.Active.Height); err != nil {
		return errors.New("请核对移动设备绑定动作、帧像素、文本、应用或设置参数")
	}
	j.action = a
	return nil
}

func (j *mobileJob) apply(ctx context.Context) error {
	result, err := j.lease.handle.Action(ctx, j.action)
	if err != nil {
		return err
	}
	j.state.Active.ActivePackage = j.text(result.ActivePackage)
	j.state.Active.NeedsObservation, j.state.Active.Locked = result.ObservationNeeded, result.Locked
	if result.Width > 0 && result.Height > 0 {
		j.state.Active.Width, j.state.Active.Height, j.state.Active.Rotation = result.Width, result.Height, result.Rotation
	}
	j.state.Action.Details = result.Delivery
	if result.Delivery == v1.DesktopDeliveryVerified {
		j.state.Action.Message = "动作效果已回读，请重新观察"
	} else {
		j.state.Action.Message = "动作已派发，效果未核实，请重新观察核对"
	}
	return nil
}

func (j *mobileJob) observe(ctx context.Context) error {
	s := &j.state
	if s.Previewing || j.cmd.Kind == v1.MobileObservationScreenshot {
		shot, err := j.lease.handle.Screenshot(ctx, j.lease.token)
		if err != nil {
			return err
		}
		s.Frame, err = png.Decode(bytes.NewReader(shot.PNG))
		if err != nil {
			return err
		}
		s.FrameVersion = s.Generation
		s.Active.Width, s.Active.Height = shot.Width, shot.Height
		s.Active.Rotation, s.Active.DPI, s.Active.ScaleFactor = shot.Rotation, shot.DPI, shot.ScaleFactor
		s.Action.Message = "已取得移动设备单帧预览"
		if s.Previewing {
			s.Action.Message = "正在连续预览，仅供查看"
		} else if j.state.manualWritable() {
			j.lease.observation = shot.ObservationID
		}
		j.lease.hasFrame = true
	} else {
		var query v1.DesktopElementQuery
		if j.cmd.Kind == v1.MobileObservationTree {
			query = v1.DesktopElementQuery{IncludeTree: true, WindowID: j.cmd.WindowID, MaxDepth: 12, MaxElements: 300}
		}
		result, err := j.lease.handle.Snapshot(ctx, j.lease.token, query)
		if err != nil {
			return err
		}
		j.showSnapshot(result)
	}
	s.SecureBlocked, s.OrientationChanged = false, false
	s.ObservedAt, s.Active.NeedsObservation = time.Now(), false
	return nil
}

func (j *mobileJob) showSnapshot(result v1.MobileSnapshot) {
	s := &j.state
	s.Action.Message = fmt.Sprintf("共 %d 个移动设备窗口", len(result.Windows))
	s.Windows = nil
	for _, window := range result.Windows[:min(len(result.Windows), maxRows)] {
		s.Windows = append(s.Windows, MobileWindow{
			ID: j.text(window.ID), Title: j.text(window.Title), Package: j.text(window.PackageName),
			Active: window.Active, Focused: window.Focused,
		})
	}
	if len(result.Windows) > maxRows {
		s.Action.Message += "，仅显示前 1000 个"
	}
	s.Active.ActivePackage = j.text(result.ActivePackage)
	s.Active.Locked = result.Locked
	s.Active.Width, s.Active.Height, s.Active.Rotation = result.Width, result.Height, result.Rotation
	if result.Displays != nil {
		for _, display := range result.Displays {
			if display.ID == s.Active.DisplayID {
				s.Active.DPI, s.Active.ScaleFactor = display.DPI, display.ScaleFactor
			}
		}
	}
	if j.cmd.WindowID == "" {
		if j.state.manualWritable() {
			j.lease.observation = result.ObservationID
			j.lease.hasFrame = false
		}
		return
	}
	s.TreeWindow = j.text(j.cmd.WindowID)
	s.Action.Message = fmt.Sprintf("已读取 %d 个移动设备控件", len(result.Elements))
	if result.ElementsTruncated {
		s.Action.Message += "，结果已截断"
	}
	s.Elements = nil
	for _, element := range result.Elements {
		actions := slices.Clone(element.Actions)
		for i := range actions {
			actions[i] = j.text(actions[i])
		}
		name, desc := "", ""
		if !element.Password {
			name, desc = j.text(element.Name), j.text(element.ContentDesc)
		}
		s.Elements = append(s.Elements, MobileElement{
			Ref: j.text(element.Ref), Role: j.text(element.Role), Name: name, ContentDesc: desc, WindowID: j.text(element.WindowID), Depth: element.Depth,
			Password: element.Password, Clickable: slices.Contains(actions, "invoke"), Editable: slices.Contains(actions, "set_value"), Actions: actions,
		})
	}
	if j.state.manualWritable() {
		j.lease.observation = result.ObservationID
		j.lease.hasFrame = false
	}
}

func (j *mobileJob) info(s v1.MobileSession) MobileInfo {
	expires, err := v1.ParseDesktopExpiry(s.ExpiresAt)
	if err != nil {
		expires = time.Time{}
	}
	bound := cloneMobileProfile(*s.Bound)
	bound.AllowedPackages = redactStrings(j.session.redact, bound.AllowedPackages)
	return MobileInfo{
		ID: j.text(s.ID), DisplayID: j.text(s.DisplayID), Owner: j.text(s.ControlOwner), ActivePackage: j.text(s.ActivePackage),
		Width: s.Width, Height: s.Height, Rotation: s.Rotation, Bound: bound, SharedChannels: redactStrings(j.session.redact, s.SharedChannels),
		Epoch: s.ControlEpoch, NeedsObservation: s.ObservationNeeded, Locked: s.Locked, Expires: expires,
	}
}

func redactStrings(redact func(string) string, values []string) []string {
	result := make([]string, len(values))
	for i, value := range values {
		result[i] = redactSessionText(redact, "", value)
	}
	return result
}

func (j *mobileJob) profile(profile v1.MobileProfile) v1.MobileProfile {
	profile = cloneMobileProfile(profile)
	profile.AllowedPackages = redactStrings(j.session.redact, profile.AllowedPackages)
	profile.Observations = redactStrings(j.session.redact, profile.Observations)
	for i := range profile.Actions {
		profile.Actions[i].Kind = j.text(profile.Actions[i].Kind)
		profile.Actions[i].CoordSpace = j.text(profile.Actions[i].CoordSpace)
		profile.Actions[i].Key = j.text(profile.Actions[i].Key)
		profile.Actions[i].Mode = j.text(profile.Actions[i].Mode)
		profile.Actions[i].TextChannel = j.text(profile.Actions[i].TextChannel)
		profile.Actions[i].Namespace = j.text(profile.Actions[i].Namespace)
	}
	return profile
}

func (j *mobileJob) text(raw string) string {
	return redactSessionText(j.session.redact, j.lease.token, raw)
}

func mobileCleanupUnconfirmed() {
	log.Print("移动设备会话结果未确认，请重新连接查询状态")
}

func (j *mobileJob) retire(err error) {
	h := j.lease.handle
	retireStrictSession(j.cmd.Kind, err, errors.Is(err, client.ErrMobileOutcomeUnknown), j.lease.uncertain, j.state.Active.Expires,
		func(ctx context.Context) error { _, e := h.Refresh(ctx); return e }, func(ctx context.Context) error { return h.Close(ctx) }, j.lease.dispose, mobileCleanupUnconfirmed)
}

func (l mobileLease) dispose() {
	if l.uncertain || l.handle != nil && closeWithTimeout(l.handle) != nil {
		mobileCleanupUnconfirmed()
	}
}
