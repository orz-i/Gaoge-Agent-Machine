package mobile

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

const stopTimeout = 5 * time.Second

type nativeRef struct {
	windowID  string
	nativeRef string
	element   v1.MobileUIElement
}

type observation struct {
	key      string
	id       string
	view     string
	target   Target
	revision uint64
	epoch    uint64
	frame    bool
	refs     map[string]nativeRef
}

// Session owns one mobile driver. Writable sessions use the lease's lock as
// their state lock; read-only sessions use an ordinary mutex.
type Session struct {
	ctx         context.Context
	cancel      context.CancelCauseFunc
	release     func()
	driver      Driver
	driverDone  <-chan struct{}
	reauthorize func(context.Context) error
	gate        chan struct{}
	lease       *control.Lease
	initial     Binding
	view        string
	info        v1.MobileSession

	mu       *sync.RWMutex
	observed *observation
	locked   bool
	revision uint64

	closed   chan struct{}
	closeErr error
}

func New(ctx context.Context, opts Options, driver Driver) (*Session, v1.MobileSession, error) {
	if driver == nil {
		return nil, v1.MobileSession{}, v1.ErrCapabilityUnavailable
	}
	done := driver.Done()
	if done == nil {
		err := errors.New("mobile driver completion channel required")
		return nil, v1.MobileSession{}, errors.Join(err, closeOwnedDriver(driver))
	}
	s := &Session{
		driver:      driver,
		driverDone:  done,
		reauthorize: opts.Reauthorize,
		closed:      make(chan struct{}),
	}
	created, err := s.open(ctx, opts)
	if err != nil {
		if s.cancel != nil {
			s.cancel(err)
		}
		return nil, v1.MobileSession{}, errors.Join(err, s.closeDriver(nil))
	}
	go s.watch()
	return s, created, nil
}

func closeOwnedDriver(driver Driver) error {
	if err := driver.Close(); err != nil {
		return &CleanupError{Err: err}
	}
	return nil
}

func (s *Session) open(ctx context.Context, opts Options) (v1.MobileSession, error) {
	opts.Request.Require = copyProfile(opts.Request.Require)
	if err := opts.Discovery.Match(opts.Request); err != nil {
		return v1.MobileSession{}, err
	}
	expires, err := v1.ParseDesktopExpiry(opts.Info.ExpiresAt)
	if err != nil || ctx == nil || opts.Reauthorize == nil {
		return v1.MobileSession{}, errors.New("mobile lifetime and policy check required")
	}
	lifetime, release := context.WithDeadline(ctx, expires)
	scope, cancel := context.WithCancelCause(lifetime)
	s.ctx, s.release = scope, release
	s.cancel = func(reason error) {
		cancel(reason)
		release()
	}
	if err := s.prepare(opts.Request.Require.InputPolicy == v1.MobilePolicyReadOnly); err != nil {
		return v1.MobileSession{}, err
	}
	op, done, err := control.Operation(s.ctx, s.ctx, s.gate, control.InheritRequest)
	if err != nil {
		return v1.MobileSession{}, err
	}
	if err := s.authorize(op); err != nil {
		done()
		return v1.MobileSession{}, err
	}
	binding, err := s.driver.Binding(op, Target{})
	done()
	if err != nil {
		return v1.MobileSession{}, s.bindingFailure(s.ctx, err)
	}
	if err := s.verifyInitial(opts, binding); err != nil {
		return v1.MobileSession{}, err
	}
	binding.Bound = copyProfile(binding.Bound)
	binding.SharedChannels = slices.Clone(binding.SharedChannels)
	s.initial = binding
	s.view = binding.View
	s.info = v1.MobileSession{
		ComputerSession: opts.Info,
		Bound:           &s.initial.Bound,
		DisplayID:       binding.Display.ID,
		Displays:        []v1.MobileDisplay{binding.Display},
		SharedChannels:  slices.Clone(binding.SharedChannels),
		ActivePackage:   binding.ActivePackage,
		Width:           binding.Display.Width,
		Height:          binding.Display.Height,
		Rotation:        binding.Display.Rotation,
		Locked:          false,
	}
	if err := opts.Discovery.ValidateBound(opts.Request, s.info); err != nil {
		return v1.MobileSession{}, errors.Join(v1.ErrCapabilityUnavailable, err)
	}
	if s.lease != nil {
		grant, err := s.lease.InitStrict(s.ctx, control.StrictOptions{
			Gate: s.gate, Stop: s.stop,
			AllowPhysical: binding.Bound.InputPolicy == v1.MobilePolicyShared,
		})
		if err != nil {
			return v1.MobileSession{}, err
		}
		created := s.Info()
		created.Control.Token = grant.Token
		if err := opts.Request.ValidateSession(created, opts.Info.MachineID, time.Now()); err != nil {
			return v1.MobileSession{}, err
		}
		return created, nil
	}
	created := s.Info()
	if err := opts.Request.ValidateSession(created, opts.Info.MachineID, time.Now()); err != nil {
		return v1.MobileSession{}, err
	}
	return created, nil
}

