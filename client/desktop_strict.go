package client

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

var desktopMachineID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// DiscoverDesktops retrieves negotiated capabilities and redacted sessions on
// one machine. A legacy desktops-only list supplies zero candidates.
func (c *Client) DiscoverDesktops(ctx context.Context, mid string) (v1.DesktopDiscovery, error) {
	if !desktopMachineID.MatchString(mid) {
		return v1.DesktopDiscovery{}, errors.New("invalid desktop machine ID")
	}
	data, _, err := c.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodGet, path: mp(mid) + "/desktops?include=capabilities", wantStatus: http.StatusOK,
	})
	if err != nil {
		return v1.DesktopDiscovery{}, err
	}
	var d v1.DesktopDiscovery
	if err := v1.DecodeDesktopJSON(data, &d); err != nil {
		var legacy struct {
			Desktops []v1.DesktopSession `json:"desktops"`
		}
		if v1.DecodeDesktopJSON(data, &legacy) != nil {
			return v1.DesktopDiscovery{}, err
		}
		for _, s := range legacy.Desktops {
			if s.Bound != nil {
				return v1.DesktopDiscovery{}, err
			}
		}
		d.Desktops, d.Capabilities = legacy.Desktops, []v1.DesktopProfile{}
	}
	seen := make(map[string]bool, len(d.Desktops))
	for i, s := range d.Desktops {
		if s.MachineID != mid || s.Kind != "desktop" || s.ID == "" || seen[s.ID] {
			return v1.DesktopDiscovery{}, errors.New("invalid listed desktop identity")
		}
		seen[s.ID] = true
		d.Desktops[i].Control.Token = ""
	}
	return d, nil
}

// StrictDesktop is the handle to one verified binding. Keep the creation and
// transfer receipts with their respective owners. The handle never supplies a
// missing token, epoch or observation ID. It is safe for concurrent use.
type StrictDesktop struct {
	state *desktopState
}

type desktopState struct {
	client  *Client
	path    string
	expires time.Time

	mu           sync.Mutex
	session      v1.DesktopSession
	mapping      desktopMapping
	transferring bool
	uncertain    bool
	refreshErr   error
	closed       bool
	active       *v1.DesktopSession
	observation  desktopObservation
	seen         map[string]bool
	tokens       map[string]bool
}

// The session fixes display ID and dimensions at creation. Headers may
// establish scale before a display list establishes the (possibly zero) origin.
type desktopMapping struct {
	hasOrigin bool
	x, y      int
	dpi       int
	scale     float64
}

func selectedMapping(id string, displays []v1.DesktopDisplay) desktopMapping {
	for _, display := range displays {
		if display.ID == id {
			return desktopMapping{hasOrigin: true, x: display.X, y: display.Y, dpi: display.DPI, scale: display.ScaleFactor}
		}
	}
	return desktopMapping{}
}

// Check every reported field before committing any new evidence. A partial
// reply cannot replace a previously verified coordinate mapping.
func (m *desktopMapping) merge(next desktopMapping) error {
	if m.hasOrigin && next.hasOrigin && (m.x != next.x || m.y != next.y) ||
		m.dpi != 0 && next.dpi != 0 && m.dpi != next.dpi ||
		m.scale != 0 && next.scale != 0 && m.scale != next.scale {
		return errors.New("desktop display mapping changed")
	}
	if next.hasOrigin {
		m.hasOrigin, m.x, m.y = true, next.x, next.y
	}
	m.dpi, m.scale = cmp.Or(m.dpi, next.dpi), cmp.Or(m.scale, next.scale)
	return nil
}

// OpenStrictDesktop discovers and matches a single candidate immediately
// before POST /strict. Only a complete, matching 201 yields a usable handle.
// On ErrDesktopOutcomeUnknown use DiscoverDesktops to inspect the machine.
func (c *Client) OpenStrictDesktop(ctx context.Context, mid string, req v1.DesktopStrictCreate) (*StrictDesktop, v1.DesktopSession, error) {
	if err := req.Validate(); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	req.Require = cloneDesktopProfile(req.Require)
	d, err := c.DiscoverDesktops(ctx, mid)
	if err != nil {
		return nil, v1.DesktopSession{}, err
	}
	if err := d.Match(req); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	var s v1.DesktopSession
	if err := c.postDesktop(ctx, desktopPath(mid, "strict"), req, "", http.StatusCreated, &s); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	if err := validateCreatedDesktop(mid, req, d, s); err != nil {
		return nil, v1.DesktopSession{}, desktopUnknown(err)
	}
	if len(s.Displays) == 0 && req.DisplayID != "" {
		s.Displays = d.Displays
	}
	expires, err := v1.ParseDesktopExpiry(s.ExpiresAt)
	if err != nil {
		return nil, v1.DesktopSession{}, desktopUnknown(err)
	}
	state := &desktopState{
		client: c, path: desktopPath(mid, s.ID), expires: expires, session: s,
		mapping: selectedMapping(s.DisplayID, s.Displays),
		seen:    make(map[string]bool), tokens: map[string]bool{s.Control.Token: true},
	}
	// Keep the required ID and dimensions in session. Compare optional fields
	// against mapping by value, so subsequent reads can complement the receipt
	// and the caller owns the returned display slice.
	state.session.Displays = nil
	s.Bound = new(cloneDesktopProfile(*s.Bound))
	return &StrictDesktop{state: state}, s, nil
}

