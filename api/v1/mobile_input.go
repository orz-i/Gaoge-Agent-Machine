package v1

import (
	"errors"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// ValidateScreenshot permits only a full, unscaled frame of the bound mobile
// display. Mobile frame geometry is always tied to the current orientation.
func (p MobileProfile) ValidateScreenshot(o DesktopScreenshotOptions, displayID string) error {
	if !p.supported() || !p.Observes(MobileObservationScreenshot) {
		return ErrCapabilityUnavailable
	}
	if !desktopHeaderID.MatchString(displayID) || o.DisplayID != "" && o.DisplayID != displayID || o.Region != nil || o.MaxWidth != 0 || o.MaxHeight != 0 {
		return errors.New("expected the full bound mobile display")
	}
	return nil
}

// ValidateSnapshot permits listing windows or querying one explicit window.
// Driver default-window selection and title matching remain forbidden.
func (p MobileProfile) ValidateSnapshot(q DesktopElementQuery) error {
	if err := q.Validate(); err != nil {
		return err
	}
	if !p.supported() || !p.Observes(MobileObservationWindows) {
		return ErrCapabilityUnavailable
	}
	if !q.WantsElements() {
		return nil
	}
	if !q.IncludeTree || !validMobileWindow(q.WindowID) || q.WindowTitle != "" {
		return errors.New("mobile tree requires includeTree and an explicit windowId")
	}
	if !p.Observes(MobileObservationTree) {
		return ErrCapabilityUnavailable
	}
	return nil
}

func validMobileWindow(id string) bool {
	return len(id) <= 128 && desktopHeaderID.MatchString(id)
}

func (r MobileScreenshotResult) ValidateFor(s MobileSession) error {
	if s.Bound == nil || !s.Bound.supported() || !s.Bound.Observes(MobileObservationScreenshot) {
		return ErrCapabilityUnavailable
	}
	if s.Locked {
		return ErrMobileLocked
	}
	if len(r.PNG) == 0 || len(r.PNG) > MaxScreenshotBytes || !r.matchesDisplay(s) {
		return errors.New("invalid negotiated mobile screenshot")
	}
	return s.validateObservation(r.ObservationID, r.DisplayID, r.Width, r.Height, r.Rotation)
}

func (r MobileScreenshotResult) matchesDisplay(s MobileSession) bool {
	if r.DPI < 0 || r.ScaleFactor < 0 || math.IsInf(r.ScaleFactor, 0) || math.IsNaN(r.ScaleFactor) {
		return false
	}
	if !validMobileRotation(r.Rotation) {
		return false
	}
	bound, ok := mobileDisplay(s.Displays, s.DisplayID)
	return !ok || (bound.DPI == 0 || r.DPI == 0 || bound.DPI == r.DPI) &&
		(bound.ScaleFactor == 0 || r.ScaleFactor == 0 || bound.ScaleFactor == r.ScaleFactor)
}

func (r MobileSnapshot) ValidateFor(s MobileSession, q DesktopElementQuery) error {
	if s.Bound == nil {
		return ErrCapabilityUnavailable
	}
	if s.Locked {
		return ErrMobileLocked
	}
	if err := s.Bound.ValidateSnapshot(q); err != nil {
		return err
	}
	if err := validateMobileWire(r); err != nil {
		return err
	}
	if err := s.validateObservation(r.ObservationID, r.DisplayID, r.Width, r.Height, r.Rotation); err != nil {
		return err
	}
	if r.Locked || r.ObservationNeeded || r.ControlEpoch != s.ControlEpoch || r.ControlOwner != s.ControlOwner {
		return errors.New("mobile observation has stale control state")
	}
	if r.Secure {
		return ErrSecureWindowBlocked
	}
	if err := s.checkMapping(r.Displays); err != nil {
		return err
	}
	return r.validateElements(q)
}

func (r MobileSnapshot) validateElements(q DesktopElementQuery) error {
	if !q.IncludeTree && (len(r.Elements) != 0 || r.ElementsTruncated) || r.ElementsWindowID != q.WindowID {
		return ErrElementStale
	}
	refs := make(map[string]bool, len(r.Elements))
	for _, element := range r.Elements {
		if element.WindowID != q.WindowID || !desktopRef.MatchString(element.Ref) || refs[element.Ref] {
			return ErrElementStale
		}
		refs[element.Ref] = true
	}
	return nil
}

func (s MobileSession) validateObservation(id, displayID string, width, height, rotation int) error {
	if s.Locked {
		return ErrMobileLocked
	}
	if displayID != s.DisplayID || width != s.Width || height != s.Height || rotation != s.Rotation {
		return ErrOrientationChanged
	}
	if (s.Bound.InputPolicy != MobilePolicyReadOnly || id != "") && !desktopHeaderID.MatchString(id) {
		return errors.New("missing or invalid mobile observationId")
	}
	return s.validateDisplay()
}

func (a MobileStrictAction) Spec() MobileActionSpec {
	return MobileActionSpec{Kind: a.Kind, CoordSpace: a.CoordSpace, Mode: a.Mode, TextChannel: a.TextChannel, Key: a.Key, Namespace: a.Namespace}
}

func (a MobileStrictAction) Validate() error {
	if !desktopHeaderID.MatchString(a.ControlToken) || a.ExpectedEpoch == 0 || !desktopHeaderID.MatchString(a.ObservationID) {
		return errors.New("mobile action requires control_token, expectedEpoch and observationId")
	}
	if err := a.Spec().Validate(); err != nil {
		return err
	}
	if err := a.validateMobileSettings(); err != nil {
		return err
	}
	if err := a.validateArguments(); err != nil {
		return err
	}
	return a.validateTargetAndText()
}

func (a MobileStrictAction) validateArguments() error {
	switch a.Kind {
	case "tap", "uinput_tap":
		return a.validateMobileTap()
	case "long_press":
		return a.validateMobileLongPress()
	case "swipe", "uinput_swipe":
		return a.validateMobileSwipe()
	default:
		return a.rejectMobileCoordinates()
	}
}

func (a MobileStrictAction) validateMobileSettings() error {
	if a.Kind != "settings_put" {
		if a.Namespace != "" || a.SettingKey != "" || a.SettingValue != nil {
			return errors.New("unexpected mobile settings arguments")
		}
		return nil
	}
	if !mobileSettingKey.MatchString(a.SettingKey) {
		return errors.New("mobile settings action requires a valid settingKey")
	}
	if a.SettingValue == nil || !validMobileActionText(*a.SettingValue) {
		return errors.New("mobile settings action requires settingValue at most 4096 UTF-8 bytes without NUL")
	}
	return nil
}

func (a MobileStrictAction) validateMobileTap() error {
	if a.X == nil || a.Y == nil || *a.X < 0 || *a.Y < 0 || a.StartX != nil || a.StartY != nil || a.EndX != nil || a.EndY != nil {
		return errors.New("mobile tap requires frame pixels")
	}
	if a.DurationMS != nil {
		return errors.New("mobile tap forbids durationMs")
	}
	return nil
}

func (a MobileStrictAction) validateMobileLongPress() error {
	if a.X == nil || a.Y == nil || *a.X < 0 || *a.Y < 0 || a.StartX != nil || a.StartY != nil || a.EndX != nil || a.EndY != nil {
		return errors.New("mobile long_press requires frame pixels")
	}
	if a.DurationMS == nil || *a.DurationMS < 300 || *a.DurationMS > 5000 {
		return errors.New("mobile long_press requires durationMs 300..5000")
	}
	return nil
}

func (a MobileStrictAction) validateMobileSwipe() error {
	if a.StartX == nil || a.StartY == nil || a.EndX == nil || a.EndY == nil || *a.StartX < 0 || *a.StartY < 0 || *a.EndX < 0 || *a.EndY < 0 || a.X != nil || a.Y != nil {
		return errors.New("mobile swipe requires frame endpoints")
	}
	if a.DurationMS == nil || *a.DurationMS < 50 || *a.DurationMS > 5000 {
		return errors.New("mobile swipe requires durationMs 50..5000")
	}
	return nil
}

func (a MobileStrictAction) rejectMobileCoordinates() error {
	if a.X != nil || a.Y != nil || a.StartX != nil || a.StartY != nil || a.EndX != nil || a.EndY != nil || a.DurationMS != nil {
		return errors.New("unexpected mobile coordinates")
	}
	return nil
}

func (a MobileStrictAction) validateTargetAndText() error {
	if err := a.validateMobileTarget(); err != nil {
		return err
	}
	if err := a.validateMobileText(); err != nil {
		return err
	}
	return a.validateMobilePackage()
}

func (a MobileStrictAction) validateMobileTarget() error {
	if a.Mode == "accessibility" {
		if !validMobileWindow(a.WindowID) || !desktopRef.MatchString(a.Ref) {
			return errors.New("mobile accessibility action requires windowId and ref")
		}
	} else if a.WindowID != "" || a.Ref != "" {
		return errors.New("unexpected mobile element target")
	}
	return nil
}

func (a MobileStrictAction) validateMobileText() error {
	if a.Kind == "set_value" || a.Kind == "type" {
		if a.Text == nil {
			return errors.New("mobile text required")
		}
	} else if a.Text != nil {
		return errors.New("unexpected mobile text")
	}
	if a.Text != nil && !validMobileActionText(*a.Text) {
		return errors.New("mobile text must be at most 4096 UTF-8 bytes without NUL")
	}
	return nil
}

func validMobileActionText(text string) bool {
	return len(text) <= 4096 && utf8.ValidString(text) && !strings.ContainsRune(text, 0)
}

func (a MobileStrictAction) validateMobilePackage() error {
	if a.Kind == "launch_app" || a.Kind == "stop_app" || a.Kind == "pm_clear" {
		if !mobilePackage.MatchString(a.PackageName) || len(a.PackageName) > 128 {
			return errors.New("mobile app action requires a valid packageName")
		}
	} else if a.PackageName != "" {
		return errors.New("unexpected mobile packageName")
	}
	return nil
}

func (a MobileStrictAction) ValidateFor(bound MobileProfile, width, height int) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if !bound.supported() || !slices.Contains(bound.Actions, a.Spec()) {
		return ErrCapabilityUnavailable
	}
	if width <= 0 || height <= 0 {
		return errors.New("mobile action outside bound frame")
	}
	if !mobileCoordinatesInside(a, width, height) {
		return errors.New("mobile action outside bound frame")
	}
	if (a.Kind == "launch_app" || a.Kind == "stop_app" || a.Kind == "pm_clear") && (len(bound.AllowedPackages) == 0 || !slices.Contains(bound.AllowedPackages, a.PackageName)) {
		return ErrCapabilityUnavailable
	}
	return nil
}

