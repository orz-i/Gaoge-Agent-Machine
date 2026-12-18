package v1

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	mobilePackage    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)
	mobileKey        = regexp.MustCompile(`^(back|home|recents|enter|delete|tab|escape|space|up|down|left|right|volume_up|volume_down|wake)$`)
	mobileSettingKey = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
)

var (
	ErrMobileLocked        = errors.New(CodeMobileLocked)
	ErrSecureWindowBlocked = errors.New(CodeSecureWindowBlocked)
	ErrOrientationChanged  = errors.New(CodeOrientationChanged)
)

// Validate checks a mobile requirement or candidate's syntax. The supported
// subset used for admission is applied by supported and Covers.
func (p MobileProfile) Validate() error {
	if p.Target != MobileTargetManaged && p.Target != MobileTargetInteractive {
		return errors.New("invalid mobile target")
	}
	switch p.InputPolicy {
	case MobilePolicyReadOnly, MobilePolicyTargeted, MobilePolicyShared, MobilePolicyIsolated:
	default:
		return errors.New("invalid mobile inputPolicy")
	}
	if !validMobilePrivilege(p.PrivilegeTier) {
		return errors.New("invalid mobile privilegeTier")
	}
	if err := validateMobilePackages(p.AllowedPackages); err != nil {
		return err
	}
	if err := validateMobileObservations(p.Observations); err != nil {
		return err
	}
	if p.Actions == nil || (len(p.Actions) == 0) != (p.InputPolicy == MobilePolicyReadOnly) {
		return errors.New("mobile actions must be present and empty only for read_only")
	}
	seen := make(map[MobileActionSpec]bool, len(p.Actions))
	for _, action := range p.Actions {
		if seen[action] {
			return errors.New("repeated mobile action specification")
		}
		if err := action.Validate(); err != nil {
			return err
		}
		seen[action] = true
	}
	return nil
}

func validateMobilePackages(packages []string) error {
	if len(packages) > 64 {
		return errors.New("mobile allowedPackages must contain at most 64 packages")
	}
	seen := make(map[string]bool, len(packages))
	for _, name := range packages {
		if len(name) > 128 || !mobilePackage.MatchString(name) || seen[name] {
			return errors.New("invalid or repeated mobile package name")
		}
		seen[name] = true
	}
	return nil
}

func validateMobileObservations(observations []string) error {
	seen := make(map[string]bool, len(observations))
	for _, name := range observations {
		switch name {
		case MobileObservationScreenshot, MobileObservationWindows, MobileObservationTree:
		default:
			return errors.New("unknown mobile observation")
		}
		if seen[name] {
			return errors.New("repeated mobile observation")
		}
		seen[name] = true
	}
	if len(seen) == 0 || seen[MobileObservationTree] && !seen[MobileObservationWindows] {
		return errors.New("mobile observations required and tree requires windows")
	}
	return nil
}

func validMobilePrivilege(tier string) bool {
	switch tier {
	case MobilePrivilegeAppSandbox, MobilePrivilegeADBShell, MobilePrivilegeDeviceOwner, MobilePrivilegeRoot, MobilePrivilegeSystemPrivileged:
		return true
	default:
		return false
	}
}

func validMobileRotation(rotation int) bool {
	return rotation == 0 || rotation == 90 || rotation == 180 || rotation == 270
}

// Validate checks the exact negotiated combination for one mobile action.
func (s MobileActionSpec) Validate() error {
	want := MobileActionSpec{Kind: s.Kind}
	switch s.Kind {
	case "tap", "long_press", "swipe", "uinput_tap", "uinput_swipe":
		want.CoordSpace = "frame"
	case "type":
		switch s.TextChannel {
		case MobileTextChannelAccessibility, MobileTextChannelKeyEventsASCII, MobileTextChannelPinnedIME, MobileTextChannelClipboardPaste:
		default:
			return errors.New("invalid mobile text channel")
		}
		want.TextChannel = s.TextChannel
	case "key":
		if !mobileKey.MatchString(s.Key) {
			return errors.New("expected one mobile key")
		}
		want.Key = s.Key
	case "invoke", "set_value":
		want.Mode = "accessibility"
	case "launch_app", "stop_app", "pm_clear":
	case "settings_put":
		switch s.Namespace {
		case MobileSettingsNamespaceSystem, MobileSettingsNamespaceSecure, MobileSettingsNamespaceGlobal:
		default:
			return errors.New("invalid mobile settings namespace")
		}
		want.Namespace = s.Namespace
	default:
		return errors.New("invalid mobile action kind")
	}
	if s != want {
		return errors.New("invalid arguments for mobile action kind")
	}
	return nil
}