func cloneDesktopProfile(p v1.DesktopProfile) v1.DesktopProfile {
	p.Actions, p.Observations = slices.Clone(p.Actions), slices.Clone(p.Observations)
	return p
}

func validateCreatedDesktop(mid string, req v1.DesktopStrictCreate, d v1.DesktopDiscovery, s v1.DesktopSession) error {
	if err := req.ValidateSession(s, mid, time.Now()); err != nil {
		return err
	}
	if err := d.ValidateBound(req, s); err != nil {
		return err
	}
	for _, existing := range d.Desktops {
		if existing.ID == s.ID {
			return errors.New("desktop creation returned an existing session")
		}
	}
	return nil
}

func (d *desktopState) ready() error {
	switch {
	case d.closed:
		return errors.New("desktop closed")
	case d.uncertain:
		return desktopUnknown(errors.New("desktop control state unknown"))
	case d.refreshErr != nil:
		return d.refreshErr
	case d.transferring:
		return errors.New("desktop transfer in progress")
	case !time.Now().Before(d.expires):
		return errors.New("desktop expired")
	}
	return nil
}

// Refresh checks the redacted listing against the original binding. After a
// local takeover or manual disconnect, sign a new manual Control request at
// the returned epoch. This read cannot acquire control or restore a lost token.
func (h *StrictDesktop) Refresh(ctx context.Context) (v1.DesktopSession, error) {
	d := h.state
	d.mu.Lock()
	if d.closed || d.transferring || d.active != nil {
		d.mu.Unlock()
		return v1.DesktopSession{}, errors.New("desktop closed or busy")
	}
	s := d.session
	d.active = &s
	d.mu.Unlock()

	listing, err := d.client.DiscoverDesktops(ctx, s.MachineID)
	var current v1.DesktopSession
	if err == nil {
		current, err = listedDesktop(listing, s)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active != &s {
		return v1.DesktopSession{}, errors.Join(err, errors.New("desktop changed during refresh"))
	}
	d.invalidate()
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && !time.Now().Before(d.expires) {
		err = errors.New("desktop expired")
	}
	if err == nil {
		err = d.mapping.mergeListing(current, listing.Displays)
	}
	d.refreshErr = err
	if err != nil {
		return v1.DesktopSession{}, err
	}
	if current.ControlEpoch > s.ControlEpoch {
		d.session.Control = current.Control
		d.session.ControlOwner, d.session.ControlEpoch = current.ControlOwner, current.ControlEpoch
		d.uncertain = false
	}
	return current, nil
}

func (m *desktopMapping) mergeListing(current v1.DesktopSession, interactive []v1.DesktopDisplay) error {
	next := selectedMapping(current.DisplayID, current.Displays)
	// The top-level displays describe interactive targets only. Even a
	// matching ID there tells us nothing about a private display.
	if current.Bound.Target == v1.DesktopTargetInteractive {
		if err := next.merge(selectedMapping(current.DisplayID, interactive)); err != nil {
			return err
		}
	}
	return m.merge(next)
}

func listedDesktop(listing v1.DesktopDiscovery, s v1.DesktopSession) (v1.DesktopSession, error) {
	for _, current := range listing.Desktops {
		if current.ComputerSession != s.ComputerSession || !s.MatchesListedDisplay(current) {
			continue
		}
		if current.ControlEpoch < s.ControlEpoch || current.ControlEpoch == s.ControlEpoch && current.ControlOwner != s.ControlOwner {
			return v1.DesktopSession{}, errors.New("stale desktop control state")
		}
		req := v1.DesktopStrictCreate{Require: *s.Bound}
		if s.Bound.Target == v1.DesktopTargetInteractive {
			req.DisplayID = s.DisplayID
		} else {
			req.Width, req.Height = s.Width, s.Height
		}
		// Verify the listed profile and the discovery's selected display ID
		// and dimensions. mergeListing checks both sources' optional fields.
		if err := req.ValidateBound(current); err != nil {
			return v1.DesktopSession{}, err
		}
		if err := listing.ValidateBound(req, s); err != nil {
			return v1.DesktopSession{}, err
		}
		return current, nil
	}
	return v1.DesktopSession{}, errors.New("verified desktop missing from discovery")
}

// Close invalidates local observations and sends one DELETE for this verified
// session. A failed close is returned to the caller and is never replayed.
func (h *StrictDesktop) Close(ctx context.Context) error {
	d := h.state
	d.mu.Lock()
	if d.closed || d.refreshErr != nil || !time.Now().Before(d.expires) {
		d.mu.Unlock()
		return errors.New("desktop closed, expired or no longer confirmed")
	}
	d.closed = true
	d.invalidate()
	d.mu.Unlock()
	_, _, err := d.client.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodDelete, path: d.path, wantStatus: http.StatusNoContent,
	})
	return err
}

func (d *desktopState) invalidate() {
	d.active = nil
	d.observation = desktopObservation{}
}
