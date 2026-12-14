package server

import (
	"sync"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type desktopSocketCommand struct {
	Type       string   `json:"type"`
	Owner      string   `json:"owner,omitempty"`
	DisplayID  string   `json:"displayId,omitempty"`
	Action     string   `json:"action,omitempty"`
	CoordSpace string   `json:"coordSpace,omitempty"`
	X          float64  `json:"x,omitempty"`
	Y          float64  `json:"y,omitempty"`
	Button     string   `json:"button,omitempty"`
	DeltaX     float64  `json:"deltaX,omitempty"`
	DeltaY     float64  `json:"deltaY,omitempty"`
	ClickCount int      `json:"clickCount,omitempty"`
	Key        string   `json:"key,omitempty"`
	Text       string   `json:"text,omitempty"`
	Keys       []string `json:"keys,omitempty"`
	Modifiers  []string `json:"modifiers,omitempty"`
	MaxWidth   int      `json:"maxWidth,omitempty"`
	MaxHeight  int      `json:"maxHeight,omitempty"`
	Quality    int      `json:"quality,omitempty"`
}

// Like legacy HTTP, reject negotiated fields before dispatching any command.
func (c *desktopSocketCommand) UnmarshalJSON(data []byte) error {
	return v1.DecodeDesktopJSON(data, c)
}

type desktopSocketState struct {
	Type              string              `json:"type"`
	DisplayID         string              `json:"displayId"`
	Displays          []v1.DesktopDisplay `json:"displays"`
	ActiveWindow      string              `json:"activeWindow"`
	DesktopLocked     bool                `json:"desktopLocked"`
	ControlOwner      string              `json:"controlOwner"`
	ControlEpoch      uint64              `json:"controlEpoch"`
	ObservationNeeded bool                `json:"observationNeeded"`
	Width             int                 `json:"width"`
	Height            int                 `json:"height"`
}

type desktopSocketFrame struct {
	desktopSocketState
	Data   string `json:"data"`
	Format string `json:"format"`
}

// A single outstanding frame per connection bounds transport memory. State and
// gesture events remain independent of frame acknowledgements and pause.
type desktopSocketFlow struct {
	mu              sync.Mutex
	paused          bool
	inFlight        bool
	hasViewport     bool
	viewportQuality int
	viewportWidth   int
	viewportHeight  int
	viewportControl *machine.DesktopScreencastControl
}

func (f *desktopSocketFlow) attachViewport(control *machine.DesktopScreencastControl) {
	f.mu.Lock()
	f.viewportControl = control
	apply, quality, width, height := f.hasViewport, f.viewportQuality, f.viewportWidth, f.viewportHeight
	f.mu.Unlock()
	if apply {
		control.SetViewport(quality, width, height)
	}
}

func (f *desktopSocketFlow) setViewport(quality, maxWidth, maxHeight int) {
	f.mu.Lock()
	f.hasViewport = true
	if quality != 0 {
		f.viewportQuality = quality
	}
	if maxWidth != 0 {
		f.viewportWidth = maxWidth
	}
	if maxHeight != 0 {
		f.viewportHeight = maxHeight
	}
	control := f.viewportControl
	q, w, h := f.viewportQuality, f.viewportWidth, f.viewportHeight
	f.mu.Unlock()
	if control != nil {
		control.SetViewport(q, w, h)
	}
}

func (f *desktopSocketFlow) takeFrame() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paused || f.inFlight {
		return false
	}
	f.inFlight = true
	return true
}

func (f *desktopSocketFlow) update(kind string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch kind {
	case "ack":
		f.inFlight = false
	case "pause":
		f.paused = true
	case "resume":
		f.paused, f.inFlight = false, false
	}
}

func desktopSocketInfo(c *computerSession, kind string) desktopSocketState {
	info := desktopSessionInfo(c)
	return desktopSocketState{Type: kind, DisplayID: info.DisplayID, Displays: info.Displays, ActiveWindow: info.ActiveWindow, DesktopLocked: info.DesktopLocked, ControlOwner: info.ControlOwner, ControlEpoch: info.ControlEpoch, ObservationNeeded: info.ObservationNeeded, Width: info.Width, Height: info.Height}
}

func serveDesktopScreencast(ws *computerWS, c *computerSession, host hostDesktopSurface) {
	ws.state = func() any { return desktopSocketInfo(c, "state") }
	flow := &desktopSocketFlow{}
	manual := false
	defer func() {
		if manual {
			if err := host.ReleaseTrackedInputs(); err != nil {
				logDesktopRelease(err)
			}
		}
	}()
	stream := func() error { return streamDesktopSocket(ws, c, host, flow) }
	runComputerWS(ws, host, stream, func(command desktopSocketCommand) error {
		if desktopManualCommand(command.Type) && host.ControlOwner() == "manual" {
			manual = true
		}
		return dispatchDesktopCommand(ws, host, command, flow)
	})
}