// supported is narrower than requirement syntax. It is applied to both offers
// and requirements so an invalid offer cannot create a new input path.
func (p MobileProfile) supported() bool {
	if p.Validate() != nil || !supportedMobileTargetPolicy(p.Target, p.InputPolicy) {
		return false
	}
	targeted := p.InputPolicy == MobilePolicyTargeted
	for _, action := range p.Actions {
		if !mobilePrivilegeAllows(action.Kind, p.PrivilegeTier) {
			return false
		}
		if (action.Mode == "accessibility") != targeted {
			return false
		}
		if (p.InputPolicy == MobilePolicyShared || p.InputPolicy == MobilePolicyIsolated) && mobileCoordinateAction(action.Kind) && !p.Observes(MobileObservationScreenshot) {
			return false
		}
	}
	if p.InputPolicy == MobilePolicyTargeted && !p.Observes(MobileObservationTree) {
		return false
	}
	return !mobileHasAction(p.Actions, "launch_app") || len(p.AllowedPackages) > 0
}

func supportedMobileTargetPolicy(target, policy string) bool {
	switch target {
	case MobileTargetInteractive:
		return policy == MobilePolicyReadOnly || policy == MobilePolicyTargeted || policy == MobilePolicyShared
	case MobileTargetManaged:
		return policy == MobilePolicyShared || policy == MobilePolicyIsolated
	default:
		return false
	}
}

func mobilePrivilegeAllows(kind, tier string) bool {
	switch kind {
	case "stop_app", "pm_clear":
		return tier == MobilePrivilegeDeviceOwner || tier == MobilePrivilegeRoot || tier == MobilePrivilegeSystemPrivileged
	case "uinput_tap", "uinput_swipe", "settings_put":
		return tier == MobilePrivilegeRoot || tier == MobilePrivilegeSystemPrivileged
	default:
		return true
	}
}

func mobileCoordinateAction(kind string) bool {
	switch kind {
	case "tap", "long_press", "swipe", "uinput_tap", "uinput_swipe":
		return true
	default:
		return false
	}
}

func mobileHasAction(actions []MobileActionSpec, kind string) bool {
	for _, action := range actions {
		if action.Kind == kind {
			return true
		}
	}
	return false
}

func (p MobileProfile) Observes(name string) bool {
	return slices.Contains(p.Observations, name)
}

// Covers checks whether this complete authorized offer covers one request.
// Privilege tiers are deliberately exact; a broader-looking tier never
// silently upgrades or downgrades a request.
func (p MobileProfile) Covers(require MobileProfile) bool {
	return p.supported() && require.supported() && p.covers(require)
}

