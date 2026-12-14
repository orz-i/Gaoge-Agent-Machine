package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"math"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func logDesktopRelease(err error) { log.Printf("GAM: release desktop inputs: %v", err) }

func desktopManualCommand(kind string) bool {
	return kind == "mouse" || kind == "key" || kind == "paste" || kind == "hotkey"
}

func dispatchDesktopCommand(ws *computerWS, host hostDesktopSurface, command desktopSocketCommand, flow *desktopSocketFlow) error {
	switch command.Type {
	case "ack", "pause", "resume":
		flow.update(command.Type)
		return nil
	case "viewport":
		if err := validateDesktopSocketViewport(command); err != nil {
			return err
		}
		flow.setViewport(command.Quality, command.MaxWidth, command.MaxHeight)
		return nil
	case "ping":
		return ws.send(map[string]string{"type": "pong"})
	case "control":
		return transferComputerControl(ws, host, command.Owner)
	case "display":
		return host.SelectDisplay(ws.ctx, command.DisplayID)
	default:
		if err := dispatchDesktopInput(ws.ctx, host, command); err != nil {
			return err
		}
	}
	return ws.send(ws.state())
}

func dispatchDesktopInput(ctx context.Context, host hostDesktopSurface, command desktopSocketCommand) error {
	if host.ControlOwner() != "manual" {
		return errors.New("manual desktop control is not active")
	}
	action, err := desktopCommandAction(command)
	if err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, computerActionTimeout)
	defer cancel()
	return host.ManualInput(bounded, action)
}

func desktopCommandAction(command desktopSocketCommand) (v1.DesktopAction, error) {
	action := v1.DesktopAction{Key: command.Key, Text: command.Text, Keys: command.Keys, Modifiers: command.Modifiers}
	switch command.Type {
	case "paste", "hotkey":
		action.Kind = command.Type
	case "key":
		action.Kind = command.Action
		if action.Kind == "" {
			action.Kind = "press"
		}
	case "mouse":
		if err := validateDesktopSocketCoordinates(command); err != nil {
			return action, err
		}
		action.Kind = command.Action
		if action.Kind == "wheel" {
			action.Kind = "scroll"
		}
		if command.CoordSpace == "normalized" {
			action.CoordSpace = "normalized"
			action.X, action.Y = command.X, command.Y
		} else {
			action.CoordSpace = command.CoordSpace
			action.X, action.Y = math.Round(command.X), math.Round(command.Y)
		}
		action.Button, action.ClickCount = command.Button, command.ClickCount
		if action.Button == "" && (action.Kind == "down" || action.Kind == "up") {
			action.Button = "left"
		}
		action.DeltaX, action.DeltaY = int(math.Round(command.DeltaX)), int(math.Round(command.DeltaY))
	default:
		return action, errors.New("unsupported desktop command")
	}
	return action, nil
}

func validateDesktopSocketViewport(command desktopSocketCommand) error {
	if command.MaxWidth != 0 && (command.MaxWidth < 320 || command.MaxWidth > 3840) {
		return errors.New("desktop viewport maxWidth must be 0 or 320..3840")
	}
	if command.MaxHeight != 0 && (command.MaxHeight < 240 || command.MaxHeight > 2160) {
		return errors.New("desktop viewport maxHeight must be 0 or 240..2160")
	}
	if command.Quality != 0 && (command.Quality < 40 || command.Quality > 85) {
		return errors.New("desktop viewport quality must be 0 or 40..85")
	}
	return nil
}

func validateDesktopSocketCoordinates(command desktopSocketCommand) error {
	switch command.CoordSpace {
	case "", "frame", "normalized":
	default:
		return errors.New("unsupported desktop mouse coordSpace")
	}
	for _, value := range []float64{command.X, command.Y, command.DeltaX, command.DeltaY} {
		if math.IsNaN(value) || math.IsInf(value, 0) || math.Abs(value) > 100000 {
			return errors.New("desktop mouse coordinates exceed bounds")
		}
	}
	if command.CoordSpace == "normalized" && (command.X < 0 || command.X > 1 || command.Y < 0 || command.Y > 1) {
		return errors.New("normalized desktop mouse coordinates must be in 0..1")
	}
	return nil
}

type queuedDesktopFrame struct {
	desktopSocketFrame
	invalidated <-chan struct{}
}

func streamDesktopSocket(ws *computerWS, c *computerSession, host hostDesktopSurface, flow *desktopSocketFlow) error {
	// Retain the latest frame while waiting for ack, including an idle screen.
	frames := make(chan queuedDesktopFrame, 1)
	producerDone := make(chan error, 1)
	go func() {
		var control *machine.DesktopScreencastControl
		attach := func(ctrl *machine.DesktopScreencastControl) {
			control = ctrl
			flow.attachViewport(ctrl)
		}
		producerDone <- host.StartDisplayScreencastWithControl(ws.ctx, 60, 1280, 800, attach, func(data []byte, width, height int, displayID string) error {
			state := desktopSocketState{DisplayID: displayID, Width: width, Height: height}
			frame := queuedDesktopFrame{desktopSocketFrame: desktopSocketFrame{desktopSocketState: state, Data: base64.StdEncoding.EncodeToString(data), Format: "jpeg"}}
			if control != nil && control.FrameInvalidated != nil {
				frame.invalidated = control.FrameInvalidated()
			}
			offerDesktopSocketFrame(frames, frame)
			return nil
		})
	}()
	return sendDesktopFrames(ws, c, flow, frames, producerDone)
}

func offerDesktopSocketFrame(frames chan queuedDesktopFrame, frame queuedDesktopFrame) {
	select {
	case frames <- frame:
	default:
		select {
		case <-frames:
		default:
		}
		select {
		case frames <- frame:
		default:
		}
	}
}

func sendDesktopFrames(ws *computerWS, c *computerSession, flow *desktopSocketFlow, frames <-chan queuedDesktopFrame, producerDone <-chan error) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var pending queuedDesktopFrame
	for {
		select {
		case <-ws.ctx.Done():
			return <-producerDone
		case err := <-producerDone:
			return err
		case <-pending.invalidated:
			pending = queuedDesktopFrame{}
		case frame := <-frames:
			pending = frame
		case <-ticker.C:
		}
		if pending.Data != "" && flow.takeFrame() {
			if err := writeDesktopFrame(ws, c, flow, pending); err != nil {
				ws.cancel()
				return <-producerDone
			}
			pending = queuedDesktopFrame{}
		}
	}
}

func writeDesktopFrame(ws *computerWS, c *computerSession, flow *desktopSocketFlow, frame queuedDesktopFrame) error {
	// A frame can expire while waiting for a state/gesture write or during
	// encoding. Validate inside the writer lock, immediately before transport.
	ws.writeMu.Lock()
	defer ws.writeMu.Unlock()
	state := desktopSocketInfo(c, "frame")
	if state.DesktopLocked || frame.DisplayID != state.DisplayID {
		flow.update("ack")
		return nil
	}
	state.Width, state.Height = frame.Width, frame.Height
	frame.desktopSocketState = state
	data, err := json.Marshal(frame.desktopSocketFrame)
	if err != nil {
		return err
	}
	if err := ws.checkAccess(); err != nil {
		return err
	}
	select {
	case <-ws.ctx.Done():
		return ws.ctx.Err()
	case <-frame.invalidated:
		flow.update("ack")
		return nil
	default:
		return ws.conn.WriteMessage(websocket.TextMessage, data)
	}
}
