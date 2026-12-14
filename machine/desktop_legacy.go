package machine

import (
	"context"
	"errors"
	"math"
	"time"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

type legacyGuestGate struct {
	lease control.Lease
	gate  chan struct{}
}

func newLegacyGuestGate() *legacyGuestGate {
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	return &legacyGuestGate{gate: gate}
}

// LegacyGuestInput performs complete clicks, keystrokes and text input. A
// driver reporting an uncertain result must not be used for further input.
type LegacyGuestInput interface {
	Click(context.Context, int, int) error
	Type(context.Context, string) error
	Key(context.Context, string) error
}

// LegacyGuestControl is the mode/token adapter for a single admitted guest.
// Reauthorize reads the local Machine policy outside the lease lock. Retire
// cancels the session lifetime on lost transport or unconfirmed release.
type LegacyGuestControl struct {
	lease       *control.Lease
	driver      LegacyGuestInput
	workerDone  <-chan struct{}
	reauthorize func() bool
	retire      context.CancelFunc
}

func NewLegacyGuestControl(ctx context.Context, driver LegacyGuestInput, token string, reauthorize func() bool, retire context.CancelFunc) (*LegacyGuestControl, error) {
	if driver == nil || reauthorize == nil || retire == nil {
		return nil, ErrDesktopControlDenied
	}
	g := &LegacyGuestControl{driver: driver, reauthorize: reauthorize, retire: retire}
	var commands *legacyGuestGate
	if d, ok := driver.(*Desktop); ok {
		if d == nil || d.legacy == nil {
			return nil, ErrClosed
		}
		commands = d.legacy
	} else {
		commands = newLegacyGuestGate()
	}
	g.lease = &commands.lease
	if d, ok := driver.(interface{ Done() <-chan struct{} }); ok {
		g.workerDone = d.Done()
	}
	if err := g.lease.InitLegacyGuest(ctx, commands.gate, g.stop, token); err != nil {
		return nil, err
	}
	return g, nil
}

// Done reports an idle worker exit even when there is no HTTP request.
func (s *Desktop) Done() <-chan struct{} { return s.term.done }

func (g *LegacyGuestControl) Done() <-chan struct{} { return g.workerDone }

func (g *LegacyGuestControl) Live() bool {
	select {
	case <-g.workerDone:
		return false
	default:
		return true
	}
}

func (g *LegacyGuestControl) State() v1.DesktopControl {
	if !g.Live() {
		return v1.DesktopControl{}
	}
	grant := g.lease.LegacyGuestGrant()
	return v1.DesktopControl{Mode: grant.Owner, Token: grant.Token}
}

func (g *LegacyGuestControl) authorize() error {
	if !g.Live() || !g.reauthorize() {
		g.retire()
		return ErrDesktopControlDenied
	}
	return nil
}

func (g *LegacyGuestControl) stop(ctx context.Context) error {
	if !g.Live() {
		return ErrClosed
	}
	if d, ok := g.driver.(*Desktop); ok {
		if err := d.stopLegacy(ctx); err != nil {
			return err
		}
	}
	return g.authorize()
}

func (g *LegacyGuestControl) Transfer(ctx context.Context, owner string) (v1.DesktopControl, error) {
	return g.TransferChecked(ctx, owner, nil)
}

// TransferChecked revokes the old grant first. Any remote Machine check is
// part of the bounded stop barrier and must succeed before token rotation.
func (g *LegacyGuestControl) TransferChecked(ctx context.Context, owner string, check func(context.Context) error) (v1.DesktopControl, error) {
	if err := g.authorize(); err != nil {
		return v1.DesktopControl{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, control.LegacyStopTimeout)
	defer cancel()
	grant, err := g.lease.TransferLegacyGuestChecked(ctx, owner, check)
	if errors.Is(err, ErrDesktopFrozen) {
		g.retire()
	}
	if err != nil {
		return v1.DesktopControl{}, err
	}
	state := g.State()
	if state.Token != grant.Token {
		return v1.DesktopControl{}, ErrOutcomeUnknown
	}
	if err := ctx.Err(); err != nil {
		if owner == "manual" {
			err = errors.Join(err, g.disconnectManual(grant.Epoch, grant.Token))
		}
		return v1.DesktopControl{}, errors.Join(ErrOutcomeUnknown, err)
	}
	return state, nil
}

// ManualDisconnect binds a transport failure to this generation, including
// failures before Action starts or while writing the HTTP receipt. The epoch
// stays private to the legacy adapter. The lease checks both values at use.
func (g *LegacyGuestControl) ManualDisconnect(token string) func() error {
	grant := g.lease.LegacyGuestGrant()
	if grant.Owner != "manual" || token == "" {
		return nil
	}
	return func() error { return g.disconnectManual(grant.Epoch, token) }
}

func (g *LegacyGuestControl) disconnectManual(epoch uint64, token string) error {
	ctx, cancel := context.WithTimeout(context.Background(), control.LegacyStopTimeout)
	defer cancel()
	err := g.lease.DisconnectManual(ctx, epoch, token)
	if errors.Is(err, ErrDesktopFrozen) {
		g.retire()
	}
	return err
}

func (g *LegacyGuestControl) Action(ctx context.Context, a v1.DesktopAction) error {
	var completed bool
	err := g.lease.ApplyLegacyGuest(ctx, a.ControlToken, func(op context.Context, fence control.Dispatch) error {
		req := legacyInputRequest(a)
		// The lease already owns the gate. Fence only the frame write,
		// never a policy read or the wait for its receipt.
		dispatch := func(send func() error) error {
			if err := g.authorize(); err != nil {
				return err
			}
			return fence(send)
		}
		var err error
		if d, ok := g.driver.(*Desktop); ok {
			err = d.executeLegacy(op, req, dispatch)
			if d.closed {
				g.retire()
			}
		} else {
			err = legacyBatches(op, req, dispatch, g.simpleInput)
		}
		completed = err == nil
		return err
	})
	if errors.Is(err, ErrDesktopFrozen) {
		g.retire()
	}
	if completed && err != nil {
		return errors.Join(ErrOutcomeUnknown, err)
	}
	return err
}

func legacyInputRequest(a v1.DesktopAction) desktopRequest {
	r := desktopRequest{Op: a.Kind}
	switch a.Kind {
	case "click":
		r.X, r.Y = int(math.Round(a.X)), int(math.Round(a.Y))
	case "key":
		r.Key = a.Key
	case "type":
		r.Text = a.Text
	}
	return r
}

// A synchronous surface has no separate send/receipt API. Its operation must
// honor ctx and finish all local input before returning the gate. On failure
// there is no further evidence, so retire it before releasing that gate.
func (g *LegacyGuestControl) simpleInput(ctx context.Context, a desktopRequest, dispatch control.Dispatch) error {
	if err := dispatch(ctx.Err); err != nil {
		return err
	}
	var err error
	switch a.Op {
	case "click":
		err = g.driver.Click(ctx, a.X, a.Y)
	case "type":
		err = g.driver.Type(ctx, a.Text)
	case "key":
		err = g.driver.Key(ctx, a.Key)
	default:
		return ErrDesktopNotDelivered
	}
	if err != nil && !errors.Is(err, ErrDesktopNotDelivered) {
		g.retire()
		return errors.Join(ErrOutcomeUnknown, err)
	}
	return err
}

func (s *Desktop) executeLegacy(ctx context.Context, req desktopRequest, dispatch control.Dispatch) error {
	switch req.Op {
	case "click":
		if req.X < 0 || req.Y < 0 || req.X >= s.width || req.Y >= s.height {
			return errors.New("desktop click is outside the screen")
		}
	case "type":
	case "key":
		key, err := normalizeDesktopKey(req.Key)
		if err != nil {
			return err
		}
		req.Key = key
	default:
		return ErrDesktopNotDelivered
	}
	return legacyBatches(ctx, req, dispatch, s.sendLegacy)
}

// legacyBatches runs with the action gate held. Validate the entire message
// before sending its first byte, including when a later batch is malformed.
func legacyBatches(ctx context.Context, req desktopRequest, dispatch control.Dispatch, send func(context.Context, desktopRequest, control.Dispatch) error) error {
	if err := validateDesktopText(req.Text); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	remaining := req.Text
	var sent bool
	for {
		n := min(len(remaining), desktopGuestBatchBytes)
		for n < len(remaining) && !utf8.RuneStart(remaining[n]) {
			n--
		}
		req.Text = remaining[:n]
		err := send(ctx, req, dispatch)
		if err != nil {
			if sent {
				return errors.Join(ErrOutcomeUnknown, err)
			}
			return err
		}
		sent = true
		if ctx.Err() != nil {
			return errors.Join(ErrOutcomeUnknown, ctx.Err())
		}
		remaining = remaining[n:]
		if remaining == "" {
			return nil
		}
	}
}

func (s *Desktop) sendLegacy(ctx context.Context, req desktopRequest, dispatch control.Dispatch) error {
	var id uint64
	err := dispatch(func() error {
		var err error
		id, err = s.writeRequestLocked(ctx, req)
		return err
	})
	if err != nil {
		if errors.Is(err, ErrOutcomeUnknown) {
			return s.failRequestLocked(err)
		}
		return err
	}
	// Revoke eligibility immediately, but keep the gate until the child
	// process has stopped. Never consume this reply as a later command's.
	msg, err := s.legacyReceipt(ctx, id)
	if err == nil && msg != (desktopMessage{Type: "result", ID: id, OK: true}) {
		err = errors.New(nonempty(msg.Error, "desktop command failed"))
	}
	if err != nil {
		return s.failRequestLocked(err)
	}
	return nil
}

// The lease can freeze and return to a disconnected caller before Stop
// finishes. Keep the gate until the worker replies or its own deadline fires.
func (s *Desktop) legacyReceipt(ctx context.Context, id uint64) (desktopMessage, error) {
	await, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3500*time.Millisecond)
	defer cancel()
	return s.waitResult(await, id)
}

func (s *Desktop) stopLegacy(ctx context.Context) error {
	id, err := s.writeRequestLocked(ctx, desktopRequest{Op: "stop"})
	if err != nil {
		if errors.Is(err, ErrOutcomeUnknown) {
			return s.failRequestLocked(err)
		}
		return err
	}
	msg, err := s.legacyReceipt(ctx, id)
	if err != nil || msg != (desktopMessage{Type: "result", ID: id, OK: true, Stopped: true, Released: true}) {
		return s.failRequestLocked(errors.Join(ErrDesktopFrozen, err))
	}
	return nil
}
