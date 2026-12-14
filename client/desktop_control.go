package client

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"net/http"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
)

// SignDesktopControl creates an operator authorization for one transfer at
// the current epoch. The private key stays with the signing caller.
func SignDesktopControl(privateKey ed25519.PrivateKey, machineID, sessionID, owner string, epoch uint64) (string, error) {
	return desktopauth.SignControl(privateKey, machineID, sessionID, owner, epoch)
}

// Action submits one exact action using the caller's lease and most recent
// observation. Even a failed exchange consumes that observation locally.
func (h *StrictDesktop) Action(ctx context.Context, action v1.DesktopStrictAction) (v1.DesktopActionResult, error) {
	d := h.state
	s, err := d.beginAction(action)
	if err != nil {
		return v1.DesktopActionResult{}, err
	}
	var result v1.DesktopActionResult
	err = d.client.postDesktop(ctx, d.path+"/actions", action, "", http.StatusOK, &result)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active == s {
		d.active = nil
	}
	if err != nil {
		return v1.DesktopActionResult{}, err
	}
	if err := action.ValidateResult(result, *s); err != nil {
		return v1.DesktopActionResult{}, desktopUnknown(err)
	}
	return result, nil
}

func (d *desktopState) beginAction(a v1.DesktopStrictAction) (*v1.DesktopSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ready(); err != nil {
		return nil, err
	}
	s := d.session
	if err := a.ValidateFor(*s.Bound, s.Width, s.Height); err != nil {
		return nil, err
	}
	if s.Control.Token != a.ControlToken || s.ControlEpoch != a.ExpectedEpoch {
		return nil, errors.New("stale desktop lease")
	}
	o := d.observation
	if d.active != nil || o.id != a.ObservationID {
		return nil, errors.New(v1.CodeObservationRequired)
	}
	if a.Mode == "accessibility" {
		if err := a.ValidateElement(o.elements[a.Ref]); err != nil {
			return nil, err
		}
	} else if !o.frame {
		return nil, errors.New("desktop action requires a full frame")
	}
	d.observation = desktopObservation{}
	d.active = &s
	return &s, nil
}

// Control transfers or reclaims control with a separate operator signature.
// Returning to agent also requires the current manual ControlToken. A transfer
// never queues behind a screenshot or an action in flight.
func (h *StrictDesktop) Control(ctx context.Context, req v1.DesktopStrictControl, authorization string) (v1.DesktopControlResult, error) {
	d := h.state
	s, err := d.beginControl(req, authorization)
	if err != nil {
		return v1.DesktopControlResult{}, err
	}
	var result v1.DesktopControlResult
	err = d.client.postDesktop(ctx, d.path+"/control", req, authorization, http.StatusOK, &result)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.transferring = false
	if err != nil {
		d.uncertain = errors.Is(err, ErrDesktopOutcomeUnknown)
		return v1.DesktopControlResult{}, err
	}
	if err := req.ValidateResult(result, s.ID, s.Control.Token); err != nil {
		d.uncertain = true
		return v1.DesktopControlResult{}, desktopUnknown(err)
	}
	if d.tokens[result.Token] || d.ready() != nil {
		d.uncertain = true
		return v1.DesktopControlResult{}, desktopUnknown(errors.New("stale desktop control receipt"))
	}
	d.tokens[result.Token] = true
	d.session.Control = v1.DesktopControl{Mode: result.Mode, Token: result.Token}
	d.session.ControlOwner, d.session.ControlEpoch = result.ControlOwner, result.ControlEpoch
	return result, nil
}

func (d *desktopState) beginControl(req v1.DesktopStrictControl, authorization string) (v1.DesktopSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ready(); err != nil {
		return v1.DesktopSession{}, err
	}
	s := d.session
	if err := req.ValidateFor(*s.Bound); err != nil {
		return v1.DesktopSession{}, err
	}
	if req.ExpectedEpoch != s.ControlEpoch || req.ControlToken != "" && req.ControlToken != s.Control.Token ||
		req.Owner == "agent" && s.ControlOwner != "manual" {
		return v1.DesktopSession{}, errors.New("stale desktop transfer credentials")
	}
	if !validDesktopSignature(authorization) || d.tokens[authorization] {
		return v1.DesktopSession{}, errors.New("desktop operator authorization required")
	}
	d.invalidate()
	d.transferring = true
	return s, nil
}

// The target checks the actual signature against its configured public key.
func validDesktopSignature(value string) bool {
	if len(value) != base64.StdEncoding.EncodedLen(ed25519.SignatureSize) {
		return false
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(value)
	return err == nil && len(raw) == ed25519.SignatureSize
}
