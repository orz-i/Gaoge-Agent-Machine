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
	Kind     string `json:"kind"` // navigate, click, fill
	URL      string `json:"url,omitempty"`
	Selector string `json:"selector,omitempty"`
	Value    string `json:"value,omitempty"`
}

type DesktopCreate struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// DesktopControl is a single-writer lease, not a new identity authority.
// The authenticated operator transfers control between agent and manual use.
type DesktopControl struct {
	Mode  string `json:"mode"`
	Token string `json:"token"`
}

type DesktopSession struct {
	ComputerSession
	Control DesktopControl `json:"control"`
}

type DesktopAction struct {
	ControlToken string `json:"control_token"`
	Kind         string `json:"kind"` // click, type, key
	X            int    `json:"x,omitempty"`
	Y            int    `json:"y,omitempty"`
	Text         string `json:"text,omitempty"`
	Key          string `json:"key,omitempty"`
}
