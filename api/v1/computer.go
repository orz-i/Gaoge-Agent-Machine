package v1

// ComputerSession represents a live, server-owned browser or desktop. These
// resources are intentionally ephemeral, unlike durable Operations.
type ComputerSession struct {
	ID        string `json:"id"`
	MachineID string `json:"machine_id"`
	Kind      string `json:"kind"`
	ExpiresAt string `json:"expires_at"`
}

type BrowserPage struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	Text  string `json:"text"`
}

type BrowserAction struct {
	Kind       string   `json:"kind"` // navigate, back, forward, reload, click, fill, type, press, scroll, hover, select, wait
	URL        string   `json:"url,omitempty"`
	Selector   string   `json:"selector,omitempty"`
	Value      string   `json:"value,omitempty"`
	Ref        string   `json:"ref,omitempty"`
	X          *float64 `json:"x,omitempty"`
	Y          *float64 `json:"y,omitempty"`
	Button     string   `json:"button,omitempty"`
	ClickCount int      `json:"clickCount,omitempty"`
	Text       string   `json:"text,omitempty"`
	Clear      *bool    `json:"clear,omitempty"`
	Submit     bool     `json:"submit,omitempty"`
	Key        string   `json:"key,omitempty"`
	Modifiers  []string `json:"modifiers,omitempty"`
	DeltaX     float64  `json:"deltaX,omitempty"`
	DeltaY     float64  `json:"deltaY,omitempty"`
	Direction  string   `json:"direction,omitempty"`
	WaitMs     int      `json:"waitMs,omitempty"`
	WaitText   string   `json:"waitText,omitempty"`
}

type BrowserViewport struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