func (s *Session) prepare(readOnly bool) error {
	s.gate = make(chan struct{}, 1)
	s.gate <- struct{}{}
	if cap(s.gate) != 1 || len(s.gate) != 1 {
		return control.ErrControlDenied
	}
	if readOnly {
		s.mu = new(sync.RWMutex)
		return nil
	}
	s.lease = new(control.Lease)
	s.mu = &s.lease.RWMutex
	return nil
}

func copyProfile(profile v1.MobileProfile) v1.MobileProfile {
	profile.AllowedPackages = slices.Clone(profile.AllowedPackages)
	profile.Observations = slices.Clone(profile.Observations)
	profile.Actions = slices.Clone(profile.Actions)
	return profile
}

func (s *Session) verifyInitial(opts Options, binding Binding) error {
	if binding.Instance == "" {
		return errors.Join(v1.ErrCapabilityUnavailable, ErrEvidenceLost)
	}
	if binding.MachineID != opts.Info.MachineID {
		return errors.Join(v1.ErrCapabilityUnavailable, ErrEvidenceLost)
	}
	if !binding.Bound.Covers(opts.Request.Require) || !opts.Request.Require.Covers(binding.Bound) {
		return errors.Join(v1.ErrCapabilityUnavailable, ErrEvidenceLost)
	}
	if opts.Request.Require.Target == v1.MobileTargetManaged &&
		(binding.IsolationID == "" || binding.Display.ID == "") {
		return errors.Join(v1.ErrCapabilityUnavailable, ErrEvidenceLost)
	}
	if binding.Locked {
		return ErrLocked
	}
	displayMatches := binding.Display.ID == opts.Request.DisplayID
	if opts.Request.DisplayID == "" {
		displayMatches = binding.Display.Width == opts.Request.Width && binding.Display.Height == opts.Request.Height
	}
	if !displayMatches {
		return errors.Join(v1.ErrCapabilityUnavailable, ErrEvidenceLost)
	}
	return nil
}

func (s *Session) authorize(ctx context.Context) error {
	if err := s.live(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.reauthorize(ctx); err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return err
		}
		reason := errors.Join(ErrEvidenceLost, err)
		s.cancel(reason)
		return reason
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.live()
}

func (s *Session) live() error {
	select {
	case <-s.driverDone:
		return lifecycle.ErrClosed
	case <-s.ctx.Done():
		return lifecycle.ErrClosed
	default:
		return nil
	}
}

func (s *Session) bindingFailure(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, ErrEvidenceLost), errors.Is(err, lifecycle.ErrClosed):
		s.cancel(err)
	case errors.Is(err, ErrLocked), errors.Is(err, ErrSecureWindowBlocked), errors.Is(err, ErrOrientationChanged), errors.Is(err, v1.ErrElementStale), errors.Is(err, control.ErrStaleObservation):
		s.invalidateObservation(err)
	case ctx.Err() == nil || !errors.Is(err, ctx.Err()):
		reason := errors.Join(ErrEvidenceLost, err)
		s.cancel(reason)
		return reason
	}
	return err
}

func (s *Session) watch() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	defer s.shutdown()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.driverDone:
			s.cancel(ErrEvidenceLost)
			return
		case <-ticker.C:
			s.pollIdle()
		}
	}
}

func (s *Session) pollIdle() {
	ctx, cancel := context.WithTimeout(s.ctx, stopTimeout)
	defer cancel()
	select {
	case <-s.gate:
		err := s.refreshLockedGate(ctx)
		s.gate <- struct{}{}
		if errors.Is(err, context.DeadlineExceeded) {
			s.cancel(err)
		}
	default:
		if err := s.authorize(ctx); err != nil {
			s.cancel(err)
		}
	}
}

