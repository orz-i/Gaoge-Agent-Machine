package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// Container desktops expose only the token-controlled X11 operations.
type desktopSurface interface {
	Screenshot(context.Context) ([]byte, error)
	Click(context.Context, int, int) error
	Type(context.Context, string) error
	Key(context.Context, string) error
	Close() error
}

type hostDesktopSurface interface {
	desktopSurface
	liveControl[v1.DesktopGesture]
	CachedState() v1.DesktopSnapshot
	SnapshotWithQuery(context.Context, v1.DesktopElementQuery) (v1.DesktopSnapshot, error)
	ScreenshotWithOptions(context.Context, v1.DesktopScreenshotOptions) (v1.DesktopScreenshotResult, error)
	StartDisplayScreencastWithControl(context.Context, int, int, int, func(*machine.DesktopScreencastControl), func([]byte, int, int, string) error) error
	ExecuteAction(context.Context, v1.DesktopAction) (v1.DesktopActionResult, error)
	ManualInput(context.Context, v1.DesktopAction) error
	ReleaseTrackedInputs() error
	SelectDisplay(context.Context, string) error
}

var (
	_ desktopSurface     = (*machine.Desktop)(nil)
	_ hostDesktopSurface = (*machine.HostDesktop)(nil)
)

// macOS availability reflects current permissions and console state. After
// explicit opt-in, let StartHostDesktop report the precise startup failure.
func (s *Server) canStartDesktop(m v1.Machine) bool {
	if m.Backend == "local" {
		return s.allowHostDesktop && (m.Desktop || m.OS == "darwin")
	}
	return m.Desktop
}

func (s *Server) startDesktop(c *computerSession, m v1.Machine, opts v1.DesktopCreate) error {
	if !s.canStartDesktop(m) {
		return errDisabled
	}
	if m.Backend == "local" {
		host, err := s.newHostDesktop(c.ctx, machine.HostDesktopOptions{Width: opts.Width, Height: opts.Height, DisplayID: opts.DisplayID})
		if err != nil {
			return err
		}
		c.desktop = host
	} else {
		guest, err := s.docker.StartDesktop(c.ctx, m.ID, machine.DesktopOptions{Width: opts.Width, Height: opts.Height})
		if err != nil {
			return err
		}
		c.desktop = guest
	}
	c.control = v1.DesktopControl{Mode: "agent", Token: randomComputerID()}
	return nil
}

func desktopSessionInfo(c *computerSession) v1.DesktopSession {
	c.mu.Lock()
	info := v1.DesktopSession{ComputerSession: c.info, Control: c.control}
	c.mu.Unlock()
	if reader, ok := c.desktop.(hostDesktopSurface); ok {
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
	candidates := s.computerSessions(m.ID, "desktop")
	items := make([]v1.DesktopSession, 0, len(candidates))
	for _, c := range candidates {
		items = append(items, desktopSessionInfo(c))
	}
	jsonResponse(w, http.StatusOK, map[string]any{"desktops": items})
}

// Host ownership changes and observations must not wait behind long AI input.
// Each controller owns its concurrency; the legacy lease has a separate lock.
func (s *Server) withDesktop(w http.ResponseWriter, r *http.Request, action func(context.Context, *computerSession) error) {
	c, err := s.lookupComputer(r.Context(), r.PathValue("machine"), r.PathValue("session"), "desktop")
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

func queryDesktopSnapshot(ctx context.Context, desktop desktopSurface, query v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	if reader, ok := desktop.(hostDesktopSurface); ok {
		return reader.SnapshotWithQuery(ctx, query)
	}
	if query.WantsElements() {
		return v1.DesktopSnapshot{}, machine.ErrDesktopAccessibilityUnavailable
	}
	return v1.DesktopSnapshot{}, errDisabled
}

func parseDesktopElementQuery(values url.Values) (v1.DesktopElementQuery, error) {
	q := v1.DesktopElementQuery{WindowID: values.Get("windowId"), WindowTitle: values.Get("windowTitle"), Role: values.Get("role"), Name: values.Get("name"), AutomationID: values.Get("automationId")}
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

func setDesktopScreenshotResultHeaders(w http.ResponseWriter, result v1.DesktopScreenshotResult) {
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

func parseDesktopScreenshotOptions(values url.Values) (v1.DesktopScreenshotOptions, error) {
	opts := v1.DesktopScreenshotOptions{DisplayID: values.Get("displayId")}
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
	case errors.Is(err, machine.ErrDesktopCapturePermissionRequired):
		return http.StatusForbidden, "screen_recording_permission_required"
	case errors.Is(err, machine.ErrDesktopInputPermissionRequired):
		return http.StatusForbidden, "accessibility_permission_required"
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