type BrowserOpenRequest struct {
	URL    string `json:"url,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type BrowserSession struct {
	ComputerSession
	URL               string          `json:"url"`
	Title             string          `json:"title"`
	ControlOwner      string          `json:"controlOwner"`
	ControlEpoch      uint64          `json:"controlEpoch"`
	ObservationNeeded bool            `json:"observationNeeded"`
	Viewport          BrowserViewport `json:"viewport"`
}

type BrowserControlResult struct {
	ID                string `json:"id"`
	ControlOwner      string `json:"controlOwner"`
	ControlEpoch      uint64 `json:"controlEpoch"`
	ObservationNeeded bool   `json:"observationNeeded"`
}

type BrowserRect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type BrowserPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type BrowserSnapshotElement struct {
	Ref         string      `json:"ref"`
	Role        string      `json:"role"`
	Name        string      `json:"name"`
	Tag         string      `json:"tag"`
	Placeholder string      `json:"placeholder,omitempty"`
	Value       string      `json:"value,omitempty"`
	Href        string      `json:"href,omitempty"`
	Disabled    bool        `json:"disabled,omitempty"`
	Focused     bool        `json:"focused,omitempty"`
	BBox        BrowserRect `json:"bbox"`
}

type BrowserSnapshot struct {
	URL               string                   `json:"url"`
	Title             string                   `json:"title"`
	Viewport          BrowserViewport          `json:"viewport"`
	ObservationID     string                   `json:"observationId"`
	ControlOwner      string                   `json:"controlOwner"`
	ControlEpoch      uint64                   `json:"controlEpoch"`
	ObservationNeeded bool                     `json:"observationNeeded"`
	TextPreview       string                   `json:"textPreview"`
	Elements          []BrowserSnapshotElement `json:"elements"`
}

// BrowserGesture contains only safe action hints, never input text or form values.
type BrowserGesture struct {
	ActionID  string        `json:"actionId"`
	Kind      string        `json:"kind"`
	Phase     string        `json:"phase"`
	Point     *BrowserPoint `json:"point,omitempty"`
	BBox      *BrowserRect  `json:"bbox,omitempty"`
	Label     string        `json:"label,omitempty"`
	Timestamp string        `json:"timestamp"`
}

type BrowserActionResult struct {
	OK                bool            `json:"ok"`
	URL               string          `json:"url"`
	Title             string          `json:"title"`
	ControlOwner      string          `json:"controlOwner"`
	ControlEpoch      uint64          `json:"controlEpoch"`
	ObservationNeeded bool            `json:"observationNeeded"`
	Viewport          BrowserViewport `json:"viewport"`
}

type DesktopCreate struct {
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
	DisplayID string `json:"displayId,omitempty"`
}

// DesktopControl is a single-writer lease, not a new identity authority.
// The authenticated operator transfers control between agent and manual use.
type DesktopControl struct {
	Mode  string `json:"mode"`
	Token string `json:"token"`
}

type DesktopSession struct {
	ComputerSession
	Bound             *DesktopProfile  `json:"bound,omitempty"`
	Control           DesktopControl   `json:"control"`
	ControlOwner      string           `json:"controlOwner,omitempty"`
	ControlEpoch      uint64           `json:"controlEpoch,omitempty"`
	ObservationNeeded bool             `json:"observationNeeded,omitempty"`
	DisplayID         string           `json:"displayId,omitempty"`
	Displays          []DesktopDisplay `json:"displays,omitempty"`
	ActiveWindow      string           `json:"activeWindow,omitempty"`
	Width             int              `json:"width,omitempty"`
	Height            int              `json:"height,omitempty"`
	DesktopLocked     bool             `json:"desktopLocked,omitempty"`
}

type DesktopAction struct {
	ControlToken string   `json:"control_token,omitempty"`
	Kind         string   `json:"kind"`
	Ref          string   `json:"ref,omitempty"`
	Mode         string   `json:"mode,omitempty"`
	CoordSpace   string   `json:"coordSpace,omitempty"`
	X            float64  `json:"x,omitempty"`
	Y            float64  `json:"y,omitempty"`
	Text         string   `json:"text,omitempty"`
	Key          string   `json:"key,omitempty"`
	EndX         float64  `json:"endX,omitempty"`
	EndY         float64  `json:"endY,omitempty"`
	Button       string   `json:"button,omitempty"`
	ClickCount   int      `json:"clickCount,omitempty"`
	DeltaX       int      `json:"deltaX,omitempty"`
	DeltaY       int      `json:"deltaY,omitempty"`
	Direction    string   `json:"direction,omitempty"`
	Modifiers    []string `json:"modifiers,omitempty"`
	Keys         []string `json:"keys,omitempty"`
	WindowID     string   `json:"windowId,omitempty"`
	WindowTitle  string   `json:"windowTitle,omitempty"`
	DisplayID    string   `json:"displayId,omitempty"`
	WaitMs       int      `json:"waitMs,omitempty"`
}

type DesktopDisplay struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Primary     bool    `json:"primary"`
	X           int     `json:"x"`
	Y           int     `json:"y"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	DPI         int     `json:"dpi,omitempty"`
	ScaleFactor float64 `json:"scaleFactor,omitempty"`
}

type DesktopRect struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// DesktopAccessibilityInfo describes the platform's semantic desktop support.
type DesktopAccessibilityInfo struct {
	Supported          bool   `json:"supported"`
	Engine             string `json:"engine,omitempty"`
	BackgroundDispatch bool   `json:"backgroundDispatch,omitempty"`
}