func (s *Session) refreshLockedGate(ctx context.Context) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	binding, err := s.driver.Binding(ctx, Target{})
	if err != nil {
		return s.bindingFailure(ctx, err)
	}
	if err := s.live(); err != nil {
		return err
	}
	return s.acceptBinding(binding)
}

func (s *Session) Info() v1.MobileSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	info := s.info
	if info.Bound != nil {
		bound := copyProfile(*info.Bound)
		info.Bound = &bound
	}
	info.Displays = slices.Clone(info.Displays)
	info.SharedChannels = slices.Clone(info.SharedChannels)
	info.Locked = s.locked
	info.Control.Token = ""
	if s.lease == nil {
		info.Control = v1.DesktopControl{Mode: v1.MobilePolicyReadOnly}
		info.ControlOwner, info.ControlEpoch, info.ObservationNeeded = "", 0, false
		return info
	}
	info.ControlOwner, info.ControlEpoch, info.ObservationNeeded = s.lease.StateLocked()
	info.ObservationNeeded = info.ObservationNeeded || s.observed == nil || s.observed.id == ""
	info.Control.Mode = info.ControlOwner
	return info
}

func (s *Session) Done() <-chan struct{} { return s.ctx.Done() }

func (s *Session) Cause() error { return context.Cause(s.ctx) }

func (s *Session) Close() error {
	s.cancel(lifecycle.ErrClosed)
	<-s.closed
	return s.closeErr
}

func (s *Session) shutdown() {
	defer close(s.closed)
	s.Invalidate(lifecycle.ErrClosed)
	s.closeErr = s.closeDriver(s.drainGate())
}

func (s *Session) drainGate() error {
	timer := time.NewTimer(stopTimeout)
	defer timer.Stop()
	select {
	case <-s.driverDone:
		return nil
	case <-s.gate:
		s.gate <- struct{}{}
		return nil
	case <-timer.C:
		return errors.Join(control.ErrFrozen, context.DeadlineExceeded)
	}
}

func (s *Session) closeDriver(drainErr error) error {
	combined := errors.Join(drainErr, s.driver.Close())
	if combined == nil {
		return nil
	}
	return &CleanupError{Err: combined}
}

func (s *Session) Check(ctx context.Context) error {
	op, done, err := control.Operation(ctx, s.ctx, s.gate, control.InheritRequest)
	if err != nil {
		return err
	}
	defer done()
	return s.refreshLockedGate(op)
}

func (s *Session) acceptBinding(binding Binding) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.verifyBindingIdentityLocked(binding); err != nil {
		return err
	}
	if err := s.verifyBindingProfileLocked(binding); err != nil {
		return err
	}
	if err := s.verifyBindingDisplayLocked(binding.Display); err != nil {
		return err
	}
	return s.recordBindingLocked(binding)
}

func (s *Session) verifyBindingDisplayLocked(display v1.MobileDisplay) error {
	validRot := display.Rotation == 0 || display.Rotation == 90 || display.Rotation == 180 || display.Rotation == 270
	if display.ID == "" || display.ID != s.info.DisplayID || display.Width <= 0 || display.Height <= 0 || !validRot {
		return s.bindingIdentityLostLocked("mobile display identity changed")
	}
	return nil
}

func (s *Session) verifyBindingIdentityLocked(binding Binding) error {
	if binding.Instance == "" || binding.Instance != s.initial.Instance || binding.MachineID != s.initial.MachineID ||
		binding.IsolationID != s.initial.IsolationID || !slices.Equal(binding.SharedChannels, s.initial.SharedChannels) {
		return s.bindingIdentityLostLocked("mobile binding identity changed")
	}
	return nil
}

func (s *Session) verifyBindingProfileLocked(binding Binding) error {
	if binding.Bound.Covers(s.initial.Bound) && s.initial.Bound.Covers(binding.Bound) {
		return nil
	}
	reason := errors.Join(ErrEvidenceLost, v1.ErrCapabilityUnavailable)
	s.cancel(reason)
	return reason
}

func (s *Session) bindingIdentityLostLocked(message string) error {
	reason := errors.Join(ErrEvidenceLost, errors.New(message))
	s.cancel(reason)
	return reason
}

