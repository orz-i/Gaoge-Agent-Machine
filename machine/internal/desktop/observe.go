package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"image/png"
	"slices"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

// key is the opaque lease binding for exactly one capture. The session never
// caches pixels or window titles. id is published only after Observe commits.
type observation struct {
	key, id, view string
	target        Target
	epoch         uint64
	frame         bool
	windows       map[string]int
	elements      map[string]element
}

type element struct {
	public v1.DesktopUIElement
	native string
}

func (s *Session) Screenshot(ctx context.Context, token string, opts v1.DesktopScreenshotOptions) (v1.DesktopScreenshotResult, error) {
	if err := s.info.Bound.ValidateScreenshot(opts, s.info.DisplayID); err != nil {
		return v1.DesktopScreenshotResult{}, err
	}
	var shot v1.DesktopScreenshotResult
	id, err := s.observe(ctx, token, Target{}, func(op context.Context, o *observation) error {
		result, err := s.driver.Screenshot(op)
		if err != nil {
			return err
		}
		if result.ObservationID != "" {
			return control.ErrStaleObservation
		}
		result.ObservationID = o.key
		if err := result.ValidateFor(s.info); err != nil {
			return err
		}
		shot, o.frame = result, true
		return validatePNG(result)
	})
	if err != nil {
		return v1.DesktopScreenshotResult{}, err
	}
	shot.ObservationID = id
	return shot, nil
}

func validatePNG(frame v1.DesktopScreenshotResult) error {
	const pixelLimit = 8192 * 4320
	config, err := png.DecodeConfig(bytes.NewReader(frame.PNG))
	if err != nil {
		return err
	}
	if config.Width != frame.Width || config.Height != frame.Height || config.Width > pixelLimit/config.Height {
		return errors.New("PNG dimensions differ from the bound desktop frame or exceed the pixel limit")
	}
	buf := bytes.NewReader(frame.PNG)
	if _, err := png.Decode(buf); err != nil {
		return err
	}
	if buf.Len() > 0 {
		return errors.New("extra data following desktop frame")
	}
	return nil
}

func (s *Session) Snapshot(ctx context.Context, token string, q v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	if err := s.info.Bound.ValidateSnapshot(q); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	var snapshot v1.DesktopSnapshot
	id, err := s.observe(ctx, token, Target{WindowID: q.WindowID}, func(op context.Context, o *observation) error {
		result, err := s.driver.Snapshot(op, q)
		if err != nil {
			return err
		}
		if result.DesktopLocked {
			return ErrLocked
		}
		if result.ObservationID != "" || result.ControlOwner != "" || result.ControlEpoch != 0 || result.ObservationNeeded {
			return control.ErrStaleObservation
		}
		state := s.Info()
		state.DesktopLocked = false // Successful live revalidation can recover a lock.
		result.ControlOwner, result.ControlEpoch = state.ControlOwner, state.ControlEpoch
		result.ObservationID = o.key
		if err := result.ValidateFor(state, q); err != nil {
			return err
		}
		if err := o.indexWindows(result, q); err != nil {
			return err
		}
		if q.IncludeTree {
			result.Elements = publicElements(result.Elements)
			if state.Bound.InputPolicy == v1.DesktopPolicyTargeted {
				o.indexElements(result.Elements)
			}
		}
		snapshot = result
		return nil
	})
	if err != nil {
		return v1.DesktopSnapshot{}, err
	}
	snapshot.ObservationID = id
	return snapshot, nil
}

func (o *observation) indexWindows(snapshot v1.DesktopSnapshot, q v1.DesktopElementQuery) error {
	o.windows = make(map[string]int, len(snapshot.Windows))
	for _, w := range snapshot.Windows {
		_, duplicate := o.windows[w.ID]
		if w.ID == "" || duplicate || w.DisplayID != "" && w.DisplayID != snapshot.DisplayID {
			return v1.ErrElementStale
		}
		o.windows[w.ID] = w.PID
	}
	if active := snapshot.ActiveWindow; active != nil {
		if pid, ok := o.windows[active.ID]; !ok || pid != active.PID || active.DisplayID != "" && active.DisplayID != snapshot.DisplayID {
			return v1.ErrElementStale
		}
	}
	if _, ok := o.windows[q.WindowID]; q.IncludeTree && !ok {
		return v1.ErrElementStale
	}
	if len(snapshot.Elements) > q.WithDefaults().MaxElements {
		return v1.ErrElementStale
	}
	return nil
}

// Redact before publishing any adapter's tree, including read-only snapshots.
func publicElements(elements []v1.DesktopUIElement) []v1.DesktopUIElement {
	public := slices.Clone(elements)
	for i := range public {
		if public[i].Password {
			public[i].Value = ""
		}
	}
	return public
}

