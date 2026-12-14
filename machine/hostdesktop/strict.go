package hostdesktop

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

// inspect is a permission and geometry check. Only open allocates a driver,
// and only a bound shared session may install a local takeover listener.
type strictPlatform struct {
	inspect func(context.Context, strictNeeds) (strictStatus, error)
	open    func(strictNeeds) strictNative
}

type strictNeeds struct{ screenshot, windows, tree, shared bool }

type strictStatus struct {
	strictNeeds
	displays []v1.DesktopDisplay
	instance string
	// Partial readiness may still yield a read-only offer. Retain diagnostics
	// when an already bound observation or input path is no longer available.
	denied error
}

type strictNative interface {
	hostDesktopDriver
	startOverride(*HostDesktop) error
	overrideReady() bool
	processStart(int) (int64, error)
	inputFocus(context.Context, v1.DesktopDisplay, v1.DesktopWindow, desktop.Target) (string, error)
	hitTarget(context.Context, v1.DesktopWindow, int, int) (string, error)
}

type strictAccessibility interface {
	hostDesktopAccessibilityDriver
	strictTree(context.Context, v1.DesktopWindow, v1.DesktopDisplay, v1.DesktopElementQuery) (DesktopAccessibilityResult, error)
	// A nil dispatch only verifies the original native reference. Resolve and
	// verify again immediately before fencing the single semantic mutation.
	strictElement(context.Context, v1.DesktopWindow, DesktopResolvedElement, v1.DesktopAction, desktop.Dispatch) error
}

func (s strictStatus) offer(policy string) (v1.DesktopProfile, bool) {
	p := v1.DesktopProfile{
		Target: v1.DesktopTargetInteractive, InputPolicy: policy,
		Actions: []v1.DesktopActionSpec{},
	}
	if s.windows {
		p.Observations = append(p.Observations, v1.DesktopObservationWindows)
	}
	if s.screenshot {
		p.Observations = append(p.Observations, v1.DesktopObservationScreenshot)
	}
	if s.tree && s.windows {
		p.Observations = append(p.Observations, v1.DesktopObservationTree)
	}
	switch policy {
	case v1.DesktopPolicyReadOnly:
		return p, len(p.Observations) != 0
	case v1.DesktopPolicyTargeted:
		p.Actions = []v1.DesktopActionSpec{{Kind: "invoke", Mode: "accessibility"}, {Kind: "set_value", Mode: "accessibility"}}
		return p, s.tree && s.windows
	case v1.DesktopPolicyShared:
		p.Actions = []v1.DesktopActionSpec{{Kind: "click", CoordSpace: "frame", Button: "left"}, {Kind: "type"}}
		for _, key := range []string{"enter", "tab", "backspace", "escape", "left", "right", "up", "down", "space"} {
			p.Actions = append(p.Actions, v1.DesktopActionSpec{Kind: "key", Key: key})
		}
		return p, s.shared && s.screenshot
	default:
		return v1.DesktopProfile{}, false
	}
}

func Discover(ctx context.Context, allowed func(string) bool) (v1.DesktopDiscovery, error) {
	return nativeStrictPlatform().discover(ctx, allowed)
}

func (p *strictPlatform) discover(ctx context.Context, allowed func(string) bool) (v1.DesktopDiscovery, error) {
	empty := v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: []v1.DesktopProfile{}, Displays: []v1.DesktopDisplay{}}
	if p == nil || allowed == nil {
		return empty, nil
	}
	if ctx == nil {
		return empty, errors.New("desktop context is required")
	}
	var policies []string
	for _, policy := range []string{v1.DesktopPolicyReadOnly, v1.DesktopPolicyTargeted, v1.DesktopPolicyShared} {
		if allowed(policy) {
			policies = append(policies, policy)
		}
	}
	if len(policies) == 0 || ctx.Err() != nil {
		return empty, ctx.Err()
	}
	s, err := p.inspect(ctx, strictNeeds{screenshot: true, windows: true, tree: true, shared: slices.Contains(policies, v1.DesktopPolicyShared)})
	if errors.Is(err, ErrDesktopLocked) || errors.Is(err, ErrHostDesktopUnsupported) || errors.Is(err, ErrDesktopCapturePermissionRequired) {
		return empty, ctx.Err()
	}
	if err != nil || ctx.Err() != nil {
		return empty, errors.Join(err, ctx.Err())
	}
	return s.discovery(empty, policies)
}

func (s strictStatus) discovery(empty v1.DesktopDiscovery, policies []string) (v1.DesktopDiscovery, error) {
	out := empty
	if s.instance == "" {
		return empty, nil
	}
	for _, policy := range policies {
		if offer, ok := s.offer(policy); ok {
			out.Capabilities = append(out.Capabilities, offer)
		}
	}
	if len(out.Capabilities) == 0 {
		return empty, nil
	}
	for _, d := range s.displays {
		if strictGeometry(d) {
			out.Displays = append(out.Displays, d)
		}
	}
	if len(out.Displays) == 0 {
		return empty, nil
	}
	if err := out.Validate(); err != nil {
		return empty, err
	}
	return out, nil
}

func strictGeometry(d v1.DesktopDisplay) bool {
	return d.Width > 1 && d.Width <= 7680 && d.Height > 1 && d.Height <= 4320 && d.ScaleFactor > 0 && d.DPI > 0
}