func (s *Session) recordBindingLocked(binding Binding) error {
	old := s.info
	geometryChanged := old.Width != binding.Display.Width || old.Height != binding.Display.Height || old.Rotation != binding.Display.Rotation
	mappingChanged := old.Displays[0].DPI != binding.Display.DPI || old.Displays[0].ScaleFactor != binding.Display.ScaleFactor
	viewChanged := s.view != binding.View
	hadObservation := s.observed != nil
	s.info.Bound = &s.initial.Bound
	s.info.Displays = []v1.MobileDisplay{binding.Display}
	s.info.Width, s.info.Height, s.info.Rotation = binding.Display.Width, binding.Display.Height, binding.Display.Rotation
	s.info.ActivePackage = binding.ActivePackage
	s.view = binding.View
	if binding.Locked {
		s.locked = true
		s.invalidateObservationLocked()
		return ErrLocked
	}
	s.locked = false
	if geometryChanged || mappingChanged {
		s.invalidateObservationLocked()
		return ErrOrientationChanged
	}
	if viewChanged {
		s.invalidateObservationLocked()
		if hadObservation {
			return v1.ErrElementStale
		}
	}
	return nil
}

func (s *Session) invalidateObservationLocked() {
	s.revision++
	s.observed = nil
	if s.lease != nil {
		s.lease.RequireObservationLocked(true)
	}
}

func (s *Session) invalidateObservation(reason error) {
	s.mu.Lock()
	s.invalidateObservationLocked()
	if errors.Is(reason, ErrLocked) {
		s.locked = true
	}
	s.mu.Unlock()
}

func isNonFatalInvalidation(reason error) bool {
	return reason == nil ||
		errors.Is(reason, ErrLocked) ||
		errors.Is(reason, ErrSecureWindowBlocked) ||
		errors.Is(reason, ErrOrientationChanged) ||
		errors.Is(reason, v1.ErrElementStale) ||
		errors.Is(reason, control.ErrStaleObservation)
}

func isStaleBinding(err error) bool {
	return errors.Is(err, ErrOrientationChanged) || errors.Is(err, v1.ErrElementStale)
}

func (s *Session) Invalidate(reason error) {
	s.mu.Lock()
	s.invalidateObservationLocked()
	if errors.Is(reason, ErrLocked) {
		s.locked = true
	}
	s.mu.Unlock()
	if errors.Is(reason, ErrEvidenceLost) || errors.Is(reason, lifecycle.ErrClosed) {
		s.cancel(reason)
	} else if !isNonFatalInvalidation(reason) {
		s.cancel(errors.Join(ErrEvidenceLost, reason))
	}
}