func (p MobileProfile) covers(require MobileProfile) bool {
	if p.Target != require.Target || p.InputPolicy != require.InputPolicy || p.PrivilegeTier != require.PrivilegeTier {
		return false
	}
	if len(p.AllowedPackages) > 0 {
		if len(require.AllowedPackages) == 0 {
			return false
		}
		for _, name := range require.AllowedPackages {
			if !slices.Contains(p.AllowedPackages, name) {
				return false
			}
		}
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

func (r MobileStrictCreate) Validate() error {
	if err := r.Require.Validate(); err != nil {
		return err
	}
	if r.Require.Target == MobileTargetManaged {
		if r.DisplayID != "" || r.Width < 240 || r.Width > 4096 || r.Height < 240 || r.Height > 4096 {
			return errors.New("managed mobile requires width 240..4096 and height 240..4096 without displayId")
		}
		return nil
	}
	if !desktopHeaderID.MatchString(r.DisplayID) || r.Width != 0 || r.Height != 0 {
		return errors.New("interactive mobile requires only displayId")
	}
	return nil
}

func (d MobileDeviceInfo) Validate() error {
	if d.Platform != "android" {
		return errors.New("mobile device platform must be android")
	}
	if d.Transport != "" && d.Transport != "usb" && d.Transport != "tls_mdns" && d.Transport != "emulator" && d.Transport != "tcp" && d.Transport != MobileTransportOnDevice {
		return errors.New("invalid mobile transport")
	}
	if d.SDKInt < 0 || !validMobileText(d.Model) || !validMobileText(d.OSVersion) || !validMobileText(d.SerialSuffix) {
		return errors.New("invalid mobile device information")
	}
	return nil
}

func validMobileText(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (d MobileDiscovery) Validate() error {
	if d.Mobiles == nil || d.Capabilities == nil {
		return errors.New("mobiles and capabilities lists required")
	}
	for _, session := range d.Mobiles {
		if session.Kind != "mobile" || session.Control.Token != "" {
			return errors.New("invalid listed mobile session")
		}
		if session.Bound == nil {
			return errors.New("mobile listing contains an unnegotiated session")
		}
		if err := session.validateListing(); err != nil {
			return err
		}
	}
	interactive := false
	for _, profile := range d.Capabilities {
		if !profile.supported() {
			return errors.New("invalid mobile capability")
		}
		interactive = interactive || profile.Target == MobileTargetInteractive
	}
	if interactive != (len(d.Displays) > 0) {
		return errors.New("interactive mobile capabilities and displays must be offered together")
	}
	if err := validateMobileDisplays(d.Displays); err != nil {
		return err
	}
	if d.Device != nil {
		return d.Device.Validate()
	}
	return nil
}

func validateMobileDisplays(displays []MobileDisplay) error {
	seen := make(map[string]bool, len(displays))
	for _, display := range displays {
		if !desktopHeaderID.MatchString(display.ID) || seen[display.ID] || display.Width <= 0 || display.Height <= 0 || !validMobileRotation(display.Rotation) || display.DPI < 0 || display.ScaleFactor < 0 || math.IsNaN(display.ScaleFactor) || math.IsInf(display.ScaleFactor, 0) {
			return errors.New("invalid mobile display or duplicate displayId")
		}
		seen[display.ID] = true
	}
	return nil
}

func mobileDisplay(displays []MobileDisplay, id string) (MobileDisplay, bool) {
	for _, display := range displays {
		if display.ID == id {
			return display, true
		}
	}
	return MobileDisplay{}, false
}

func (s MobileSession) validateListing() error {
	if _, err := s.expiry(); err != nil {
		return err
	}
	if s.Bound == nil || !s.Bound.supported() || s.Control.Token != "" {
		return errors.New("invalid negotiated mobile listing")
	}
	if err := s.validateSharedChannels(); err != nil {
		return err
	}
	if err := s.validateDisplay(); err != nil {
		return err
	}
	if s.Bound.InputPolicy == MobilePolicyReadOnly {
		return s.validateInitialControl()
	}
	if s.Control.Mode != s.ControlOwner || s.ControlEpoch == 0 || s.ControlOwner != "agent" && s.ControlOwner != "manual" {
		return errors.New("invalid listed mobile control state")
	}
	return nil
}

func (s MobileSession) validateSharedChannels() error {
	seen := make(map[string]bool, len(s.SharedChannels))
	for _, channel := range s.SharedChannels {
		switch channel {
		case MobileSharedChannelAudio, MobileSharedChannelClipboard, MobileSharedChannelNotifications:
		default:
			return errors.New("unknown mobile shared channel")
		}
		if seen[channel] {
			return errors.New("repeated mobile shared channel")
		}
		seen[channel] = true
	}
	if s.Bound.Target == MobileTargetManaged && s.Bound.InputPolicy == MobilePolicyShared && len(s.SharedChannels) == 0 {
		return errors.New("managed shared mobile requires sharedChannels")
	}
	if s.Bound.InputPolicy == MobilePolicyIsolated && len(s.SharedChannels) != 0 {
		return errors.New("isolated mobile cannot declare sharedChannels")
	}
	if s.Bound.Target == MobileTargetInteractive && len(s.SharedChannels) != 0 {
		return errors.New("interactive mobile cannot declare sharedChannels")
	}
	return nil
}

func (s MobileSession) validateDisplay() error {
	if !desktopHeaderID.MatchString(s.DisplayID) || s.Width <= 0 || s.Height <= 0 || !validMobileRotation(s.Rotation) {
		return errors.New("invalid mobile display")
	}
	if err := validateMobileDisplays(s.Displays); err != nil {
		return err
	}
	return s.checkMapping(s.Displays)
}

func (s MobileSession) checkMapping(displays []MobileDisplay) error {
	if len(displays) == 0 {
		return nil
	}
	display, ok := mobileDisplay(displays, s.DisplayID)
	if !ok || display.Width != s.Width || display.Height != s.Height || display.Rotation != s.Rotation {
		return errors.New("inconsistent bound mobile geometry")
	}
	if bound, ok := mobileDisplay(s.Displays, s.DisplayID); ok && !sameMobileMapping(bound, display, true) {
		return errors.New("mobile display mapping changed")
	}
	return nil
}

func sameMobileMapping(a, b MobileDisplay, allowOmitted bool) bool {
	return a.Width == b.Width && a.Height == b.Height && a.Rotation == b.Rotation &&
		(a.DPI == b.DPI || allowOmitted && (a.DPI == 0 || b.DPI == 0)) &&
		(a.ScaleFactor == b.ScaleFactor || allowOmitted && (a.ScaleFactor == 0 || b.ScaleFactor == 0))
}

func (d MobileDiscovery) Match(r MobileStrictCreate) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if err := d.Validate(); err != nil {
		return err
	}
	if !r.Require.supported() {
		return ErrCapabilityUnavailable
	}
	if _, ok := mobileDisplay(d.Displays, r.DisplayID); r.DisplayID != "" && !ok {
		return ErrCapabilityUnavailable
	}
	for _, profile := range d.Capabilities {
		if profile.covers(r.Require) {
			return nil
		}
	}
	return ErrCapabilityUnavailable
}

func (d MobileDiscovery) ValidateBound(r MobileStrictCreate, s MobileSession) error {
	if err := d.Match(r); err != nil {
		return err
	}
	if err := r.ValidateBound(s); err != nil {
		return err
	}
	if r.DisplayID != "" {
		return s.checkMapping(d.Displays)
	}
	return nil
}

func (r MobileStrictCreate) ValidateBound(s MobileSession) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if s.Bound == nil || !s.Bound.Covers(r.Require) || !r.Require.Covers(*s.Bound) {
		return errors.New("mobile binding differs from requirement")
	}
	if err := s.validateSharedChannels(); err != nil {
		return err
	}
	if s.Locked {
		return ErrMobileLocked
	}
	if r.DisplayID != "" {
		if r.DisplayID != s.DisplayID {
			return errors.New("mobile displayId changed")
		}
	} else if r.Width != s.Width || r.Height != s.Height {
		return errors.New("managed mobile dimensions changed")
	}
	return s.validateDisplay()
}

func (r MobileStrictCreate) ValidateSession(s MobileSession, machineID string, now time.Time) error {
	if err := r.ValidateBound(s); err != nil {
		return err
	}
	expires, err := s.expiry()
	if err != nil || !expires.After(now) || s.MachineID != machineID {
		return errors.New("invalid mobile session identity or expiry")
	}
	return s.validateInitialControl()
}

func (s MobileSession) expiry() (time.Time, error) {
	if s.Kind != "mobile" || !desktopID.MatchString(s.ID) || s.MachineID == "" {
		return time.Time{}, errors.New("invalid mobile session identity")
	}
	return ParseDesktopExpiry(s.ExpiresAt)
}

func (s MobileSession) validateCreated() error {
	if s.Bound == nil || !s.Bound.supported() || s.Locked {
		return errors.New("negotiated mobile binding required")
	}
	if _, err := s.expiry(); err != nil {
		return err
	}
	if err := s.validateSharedChannels(); err != nil {
		return err
	}
	if err := s.validateDisplay(); err != nil {
		return err
	}
	return s.validateInitialControl()
}

func (s MobileSession) validateInitialControl() error {
	if s.Bound.InputPolicy == MobilePolicyReadOnly {
		if s.Control != (DesktopControl{Mode: MobilePolicyReadOnly}) || s.ControlOwner != "" || s.ControlEpoch != 0 || s.ObservationNeeded {
			return errors.New("read_only mobile cannot have a write lease")
		}
	} else if s.Control.Mode != "agent" || s.ControlOwner != "agent" || s.ControlEpoch != 1 || !s.ObservationNeeded || !desktopHeaderID.MatchString(s.Control.Token) {
		return errors.New("invalid initial mobile lease")
	}
	return nil
}