func mobileCoordinatesInside(a MobileStrictAction, width, height int) bool {
	points := [][2]*int{{a.X, a.Y}, {a.StartX, a.StartY}, {a.EndX, a.EndY}}
	for _, point := range points {
		if point[0] != nil && (*point[0] >= width || *point[1] >= height) {
			return false
		}
	}
	return true
}

func (a MobileStrictAction) ValidateElement(element MobileUIElement) error {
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

func (a MobileStrictAction) ValidateResult(result MobileActionResult, s MobileSession) error {
	if s.Bound == nil {
		return errors.New("invalid negotiated mobile action receipt")
	}
	if s.Locked {
		return ErrMobileLocked
	}
	if a.ValidateFor(*s.Bound, s.Width, s.Height) != nil || !validMobileDelivery(result) {
		return errors.New("invalid negotiated mobile action receipt")
	}
	method := mobileActionMethod(a)
	if result.Method != method || result.ControlOwner != s.ControlOwner || result.ControlEpoch != a.ExpectedEpoch || s.ControlEpoch != a.ExpectedEpoch || result.DisplayID != s.DisplayID || result.Width != s.Width || result.Height != s.Height || result.Rotation != s.Rotation {
		return errors.New("mobile action receipt differs from observed state")
	}
	return nil
}

func mobileActionMethod(a MobileStrictAction) string {
	if a.Mode == "accessibility" {
		return a.Mode
	}
	switch a.Kind {
	case "launch_app", "stop_app", "pm_clear", "settings_put":
		return "system"
	default:
		return "input"
	}
}

func validMobileDelivery(r MobileActionResult) bool {
	return r.OK && !r.Locked && r.ObservationNeeded && validMobileRetry(r) && validMobileControl(r) && validMobileReceiptState(r)
}

func validMobileRetry(r MobileActionResult) bool {
	return r.Retry != nil && !*r.Retry
}

func validMobileControl(r MobileActionResult) bool {
	return (r.ControlOwner == "agent" || r.ControlOwner == "manual") && r.ControlEpoch != 0
}

func validMobileReceiptState(r MobileActionResult) bool {
	return (r.Method == "input" || r.Method == "accessibility" || r.Method == "system") && desktopHeaderID.MatchString(r.DisplayID) && r.Width > 0 && r.Height > 0 && validMobileRotation(r.Rotation) && (r.Delivery == DesktopDeliveryVerified || r.Delivery == DesktopDeliveryUnverified)
}

func (c DesktopStrictControl) ValidateForMobile(bound MobileProfile) error {
	if !bound.supported() || bound.InputPolicy == MobilePolicyReadOnly {
		return ErrCapabilityUnavailable
	}
	return c.Validate()
}

func validateMobileWire(message any) error {
	switch value := message.(type) {
	case MobileSession:
		return value.validateCreated()
	case MobileSnapshot:
		if value.Displays == nil || value.Windows == nil {
			return errors.New("mobile snapshot requires displays and windows lists")
		}
		if err := validateMobileDisplays(value.Displays); err != nil {
			return err
		}
		if !validMobileRotation(value.Rotation) {
			return errors.New("invalid mobile snapshot rotation")
		}
	case MobileActionResult:
		if !validMobileDelivery(value) {
			return errors.New("invalid mobile delivery or retry")
		}
	}
	return nil
}