func (s *Session) CheckObservation(ctx context.Context, observationID string) error {
	op, done, err := control.Operation(ctx, s.ctx, s.gate, control.InheritRequest)
	if err != nil {
		return err
	}
	defer done()
	if err := s.authorize(op); err != nil {
		return err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if observationID == "" || s.locked || s.observed == nil || s.observed.id != observationID || s.live() != nil {
		return control.ErrStaleObservation
	}
	if s.lease != nil {
		_, _, needed := s.lease.StateLocked()
		if needed {
			return control.ErrStaleObservation
		}
	}
	return op.Err()
}

func (s *Session) Screenshot(ctx context.Context, token string, opts v1.DesktopScreenshotOptions) (v1.MobileScreenshotResult, error) {
	state := s.Info()
	if state.Bound == nil {
		return v1.MobileScreenshotResult{}, v1.ErrCapabilityUnavailable
	}
	if err := state.Bound.ValidateScreenshot(opts, state.DisplayID); err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	if err := s.Check(ctx); err != nil && !isStaleBinding(err) {
		return v1.MobileScreenshotResult{}, err
	}
	if s.Info().Locked {
		return v1.MobileScreenshotResult{}, ErrLocked
	}
	var shot v1.MobileScreenshotResult
	id, err := s.observe(ctx, token, Target{}, func(op context.Context, o *observation) error {
		result, err := s.driver.Screenshot(op)
		if err != nil {
			return err
		}
		if result.ObservationID != "" {
			return control.ErrStaleObservation
		}
		state := s.Info()
		result.ObservationID = o.key
		if err := result.ValidateFor(state); err != nil {
			return err
		}
		shot = result
		o.frame = true
		return nil
	})
	if err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	shot.ObservationID = id
	return shot, nil
}

func (s *Session) Snapshot(ctx context.Context, token string, query v1.DesktopElementQuery) (v1.MobileSnapshot, error) {
	state := s.Info()
	if state.Bound == nil {
		return v1.MobileSnapshot{}, v1.ErrCapabilityUnavailable
	}
	if err := state.Bound.ValidateSnapshot(query); err != nil {
		return v1.MobileSnapshot{}, err
	}
	if err := s.Check(ctx); err != nil && !isStaleBinding(err) {
		return v1.MobileSnapshot{}, err
	}
	if s.Info().Locked {
		return v1.MobileSnapshot{}, ErrLocked
	}
	var snapshot v1.MobileSnapshot
	id, err := s.observe(ctx, token, Target{WindowID: query.WindowID}, func(op context.Context, o *observation) error {
		result, err := s.driver.Snapshot(op, query)
		if err != nil {
			return err
		}
		finalized, err := s.finalizeSnapshot(result, query, o)
		if err != nil {
			return err
		}
		snapshot = finalized
		return nil
	})
	if err != nil {
		return v1.MobileSnapshot{}, err
	}
	snapshot.ObservationID = id
	return snapshot, nil
}

func (s *Session) finalizeSnapshot(result v1.MobileSnapshot, query v1.DesktopElementQuery, o *observation) (v1.MobileSnapshot, error) {
	if result.ObservationID != "" || result.ControlOwner != "" || result.ControlEpoch != 0 || result.ObservationNeeded {
		return v1.MobileSnapshot{}, control.ErrStaleObservation
	}
	if result.Locked {
		return v1.MobileSnapshot{}, ErrLocked
	}
	state := s.Info()
	result.ObservationID = o.key
	result.ControlOwner, result.ControlEpoch = state.ControlOwner, state.ControlEpoch
	result.ObservationNeeded = false
	result.DisplayID = state.DisplayID
	result.Displays = slices.Clone(state.Displays)
	result.Width, result.Height, result.Rotation = state.Width, state.Height, state.Rotation
	if result.ActivePackage == "" {
		result.ActivePackage = state.ActivePackage
	}
	if result.Windows == nil {
		result.Windows = []v1.MobileWindow{}
	}
	if err := s.scopeSnapshot(&result, query, o); err != nil {
		return v1.MobileSnapshot{}, err
	}
	if err := result.ValidateFor(state, query); err != nil {
		return v1.MobileSnapshot{}, err
	}
	return result, nil
}

func (s *Session) observe(ctx context.Context, token string, target Target, capture func(context.Context, *observation) error) (string, error) {
	s.mu.RLock()
	revision, view, locked := s.revision, s.view, s.locked
	var epoch uint64
	if s.lease != nil {
		_, epoch, _ = s.lease.StateLocked()
	}
	s.mu.RUnlock()
	if locked {
		return "", ErrLocked
	}
	o := &observation{key: rand.Text(), view: view, target: target, revision: revision, epoch: epoch}
	binding := func() (string, error) {
		if revision != s.revision || s.locked {
			return "", control.ErrStaleObservation
		}
		return o.key, s.live()
	}
	run := func(op context.Context) error {
		if err := s.captureBinding(op, target, view); err != nil {
			return err
		}
		if err := capture(op, o); err != nil {
			return s.captureFailure(op, err)
		}
		if err := s.stageObservation(o); err != nil {
			return err
		}
		return nil
	}
	if s.lease == nil {
		if token != "" {
			return "", control.ErrControlDenied
		}
		op, done, err := control.Operation(ctx, s.ctx, s.gate, control.InheritRequest)
		if err != nil {
			return "", err
		}
		defer done()
		if err := run(op); err != nil {
			return "", err
		}
		id := rand.Text()
		return id, s.publish(op, o, id)
	}
	id, err := s.lease.Observe(ctx, token, binding, run)
	if err != nil {
		return "", err
	}
	if err := s.publish(ctx, o, id); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Session) captureBinding(ctx context.Context, target Target, expectedView string) error {
	if err := s.authorize(ctx); err != nil {
		return err
	}
	binding, err := s.driver.Binding(ctx, target)
	if err != nil {
		return s.bindingFailure(ctx, err)
	}
	if err := s.acceptBinding(binding); err != nil {
		return err
	}
	s.mu.RLock()
	view := s.view
	s.mu.RUnlock()
	if view != expectedView {
		s.invalidateObservation(v1.ErrElementStale)
		return v1.ErrElementStale
	}
	return nil
}

func (s *Session) captureFailure(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, ErrLocked), errors.Is(err, ErrEvidenceLost), errors.Is(err, lifecycle.ErrClosed):
		s.Invalidate(err)
	case errors.Is(err, ErrOrientationChanged), errors.Is(err, v1.ErrElementStale), errors.Is(err, control.ErrStaleObservation):
		s.invalidateObservation(err)
	case ctx.Err() == nil:
		s.invalidateObservation(control.ErrStaleObservation)
	}
	return err
}

