package v1

// Negotiated desktops use HTTP only. The digest covers the exact POST /strict
// body, including any whitespace. Control tokens are never URL parameters.
const (
	ContentDigestHeader        = "Content-Digest"
	DesktopControlTokenHeader  = "X-Desktop-Control-Token"
	DesktopObservationIDHeader = "X-Desktop-Observation-Id"
	DesktopDisplayIDHeader     = "X-Desktop-Display-Id"
	DesktopWidthHeader         = "X-Desktop-Width"
	DesktopHeightHeader        = "X-Desktop-Height"
	DesktopDisplayWidthHeader  = "X-Desktop-Display-Width"
	DesktopDisplayHeightHeader = "X-Desktop-Display-Height"
	DesktopScaleFactorHeader   = "X-Desktop-Scale-Factor"
	DesktopRegionHeader        = "X-Desktop-Region"

	CodeCapabilityUnavailable = "capability_unavailable"
	CodeOutcomeUnknown        = "outcome_unknown"
	CodeElementStale          = "element_stale"
	CodeObservationRequired   = "observation_required"
	CodeDesktopLocked         = "desktop_locked"
	CodeActionUnsupported     = "action_unsupported"

	DesktopDeliveryVerified     = "verified"
	DesktopDeliveryUnverified   = "unverified"
	DesktopDeliveryNotDelivered = "not_delivered"
)

const (
	DesktopTargetManaged     = "managed"
	DesktopTargetInteractive = "interactive"

	DesktopPolicyIsolated = "isolated"
	DesktopPolicyReadOnly = "read_only"
	DesktopPolicyTargeted = "targeted"
	DesktopPolicyShared   = "shared"

	DesktopObservationScreenshot = "screenshot"
	DesktopObservationWindows    = "windows"
	DesktopObservationTree       = "tree"
)

// DesktopDiscovery is the expanded GET desktops?include=capabilities response.
// Both lists are required, even when empty. Only interactive targets use Displays.
type DesktopDiscovery struct {
	Desktops     []DesktopSession `json:"desktops"`
	Capabilities []DesktopProfile `json:"capabilities"`
	Displays     []DesktopDisplay `json:"displays,omitempty"`
}

// DesktopStrictCreate is accepted only at POST desktops/strict. Managed targets
// require explicit dimensions and interactive targets require a display ID.
type DesktopStrictCreate struct {
	Width     int            `json:"width,omitempty"`
	Height    int            `json:"height,omitempty"`
	DisplayID string         `json:"displayId,omitempty"`
	Require   DesktopProfile `json:"require"`
}

// DesktopProfile describes one candidate, one hard requirement or the exact
// binding. An empty, non-nil Actions slice is required for read-only access.
type DesktopProfile struct {
	Target       string              `json:"target"`
	InputPolicy  string              `json:"inputPolicy"`
	AppID        string              `json:"appId,omitempty"`
	Observations []string            `json:"observations"`
	Actions      []DesktopActionSpec `json:"actions"`
}

// DesktopActionSpec is a single, comparable combination. Empty fields are
// absent, never wildcards. Each allowed single key has its own spec.
type DesktopActionSpec struct {
	Kind       string `json:"kind"`
	CoordSpace string `json:"coordSpace,omitempty"`
	Button     string `json:"button,omitempty"`
	Key        string `json:"key,omitempty"`
	Mode       string `json:"mode,omitempty"`
}

// DesktopStrictAction consumes one observation. Pixel zero and empty text are
// deliberate input, so only nil pointers mean those arguments were omitted.
type DesktopStrictAction struct {
	Kind          string  `json:"kind"`
	CoordSpace    string  `json:"coordSpace,omitempty"`
	Button        string  `json:"button,omitempty"`
	X             *int    `json:"x,omitempty"`
	Y             *int    `json:"y,omitempty"`
	Text          *string `json:"text,omitempty"`
	Key           string  `json:"key,omitempty"`
	Mode          string  `json:"mode,omitempty"`
	WindowID      string  `json:"windowId,omitempty"`
	Ref           string  `json:"ref,omitempty"`
	ControlToken  string  `json:"control_token"`
	ExpectedEpoch uint64  `json:"expectedEpoch"`
	ObservationID string  `json:"observationId"`
}

// DesktopStrictControl requests an authorized transfer. Returning control to
// the agent also requires the current manual token.
type DesktopStrictControl struct {
	Owner         string `json:"owner"`
	ExpectedEpoch uint64 `json:"expectedEpoch"`
	ControlToken  string `json:"control_token,omitempty"`
}
