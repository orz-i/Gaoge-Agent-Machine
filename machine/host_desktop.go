package machine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

var (
	ErrDesktopLocked          = errors.New("desktop session is locked or unavailable")
	ErrDesktopInputBlocked    = errors.New("desktop input blocked by Windows privilege isolation (UIPI)")
	ErrDesktopHotkeyBlocked   = errors.New("system hotkey is blocked by safety policy")
	ErrHostDesktopUnsupported = errors.New("host desktop is only supported on Windows")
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
	capture(v1.DesktopDisplay, int, int, string, int, *uint64) (hostDesktopFrame, error)
	execute(context.Context, v1.DesktopAction, v1.DesktopDisplay, int, int, func(func() error) error) error
	release() error
	close() error
}

type hostDesktopRegionCapturer interface {
	captureRegion(v1.DesktopDisplay, *v1.DesktopRect, int, int, string, int, *uint64) (hostDesktopFrame, error)
}

type hostDesktopViewerPref struct {
	quality int
	width   int
	height  int
}

// HostDesktop owns input state, never the user's applications or display mode.
// Capture has its own lock and never consumes the action gate.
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

	ownerMu            sync.RWMutex
	owner              string
	controlEpoch       uint64
	observationNeeded  bool
	activeCancel       context.CancelFunc
	agentActive        bool
	lastAgentActionAt  time.Time
	displayRevision    uint64
	elements           map[string]DesktopResolvedElement
	elementsEpoch      uint64
	elementsRevision   uint64
	elementsGeneration uint64
	state              v1.DesktopSnapshot
	maxWidth           int
	maxHeight          int
	actionID           atomic.Uint64

	captureMu                          sync.Mutex
	eventMu                            sync.Mutex
	events                             map[*hostDesktopSubscription]struct{}
	castMu                             sync.Mutex
	viewers                            map[chan hostDesktopFrame]*hostDesktopViewerPref
	castLast                           *hostDesktopFrame
	castWake                           chan struct{}
	castQuality, castWidth, castHeight int
	castRevision                       uint64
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
	lifetime, cancel := context.WithCancel(ctx)
	w, h := hostImageBounds(opts.Width, opts.Height)
	d := &HostDesktop{ctx: lifetime, cancel: cancel, driver: driver, gate: make(chan struct{}, 1), done: make(chan struct{}), owner: "agent", controlEpoch: 1, maxWidth: w, maxHeight: h, castWake: make(chan struct{}, 1)}
	d.state = v1.DesktopSnapshot{DisplayID: display.ID, Displays: displays, Windows: []v1.DesktopWindow{}}
	d.a11y = desktopAccessibility(driver)
	info := d.a11y.info()
	d.state.Accessibility = &info
	d.state.ActiveWindow, d.state.Windows = active, windows
	d.state.Width, d.state.Height = hostFrameSize(display.Width, display.Height, w, h)
	d.gate <- struct{}{}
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

func (d *HostDesktop) ControlOwner() string {
	d.ownerMu.RLock()
	defer d.ownerMu.RUnlock()
	return d.owner
}

func (d *HostDesktop) isAgentActivelyControlling() bool {
	d.ownerMu.RLock()
	defer d.ownerMu.RUnlock()
	if d.owner != "agent" {
		return false
	}
	return d.agentActive || (!d.lastAgentActionAt.IsZero() && time.Since(d.lastAgentActionAt) <= 1500*time.Millisecond)
}

func (d *HostDesktop) SetControlOwner(owner string) error {
	if owner != "agent" && owner != "manual" {
		return errors.New("desktop control owner must be agent or manual")
	}
	d.ownerMu.Lock()
	if d.ctx.Err() != nil {
		d.ownerMu.Unlock()
		return ErrClosed
	}
	if d.owner == owner {
		d.ownerMu.Unlock()
		return nil
	}
	d.owner, d.controlEpoch, d.observationNeeded = owner, d.controlEpoch+1, true
	d.invalidateDesktopElements()
	if d.activeCancel != nil {
		d.activeCancel()
	}
	// Input dispatch holds ownerMu.RLock, so nothing can enter SendInput after
	// this transition until the old ledger has been released.
	err := d.driver.release()
	d.ownerMu.Unlock()
	d.notifyDesktopState()
	return err
}

func (d *HostDesktop) CachedState() v1.DesktopSnapshot {
	d.ownerMu.RLock()
	defer d.ownerMu.RUnlock()
	return d.stateLocked()
}

func (d *HostDesktop) stateLocked() v1.DesktopSnapshot {
	state := d.state
	state.ControlOwner, state.ControlEpoch, state.ObservationNeeded = d.owner, d.controlEpoch, d.observationNeeded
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
	d.ownerMu.Lock()
	defer d.ownerMu.Unlock()
	return d.driver.release()
}

func (d *HostDesktop) Close() error {
	d.shutdown.Do(func() {
		d.cancel()
		<-d.gate
		d.workers.Wait()
		d.captureMu.Lock()
		d.closeErr = errors.Join(d.ReleaseTrackedInputs(), d.a11y.close(), d.driver.close())
		d.captureMu.Unlock()
		close(d.done)
	})
	<-d.done
	return d.closeErr
}
