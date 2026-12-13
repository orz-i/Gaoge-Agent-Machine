package server

import (
	"context"
	"encoding/base64"
	"errors"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type browserSocketCommand struct {
	Type       string   `json:"type"`
	Owner      string   `json:"owner,omitempty"`
	Action     string   `json:"action,omitempty"`
	X          float64  `json:"x,omitempty"`
	Y          float64  `json:"y,omitempty"`
	Button     string   `json:"button,omitempty"`
	DeltaX     float64  `json:"deltaX,omitempty"`
	DeltaY     float64  `json:"deltaY,omitempty"`
	Key        string   `json:"key,omitempty"`
	Text       string   `json:"text,omitempty"`
	URL        string   `json:"url,omitempty"`
	Code       string   `json:"code,omitempty"`
	ClickCount int      `json:"clickCount,omitempty"`
	Modifiers  []string `json:"modifiers,omitempty"`
	Width      int      `json:"width,omitempty"`
	Height     int      `json:"height,omitempty"`
}

type browserSocketState struct {
	Type              string             `json:"type"`
	URL               string             `json:"url"`
	Title             string             `json:"title"`
	ControlOwner      string             `json:"controlOwner"`
	ControlEpoch      uint64             `json:"controlEpoch"`
	ObservationNeeded bool               `json:"observationNeeded"`
	Viewport          v1.BrowserViewport `json:"viewport"`
}

type browserSocketFrame struct {
	Type              string             `json:"type"`
	Data              string             `json:"data"`
	Width             int                `json:"width"`
	Height            int                `json:"height"`
	URL               string             `json:"url"`
	Title             string             `json:"title"`
	ControlOwner      string             `json:"controlOwner"`
	ControlEpoch      uint64             `json:"controlEpoch"`
	ObservationNeeded bool               `json:"observationNeeded"`
	Viewport          v1.BrowserViewport `json:"viewport"`
}

func (s *Server) serveBrowserScreencast(ws *computerWS, c *computerSession) {
	ws.state = func() any {
		info := browserSessionInfo(c)
		return browserSocketState{Type: "state", URL: info.URL, Title: info.Title, ControlOwner: info.ControlOwner, ControlEpoch: info.ControlEpoch, ObservationNeeded: info.ObservationNeeded, Viewport: info.Viewport}
	}
	stream := func() error {
		return c.browser.StartScreencast(ws.ctx, 60, 1280, 800, func(data []byte, width, height int) error {
			info := browserSessionInfo(c)
			return ws.send(browserSocketFrame{Type: "frame", Data: base64.StdEncoding.EncodeToString(data), Width: width, Height: height, URL: info.URL, Title: info.Title, ControlOwner: info.ControlOwner, ControlEpoch: info.ControlEpoch, ObservationNeeded: info.ObservationNeeded, Viewport: info.Viewport})
		})
	}
	runComputerWS(ws, c.browser, stream, func(command browserSocketCommand) error {
		return s.dispatchBrowserCommand(ws, c.browser, command)
	})
}

func (s *Server) dispatchBrowserCommand(ws *computerWS, b browserSurface, cmd browserSocketCommand) error {
	switch cmd.Type {
	case "ack":
		return nil
	case "ping":
		return ws.send(map[string]string{"type": "pong"})
	case "control":
		if cmd.Owner != "agent" && cmd.Owner != "manual" {
			return errors.New("invalid browser owner")
		}
		return transferComputerControl(ws, b, cmd.Owner)
	case "resize":
		if err := b.ResizeViewport(ws.ctx, cmd.Width, cmd.Height); err != nil {
			return err
		}
	default:
		if err := s.dispatchBrowserInput(ws.ctx, b, cmd); err != nil {
			return err
		}
	}
	return ws.send(ws.state())
}

func (s *Server) dispatchBrowserInput(ctx context.Context, b browserSurface, cmd browserSocketCommand) error {
	if b.ControlOwner() != "manual" {
		return errors.New("manual browser control is not active")
	}
	switch cmd.Type {
	case "mouse":
		return b.ManualMouseWithOptions(ctx, cmd.Action, cmd.X, cmd.Y, cmd.Button, cmd.DeltaX, cmd.DeltaY, cmd.ClickCount, cmd.Modifiers)
	case "key":
		return b.ManualKeyWithOptions(ctx, cmd.Action, cmd.Key, cmd.Code, cmd.Text, cmd.Modifiers)
	case "navigate":
		if err := s.validateBrowserNavigation(ctx, cmd.URL); err != nil {
			return err
		}
		return b.ManualNavigate(ctx, cmd.URL)
	case "paste":
		return b.ManualPaste(ctx, cmd.Text)
	case "history":
		return b.ManualHistory(ctx, cmd.Action)
	default:
		return errors.New("unsupported browser control message")
	}
}
