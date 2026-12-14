package v1

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"time"
)

// ErrCapabilityUnavailable identifies a well-formed request with no single
// eligible candidate. Malformed requests must be rejected separately (400).
var ErrCapabilityUnavailable = errors.New(CodeCapabilityUnavailable)

var (
	desktopID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// These opaque values must round-trip through a single HTTP header value.
	desktopHeaderID = regexp.MustCompile(`^[\x21-\x2b\x2d-\x7e]{1,256}$`)
	desktopKey      = regexp.MustCompile(`^([a-z0-9]|enter|return|tab|backspace|escape|esc|left|right|up|down|home|end|delete|insert|pageup|pagedown|space|f([1-9]|1[0-2]))$`)
	desktopExpiry   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
)

// Validate checks the shape of a requirement. Whether a known combination is
// available (e.g. interactive + isolated) is decided by DesktopDiscovery.Match.
func (r DesktopStrictCreate) Validate() error {
	if err := r.Require.Validate(); err != nil {
		return err
	}
	if r.Require.Target == DesktopTargetManaged {
		if r.DisplayID != "" || r.Width < 320 || r.Width > 1920 || r.Height < 200 || r.Height > 1080 {
			return errors.New("managed desktop requires width 320..1920 and height 200..1080 without displayId")
		}
	} else if !desktopHeaderID.MatchString(r.DisplayID) || r.Width != 0 || r.Height != 0 {
		return errors.New("interactive desktop requires only displayId")
	}
	return nil
}

// Validate checks the profile syntax, including the distinction between []
// and a missing actions list. Candidates and bindings must also be supported.
func (p DesktopProfile) Validate() error {
	switch p.Target {
	case DesktopTargetManaged:
		if !desktopID.MatchString(p.AppID) {
			return errors.New("managed desktop requires an application ID")
		}
	case DesktopTargetInteractive:
		if p.AppID != "" {
			return errors.New("interactive desktop forbids appId")
		}
	default:
		return errors.New("invalid desktop target")
	}
	switch p.InputPolicy {
	case DesktopPolicyReadOnly, DesktopPolicyIsolated, DesktopPolicyShared, DesktopPolicyTargeted:
	default:
		return errors.New("invalid desktop inputPolicy")
	}
	if p.Actions == nil || (len(p.Actions) == 0) != (p.InputPolicy == DesktopPolicyReadOnly) {
		return errors.New("actions must be present and empty only for read_only")
	}
	if err := p.validateObservations(); err != nil {
		return err
	}
	seen := make(map[DesktopActionSpec]bool, len(p.Actions))
	for _, spec := range p.Actions {
		if seen[spec] || spec.Validate() != nil {
			return errors.New("invalid or repeated desktop action specification")
		}
		seen[spec] = true
	}
	return nil
}

func (p DesktopProfile) validateObservations() error {
	seen := make(map[string]bool)
	for _, name := range p.Observations {
		switch name {
		case DesktopObservationScreenshot, DesktopObservationWindows, DesktopObservationTree:
		default:
			return errors.New("unknown desktop observation")
		}
		if seen[name] {
			return errors.New("repeated desktop observation")
		}
		seen[name] = true
	}
	if len(seen) == 0 || seen[DesktopObservationTree] && !seen[DesktopObservationWindows] {
		return errors.New("observations required and tree requires windows")
	}
	return nil
}

// Validate checks the exact arguments for one action kind. A requested right
// click, for example, is unambiguous but cannot be offered by this version.
func (s DesktopActionSpec) Validate() error {
	want := DesktopActionSpec{Kind: s.Kind}
	switch s.Kind {
	case "click":
		want.CoordSpace = "frame"
		if s.Button == "left" || s.Button == "right" || s.Button == "middle" {
			want.Button = s.Button
		} else {
			return errors.New("invalid desktop click button")
		}
	case "type":
	case "key":
		if !desktopKey.MatchString(s.Key) {
			return errors.New("expected one desktop key")
		}
		want.Key = s.Key
	case "invoke", "set_value":
		want.Mode = "accessibility"
	default:
		return errors.New("invalid desktop action kind")
	}
	if s != want {
		return errors.New("invalid arguments for desktop action kind")
	}
	return nil
}

// supported is deliberately narrower than requirement syntax. It applies to
// both sides of a match, so an invalid offer cannot enable a new input path.
func (p DesktopProfile) supported() bool {
	if p.Validate() != nil || (p.Target == DesktopTargetManaged) != (p.InputPolicy == DesktopPolicyIsolated) {
		return false
	}
	targeted := p.InputPolicy == DesktopPolicyTargeted
	for _, action := range p.Actions {
		if (action.Mode == "accessibility") != targeted || action.Kind == "click" && action.Button != "left" {
			return false
		}
	}
	if targeted {
		return p.Observes(DesktopObservationTree)
	}
	return p.InputPolicy == DesktopPolicyReadOnly || p.Observes(DesktopObservationScreenshot)
}

