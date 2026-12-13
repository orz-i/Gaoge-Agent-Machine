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

func (w *WSLC) StartDesktop(ctx context.Context, id string, opts DesktopOptions) (*Desktop, error) {
	if err := w.requireExecutionConsent(); err != nil {
		return nil, err
	}
	return startContainerDesktopWith(ctx, id, opts, func(ctx context.Context, id string) error {
		c, err := w.inspectOwned(ctx, id)
		if err != nil {
			return err
		}
		if c.State == nil || (!c.State.Running && c.State.Status != "running") {
			return errors.New("machine must be running")
		}
		if c.Image == "" {
			return errors.New("missing WSLC image configuration")
		}
		img, err := w.inspectImage(ctx, c.Image)
		if err != nil {
			return fmt.Errorf("inspect desktop guest image: %w", err)
		}
		if img.Config == nil || img.Config.Labels[desktopCapabilityLabel] != "1" || img.Config.Labels[guestCapabilityLabel] != "1" {
			return errors.New("desktop requires a GAM desktop guest image")
		}
		return nil
	}, w.StartTerminal)
}
