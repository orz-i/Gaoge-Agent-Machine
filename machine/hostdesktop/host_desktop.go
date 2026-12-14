package hostdesktop

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

var (
	ErrDesktopLocked                    = errors.New("desktop session is locked or unavailable")
	ErrDesktopInputBlocked              = errors.New("desktop input blocked by Windows privilege isolation (UIPI)")
	ErrDesktopCapturePermissionRequired = errors.New("screen recording permission is required to capture the desktop")
	ErrDesktopInputPermissionRequired   = errors.New("desktop control requires Accessibility and Input Monitoring permissions")
	ErrDesktopHotkeyBlocked             = errors.New("system hotkey is blocked by safety policy")
	ErrHostDesktopUnsupported           = errors.New("host desktop is not supported on this platform")
)

// HostDesktopOptions bounds images, without changing the physical display mode.
type HostDesktopOptions struct {
	Width, Height int
	DisplayID     string
}

// hostDesktopDriver keeps all OS calls behind a small, injectable boundary.
// dispatch fences each atomic input batch against cancellation and ownership.
type hostDesktopDriver interface {
	displays() ([]v1.DesktopDisplay, error)
	windows([]v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error)
	capture(context.Context, v1.DesktopDisplay, int, int, string, int, *uint64) (hostDesktopFrame, error)
	execute(context.Context, v1.DesktopAction, v1.DesktopDisplay, int, int, func(func() error) error) error
	release() error
	close() error
}

type hostDesktopRegionCapturer interface {
	captureRegion(context.Context, v1.DesktopDisplay, *v1.DesktopRect, int, int, string, int, *uint64) (hostDesktopFrame, error)
}

// HostDesktop owns input state, never the user's applications or display mode.
// Capture and actions have separate gates so both queues are cancellable.
type HostDesktop struct {
	ctx      context.Context
	cancel   context.CancelFunc
	driver   hostDesktopDriver
	a11y     hostDesktopAccessibilityDriver
	gate     chan struct{}
	shutdown sync.Once
	done     chan struct{}
	closeErr error
	workers  sync.WaitGroup
	strict   *desktop.Session // installed before enabling shared local takeover

	lease              control.Lease
	sharedCaptureEpoch uint64
	agentActive        bool
	lastAgentActionAt  time.Time
	displayRevision    uint64
	captureErr         error // lock or screen capture permission failure, guarded by lease
	elements           map[string]DesktopResolvedElement
	elementsEpoch      uint64
	elementsRevision   uint64
	elementsGeneration uint64
	elementsIssued     uint64
	state              v1.DesktopSnapshot
	maxWidth           int
	maxHeight          int
	actionID           atomic.Uint64

	snapshotMu  sync.RWMutex // keep the window and accessibility drivers alive through a snapshot
	captureGate chan struct{}
	events      control.EventHub[v1.DesktopGesture]
	screencastHub
	castWake        chan struct{}
	castInvalidated chan struct{} // guarded by castMu, closed when buffered frames expire
}

func newHostDesktop(ctx context.Context, opts HostDesktopOptions, driver hostDesktopDriver) (*HostDesktop, error) {
	if ctx == nil {
		return nil, errors.New("desktop context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.Width < 0 || opts.Height < 0 || opts.Width > 7680 || opts.Height > 4320 {
		return nil, errors.New("desktop image bounds exceed 7680x4320")
	}
	displays, err := driver.displays()
	if err != nil {
		return nil, err
	}
	display, err := findHostDisplay(displays, opts.DisplayID)
	if err != nil {
		return nil, err
	}
	active, windows, err := driver.windows(displays)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lifetime, cancel := context.WithCancel(ctx)
	w, h := hostImageBounds(opts.Width, opts.Height)
	d := &HostDesktop{ctx: lifetime, cancel: cancel, driver: driver, gate: make(chan struct{}, 1), done: make(chan struct{}), maxWidth: w, maxHeight: h, castWake: make(chan struct{}, 1)}
	d.state = v1.DesktopSnapshot{DisplayID: display.ID, Displays: displays, Windows: []v1.DesktopWindow{}}
	d.castInvalidated = make(chan struct{})
	d.a11y = desktopAccessibility(driver)
	info := d.a11y.info()
	d.state.Accessibility = &info
	d.state.ActiveWindow, d.state.Windows = active, windows
	d.state.Width, d.state.Height = d.sessionFrameSize(display)
	d.gate <- struct{}{}
	d.captureGate = make(chan struct{}, 1)
	d.captureGate <- struct{}{}
	d.workers.Go(d.captureLoop)
	return d, nil
}

func findHostDisplay(displays []v1.DesktopDisplay, id string) (v1.DesktopDisplay, error) {
	for _, display := range displays {
		if id == "" || display.ID == id {
			return display, nil
		}
	}
	return v1.DesktopDisplay{}, fmt.Errorf("desktop display %q is unavailable", id)
}

// ControlOwner reports which operator currently owns input.
func (d *HostDesktop) ControlOwner() string { return d.lease.Owner() }

func (d *HostDesktop) isAgentActivelyControlling() bool {
	d.lease.RLock()
	defer d.lease.RUnlock()
	if d.strict != nil {
		// Either remote owner can be preempted from its first capture until
		// the grant changes. Apply consumes a frame before it even queues.
		return d.sharedCaptureEpoch == d.lease.EpochLocked()
	}
	if d.lease.OwnerLocked() != "agent" {
		return false
	}
	return d.agentActive || (!d.lastAgentActionAt.IsZero() && time.Since(d.lastAgentActionAt) <= 1500*time.Millisecond)
}

func (d *HostDesktop) SetControlOwner(owner string) error {
	if d.strict != nil {
		if owner != "manual" {
			return control.ErrControlDenied
		}
		return d.strict.PhysicalTakeover(d.ctx)
	}
	return d.lease.Transfer(d.ctx, "desktop", owner, func() error {
		d.invalidateDesktopElements()
		return d.driver.release()
	}, d.events.NotifyState)
}

func (d *HostDesktop) CachedState() v1.DesktopSnapshot {
	d.lease.RLock()
	defer d.lease.RUnlock()
	return d.stateLocked()
}

func (d *HostDesktop) stateLocked() v1.DesktopSnapshot {
	state := d.state
	state.ControlOwner, state.ControlEpoch, state.ObservationNeeded = d.lease.StateLocked()
	state.Displays = append([]v1.DesktopDisplay{}, state.Displays...)
	state.Windows = append([]v1.DesktopWindow{}, state.Windows...)
	if state.Accessibility != nil {
		info := *state.Accessibility
		state.Accessibility = &info
	}
	if state.ActiveWindow != nil {
		active := *state.ActiveWindow
		state.ActiveWindow = &active
	}
	return state
}

func (d *HostDesktop) ReleaseTrackedInputs() error {
	d.lease.Lock()
	defer d.lease.Unlock()
	return d.driver.release()
}

func (d *HostDesktop) Close() error {
	d.shutdown.Do(func() {
		d.cancel()
		<-d.gate
		d.workers.Wait()
		d.snapshotMu.Lock()
		<-d.captureGate
		d.lease.Lock()
		d.invalidateDesktopElements()
		d.state.ActiveWindow, d.state.Windows, d.state.ObservationID = nil, nil, ""
		releaseErr := d.driver.release()
		d.lease.Unlock()
		d.closeErr = errors.Join(releaseErr, d.a11y.close(), d.driver.close())
		d.snapshotMu.Unlock()
		close(d.done)
	})
	<-d.done
	return d.closeErr
}