// Observes reports membership in an already validated binding.
func (p DesktopProfile) Observes(name string) bool {
	return slices.Contains(p.Observations, name)
}

// Covers checks one complete candidate. AppID is an exact match against the
// machine's authorized offers, never a path, pattern or caller-supplied command.
func (p DesktopProfile) Covers(require DesktopProfile) bool {
	return p.supported() && require.supported() && p.covers(require)
}

func (p DesktopProfile) covers(require DesktopProfile) bool {
	if p.Target != require.Target || p.InputPolicy != require.InputPolicy || p.AppID != require.AppID {
		return false
	}
	for _, name := range require.Observations {
		if !p.Observes(name) {
			return false
		}
	}
	for _, action := range require.Actions {
		if !slices.Contains(p.Actions, action) {
			return false
		}
	}
	return true
}

// Validate rejects incomplete discovery (including a legacy list), ambiguous
// display identities and negotiated listings that would expose a write token.
func (d DesktopDiscovery) Validate() error {
	if d.Desktops == nil || d.Capabilities == nil {
		return errors.New("desktops and capabilities lists required")
	}
	for _, session := range d.Desktops {
		if session.Bound != nil {
			if err := session.validateListing(); err != nil {
				return err
			}
		}
	}
	interactive := false
	for _, p := range d.Capabilities {
		if !p.supported() {
			return errors.New("invalid desktop capability")
		}
		interactive = interactive || p.Target == DesktopTargetInteractive
	}
	if interactive != (len(d.Displays) > 0) {
		return errors.New("interactive capabilities and displays must be offered together")
	}
	return validateDesktopDisplays(d.Displays)
}

func (s DesktopSession) validateListing() error {
	if _, err := s.expiry(); err != nil {
		return err
	}
	if !s.Bound.supported() || s.Control.Token != "" {
		return errors.New("invalid negotiated desktop listing")
	}
	if err := s.validateDisplay(); err != nil {
		return err
	}
	if s.Bound.InputPolicy == DesktopPolicyReadOnly {
		return s.validateInitialControl()
	}
	if s.Control.Mode != s.ControlOwner || s.ControlEpoch == 0 || s.ControlOwner != "agent" && s.ControlOwner != "manual" {
		return errors.New("invalid listed desktop control state")
	}
	return nil
}

func validateDesktopDisplays(displays []DesktopDisplay) error {
	seen := make(map[string]bool, len(displays))
	for _, display := range displays {
		if !desktopHeaderID.MatchString(display.ID) || seen[display.ID] || display.Width <= 0 || display.Height <= 0 ||
			display.DPI < 0 || display.ScaleFactor < 0 || math.IsNaN(display.ScaleFactor) || math.IsInf(display.ScaleFactor, 0) {
			return errors.New("invalid desktop display or duplicate displayId")
		}
		seen[display.ID] = true
	}
	return nil
}

func desktopDisplay(displays []DesktopDisplay, id string) (DesktopDisplay, bool) {
	for _, display := range displays {
		if display.ID == id {
			return display, true
		}
	}
	return DesktopDisplay{}, false
}

// Match must succeed before starting resources. An empty, valid discovery is
// allowed and can never match. A display is never selected by default.
func (d DesktopDiscovery) Match(r DesktopStrictCreate) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if err := d.Validate(); err != nil {
		return err
	}
	if !r.Require.supported() {
		return ErrCapabilityUnavailable
	}
	if _, ok := desktopDisplay(d.Displays, r.DisplayID); r.DisplayID != "" && !ok {
		return ErrCapabilityUnavailable
	}
	for _, p := range d.Capabilities {
		if p.covers(r.Require) {
			return nil
		}
	}
	return ErrCapabilityUnavailable
}

// ValidateBound additionally checks the display selected at discovery. This
// detects a replaced or resized display even when the opaque ID was reused.
func (d DesktopDiscovery) ValidateBound(r DesktopStrictCreate, s DesktopSession) error {
	if err := d.Match(r); err != nil {
		return err
	}
	if err := r.ValidateBound(s); err != nil {
		return err
	}
	if r.DisplayID == "" {
		return nil
	}
	return s.checkMapping(d.Displays)
}

