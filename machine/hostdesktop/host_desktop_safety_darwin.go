//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ebitengine/purego"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

// NewCallback slots live for the process lifetime. Reuse one trampoline and
// give Quartz a numeric cookie, never a pointer into a Go session.
var (
	darwinTapCallback = sync.OnceValue(func() uintptr { return purego.NewCallback(darwinObserveEvent) })
	darwinTapSequence atomic.Uint64
	darwinTaps        sync.Map // uintptr -> *darwinInputTap
)

// Only the worker's pinned run-loop thread touches this state. The passive
// callback never blocks on the action gate or reads typed text.
type darwinInputTap struct {
	api                           *darwinInputAPI
	activity, emergency, disabled bool
}

func darwinObserveEvent(_ uintptr, kind uint32, event, cookie uintptr) uintptr {
	value, _ := darwinTaps.Load(cookie)
	if tap, ok := value.(*darwinInputTap); ok {
		tap.observe(kind, event)
	}
	return event
}

func (t *darwinInputTap) observe(kind uint32, event uintptr) {
	// Timeout and user-disable notifications may carry a null event.
	if kind == 0xfffffffe || kind == 0xffffffff {
		t.disabled = true
		return
	}
	if event == 0 || t.api.CGEventGetIntegerValueField(event, darwinSourceData) == darwinInputTag {
		return
	}
	t.activity = true
	if kind == darwinKeyDown && t.api.CGEventGetFlags(event)&darwinEmergencyFlags == darwinEmergencyFlags &&
		t.api.CGEventGetIntegerValueField(event, darwinKeyField) == darwinBackspace {
		t.emergency = true
	}
}

func darwinActivityMask() uint64 {
	mask := uint64(1<<darwinKeyUp | 1<<darwinFlagsChanged | 1<<darwinMouseMoved | 1<<darwinScroll)
	for _, k := range darwinMouseKinds {
		mask |= 1<<k.down | 1<<k.up | 1<<k.drag
	}
	return mask
}

func (d *HostDesktop) takeDarwinControl(emergency bool) {
	if emergency || d.isAgentActivelyControlling() {
		d.SetControlOwner("manual") //nolint:errcheck // Ownership transfers before release, and shutdown may race the callback.
	}
}

func (i *darwinInput) inputController() *darwinInput { return i }

type darwinOverrideState struct {
	once    sync.Once
	started chan struct{}
	active  atomic.Bool
	portsMu sync.Mutex
	ports   darwinTapPorts
}

func (s *darwinOverrideState) setPorts(p darwinTapPorts) {
	s.portsMu.Lock()
	defer s.portsMu.Unlock()
	s.ports = p
}

func (s *darwinOverrideState) live(api *darwinInputAPI) bool {
	s.portsMu.Lock()
	defer s.portsMu.Unlock()
	return s.active.Load() && s.ports[0] != 0 && s.ports.enabled(api)
}

func (s *darwinOverrideState) startup() chan struct{} {
	s.once.Do(func() { s.started = make(chan struct{}) })
	return s.started
}

func (s *darwinOverrideState) wait(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.active.Load() {
		return nil
	}
	// Bound startup even if the OS cannot initialize a run-loop source.
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return ErrDesktopInputPermissionRequired
	case <-s.startup():
		if !s.active.Load() {
			return ErrDesktopInputPermissionRequired
		}
		return nil
	}
}

// Preview can start without input permission. Never allow a control action
// until the session has an enabled event tap, including just after startup.
func (d *HostDesktop) monitorDarwinOverride() {
	driver, ok := d.driver.(interface{ inputController() *darwinInput })
	if !ok {
		return
	}
	input := driver.inputController()
	started := sync.OnceFunc(func() { close(input.override.startup()) })
	defer started()
	api, err := darwinInputBindings()
	if err != nil {
		return
	}
	for d.ctx.Err() == nil {
		// A previous release may have been blocked by a lock. Retry on
		// unlock even if recording or monitoring permission is still absent.
		input.retryRelease()
		if d.darwinInputAuthorized(api) {
			d.runDarwinTap(api, input, started)
		}
		started()
		if waitHostDesktop(d.ctx, 1000) != nil {
			return
		}
	}
}

