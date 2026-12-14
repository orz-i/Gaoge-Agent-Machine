package v1

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	ErrElementStale = errors.New(CodeElementStale)
	desktopRef      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// ValidateScreenshot permits only a full, unscaled frame of the bound display.
func (p DesktopProfile) ValidateScreenshot(o DesktopScreenshotOptions, displayID string) error {
	if !p.supported() || !p.Observes(DesktopObservationScreenshot) {
		return ErrCapabilityUnavailable
	}
	if !desktopHeaderID.MatchString(displayID) || o.DisplayID != "" && o.DisplayID != displayID ||
		o.Region != nil || o.MaxWidth != 0 || o.MaxHeight != 0 {
		return errors.New("expected the full bound desktop display")
	}
	return nil
}

// ValidateSnapshot permits listing windows or querying one explicit window.
// Driver default-window selection and title matching are forbidden.
func (p DesktopProfile) ValidateSnapshot(q DesktopElementQuery) error {
	if err := q.Validate(); err != nil {
		return err
	}
	if !p.supported() || !p.Observes(DesktopObservationWindows) {
		return ErrCapabilityUnavailable
	}
	if !q.WantsElements() {
		return nil
	}
	if !q.IncludeTree || !validDesktopWindow(q.WindowID) || q.WindowTitle != "" {
		return errors.New("desktop tree requires includeTree and an explicit windowId")
	}
	if !p.Observes(DesktopObservationTree) {
		return ErrCapabilityUnavailable
	}
	return nil
}

func validDesktopWindow(id string) bool {
	return len(id) <= 128 && desktopHeaderID.MatchString(id)
}

// ValidateFor checks a negotiated screenshot after parsing the PNG and headers.
// The caller checks header multiplicity and keeps track of consumed IDs.
func (r DesktopScreenshotResult) ValidateFor(s DesktopSession) error {
	if s.Bound == nil || !s.Bound.supported() || !s.Bound.Observes(DesktopObservationScreenshot) {
		return ErrCapabilityUnavailable
	}
	if r.Region != nil || len(r.PNG) == 0 || len(r.PNG) > MaxScreenshotBytes || !r.matchesDisplay(s) {
		return errors.New("invalid negotiated desktop screenshot")
	}
	return s.validateObservation(r.ObservationID, r.DisplayID, r.Width, r.Height)
}

func (r DesktopScreenshotResult) matchesDisplay(s DesktopSession) bool {
	if r.DisplayWidth != 0 && r.DisplayWidth != s.Width || r.DisplayHeight != 0 && r.DisplayHeight != s.Height ||
		r.ScaleFactor < 0 || math.IsInf(r.ScaleFactor, 0) || math.IsNaN(r.ScaleFactor) {
		return false
	}
	bound, ok := desktopDisplay(s.Displays, s.DisplayID)
	return !ok || bound.ScaleFactor == 0 || r.ScaleFactor == 0 || r.ScaleFactor == bound.ScaleFactor
}

// ValidateFor checks a negotiated snapshot and rejects a default-window tree
// or an element from a different window. No query permits an implicit fallback.
func (r DesktopSnapshot) ValidateFor(s DesktopSession, q DesktopElementQuery) error {
	if s.Bound == nil {
		return ErrCapabilityUnavailable
	}
	if err := s.Bound.ValidateSnapshot(q); err != nil {
		return err
	}
	if err := validateDesktopWire(r); err != nil {
		return err
	}
	if err := s.validateObservation(r.ObservationID, r.DisplayID, r.Width, r.Height); err != nil {
		return err
	}
	if r.DesktopLocked || r.ObservationNeeded || r.ControlEpoch != s.ControlEpoch || r.ControlOwner != s.ControlOwner {
		return errors.New("desktop observation has stale control state")
	}
	if err := s.checkMapping(r.Displays); err != nil {
		return err
	}
	return r.validateElements(q)
}

func (r DesktopSnapshot) validateElements(q DesktopElementQuery) error {
	if !q.IncludeTree && (len(r.Elements) != 0 || r.ElementsTruncated) || r.ElementsWindowID != q.WindowID {
		return ErrElementStale
	}
	refs := make(map[string]bool, len(r.Elements))
	for _, e := range r.Elements {
		if e.WindowID != q.WindowID || !desktopRef.MatchString(e.Ref) || refs[e.Ref] {
			return ErrElementStale
		}
		refs[e.Ref] = true
	}
	return nil
}

func (s DesktopSession) validateObservation(id, displayID string, width, height int) error {
	if s.DesktopLocked || displayID != s.DisplayID || width != s.Width || height != s.Height {
		return errors.New("desktop observation differs from binding")
	}
	if (s.Bound.InputPolicy != DesktopPolicyReadOnly || id != "") && !desktopHeaderID.MatchString(id) {
		return errors.New("missing or invalid desktop observationId")
	}
	return s.validateDisplay()
}

// Spec returns the exact negotiated combination used for this action.
func (a DesktopStrictAction) Spec() DesktopActionSpec {
	return DesktopActionSpec{Kind: a.Kind, CoordSpace: a.CoordSpace, Button: a.Button, Key: a.Key, Mode: a.Mode}
}

