package v1

// Negotiated mobile sessions use HTTP only. The digest covers the exact
// request body, including whitespace, and control tokens stay in headers or
// strict request bodies rather than URL parameters.
const (
	MobileControlTokenHeader  = "X-Mobile-Control-Token"
	MobileObservationIDHeader = "X-Mobile-Observation-Id"
	MobileDisplayIDHeader     = "X-Mobile-Display-Id"
	MobileWidthHeader         = "X-Mobile-Width"
	MobileHeightHeader        = "X-Mobile-Height"
	MobileRotationHeader      = "X-Mobile-Rotation"
	MobileDPIHeader           = "X-Mobile-DPI"
	MobileScaleFactorHeader   = "X-Mobile-Scale-Factor"

	CodeMobileLocked        = "mobile_locked"
	CodeSecureWindowBlocked = "secure_window_blocked"
	CodeOrientationChanged  = "orientation_changed"
)

const (
	MobileTargetInteractive = DesktopTargetInteractive
	MobileTargetManaged     = DesktopTargetManaged
	MobileTransportOnDevice = "on_device"

	MobilePolicyReadOnly = DesktopPolicyReadOnly
	MobilePolicyTargeted = DesktopPolicyTargeted
	MobilePolicyShared   = DesktopPolicyShared
	MobilePolicyIsolated = DesktopPolicyIsolated

	MobileSettingsNamespaceSystem = "system"
	MobileSettingsNamespaceSecure = "secure"
	MobileSettingsNamespaceGlobal = "global"

	MobilePrivilegeAppSandbox       = "app_sandbox"
	MobilePrivilegeADBShell         = "adb_shell"
	MobilePrivilegeDeviceOwner      = "device_owner"
	MobilePrivilegeRoot             = "root"
	MobilePrivilegeSystemPrivileged = "system_privileged"

	MobileObservationScreenshot = DesktopObservationScreenshot
	MobileObservationWindows    = DesktopObservationWindows
	MobileObservationTree       = DesktopObservationTree

	MobileTextChannelAccessibility  = "accessibility_set_text"
	MobileTextChannelKeyEventsASCII = "key_events_ascii"
	MobileTextChannelPinnedIME      = "pinned_ime"
	MobileTextChannelClipboardPaste = "clipboard_paste"

	MobileSharedChannelAudio         = "audio"
	MobileSharedChannelClipboard     = "clipboard"
	MobileSharedChannelNotifications = "notifications"
)

// MobileDiscovery is the expanded mobile listing and capability response.
// Both lists are required, even when empty. Displays are required when an
// interactive capability is offered.
type MobileDiscovery struct {
	Mobiles      []MobileSession   `json:"mobiles"`
	Capabilities []MobileProfile   `json:"capabilities"`
	Displays     []MobileDisplay   `json:"displays,omitempty"`
	Device       *MobileDeviceInfo `json:"device,omitempty"`
}

// MobileStrictCreate is accepted only at POST mobiles/strict. Managed targets
// use an explicit portrait or landscape frame, while interactive targets pick
// one already listed display.
type MobileStrictCreate struct {
	DisplayID string        `json:"displayId,omitempty"`
	Width     int           `json:"width,omitempty"`
	Height    int           `json:"height,omitempty"`
	Require   MobileProfile `json:"require"`
}