func StartStrict(ctx context.Context, opts desktop.Options) (*desktop.Session, v1.DesktopSession, error) {
	return nativeStrictPlatform().start(ctx, opts)
}

func (p *strictPlatform) start(ctx context.Context, opts desktop.Options) (*desktop.Session, v1.DesktopSession, error) {
	if p == nil {
		return nil, v1.DesktopSession{}, errors.Join(ErrHostDesktopUnsupported, v1.ErrCapabilityUnavailable)
	}
	if ctx == nil || opts.Reauthorize == nil || opts.Info.MachineID != "local" || opts.Request.Require.Target != v1.DesktopTargetInteractive {
		return nil, v1.DesktopSession{}, v1.ErrCapabilityUnavailable
	}
	if err := opts.Discovery.Match(opts.Request); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	if err := opts.Reauthorize(ctx); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	display, err := findHostDisplay(opts.Discovery.Displays, opts.Request.DisplayID)
	if err != nil || !strictGeometry(display) {
		return nil, v1.DesktopSession{}, errors.Join(v1.ErrCapabilityUnavailable, err)
	}
	a := p.prepare(ctx, &opts, display)
	s, created, err := desktop.New(a.host.ctx, opts, a)
	if err != nil {
		return nil, v1.DesktopSession{}, err
	}
	if err := a.activate(s); err != nil {
		return nil, v1.DesktopSession{}, errors.Join(err, s.Close())
	}
	return s, created, nil
}

// The common session owns the gate, all observations, and the writable lease.
// Legacy captureLoop, display selection and acknowledgement are never started.
type strictHost struct {
	platform *strictPlatform
	host     *HostDesktop
	native   strictNative
	bound    v1.DesktopProfile
	display  v1.DesktopDisplay
	needs    strictNeeds
	startup  sync.Mutex
	active   atomic.Bool
	// Only accessed on the operation gate.
	snapshot    v1.DesktopSnapshot
	elements    map[string]strictReference
	clickTarget string
}

func (p *strictPlatform) prepare(ctx context.Context, opts *desktop.Options, display v1.DesktopDisplay) *strictHost {
	b := opts.Request.Require
	b.Actions, b.Observations = slices.Clone(b.Actions), slices.Clone(b.Observations)
	needs := strictNeeds{
		screenshot: b.Observes(v1.DesktopObservationScreenshot), windows: b.Observes(v1.DesktopObservationWindows),
		tree: b.Observes(v1.DesktopObservationTree), shared: b.InputPolicy == v1.DesktopPolicyShared,
	}
	native := p.open(needs)
	lifetime, cancel := context.WithCancel(ctx)
	d := &HostDesktop{driver: native, ctx: lifetime, cancel: cancel, gate: make(chan struct{}, 1), done: make(chan struct{})}
	d.gate <- struct{}{}
	opts.Gate, opts.Lease, opts.Notify = d.gate, nil, nil
	if b.InputPolicy != v1.DesktopPolicyReadOnly {
		opts.Lease, opts.Notify = &d.lease, d.events.NotifyState
	}
	if needs.tree {
		d.a11y = desktopAccessibility(native)
	}
	return &strictHost{platform: p, host: d, native: native, bound: b, display: display, needs: needs}
}

func (a *strictHost) activate(s *desktop.Session) error {
	if a.needs.shared {
		a.startup.Lock()
		defer a.startup.Unlock()
		if a.host.ctx.Err() != nil || s.Cause() != nil {
			return ErrClosed
		}
		a.host.strict = s
		if err := a.native.startOverride(a.host); err != nil {
			return errors.Join(v1.ErrCapabilityUnavailable, err)
		}
		a.active.Store(true)
	}
	if err := s.Check(a.host.ctx); err != nil {
		return err
	}
	if a.needs.shared && s.Info().ControlEpoch != 1 {
		return control.ErrControlDenied
	}
	return nil
}

func (a *strictHost) Done() <-chan struct{} { return a.host.done }

func (a *strictHost) discardTree() {
	a.elements = nil
	if engine, ok := a.host.a11y.(interface{ discardTree() }); ok {
		engine.discardTree()
	}
}

func (a *strictHost) discardView() {
	a.discardTree()
	a.snapshot, a.clickTarget = v1.DesktopSnapshot{}, ""
	if driver, ok := a.native.(interface{ discardFocus() }); ok {
		driver.discardFocus()
	}
}

func (a *strictHost) Stop(ctx context.Context) error {
	a.discardView()
	if a.needs.shared {
		return errors.Join(a.native.release(), ctx.Err())
	}
	return ctx.Err()
}

func (a *strictHost) Close() error {
	d := a.host
	d.shutdown.Do(func() {
		d.cancel()
		a.startup.Lock()
		defer a.startup.Unlock()
		d.workers.Wait()
		// On forced teardown the canceled gate holder may still be unwinding.
		select {
		case <-d.gate:
			a.discardView()
			d.gate <- struct{}{}
		default:
		}
		if a.needs.shared {
			d.closeErr = a.native.release()
		}
		if d.a11y != nil {
			d.closeErr = errors.Join(d.closeErr, d.a11y.close())
		}
		d.closeErr = errors.Join(d.closeErr, a.native.close())
		close(d.done)
	})
	return d.closeErr
}
