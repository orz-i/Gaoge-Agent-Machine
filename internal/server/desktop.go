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
	machine.LegacyGuestInput
	Screenshot(context.Context) ([]byte, error)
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
		c.control = v1.DesktopControl{Mode: "agent", Token: randomComputerID()}
	} else {
		guest, err := s.docker.StartDesktop(c.ctx, m.ID, machine.DesktopOptions{Width: opts.Width, Height: opts.Height})
		if err != nil {
			return err
		}
		c.desktop = guest
	}
	return nil
}

func (s *Server) bindLegacyGuest(c *computerSession) error {
	if _, host := c.desktop.(hostDesktopSurface); host {
		return nil
	}
	token := c.control.Token
	if token == "" {
		token = randomComputerID()
	}
	guest, err := machine.NewLegacyGuestControl(c.ctx, c.desktop, token, func() bool { return s.checkLegacySession(c) }, c.cancel)
	c.guest = guest
	return err
}

func desktopSessionInfo(c *computerSession) v1.DesktopSession {
	if c.strict != nil {
		return c.strict.Info()
	}
	info := v1.DesktopSession{ComputerSession: c.info, Control: c.control}
	if c.guest != nil {
		info.Control = c.guest.State()
	}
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

func legacySnapshot(d *desktopRequest) error {
	if err := d.checkLegacyTarget(d.ctx); err != nil {
		return err
	}
	values, err := url.ParseQuery(d.r.URL.RawQuery)
	if err != nil {
		return errDesktopRequest
	}
	query, err := parseDesktopElementQuery(values)
	if err != nil {
		return errDesktopRequest
	}
	state, err := queryDesktopSnapshot(d.ctx, d.c.desktop, query)
	if err != nil {
		return err
	}
	if !d.legacyAllowed() {
		return errDenied
	}
	jsonResponse(d.w, http.StatusOK, state)
	return nil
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