func (s *Session) publish(ctx context.Context, o *observation, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.live(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.revision != o.revision || s.locked || s.view != o.view {
		return control.ErrStaleObservation
	}
	if s.observed != o {
		return control.ErrStaleObservation
	}
	o.id, s.observed = id, o
	return nil
}

func (s *Session) stageObservation(o *observation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.revision != o.revision || s.locked || s.view != o.view {
		return control.ErrStaleObservation
	}
	s.observed = o
	return nil
}

func (s *Session) scopeSnapshot(snapshot *v1.MobileSnapshot, query v1.DesktopElementQuery, o *observation) error {
	windows, err := validSnapshotWindows(snapshot)
	if err != nil {
		return err
	}
	if !query.IncludeTree {
		snapshot.Elements = nil
		snapshot.ElementsWindowID = query.WindowID
		snapshot.ElementsTruncated = false
		return nil
	}
	if !windows[query.WindowID] || snapshot.ElementsWindowID != "" && snapshot.ElementsWindowID != query.WindowID {
		return v1.ErrElementStale
	}
	snapshot.ElementsWindowID = query.WindowID
	return scopeSnapshotElements(snapshot, query, o)
}

func validSnapshotWindows(snapshot *v1.MobileSnapshot) (map[string]bool, error) {
	windows := make(map[string]bool, len(snapshot.Windows))
	for _, window := range snapshot.Windows {
		if window.ID == "" || windows[window.ID] || window.DisplayID != "" && window.DisplayID != snapshot.DisplayID {
			return nil, v1.ErrElementStale
		}
		windows[window.ID] = true
	}
	if snapshot.ActiveWindow != nil && !windows[snapshot.ActiveWindow.ID] {
		return nil, v1.ErrElementStale
	}
	return windows, nil
}

func scopeSnapshotElements(snapshot *v1.MobileSnapshot, query v1.DesktopElementQuery, o *observation) error {
	limits := query.WithDefaults()
	if len(snapshot.Elements) > limits.MaxElements {
		return v1.ErrElementStale
	}
	publicRefs := make(map[string]string, len(snapshot.Elements))
	for _, element := range snapshot.Elements {
		if element.Ref == "" || element.WindowID != query.WindowID || publicRefs[element.Ref] != "" {
			return v1.ErrElementStale
		}
		publicRefs[element.Ref] = rand.Text()
	}
	o.refs = make(map[string]nativeRef, len(snapshot.Elements))
	public := make([]v1.MobileUIElement, len(snapshot.Elements))
	for i, element := range snapshot.Elements {
		element.Ref = publicRefs[element.Ref]
		element.ParentRef = publicRefs[element.ParentRef]
		if element.Password {
			element.Value = ""
			element.Name = ""
			element.ContentDesc = ""
		}
		public[i] = element
		o.refs[element.Ref] = nativeRef{windowID: snapshot.Elements[i].WindowID, nativeRef: snapshot.Elements[i].Ref, element: element}
	}
	snapshot.Elements = public
	return nil
}

type actionRun struct {
	session      *Session
	request      v1.MobileStrictAction
	driverAction v1.MobileStrictAction
	target       Target
	entered      bool
	receipt      Receipt
}

func (s *Session) Action(ctx context.Context, req v1.MobileStrictAction) (v1.MobileActionResult, error) {
	state := s.Info()
	if state.Bound == nil || state.Bound.InputPolicy == v1.MobilePolicyReadOnly {
		return v1.MobileActionResult{}, errors.Join(ErrNotDelivered, control.ErrControlDenied)
	}
	if err := s.Check(ctx); err != nil {
		return v1.MobileActionResult{}, errors.Join(ErrNotDelivered, err)
	}
	state = s.Info()
	if err := req.ValidateFor(*state.Bound, state.Width, state.Height); err != nil {
		return v1.MobileActionResult{}, errors.Join(ErrNotDelivered, err)
	}
	run, err := s.prepareAction(req)
	if err != nil {
		return v1.MobileActionResult{}, errors.Join(ErrNotDelivered, err)
	}
	proof := control.Proof{Token: req.ControlToken, ExpectedEpoch: req.ExpectedEpoch, ObservationID: req.ObservationID}
	err = s.lease.Apply(ctx, proof, run.binding, run.execute)
	if err != nil {
		s.clearObservationIf(req.ObservationID)
		return v1.MobileActionResult{}, run.failure(err)
	}
	return s.actionResult(req, run.receipt), nil
}

func (s *Session) clearObservationIf(observationID string) {
	s.mu.Lock()
	if s.observed != nil && s.observed.id == observationID {
		if _, _, needed := s.lease.StateLocked(); needed {
			s.observed = nil
		}
	}
	s.mu.Unlock()
}

func (s *Session) prepareAction(req v1.MobileStrictAction) (*actionRun, error) {
	run := &actionRun{session: s, request: req, driverAction: cloneAction(req), target: Target{
		WindowID: req.WindowID, Ref: req.Ref, Action: req.Spec(), PackageName: req.PackageName,
	}}
	run.driverAction.ControlToken = ""
	if req.Mode != "accessibility" {
		return run, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.observed == nil || s.observed.id != req.ObservationID {
		return nil, v1.ErrElementStale
	}
	native, ok := s.observed.refs[req.Ref]
	if !ok {
		return nil, v1.ErrElementStale
	}
	if err := req.ValidateElement(native.element); err != nil {
		return nil, err
	}
	run.driverAction.WindowID, run.driverAction.Ref = native.windowID, native.nativeRef
	run.target.WindowID, run.target.Ref = native.windowID, native.nativeRef
	return run, nil
}

func cloneAction(req v1.MobileStrictAction) v1.MobileStrictAction {
	action := req
	if req.X != nil {
		action.X = new(*req.X)
	}
	if req.Y != nil {
		action.Y = new(*req.Y)
	}
	if req.StartX != nil {
		action.StartX = new(*req.StartX)
	}
	if req.StartY != nil {
		action.StartY = new(*req.StartY)
	}
	if req.EndX != nil {
		action.EndX = new(*req.EndX)
	}
	if req.EndY != nil {
		action.EndY = new(*req.EndY)
	}
	if req.DurationMS != nil {
		action.DurationMS = new(*req.DurationMS)
	}
	if req.Text != nil {
		action.Text = new(*req.Text)
	}
	if req.SettingValue != nil {
		action.SettingValue = new(*req.SettingValue)
	}
	return action
}

func (a *actionRun) binding() (string, error) {
	o := a.session.observed
	if o == nil || o.id != a.request.ObservationID || o.epoch != a.request.ExpectedEpoch {
		return "", control.ErrStaleObservation
	}
	return o.key, a.session.live()
}

func (a *actionRun) execute(ctx context.Context, fence control.Dispatch) error {
	if err := a.session.authorize(ctx); err != nil {
		return err
	}
	binding, err := a.session.driver.Binding(ctx, a.target)
	if err != nil {
		return a.session.bindingFailure(ctx, err)
	}
	if err := a.session.acceptBinding(binding); err != nil {
		return err
	}
	if err := a.checkView(binding); err != nil {
		return err
	}
	dispatch := func(batch func() error) error {
		return fence(func() error {
			a.entered = true
			return batch()
		})
	}
	receipt, err := a.session.driver.Execute(ctx, a.driverAction, dispatch)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return a.interrupt(err)
	}
	if !a.entered {
		return ErrNotDelivered
	}
	a.receipt = receipt
	return nil
}

func (a *actionRun) checkView(binding Binding) error {
	a.session.mu.RLock()
	current := a.session.observed
	view := ""
	if current != nil && current.id == a.request.ObservationID {
		view = current.view
	}
	a.session.mu.RUnlock()
	if current != nil && current.id == a.request.ObservationID && binding.View == view {
		return nil
	}
	a.session.invalidateObservation(v1.ErrElementStale)
	return v1.ErrElementStale
}

func (a *actionRun) interrupt(err error) error {
	if errors.Is(err, ErrNotDelivered) || !a.entered {
		return err
	}
	if stopErr := a.session.stopAfterAction(); stopErr != nil {
		reason := errors.Join(control.ErrFrozen, stopErr)
		a.session.cancel(reason)
		return errors.Join(err, reason)
	}
	return err
}

func (a *actionRun) failure(err error) error {
	if errors.Is(err, ErrNotDelivered) {
		return err
	}
	if a.entered || errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, control.ErrFrozen) {
		if errors.Is(err, ErrOutcomeUnknown) {
			return err
		}
		return errors.Join(ErrOutcomeUnknown, err)
	}
	return errors.Join(ErrNotDelivered, err)
}