// ValidateBound verifies the actual profile and geometry. Supersets are valid
// offers but invalid bindings. The order of observations and actions is immaterial.
func (r DesktopStrictCreate) ValidateBound(s DesktopSession) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if s.Bound == nil || !s.Bound.Covers(r.Require) || !r.Require.covers(*s.Bound) {
		return errors.New("desktop binding differs from requirement")
	}
	if s.DesktopLocked {
		return errors.New("locked desktop display")
	}
	if r.DisplayID != "" {
		if r.DisplayID != s.DisplayID {
			return errors.New("desktop displayId changed")
		}
	} else if r.Width != s.Width || r.Height != s.Height {
		return errors.New("managed desktop dimensions changed")
	}
	return s.validateDisplay()
}

func (s DesktopSession) validateDisplay() error {
	if !desktopHeaderID.MatchString(s.DisplayID) || s.Width <= 0 || s.Height <= 0 {
		return errors.New("invalid desktop display")
	}
	if err := validateDesktopDisplays(s.Displays); err != nil {
		return err
	}
	return s.checkMapping(s.Displays)
}

func (s DesktopSession) checkMapping(displays []DesktopDisplay) error {
	if len(displays) == 0 {
		return nil
	}
	display, ok := desktopDisplay(displays, s.DisplayID)
	if !ok || display.Width != s.Width || display.Height != s.Height {
		return errors.New("inconsistent bound desktop geometry")
	}
	if bound, ok := desktopDisplay(s.Displays, s.DisplayID); ok && !bound.sameMapping(display, false) {
		return errors.New("desktop display mapping changed")
	}
	return nil
}

// MatchesListedDisplay compares a creation receipt with a validated listing.
// Listings can omit displays, DPI and scale. Compare the selected display's
// reported mapping without treating an omitted value as a new baseline.
func (s DesktopSession) MatchesListedDisplay(listed DesktopSession) bool {
	if listed.DisplayID != s.DisplayID || listed.Width != s.Width || listed.Height != s.Height {
		return false
	}
	if len(s.Displays) == 0 || len(listed.Displays) == 0 {
		return true
	}
	bound, haveBound := desktopDisplay(s.Displays, s.DisplayID)
	current, haveCurrent := desktopDisplay(listed.Displays, listed.DisplayID)
	return haveBound && haveCurrent && bound.sameMapping(current, true)
}

func (d DesktopDisplay) sameMapping(other DesktopDisplay, allowOmitted bool) bool {
	return d.Width == other.Width && d.Height == other.Height && d.X == other.X && d.Y == other.Y &&
		(d.DPI == other.DPI || allowOmitted && (d.DPI == 0 || other.DPI == 0)) &&
		(d.ScaleFactor == other.ScaleFactor || allowOmitted && (d.ScaleFactor == 0 || other.ScaleFactor == 0))
}

// ValidateSession checks a strict 201 response, including the initial lease.
// The caller checks the HTTP status and retains the discovered display geometry.
func (r DesktopStrictCreate) ValidateSession(s DesktopSession, machineID string, now time.Time) error {
	if err := r.ValidateBound(s); err != nil {
		return err
	}
	expires, err := s.expiry()
	if err != nil || !expires.After(now) || s.MachineID != machineID {
		return errors.New("invalid desktop session identity or expiry")
	}
	return s.validateInitialControl()
}

func (s DesktopSession) expiry() (time.Time, error) {
	if s.Kind != "desktop" || !desktopID.MatchString(s.ID) || s.MachineID == "" {
		return time.Time{}, errors.New("invalid desktop session identity")
	}
	return ParseDesktopExpiry(s.ExpiresAt)
}

// ParseDesktopExpiry parses an RFC 3339 desktop session or grant expiry with
// up to nanosecond precision. The caller checks it against the current time.
func ParseDesktopExpiry(value string) (time.Time, error) {
	// time.Parse alone accepts single-digit hours, comma fractions and zone
	// offsets such as +24:00 or +01:60, and truncates excess fractional digits.
	if !desktopExpiry.MatchString(value) {
		return time.Time{}, errors.New("invalid RFC 3339 desktop expiry")
	}
	return time.Parse(time.RFC3339, value)
}

func (s DesktopSession) validateInitialControl() error {
	if s.Bound.InputPolicy == DesktopPolicyReadOnly {
		if s.Control != (DesktopControl{Mode: DesktopPolicyReadOnly}) || s.ControlOwner != "" || s.ControlEpoch != 0 || s.ObservationNeeded {
			return errors.New("read_only desktop cannot have a write lease")
		}
	} else if s.Control.Mode != "agent" || s.ControlOwner != "agent" || s.ControlEpoch != 1 || !s.ObservationNeeded || !desktopHeaderID.MatchString(s.Control.Token) {
		return errors.New("invalid initial desktop lease")
	}
	return nil
}