type MobileDisplay struct {
	ID          string  `json:"id"`
	Name        string  `json:"name,omitempty"`
	Primary     bool    `json:"primary"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	Rotation    int     `json:"rotation"`
	DPI         int     `json:"dpi,omitempty"`
	ScaleFactor float64 `json:"scaleFactor,omitempty"`
}

type MobileDeviceInfo struct {
	Platform     string `json:"platform"`
	Model        string `json:"model,omitempty"`
	OSVersion    string `json:"osVersion,omitempty"`
	SDKInt       int    `json:"sdkInt,omitempty"`
	Transport    string `json:"transport,omitempty"`
	SerialSuffix string `json:"serialSuffix,omitempty"`
}

type MobileProfile struct {
	Target          string             `json:"target"`
	InputPolicy     string             `json:"inputPolicy"`
	PrivilegeTier   string             `json:"privilegeTier"`
	AllowedPackages []string           `json:"allowedPackages,omitempty"`
	Observations    []string           `json:"observations"`
	Actions         []MobileActionSpec `json:"actions"`
}

type MobileActionSpec struct {
	Kind        string `json:"kind"`
	CoordSpace  string `json:"coordSpace,omitempty"`
	Key         string `json:"key,omitempty"`
	Mode        string `json:"mode,omitempty"`
	TextChannel string `json:"textChannel,omitempty"`
	Namespace   string `json:"namespace,omitempty"`
}

type MobileSession struct {
	ComputerSession
	Bound             *MobileProfile  `json:"bound,omitempty"`
	Control           DesktopControl  `json:"control"`
	ControlOwner      string          `json:"controlOwner,omitempty"`
	ControlEpoch      uint64          `json:"controlEpoch,omitempty"`
	ObservationNeeded bool            `json:"observationNeeded,omitempty"`
	DisplayID         string          `json:"displayId,omitempty"`
	Displays          []MobileDisplay `json:"displays,omitempty"`
	SharedChannels    []string        `json:"sharedChannels,omitempty"`
	ActivePackage     string          `json:"activePackage,omitempty"`
	Width             int             `json:"width,omitempty"`
	Height            int             `json:"height,omitempty"`
	Rotation          int             `json:"rotation,omitempty"`
	Locked            bool            `json:"locked,omitempty"`
}

type MobileWindow struct {
	ID           string      `json:"id"`
	Title        string      `json:"title"`
	PackageName  string      `json:"packageName,omitempty"`
	ActivityName string      `json:"activityName,omitempty"`
	DisplayID    string      `json:"displayId,omitempty"`
	Layer        int         `json:"layer,omitempty"`
	Active       bool        `json:"active,omitempty"`
	Focused      bool        `json:"focused,omitempty"`
	Bounds       DesktopRect `json:"bounds"`
}

type MobileUIElement struct {
	DesktopUIElement
	ContentDesc string `json:"contentDesc,omitempty"`
}

type MobileSnapshot struct {
	ObservationID     string            `json:"observationId"`
	ControlOwner      string            `json:"controlOwner"`
	ControlEpoch      uint64            `json:"controlEpoch"`
	ObservationNeeded bool              `json:"observationNeeded"`
	DisplayID         string            `json:"displayId"`
	Displays          []MobileDisplay   `json:"displays"`
	Width             int               `json:"width"`
	Height            int               `json:"height"`
	Rotation          int               `json:"rotation"`
	Locked            bool              `json:"locked,omitempty"`
	Secure            bool              `json:"secure,omitempty"`
	ActivePackage     string            `json:"activePackage,omitempty"`
	ActiveWindow      *MobileWindow     `json:"activeWindow,omitempty"`
	Windows           []MobileWindow    `json:"windows"`
	Elements          []MobileUIElement `json:"elements,omitempty"`
	ElementsWindowID  string            `json:"elementsWindowId,omitempty"`
	ElementsTruncated bool              `json:"elementsTruncated,omitempty"`
}

// MobileScreenshotResult combines a PNG body with metadata from response
// headers. It intentionally is not a JSON wire type.
type MobileScreenshotResult struct {
	PNG           []byte
	ObservationID string
	Width         int
	Height        int
	Rotation      int
	DisplayID     string
	DPI           int
	ScaleFactor   float64
}

type MobileStrictAction struct {
	Kind          string  `json:"kind"`
	CoordSpace    string  `json:"coordSpace,omitempty"`
	Mode          string  `json:"mode,omitempty"`
	TextChannel   string  `json:"textChannel,omitempty"`
	Namespace     string  `json:"namespace,omitempty"`
	X             *int    `json:"x,omitempty"`
	Y             *int    `json:"y,omitempty"`
	StartX        *int    `json:"startX,omitempty"`
	StartY        *int    `json:"startY,omitempty"`
	EndX          *int    `json:"endX,omitempty"`
	EndY          *int    `json:"endY,omitempty"`
	DurationMS    *int    `json:"durationMs,omitempty"`
	Text          *string `json:"text,omitempty"`
	SettingKey    string  `json:"settingKey,omitempty"`
	SettingValue  *string `json:"settingValue,omitempty"`
	Key           string  `json:"key,omitempty"`
	PackageName   string  `json:"packageName,omitempty"`
	WindowID      string  `json:"windowId,omitempty"`
	Ref           string  `json:"ref,omitempty"`
	ControlToken  string  `json:"control_token"`
	ExpectedEpoch uint64  `json:"expectedEpoch"`
	ObservationID string  `json:"observationId"`
}

type MobileActionResult struct {
	OK                bool   `json:"ok"`
	Method            string `json:"method,omitempty"`
	Delivery          string `json:"delivery,omitempty"`
	Retry             *bool  `json:"retry,omitempty"`
	ControlOwner      string `json:"controlOwner"`
	ControlEpoch      uint64 `json:"controlEpoch"`
	ObservationNeeded bool   `json:"observationNeeded"`
	DisplayID         string `json:"displayId"`
	ActivePackage     string `json:"activePackage,omitempty"`
	Width             int    `json:"width"`
	Height            int    `json:"height"`
	Rotation          int    `json:"rotation"`
	Locked            bool   `json:"locked,omitempty"`
}

// MobileFrame is the geometry and orientation attached to one observation.
// It is kept separate from JSON so callers can compare headers atomically.
type MobileFrame struct {
	DisplayID string
	Width     int
	Height    int
	Rotation  int
}

func (f MobileFrame) MatchesDisplay(s MobileSession) bool {
	return f.DisplayID == s.DisplayID && f.Width == s.Width && f.Height == s.Height && f.Rotation == s.Rotation
}

func (s MobileSession) MatchesDisplay(f MobileFrame) bool {
	return f.MatchesDisplay(s)
}

// Mobile JSON and digest helpers deliberately share the hardened desktop
// implementation, including duplicate-field and Unicode handling.
func DecodeMobileJSON(body []byte, dst any) error { return DecodeDesktopJSON(body, dst) }

func EncodeMobileJSON(message any) ([]byte, error) { return EncodeDesktopJSON(message) }

func MobileContentDigest(body []byte) string { return DesktopContentDigest(body) }

func VerifyMobileContentDigest(body []byte, values []string) error {
	return VerifyDesktopContentDigest(body, values)
}

func (r *MobileStrictCreate) UnmarshalJSON(data []byte) error { return DecodeMobileJSON(data, r) }

func (p *MobileProfile) UnmarshalJSON(data []byte) error { return DecodeMobileJSON(data, p) }

func (s *MobileActionSpec) UnmarshalJSON(data []byte) error { return DecodeMobileJSON(data, s) }

func (a *MobileStrictAction) UnmarshalJSON(data []byte) error { return DecodeMobileJSON(data, a) }

func (d *MobileDiscovery) UnmarshalJSON(data []byte) error { return DecodeMobileJSON(data, d) }
