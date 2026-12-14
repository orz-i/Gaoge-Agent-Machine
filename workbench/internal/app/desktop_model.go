package app

import (
	"errors"
	"image"
	"slices"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// DesktopCommand refers to the exact discovery, binding or window list the
// user saw. Authorization is a separate, single-use argument, never form state
// in the controller or part of a command retained by a confirmation dialog.
type DesktopCommand struct {
	Target       Target
	Generation   uint64
	FrameVersion uint64
	Kind         string
	Offer        int
	DisplayID    string
	WindowID     string
}

// DesktopInput travels only from a single frame's form to its worker. The
// controller supplies the credentials and copies the pixel before returning.
type DesktopInput struct {
	Kind, Key, Text string
	Pixel           *image.Point
}

type DesktopInfo struct {
	ID, DisplayID, Owner string
	Width, Height        int
	Bound                v1.DesktopProfile
	Epoch                uint64
	NeedsObservation     bool
	Locked               bool
	Expires              time.Time
}

type DesktopWindow struct{ ID, Title, Process string }

// DesktopState excludes SDK handles, wire receipts and observation IDs.
// Frame is immutable, shared between polls, and never serialized.
type DesktopState struct {
	Generation   uint64
	Action       ActionState
	Loaded       bool
	Capabilities []v1.DesktopProfile
	Displays     []v1.DesktopDisplay
	Sessions     []DesktopInfo
	Active       DesktopInfo
	HasLease     bool
	NeedsRefresh bool
	Previewing   bool
	FrameVersion uint64
	ObservedAt   time.Time
	Windows      []DesktopWindow
	TreeWindow   string
	Elements     []string
	Frame        image.Image `json:"-"`
}

func (s Snapshot) DesktopEligible() bool {
	if !s.Configured || s.SelectedMachine == "" || s.MachineError != "" {
		return false
	}
	for _, m := range s.Machines {
		if m.ID == s.SelectedMachine {
			return m.State == "running"
		}
	}
	return false
}

func (s DesktopState) CanObserve() bool {
	return !s.NeedsRefresh && !s.Active.Locked && (s.HasLease || s.Active.Bound.InputPolicy == v1.DesktopPolicyReadOnly)
}

func (s DesktopState) manualPrivate() bool {
	a := s.Active
	return s.HasLease && a.Owner == "manual" && a.Epoch > 1 && a.Bound.Target == v1.DesktopTargetManaged &&
		a.Bound.InputPolicy == v1.DesktopPolicyIsolated && a.Bound.AppID != ""
}

func (s DesktopState) CanPreview() bool {
	return s.Active.ID != "" && s.CanObserve() && s.Active.Bound.Observes(v1.DesktopObservationScreenshot) &&
		(s.Active.Bound.InputPolicy == v1.DesktopPolicyReadOnly || s.manualPrivate())
}

func (s DesktopState) CanApply() bool {
	return s.manualPrivate() && s.CanPreview() && !s.Action.Busy && !s.Previewing && !s.Active.NeedsObservation &&
		s.FrameVersion != 0 && !s.ObservedAt.IsZero() && time.Now().Before(s.Active.Expires) &&
		s.Frame != nil && s.Frame.Bounds() == image.Rect(0, 0, s.Active.Width, s.Active.Height)
}

func (s DesktopState) CanTransfer(owner string) bool {
	if s.Active.ID == "" || s.NeedsRefresh || s.Active.Bound.InputPolicy == v1.DesktopPolicyReadOnly {
		return false
	}
	return owner == "manual" || owner == "agent" && s.Active.Owner == "manual" && s.HasLease
}

func (s DesktopState) creation(cmd DesktopCommand) (v1.DesktopStrictCreate, error) {
	if !s.Loaded || s.Active.ID != "" || cmd.Offer < 0 || cmd.Offer >= len(s.Capabilities) {
		return v1.DesktopStrictCreate{}, errors.New("请重新查询并选择桌面策略")
	}
	r := v1.DesktopStrictCreate{Require: s.Capabilities[cmd.Offer], DisplayID: cmd.DisplayID}
	if r.Require.Target == v1.DesktopTargetManaged {
		r.Width, r.Height = 800, 600
	}
	if s.discovery().Match(r) != nil {
		return v1.DesktopStrictCreate{}, errors.New("请核对桌面策略和所选显示器")
	}
	return r, nil
}

func (s DesktopState) discovery() v1.DesktopDiscovery {
	return v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: s.Capabilities, Displays: s.Displays}
}

func (s *DesktopState) clearObservation() {
	s.ObservedAt = time.Time{}
	s.Previewing, s.FrameVersion = false, 0
	s.Active.NeedsObservation = s.Active.Epoch != 0
	s.Frame, s.Windows, s.Elements, s.TreeWindow = nil, nil, nil, ""
}

func (s DesktopState) clone() DesktopState {
	s.Capabilities = slices.Clone(s.Capabilities)
	for i := range s.Capabilities {
		s.Capabilities[i] = cloneProfile(s.Capabilities[i])
	}
	s.Displays = slices.Clone(s.Displays)
	s.Sessions = slices.Clone(s.Sessions)
	for i := range s.Sessions {
		s.Sessions[i].Bound = cloneProfile(s.Sessions[i].Bound)
	}
	s.Active.Bound = cloneProfile(s.Active.Bound)
	s.Windows, s.Elements = slices.Clone(s.Windows), slices.Clone(s.Elements)
	return s
}

func cloneProfile(p v1.DesktopProfile) v1.DesktopProfile {
	p.Observations, p.Actions = slices.Clone(p.Observations), slices.Clone(p.Actions)
	return p
}
