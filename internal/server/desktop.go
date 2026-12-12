package server

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type desktopController interface {
	Screenshot(context.Context) ([]byte, error)
	Click(context.Context, int, int) error
	Type(context.Context, string) error
	Key(context.Context, string) error
	Close() error
}

type desktopOwnerController interface {
	ControlOwner() string
	SetControlOwner(string) error
}

type desktopScreencaster interface {
	StartScreencast(context.Context, int, int, int, func([]byte, int, int) error) error
}

type desktopDisplayScreencaster interface {
	StartDisplayScreencast(context.Context, int, int, int, func([]byte, int, int, string) error) error
}

type desktopStateReader interface{ CachedState() v1.DesktopSnapshot }

type desktopEventSubscriber interface {
	SubscribeEvents(context.Context) (<-chan v1.DesktopGesture, <-chan struct{})
}

type desktopActionExecutor interface {
	ExecuteAction(context.Context, v1.DesktopAction) (v1.DesktopActionResult, error)
}

type desktopSnapshotter interface {
	Snapshot(context.Context) (v1.DesktopSnapshot, error)
}

type desktopManualInput interface {
	ManualInput(context.Context, v1.DesktopAction) error
	ReleaseTrackedInputs() error
}

type desktopDisplaySwitcher interface {
	SelectDisplay(context.Context, string) error
}

type desktopDisplayScreenshotter interface {
	ScreenshotDisplay(context.Context, string) ([]byte, int, int, string, error)
}

var (
	_ desktopController = (*machine.Desktop)(nil)
	_ desktopController = (*machine.HostDesktop)(nil)
)

func (s *Server) startDesktop(c *computerSession, m v1.Machine, opts v1.DesktopCreate) error {
	if !m.Desktop {
		return errDisabled
	}
	var err error
	if m.Backend == "local" {
		if !s.allowHostDesktop {
			return errDisabled
		}
		c.desktop, err = s.newHostDesktop(c.ctx, machine.HostDesktopOptions{Width: opts.Width, Height: opts.Height, DisplayID: opts.DisplayID})
	} else {
		c.desktop, err = s.docker.StartDesktop(c.ctx, m.ID, machine.DesktopOptions{Width: opts.Width, Height: opts.Height})
	}
	c.control = v1.DesktopControl{Mode: "agent", Token: randomComputerID()}
	return err
}

func desktopSessionInfo(c *computerSession) v1.DesktopSession {
	c.mu.Lock()
	info := v1.DesktopSession{ComputerSession: c.info, Control: c.control}
	c.mu.Unlock()
	if reader, ok := c.desktop.(desktopStateReader); ok {
		state := reader.CachedState()
		info.ControlOwner, info.ControlEpoch, info.ObservationNeeded = state.ControlOwner, state.ControlEpoch, state.ObservationNeeded
		info.Control.Mode = state.ControlOwner
		info.DisplayID, info.Displays = state.DisplayID, state.Displays
		info.Width, info.Height, info.DesktopLocked = state.Width, state.Height, state.DesktopLocked
		if state.ActiveWindow != nil {
			switch {
			case state.ActiveWindow.Title != "":
				info.ActiveWindow = state.ActiveWindow.Title
			case state.ActiveWindow.ProcessName != "":
				info.ActiveWindow = state.ActiveWindow.ProcessName
			default:
				info.ActiveWindow = state.ActiveWindow.ID
			}
		}
	}
	return info
}

func (s *Server) listDesktops(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	s.computerMu.Lock()
	var candidates []*computerSession
	for _, c := range s.computers {
		if c.info.MachineID == m.ID && c.info.Kind == "desktop" && c.ctx.Err() == nil {
			candidates = append(candidates, c)
		}
	}
	s.computerMu.Unlock()
	items := make([]v1.DesktopSession, 0, len(candidates))
	for _, c := range candidates {
		items = append(items, desktopSessionInfo(c))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	jsonResponse(w, http.StatusOK, map[string]any{"desktops": items})
}

func (s *Server) lookupDesktop(ctx context.Context, mid, id string) (*computerSession, error) {
	if _, err := s.target(ctx, mid); err != nil {
		return nil, err
	}
	s.computerMu.Lock()
	defer s.computerMu.Unlock()
	c := s.computers[id]
	if c == nil || c.info.MachineID != mid || c.info.Kind != "desktop" || c.desktop == nil || c.ctx.Err() != nil {
		return nil, errNotFound
	}
	return c, nil
}

// Host ownership changes and observations must not wait behind long AI input.
// Each controller owns its concurrency; the legacy lease has a separate lock.
func (s *Server) withDesktop(w http.ResponseWriter, r *http.Request, action func(context.Context, *computerSession) error) {
	c, err := s.lookupDesktop(r.Context(), r.PathValue("machine"), r.PathValue("session"))
	if err != nil {
		respondError(w, err, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), computerActionTimeout)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	if err := action(ctx, c); err != nil {
		respondError(w, err, nil)
	}
}

func (s *Server) desktopSnapshot(w http.ResponseWriter, r *http.Request) {
	s.withDesktop(w, r, func(ctx context.Context, c *computerSession) error {
		reader, ok := c.desktop.(desktopSnapshotter)
		if !ok {
			return errDisabled
		}
		state, err := reader.Snapshot(ctx)
		if err != nil {
			return err
		}
		jsonResponse(w, http.StatusOK, state)
		return nil
	})
}

func setDesktopScreenshotHeaders(w http.ResponseWriter, width, height int, id string) {
	w.Header().Set("X-Desktop-Width", strconv.Itoa(width))
	w.Header().Set("X-Desktop-Height", strconv.Itoa(height))
	w.Header().Set("X-Desktop-Display-Id", id)
}

func desktopError(err error) (int, string) {
	switch {
	case errors.Is(err, machine.ErrDesktopLocked):
		return http.StatusConflict, "desktop_locked"
	case errors.Is(err, machine.ErrDesktopInputBlocked):
		return http.StatusConflict, "uipi_blocked"
	case errors.Is(err, machine.ErrDesktopHotkeyBlocked):
		return http.StatusForbidden, "hotkey_blocked"
	case errors.Is(err, machine.ErrHostDesktopUnsupported):
		return http.StatusForbidden, "disabled"
	default:
		return 0, ""
	}
}
