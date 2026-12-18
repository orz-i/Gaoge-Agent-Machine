package app

import (
	"errors"
	"image"
	"slices"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type MobileCommand struct {
	Target       Target
	Generation   uint64
	FrameVersion uint64
	Kind         string // discover, open, refresh, manual, agent, screenshot, windows, tree, preview, action, close, forget
	Offer        int
	DisplayID    string
	Width        int
	Height       int
	WindowID     string
}

type MobileInput struct {
	Kind         string // tap, long_press, swipe, type, key, launch_app, stop_app, pm_clear, settings_put, invoke, set_value
	Pixel        *image.Point
	EndPixel     *image.Point
	DurationMS   int
	Text         string
	TextChannel  string
	Key          string
	PackageName  string
	Namespace    string
	SettingKey   string
	SettingValue string
	WindowID     string
	Ref          string
}

type MobileInfo struct {
	ID, DisplayID, Owner string
	ActivePackage        string
	Width, Height        int
	Rotation             int
	DPI                  int
	ScaleFactor          float64
	Bound                v1.MobileProfile
	SharedChannels       []string
	Epoch                uint64
	NeedsObservation     bool
	Locked               bool
	Expires              time.Time
}

type MobileWindow struct {
	ID, Title, Package string
	Active, Focused    bool
}

type MobileElement struct {
	Ref, Role, Name, ContentDesc  string
	WindowID                      string
	Depth                         int
	Password, Clickable, Editable bool
	Actions                       []string
}

type MobileState struct {
	Generation         uint64
	Action             ActionState
	Loaded             bool
	Device             *v1.MobileDeviceInfo
	Capabilities       []v1.MobileProfile
	Displays           []v1.MobileDisplay
	Sessions           []MobileInfo
	Active             MobileInfo
	HasLease           bool
	NeedsRefresh       bool
	Previewing         bool
	SecureBlocked      bool
	OrientationChanged bool
	FrameVersion       uint64
	ObservedAt         time.Time
	Windows            []MobileWindow
	TreeWindow         string
	Elements           []MobileElement
	Frame              image.Image `json:"-"`
}

func (s Snapshot) MobileEligible() bool {
	if !s.Configured || s.SelectedMachine == "" || s.MachineError != "" {
		return false
	}
	for _, machine := range s.Machines {
		if machine.ID == s.SelectedMachine {
			return machine.State == "running" && machine.Backend == "android"
		}
	}
	return false
}

func (s MobileState) IsPrivileged() bool {
	switch s.Active.Bound.PrivilegeTier {
	case v1.MobilePrivilegeRoot, v1.MobilePrivilegeDeviceOwner, v1.MobilePrivilegeSystemPrivileged:
		return true
	default:
		return false
	}
}

func (s MobileState) CanObserve() bool {
	return !s.NeedsRefresh && !s.Active.Locked && (s.HasLease || s.Active.Bound.InputPolicy == v1.MobilePolicyReadOnly)
}

func (s MobileState) manualWritable() bool {
	return s.HasLease && s.Active.Owner == "manual" && s.Active.Epoch > 1 && s.Active.Bound.InputPolicy != v1.MobilePolicyReadOnly
}

func (s MobileState) CanPreview() bool {
	return s.Active.ID != "" && s.CanObserve() && s.Active.Bound.Observes(v1.MobileObservationScreenshot) &&
		(s.Active.Bound.InputPolicy == v1.MobilePolicyReadOnly || s.manualWritable())
}

func (s MobileState) CanApply() bool {
	return s.manualWritable() && !s.NeedsRefresh && !s.Active.Locked && !s.Action.Busy && !s.Previewing &&
		!s.Active.NeedsObservation && !s.ObservedAt.IsZero() && time.Now().Before(s.Active.Expires)
}

func (s MobileState) CanTransfer(owner string) bool {
	if s.Active.ID == "" || s.NeedsRefresh || s.Active.Bound.InputPolicy == v1.MobilePolicyReadOnly {
		return false
	}
	return owner == "manual" || owner == "agent" && s.Active.Owner == "manual" && s.HasLease
}

func (s MobileState) creation(cmd MobileCommand) (v1.MobileStrictCreate, error) {
	if !s.Loaded || s.Active.ID != "" || cmd.Offer < 0 || cmd.Offer >= len(s.Capabilities) {
		return v1.MobileStrictCreate{}, errors.New("请重新查询并选择移动设备策略")
	}
	require := s.Capabilities[cmd.Offer]
	request := v1.MobileStrictCreate{Require: require}
	if require.Target == v1.MobileTargetInteractive {
		request.DisplayID = cmd.DisplayID
	} else {
		request.Width, request.Height = cmd.Width, cmd.Height
		if request.Width == 0 {
			request.Width = 720
		}
		if request.Height == 0 {
			request.Height = 1280
		}
	}
	if s.discovery().Match(request) != nil {
		return v1.MobileStrictCreate{}, errors.New("请核对移动设备策略、显示器或尺寸")
	}
	return request, nil
}

func (s MobileState) discovery() v1.MobileDiscovery {
	return v1.MobileDiscovery{Mobiles: []v1.MobileSession{}, Capabilities: s.Capabilities, Displays: s.Displays}
}

func (s *MobileState) clearObservation() {
	s.ObservedAt = time.Time{}
	s.Previewing, s.FrameVersion = false, 0
	s.Active.NeedsObservation = s.Active.Epoch != 0
	s.Frame, s.Windows, s.Elements, s.TreeWindow = nil, nil, nil, ""
}

func (s MobileState) clone() MobileState {
	if s.Device != nil {
		device := *s.Device
		s.Device = &device
	}
	s.Capabilities = slices.Clone(s.Capabilities)
	for i := range s.Capabilities {
		s.Capabilities[i] = cloneMobileProfile(s.Capabilities[i])
	}
	s.Displays = slices.Clone(s.Displays)
	s.Sessions = slices.Clone(s.Sessions)
	for i := range s.Sessions {
		s.Sessions[i] = cloneMobileInfo(s.Sessions[i])
	}
	s.Active = cloneMobileInfo(s.Active)
	s.Windows = slices.Clone(s.Windows)
	s.Elements = slices.Clone(s.Elements)
	for i := range s.Elements {
		s.Elements[i].Actions = slices.Clone(s.Elements[i].Actions)
	}
	return s
}

func cloneMobileProfile(profile v1.MobileProfile) v1.MobileProfile {
	profile.AllowedPackages = slices.Clone(profile.AllowedPackages)
	profile.Observations = slices.Clone(profile.Observations)
	profile.Actions = slices.Clone(profile.Actions)
	return profile
}

func cloneMobileInfo(info MobileInfo) MobileInfo {
	info.Bound = cloneMobileProfile(info.Bound)
	info.SharedChannels = slices.Clone(info.SharedChannels)
	return info
}