// Native references may be reused across trees. Give each returned element
// its own opaque reference, even when the native driver reuses an index.
func (o *observation) indexElements(elements []v1.DesktopUIElement) {
	refs := make(map[string]string, len(elements))
	for _, e := range elements {
		refs[e.Ref] = rand.Text()
	}
	o.elements = make(map[string]element, len(elements))
	for i, e := range elements {
		elements[i].Ref, elements[i].ParentRef = refs[e.Ref], refs[e.ParentRef]
		allowed := v1.DesktopUIElement{
			WindowID: e.WindowID, Ref: elements[i].Ref, Enabled: e.Enabled, ReadOnly: e.ReadOnly, Actions: slices.Clone(e.Actions),
		}
		o.elements[allowed.Ref] = element{public: allowed, native: e.Ref}
	}
}

type capture func(context.Context, *observation) error

func (s *Session) observe(ctx context.Context, token string, target Target, read capture) (string, error) {
	s.mu.RLock()
	revision := s.revision
	s.mu.RUnlock()
	o := &observation{key: rand.Text(), target: target}
	// control.Binding runs under the lease. Never query policy or drivers here.
	binding := func() (string, error) {
		if revision != s.revision {
			return "", control.ErrStaleObservation
		}
		return o.key, s.live()
	}
	run := func(op context.Context) error {
		return s.capture(op, o, revision, read)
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
		return s.publish(op, o, o.key)
	}
	id, err := s.lease.Observe(ctx, token, binding, run)
	if err != nil {
		return "", err
	}
	return s.publish(ctx, o, id)
}

func (s *Session) capture(ctx context.Context, o *observation, revision uint64, read capture) error {
	target := o.target
	previous, err := s.beforeCapture(revision, target.WindowID, o)
	if err != nil {
		return err
	}
	o.view, err = s.check(ctx, target)
	if err != nil {
		return err
	}
	if previous != nil && previous.view != o.view {
		s.Invalidate(v1.ErrElementStale)
		return v1.ErrElementStale
	}
	if err := read(ctx, o); err != nil {
		return s.captureError(ctx, err)
	}
	if previous != nil && previous.windows[target.WindowID] != o.windows[target.WindowID] {
		s.Invalidate(v1.ErrElementStale)
		return v1.ErrElementStale
	}
	if err := s.recheck(ctx, target, o.view); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if revision != s.revision || ctx.Err() != nil {
		return errors.Join(control.ErrStaleObservation, ctx.Err())
	}
	s.observed = o
	return nil
}

func (s *Session) beforeCapture(revision uint64, window string, o *observation) (*observation, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if revision != s.revision {
		return nil, control.ErrStaleObservation
	}
	var needed bool
	if s.lease != nil {
		_, o.epoch, needed = s.lease.StateLocked()
	}
	if window == "" {
		return nil, nil
	}
	last := s.observed
	if needed || last == nil || last.id == "" || o.epoch != last.epoch {
		return nil, v1.ErrElementStale
	}
	if _, ok := last.windows[window]; !ok {
		return nil, v1.ErrElementStale
	}
	return last, nil
}

func (s *Session) captureError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, ErrLocked), errors.Is(err, ErrEvidenceLost), errors.Is(err, lifecycle.ErrClosed), errors.Is(err, v1.ErrElementStale):
		s.Invalidate(err)
	case ctx.Err() == nil:
		s.Invalidate(control.ErrStaleObservation)
	}
	return err
}

func (s *Session) publish(ctx context.Context, o *observation, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.live(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if s.observed != o || !s.currentLocked(o) {
		return "", control.ErrStaleObservation
	}
	o.id, s.locked = id, false
	return id, nil
}

func (s *Session) currentLocked(o *observation) bool {
	if s.lease == nil {
		return true
	}
	_, epoch, needed := s.lease.StateLocked()
	return !needed && o.epoch == epoch
}

// Current checks only the cached observation and lease.
func (s *Session) Current(id string) bool {
	return s.currentObservation(id) != nil
}

func (s *Session) currentObservation(id string) *observation {
	s.mu.RLock()
	defer s.mu.RUnlock()
	o := s.observed
	if id == "" || o == nil || o.id != id || !s.currentLocked(o) || s.live() != nil {
		return nil
	}
	return o
}

// CheckObservation revalidates the actual capture target and policy just
// before publication. Revocation can still happen while Binding performs I/O.
func (s *Session) CheckObservation(ctx context.Context, id string) error {
	op, done, err := control.Operation(ctx, s.ctx, s.gate, control.InheritRequest)
	if err != nil {
		return err
	}
	defer done()
	o := s.currentObservation(id)
	if o == nil {
		return control.ErrStaleObservation
	}
	if err := s.recheck(op, o.target, o.view); err != nil {
		return err
	}
	if !s.Current(id) {
		return control.ErrStaleObservation
	}
	return op.Err()
}