func (d *HostDesktop) darwinInputAuthorized(api *darwinInputAPI) bool {
	d.lease.RLock()
	revision, generation := d.displayRevision, d.elementsGeneration
	d.lease.RUnlock()
	err := api.authorized()
	if err == nil {
		return true
	}
	if d.strict != nil {
		d.strict.Invalidate(strictError(err))
		return false
	}
	d.setDesktopUnavailableAtRevision(err, revision)
	if errors.Is(err, ErrDesktopInputPermissionRequired) {
		d.refreshDesktopAccessibility(revision, generation)
	}
	return false
}

// A temporary tap outage also interrupts a manual drag or paste. Transferring
// to the current owner alone would leave the active operation running.
func (d *HostDesktop) suspendDarwinInput() {
	if d.strict != nil {
		d.strict.Invalidate(errors.Join(desktop.ErrEvidenceLost, ErrDesktopInputPermissionRequired))
		return
	}
	d.lease.Lock()
	if d.lease.OwnerLocked() == "manual" {
		d.lease.CancelActiveLocked()
		d.driver.release() //nolint:errcheck // Denied ups are tracked and retried by the listener.
		d.lease.Unlock()
		return
	}
	d.lease.Unlock()
	d.takeDarwinControl(true)
}

func (d *HostDesktop) runDarwinTap(api *darwinInputAPI, input *darwinInput, started func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	loop := api.CFRunLoopGetCurrent()
	const utf8Encoding = 0x08000100
	mode := api.CFStringCreateWithCString(0, "GAM.DesktopInput", utf8Encoding)
	if mode == 0 {
		return
	}
	defer api.CFRelease(mode)
	t := &darwinInputTap{api: api}
	id := uintptr(darwinTapSequence.Add(1))
	darwinTaps.Store(id, t)
	defer darwinTaps.Delete(id)
	// Quartz silently strips unauthorized bits from a mixed mask. A tap
	// with only keyDown must succeed before we rely on emergency takeover.
	var taps darwinTapPorts
	for n, mask := range [...]uint64{1 << darwinKeyDown, darwinActivityMask()} {
		const head, listenOnly = 0, 1
		tap := api.CGEventTapCreate(darwinSessionTap, head, listenOnly, mask, darwinTapCallback(), id)
		if tap == 0 {
			return
		}
		defer api.CFRelease(tap)
		defer api.CFMachPortInvalidate(tap)
		source := api.CFMachPortCreateRunLoopSource(0, tap, 0)
		if source == 0 {
			return
		}
		defer api.CFRelease(source)
		api.CFRunLoopAddSource(loop, source, mode)
		defer api.CFRunLoopRemoveSource(loop, source, mode)
		taps[n] = tap
	}
	if !taps.enabled(api) {
		return
	}
	input.override.setPorts(taps)
	defer input.override.setPorts(darwinTapPorts{})
	input.override.active.Store(true)
	started()
	t.listen(d, taps, mode, input)
	input.override.active.Store(false)
	if d.ctx.Err() == nil {
		d.suspendDarwinInput()
	}
}

type darwinTapPorts [2]uintptr

func (p darwinTapPorts) enabled(api *darwinInputAPI) bool {
	return api.CGEventTapIsEnabled(p[0]) && api.CGEventTapIsEnabled(p[1])
}

func (t *darwinInputTap) listen(d *HostDesktop, taps darwinTapPorts, mode uintptr, input *darwinInput) {
	api := t.api
	state := &input.override
	nextCheck := time.Now().Add(time.Second)
	for d.ctx.Err() == nil {
		// Return after a single source so a quick press/release is acted on
		// immediately. A bounded idle wait also keeps Close independent of input.
		const finished = 1
		if api.CFRunLoopRunInMode(mode, 0.05, true) == finished {
			return
		}
		if t.disabled {
			state.active.Store(false)
			d.suspendDarwinInput()
			if d.strict != nil || !d.darwinInputAuthorized(api) {
				return
			}
			for _, port := range taps {
				api.CGEventTapEnable(port, true)
			}
			t.disabled = false
			if !taps.enabled(api) {
				return
			}
			state.active.Store(true)
		}
		if time.Now().After(nextCheck) {
			if !d.darwinInputAuthorized(api) || !taps.enabled(api) {
				return
			}
			// The screen may have locked and unlocked between listener checks.
			input.retryRelease()
			nextCheck = time.Now().Add(time.Second)
		}
		if t.activity {
			d.takeDarwinControl(t.emergency)
			t.activity, t.emergency = false, false
		}
	}
}