func (s *Session) actionResult(req v1.MobileStrictAction, receipt Receipt) v1.MobileActionResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	if receipt.ActivePackage != "" {
		s.info.ActivePackage = receipt.ActivePackage
	}
	owner, epoch, _ := s.lease.StateLocked()
	state := s.info
	state.Bound = &s.initial.Bound
	s.invalidateObservationLocked()
	retry := false
	method := mobileActionMethod(req)
	delivery := v1.DesktopDeliveryUnverified
	if receipt.EffectReadBack {
		delivery = v1.DesktopDeliveryVerified
	}
	return v1.MobileActionResult{
		OK: true, Method: method, Delivery: delivery, Retry: &retry,
		ControlOwner: owner, ControlEpoch: epoch, ObservationNeeded: true,
		DisplayID: state.DisplayID, ActivePackage: state.ActivePackage,
		Width: state.Width, Height: state.Height, Rotation: state.Rotation,
		Locked: false,
	}
}

func (s *Session) stopAfterAction() error {
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	return s.driver.Stop(ctx)
}

func mobileActionMethod(action v1.MobileStrictAction) string {
	if action.Mode == "accessibility" {
		return action.Mode
	}
	switch action.Kind {
	case "launch_app", "stop_app", "pm_clear", "settings_put":
		return "system"
	default:
		return "input"
	}
}

