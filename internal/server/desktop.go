package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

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

type desktopControlScreencaster interface {
	StartDisplayScreencastWithControl(context.Context, int, int, int, func(*machine.DesktopScreencastControl), func([]byte, int, int, string) error) error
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

type desktopQuerySnapshotter interface {
	SnapshotWithQuery(context.Context, machine.DesktopElementQuery) (v1.DesktopSnapshot, error)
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

type desktopOptionsScreenshotter interface {
	ScreenshotWithOptions(context.Context, machine.DesktopScreenshotOptions) (machine.DesktopScreenshotResult, error)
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
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_request", err, nil)
		return
	}
	query, err := parseDesktopElementQuery(values)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_request", err, nil)
		return
	}
	s.withDesktop(w, r, func(ctx context.Context, c *computerSession) error {
		state, err := queryDesktopSnapshot(ctx, c.desktop, query)
		if err != nil {
			return err
		}
		jsonResponse(w, http.StatusOK, state)
		return nil
	})
}

func queryDesktopSnapshot(ctx context.Context, desktop desktopController, query machine.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	if reader, ok := desktop.(desktopQuerySnapshotter); ok {
		return reader.SnapshotWithQuery(ctx, query)
	}
	if query.WantsElements() {
		return v1.DesktopSnapshot{}, machine.ErrDesktopAccessibilityUnavailable
	}
	if reader, ok := desktop.(desktopSnapshotter); ok {
		return reader.Snapshot(ctx)
	}
	return v1.DesktopSnapshot{}, errDisabled
}

func parseDesktopElementQuery(values url.Values) (machine.DesktopElementQuery, error) {
	q := machine.DesktopElementQuery{WindowID: values.Get("windowId"), WindowTitle: values.Get("windowTitle"), Role: values.Get("role"), Name: values.Get("name"), AutomationID: values.Get("automationId")}
	for _, key := range []string{"windowId", "windowTitle", "role", "name", "automationId"} {
		if len(values[key]) > 1 {
			return q, fmt.Errorf("%s must occur once", key)
		}
	}
	if entries, exists := values["includeTree"]; exists {
		if len(entries) != 1 {
			return q, errors.New("includeTree must occur once")
		}
		switch entries[0] {
		case "true", "1":
			q.IncludeTree = true
		case "false", "0":
		default:
			return q, errors.New("includeTree must be true, 1, false or 0")
		}
	}
	for key, target := range map[string]*int{"maxDepth": &q.MaxDepth, "maxElements": &q.MaxElements} {
		if entries, exists := values[key]; exists {
			if len(entries) != 1 {
				return q, fmt.Errorf("%s must occur once", key)
			}
			number, err := strconv.Atoi(entries[0])
			if err != nil {
				return q, fmt.Errorf("invalid %s: %w", key, err)
			}
			*target = number
		}
	}
	return q, q.Validate()
}

func setDesktopScreenshotHeaders(w http.ResponseWriter, width, height int, id string) {
	w.Header().Set("X-Desktop-Width", strconv.Itoa(width))
	w.Header().Set("X-Desktop-Height", strconv.Itoa(height))
	w.Header().Set("X-Desktop-Display-Id", id)
}

func setDesktopScreenshotResultHeaders(w http.ResponseWriter, result machine.DesktopScreenshotResult) {
	setDesktopScreenshotHeaders(w, result.Width, result.Height, result.DisplayID)
	if result.DisplayWidth > 0 {
		w.Header().Set("X-Desktop-Display-Width", strconv.Itoa(result.DisplayWidth))
	}
	if result.DisplayHeight > 0 {
		w.Header().Set("X-Desktop-Display-Height", strconv.Itoa(result.DisplayHeight))
	}
	if result.ScaleFactor > 0 {
		w.Header().Set("X-Desktop-Scale-Factor", strconv.FormatFloat(result.ScaleFactor, 'f', -1, 64))
	}
	if result.Region != nil {
		w.Header().Set("X-Desktop-Region", fmt.Sprintf("%d,%d,%d,%d", result.Region.X, result.Region.Y, result.Region.Width, result.Region.Height))
	}
}

func parseDesktopScreenshotOptions(values url.Values) (machine.DesktopScreenshotOptions, error) {
	opts := machine.DesktopScreenshotOptions{DisplayID: values.Get("displayId")}
	if len(values["displayId"]) > 1 {
		return opts, errors.New("displayId must occur once")
	}
	for key, target := range map[string]*int{"maxWidth": &opts.MaxWidth, "maxHeight": &opts.MaxHeight} {
		if entries, exists := values[key]; exists {
			if len(entries) != 1 {
				return opts, fmt.Errorf("%s must occur once", key)
			}
			number, err := strconv.Atoi(entries[0])
			if err != nil {
				return opts, fmt.Errorf("invalid %s: %w", key, err)
			}
			*target = number
		}
	}
	if entries, exists := values["region"]; exists {
		if len(entries) != 1 {
			return opts, errors.New("region must occur once")
		}
		region, err := parseDesktopRegionParam(entries[0])
		if err != nil {
			return opts, err
		}
		opts.Region = region
	}
	return opts, opts.Validate()
}

func parseDesktopRegionParam(raw string) (*v1.DesktopRect, error) {
	parts := strings.Split(raw, ",")
	if len(parts) != 4 {
		return nil, errors.New("region must be x,y,w,h")
	}
	var vals [4]int
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("invalid region value: %w", err)
		}
		vals[i] = n
	}
	return &v1.DesktopRect{X: vals[0], Y: vals[1], Width: vals[2], Height: vals[3]}, nil
}

func desktopError(err error) (int, string) {
	switch {
	case errors.Is(err, machine.ErrDesktopElementNotFound):
		return http.StatusNotFound, "element_not_found"
	case errors.Is(err, machine.ErrDesktopElementStale):
		return http.StatusConflict, "element_stale"
	case errors.Is(err, machine.ErrDesktopActionUnsupported):
		return http.StatusConflict, "action_unsupported"
	case errors.Is(err, machine.ErrDesktopAccessibilityUnavailable):
		return http.StatusNotImplemented, "accessibility_unavailable"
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