// Validate checks the wire arguments. The lease owner must separately verify
// and consume the observation and check the live token and epoch atomically.
func (a DesktopStrictAction) Validate() error {
	if !desktopHeaderID.MatchString(a.ControlToken) || a.ExpectedEpoch == 0 || !desktopHeaderID.MatchString(a.ObservationID) {
		return errors.New("desktop action requires control_token, expectedEpoch and observationId")
	}
	if err := a.Spec().Validate(); err != nil {
		return err
	}
	if a.Kind == "click" {
		if a.Button != "left" || a.X == nil || a.Y == nil || *a.X < 0 || *a.Y < 0 {
			return errors.New("desktop click requires left button and frame pixels")
		}
	} else if a.X != nil || a.Y != nil {
		return errors.New("unexpected desktop coordinates")
	}
	return a.validateTargetAndText()
}

func (a DesktopStrictAction) validateTargetAndText() error {
	if a.Mode == "accessibility" {
		if !validDesktopWindow(a.WindowID) || !desktopRef.MatchString(a.Ref) {
			return errors.New("accessibility action requires windowId and ref")
		}
	} else if a.WindowID != "" || a.Ref != "" {
		return errors.New("unexpected desktop element target")
	}
	if (a.Kind == "type" || a.Kind == "set_value") != (a.Text != nil) {
		return errors.New("text required only for type and set_value")
	}
	if a.Text != nil && (len(*a.Text) > 4096 || !utf8.ValidString(*a.Text) || strings.ContainsRune(*a.Text, 0)) {
		return errors.New("desktop text must be at most 4096 UTF-8 bytes without NUL")
	}
	return nil
}

// ValidateFor checks the action against the exact binding and observed frame.
func (a DesktopStrictAction) ValidateFor(bound DesktopProfile, width, height int) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if !bound.supported() || !slices.Contains(bound.Actions, a.Spec()) {
		return ErrCapabilityUnavailable
	}
	if width <= 0 || height <= 0 || a.Kind == "click" && (*a.X >= width || *a.Y >= height) {
		return errors.New("desktop action outside bound frame")
	}
	return nil
}

// ValidateElement checks a resolved target from the consumed observation.
// Native handle ownership and freshness remain the driver's responsibility.
func (a DesktopStrictAction) ValidateElement(element DesktopUIElement) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if a.Mode != "accessibility" || a.WindowID != element.WindowID || a.Ref != element.Ref {
		return ErrElementStale
	}
	if !element.Enabled || !slices.Contains(element.Actions, a.Kind) || a.Kind == "set_value" && element.ReadOnly {
		return ErrCapabilityUnavailable
	}
	return nil
}

// ValidateResult accepts only a complete success for the submitted action.
// A malformed or lost success response must be treated as outcome_unknown.
func (a DesktopStrictAction) ValidateResult(result DesktopActionResult, s DesktopSession) error {
	if s.Bound == nil || a.ValidateFor(*s.Bound, s.Width, s.Height) != nil || !validDelivery(result) {
		return errors.New("invalid negotiated desktop action receipt")
	}
	method := "input"
	if a.Mode == "accessibility" {
		method = a.Mode
	}
	if result.Method != method || result.ControlOwner != s.ControlOwner || result.ControlEpoch != a.ExpectedEpoch || s.ControlEpoch != a.ExpectedEpoch ||
		result.DisplayID != s.DisplayID || result.Width != s.Width || result.Height != s.Height {
		return errors.New("desktop action receipt differs from observed state")
	}
	return nil
}

func validDelivery(r DesktopActionResult) bool {
	return r.OK && !r.DesktopLocked && r.ObservationNeeded && r.Retry != nil && !*r.Retry &&
		(r.ControlOwner == "agent" || r.ControlOwner == "manual") && r.ControlEpoch != 0 &&
		(r.Method == "input" || r.Method == "accessibility") && desktopHeaderID.MatchString(r.DisplayID) && r.Width > 0 && r.Height > 0 &&
		(r.Delivery == DesktopDeliveryVerified || r.Delivery == DesktopDeliveryUnverified)
}

// Validate checks a control request before consulting the live lease.
func (c DesktopStrictControl) Validate() error {
	if c.ExpectedEpoch == 0 || c.Owner != "manual" && c.Owner != "agent" {
		return errors.New("desktop control requires owner and expectedEpoch")
	}
	if (c.Owner == "agent" || c.ControlToken != "") && !desktopHeaderID.MatchString(c.ControlToken) {
		return errors.New("invalid desktop control token")
	}
	return nil
}

// ValidateFor rejects all control changes on read-only bindings.
func (c DesktopStrictControl) ValidateFor(bound DesktopProfile) error {
	if !bound.supported() || bound.InputPolicy == DesktopPolicyReadOnly {
		return ErrCapabilityUnavailable
	}
	return c.Validate()
}

// ValidateResult checks identity and token rotation, including manual reclaim.
func (c DesktopStrictControl) ValidateResult(result DesktopControlResult, sessionID, previousToken string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if result.ID != sessionID || result.ControlOwner != c.Owner || result.ControlEpoch != c.ExpectedEpoch+1 ||
		result.Token == previousToken || result.Token == c.ControlToken {
		return errors.New("invalid desktop control transfer receipt")
	}
	return result.validateTransfer()
}

func (r DesktopControlResult) validateTransfer() error {
	if r.ID == "" || r.Mode != r.ControlOwner || r.Mode != "manual" && r.Mode != "agent" ||
		r.ControlEpoch < 2 || !r.ObservationNeeded || !desktopHeaderID.MatchString(r.Token) {
		return errors.New("incomplete desktop control transfer")
	}
	return nil
}