func (s *Session) Control(ctx context.Context, req v1.DesktopStrictControl, authorized bool) (v1.DesktopControlResult, error) {
	state := s.Info()
	if !authorized || s.lease == nil {
		return v1.DesktopControlResult{}, control.ErrControlDenied
	}
	if state.Bound == nil {
		return v1.DesktopControlResult{}, v1.ErrCapabilityUnavailable
	}
	if err := req.ValidateForMobile(*state.Bound); err != nil {
		return v1.DesktopControlResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	if err := s.authorize(ctx); err != nil {
		return v1.DesktopControlResult{}, err
	}
	if s.Info().Locked {
		return v1.DesktopControlResult{}, ErrLocked
	}
	grant, err := s.lease.TransferStrict(ctx, control.Handoff{
		Owner: req.Owner, ExpectedEpoch: req.ExpectedEpoch, Token: req.ControlToken, Authorized: true,
	})
	if err != nil {
		return v1.DesktopControlResult{}, s.transferFailure(err)
	}
	current := s.Info()
	if current.ControlEpoch != grant.Epoch || current.Locked || s.live() != nil || ctx.Err() != nil {
		return v1.DesktopControlResult{}, errors.Join(ErrOutcomeUnknown, ctx.Err(), s.live())
	}
	return v1.DesktopControlResult{
		ID: current.ID, Mode: grant.Owner, Token: grant.Token,
		ControlOwner: grant.Owner, ControlEpoch: grant.Epoch, ObservationNeeded: true,
	}, nil
}

func (s *Session) DisconnectManual(ctx context.Context, epoch uint64, token string) error {
	if s.lease == nil {
		return control.ErrControlDenied
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	return s.transferFailure(s.lease.DisconnectManual(ctx, epoch, token))
}

func (s *Session) transferFailure(err error) error {
	if errors.Is(err, control.ErrFrozen) {
		s.cancel(err)
		return errors.Join(ErrOutcomeUnknown, err)
	}
	return err
}

func (s *Session) stop(ctx context.Context) error {
	s.mu.Lock()
	s.invalidateObservationLocked()
	s.mu.Unlock()
	if err := s.driver.Stop(ctx); err != nil {
		return err
	}
	if err := s.authorize(ctx); err != nil {
		return err
	}
	binding, err := s.driver.Binding(ctx, Target{})
	if err != nil {
		return s.bindingFailure(ctx, err)
	}
	if err := s.acceptBinding(binding); err != nil && !isStaleBinding(err) {
		return err
	}
	return nil
}
