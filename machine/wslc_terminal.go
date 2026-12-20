package machine

import (
	"context"
	"errors"
	"fmt"
)

func (w *WSLC) hasGuestCapability(ctx context.Context, c wslcContainerInspect) bool {
	if c.allLabels()[guestCapabilityLabel] == "1" {
		return true
	}
	if c.Image != "" {
		if img, err := w.inspectImage(ctx, c.Image); err == nil && img.Config != nil {
			return img.Config.Labels[guestCapabilityLabel] == "1"
		}
	}
	return false
}

func (w *WSLC) StartTerminal(ctx context.Context, id string, req Command, size TerminalSize) (*ContainerTerminal, error) {
	if err := w.requireExecutionConsent(); err != nil {
		return nil, err
	}
	if len(req.Args) == 0 || req.Args[0] == "" || size.Rows == 0 || size.Cols == 0 {
		return nil, errors.New("command and positive terminal size required")
	}
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.State == nil || (!c.State.Running && c.State.Status != "running") {
		return nil, errors.New("machine must be running")
	}
	if !w.hasGuestCapability(ctx, c) {
		return nil, errors.New("terminal requires a GAM guest image")
	}
	args := w.baseArgs("exec", "-i", "-w", dockerWorkspacePath, c.ID, guestCLI, "terminal-worker")
	transport, err := w.runner.StartInteractive(ctx, args)
	if err != nil {
		return nil, fmt.Errorf("%w: start wslc guest terminal: %w", ErrOutcomeUnknown, err)
	}
	return startContainerTerminalWithTransport(ctx, transport, req, size)
}