// DesktopUIElement uses normalized roles and actions across accessibility engines.
// Bounds are screen coordinates; FrameBounds are captured-frame coordinates;
// NormBounds are 0..1000 normalized bounds clipped to the active display.
type DesktopUIElement struct {
	Ref          string       `json:"ref"`
	ParentRef    string       `json:"parentRef,omitempty"`
	WindowID     string       `json:"windowId,omitempty"`
	Role         string       `json:"role"`
	PlatformRole string       `json:"platformRole,omitempty"`
	Name         string       `json:"name,omitempty"`
	AutomationID string       `json:"automationId,omitempty"`
	Value        string       `json:"value,omitempty"`
	Enabled      bool         `json:"enabled"`
	Focused      bool         `json:"focused,omitempty"`
	Selected     bool         `json:"selected,omitempty"`
	Checked      string       `json:"checked,omitempty"`
	Expanded     *bool        `json:"expanded,omitempty"`
	Offscreen    bool         `json:"offscreen,omitempty"`
	ReadOnly     bool         `json:"readOnly,omitempty"`
	Password     bool         `json:"password,omitempty"`
	Actions      []string     `json:"actions,omitempty"`
	Bounds       DesktopRect  `json:"bounds"`
	FrameBounds  *DesktopRect `json:"frameBounds,omitempty"`
	NormBounds   *DesktopRect `json:"normBounds,omitempty"`
	Depth        int          `json:"depth"`
}

type DesktopWindow struct {
	ID          string      `json:"id"`
	Title       string      `json:"title"`
	ProcessName string      `json:"processName,omitempty"`
	PID         int         `json:"pid,omitempty"`
	DisplayID   string      `json:"displayId,omitempty"`
	Active      bool        `json:"active,omitempty"`
	Minimized   bool        `json:"minimized,omitempty"`
	Elevated    bool        `json:"elevated,omitempty"`
	Bounds      DesktopRect `json:"bounds"`
}

type DesktopControlResult struct {
	ID                string `json:"id"`
	Mode              string `json:"mode,omitempty"`
	Token             string `json:"token,omitempty"`
	ControlOwner      string `json:"controlOwner"`
	ControlEpoch      uint64 `json:"controlEpoch"`
	ObservationNeeded bool   `json:"observationNeeded"`
}

type DesktopSnapshot struct {
	ObservationID     string                    `json:"observationId"`
	ControlOwner      string                    `json:"controlOwner"`
	ControlEpoch      uint64                    `json:"controlEpoch"`
	ObservationNeeded bool                      `json:"observationNeeded"`
	DisplayID         string                    `json:"displayId"`
	Displays          []DesktopDisplay          `json:"displays"`
	Width             int                       `json:"width"`
	Height            int                       `json:"height"`
	DesktopLocked     bool                      `json:"desktopLocked,omitempty"`
	ActiveWindow      *DesktopWindow            `json:"activeWindow,omitempty"`
	Windows           []DesktopWindow           `json:"windows"`
	Accessibility     *DesktopAccessibilityInfo `json:"accessibility,omitempty"`
	Elements          []DesktopUIElement        `json:"elements,omitempty"`
	ElementsWindowID  string                    `json:"elementsWindowId,omitempty"`
	ElementsTruncated bool                      `json:"elementsTruncated,omitempty"`
}

type DesktopActionResult struct {
	OK                bool   `json:"ok"`
	Method            string `json:"method,omitempty"`
	Delivery          string `json:"delivery,omitempty"`
	Retry             *bool  `json:"retry,omitempty"` // Explicit false on a negotiated response.
	ControlOwner      string `json:"controlOwner"`
	ControlEpoch      uint64 `json:"controlEpoch"`
	ObservationNeeded bool   `json:"observationNeeded"`
	DisplayID         string `json:"displayId"`
	ActiveWindow      string `json:"activeWindow,omitempty"`
	Width             int    `json:"width"`
	Height            int    `json:"height"`
	DesktopLocked     bool   `json:"desktopLocked,omitempty"`
}

// DesktopGesture contains only action names, never typed text, keys or titles.
type DesktopGesture struct {
	ActionID   string        `json:"actionId"`
	Kind       string        `json:"kind"`
	Phase      string        `json:"phase"`
	CoordSpace string        `json:"coordSpace,omitempty"`
	Point      *BrowserPoint `json:"point,omitempty"`
	BBox       *BrowserRect  `json:"bbox,omitempty"`
	Label      string        `json:"label,omitempty"`
	Timestamp  string        `json:"timestamp"`
}
