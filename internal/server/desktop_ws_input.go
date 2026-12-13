package server

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"math"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func logDesktopRelease(err error) { log.Printf("GAM: release desktop inputs: %v", err) }

func desktopManualCommand(kind string) bool {
	return kind == "mouse" || kind == "key" || kind == "paste" || kind == "hotkey"
}

func desktopManualOwner(c *computerSession) bool {
	owner, ok := c.desktop.(desktopOwnerController)
	return ok && owner.ControlOwner() == "manual"
}

func (s *Server) dispatchDesktopCommand(ctx context.Context, c *computerSession, command desktopSocketCommand, writes chan<- browserSocketWrite, flow *desktopSocketFlow) error {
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
		return s.sendBrowserValue(ctx, writes, map[string]string{"type": "pong"})
	case "control":
		owner, ok := c.desktop.(desktopOwnerController)
		if !ok {
			return errDisabled
		}
		previousOwner := owner.ControlOwner()
		if err := owner.SetControlOwner(command.Owner); err != nil {
			return err
		}
		if _, subscribed := c.desktop.(desktopEventSubscriber); subscribed && previousOwner != command.Owner {
			return nil
		}
	case "display":
		switcher, ok := c.desktop.(desktopDisplaySwitcher)
		if !ok {
			return errDisabled
		}
		if err := switcher.SelectDisplay(ctx, command.DisplayID); err != nil {
			return err
		}
		if _, subscribed := c.desktop.(desktopEventSubscriber); subscribed {
			return nil
		}
	default:
		if err := dispatchDesktopInput(ctx, c, command); err != nil {
			return err
		}
	}
	return s.sendBrowserValue(ctx, writes, desktopSocketInfo(c, "state"))
}

func dispatchDesktopInput(ctx context.Context, c *computerSession, command desktopSocketCommand) error {
	owner, ok := c.desktop.(desktopOwnerController)
	if !ok || owner.ControlOwner() != "manual" {
		return errors.New("manual desktop control is not active")
	}
	input, ok := c.desktop.(desktopManualInput)
	if !ok {
		return errDisabled
	}
	action, err := desktopCommandAction(command)
	if err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, computerActionTimeout)
	defer cancel()
	return input.ManualInput(bounded, action)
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

func (s *Server) streamDesktopSocket(ctx context.Context, cancel context.CancelFunc, c *computerSession, flow *desktopSocketFlow, writes chan<- browserSocketWrite) {
	// Retain the latest frame while waiting for ack, including an idle screen.
	frames := make(chan desktopSocketFrame, 1)
	producerDone := make(chan error, 1)
	go func() {
		err := startDesktopSocketFrames(ctx, c, flow, func(data []byte, width, height int, displayID string) error {
			state := desktopSocketInfo(c, "frame")
			state.DisplayID = displayID
			state.Width, state.Height = width, height
			frame := desktopSocketFrame{desktopSocketState: state, Data: base64.StdEncoding.EncodeToString(data), Format: "jpeg"}
			offerDesktopSocketFrame(frames, frame)
			return nil
		})
		if err != nil && ctx.Err() == nil {
			_, code := desktopError(err)
			if code == "" {
				code = "screencast_failed"
			}
			_ = s.sendDesktopError(ctx, writes, code, "desktop screencast stopped") //nolint:errcheck // Terminate a failed stream even when reporting its error fails.
		}
		producerDone <- err
		cancel()
	}()
	defer func() { cancel(); <-producerDone }()
	s.sendDesktopFrames(ctx, c, flow, writes, frames)
}

func startDesktopSocketFrames(ctx context.Context, c *computerSession, flow *desktopSocketFlow, callback func([]byte, int, int, string) error) error {
	if cast, ok := c.desktop.(desktopControlScreencaster); ok {
		return cast.StartDisplayScreencastWithControl(ctx, 60, 1280, 800, flow.attachViewport, callback)
	}
	if cast, ok := c.desktop.(desktopDisplayScreencaster); ok {
		return cast.StartDisplayScreencast(ctx, 60, 1280, 800, callback)
	}
	cast, ok := c.desktop.(desktopScreencaster)
	if !ok {
		return errDisabled
	}
	return cast.StartScreencast(ctx, 60, 1280, 800, func(data []byte, width, height int) error {
		return callback(data, width, height, desktopSessionInfo(c).DisplayID)
	})
}

func offerDesktopSocketFrame(frames chan desktopSocketFrame, frame desktopSocketFrame) {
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

func (s *Server) sendDesktopFrames(ctx context.Context, c *computerSession, flow *desktopSocketFlow, writes chan<- browserSocketWrite, frames <-chan desktopSocketFrame) {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var pending *desktopSocketFrame
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-frames:
			pending = &frame
		case <-ticker.C:
		}
		if pending != nil && flow.takeFrame() {
			// Ownership metadata must be current when the buffered image is sent.
			state := desktopSocketInfo(c, "frame")
			if pending.DisplayID != state.DisplayID {
				pending = nil
				flow.update("ack")
				continue
			}
			state.Width, state.Height = pending.Width, pending.Height
			pending.desktopSocketState = state
			if err := s.sendBrowserValue(ctx, writes, pending); err != nil {
				return
			}
			pending = nil
		}
	}
}
