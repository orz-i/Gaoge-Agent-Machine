package tunnel_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

func expectUnknown(t *testing.T, err error) {
	t.Helper()
	var api *client.APIError
	if !errors.Is(err, client.ErrDesktopOutcomeUnknown) || !errors.As(err, &api) || api.Status != 503 ||
		api.Detail.Code != v1.CodeOutcomeUnknown || api.Detail.Delivery != "" || api.Detail.Retry == nil || *api.Detail.Retry {
		t.Fatalf("expected unknown outcome with retry:false, got %v", err)
	}
}

func loseReply(http.ResponseWriter, *http.Request, []byte) {
	panic(http.ErrAbortHandler)
}

func TestDesktopSDKNoDowngrade(t *testing.T) {
	t.Parallel()
	req := managedRequest()
	first, second := req.Require, req.Require
	first.Actions, second.Actions = first.Actions[:1], second.Actions[1:]
	split := desktopOffer(req)
	split.Capabilities = []v1.DesktopProfile{first, second}
	unbound := desktopSession(req)
	unbound.Bound = nil
	desktopPaths(t, func(t *testing.T, reverse bool) {
		for name, offer := range map[string]any{
			"old server":       map[string]any{"desktops": []v1.DesktopSession{}},
			"split candidates": split,
		} {
			t.Run(name, func(t *testing.T) {
				d := newDesktopLink(t, reverse, desktopStep{route: desktopDiscover, reply: desktopJSON(t, 200, offer)})
				h, _, err := d.sdk.OpenStrictDesktop(d.ctx, "local", req)
				if h != nil {
					t.Fatal("created a desktop after an incompatible discovery response")
				}
				if name == "old server" {
					if err == nil {
						t.Fatal("accepted a discovery response without capabilities")
					}
				} else if !errors.Is(err, v1.ErrCapabilityUnavailable) {
					t.Fatalf("expected split candidates to be unavailable, got %v", err)
				}
			})
		}
		for name, reply := range map[string]desktopReply{
			"old server after discovery": func(w http.ResponseWriter, _ *http.Request, _ []byte) {
				w.Header().Set("Allow", "DELETE")
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			},
			"redirect to legacy": func(w http.ResponseWriter, r *http.Request, _ []byte) {
				http.Redirect(w, r, desktopRoot, http.StatusTemporaryRedirect)
			},
			"missing bound": desktopJSON(t, 201, unbound),
			"response lost": loseReply,
		} {
			t.Run(name, func(t *testing.T) {
				d := newDesktopLink(t, reverse,
					desktopStep{route: desktopDiscover, reply: desktopJSON(t, 200, desktopOffer(req))},
					desktopStep{route: desktopCreate, body: req, reply: reply},
				)
				h, s, err := d.sdk.OpenStrictDesktop(d.ctx, "local", req)
				expectUnknown(t, err)
				if h != nil || s.ID != "" || s.Control.Token != "" {
					t.Fatal("exposed an unconfirmed desktop")
				}
			})
		}
	})
}

func TestDesktopSDKDigestSurvivesBodyChange(t *testing.T) {
	t.Parallel()
	req := managedRequest()
	narrower := req
	narrower.Require.Actions = narrower.Require.Actions[:1]
	changed, err := v1.EncodeDesktopJSON(narrower)
	if err != nil {
		t.Fatal(err)
	}
	desktopPaths(t, func(t *testing.T, reverse bool) {
		for name, replacement := range map[string][]byte{"action removed": changed, "body lost": {}} {
			t.Run(name, func(t *testing.T) {
				var starts atomic.Int32
				check := func(w http.ResponseWriter, r *http.Request, body []byte) {
					if v1.VerifyDesktopContentDigest(body, r.Header.Values(v1.ContentDigestHeader)) != nil {
						desktopJSON(t, 400, v1.Error{Code: "invalid_request", Message: "bad digest"})(w, r, body)
						return
					}
					starts.Add(1)
					w.WriteHeader(http.StatusCreated)
				}
				d := newDesktopLink(t, reverse,
					desktopStep{route: desktopDiscover, reply: desktopJSON(t, 200, desktopOffer(req))},
					desktopStep{route: desktopCreate, body: req, replaceBody: replacement, reply: check},
				)
				h, _, err := d.sdk.OpenStrictDesktop(d.ctx, "local", req)
				var api *client.APIError
				if !errors.As(err, &api) || api.Status != 400 || api.Detail.Code != "invalid_request" || starts.Load() != 0 || h != nil {
					t.Fatalf("modified request started %d desktops, err=%v", starts.Load(), err)
				}
			})
		}
	})
}

func observedAction() v1.DesktopStrictAction {
	return v1.DesktopStrictAction{Kind: "key", Key: "enter", ExpectedEpoch: 1, ControlToken: "t1+/=", ObservationID: "o1"}
}

func TestDesktopSDKMissingAndRepeatedObservation(t *testing.T) {
	t.Parallel()
	frame, a := desktopPNG(t), observedAction()
	desktopPaths(t, func(t *testing.T, reverse bool) {
		valid := frameStep(t, a.ControlToken, a.ObservationID, frame)
		d, h, s := openDesktopLink(t, reverse, managedRequest(), valid, frameStep(t, a.ControlToken, "", frame), valid)
		if _, err := h.Screenshot(d.ctx, s.Control.Token); err != nil {
			t.Fatal(err)
		}
		for _, problem := range []string{"missing", "repeated"} {
			if shot, err := h.Screenshot(d.ctx, s.Control.Token); err == nil || shot.PNG != nil {
				t.Fatalf("published frame with %s observation ID", problem)
			}
			if _, err := h.Action(d.ctx, a); err == nil {
				t.Fatalf("accepted input after %s observation ID", problem)
			}
		}
	})
}

func TestDesktopSDKLostControlReply(t *testing.T) {
	t.Parallel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manual := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	sig := desktopSignature(t, key, manual)
	desktopPaths(t, func(t *testing.T, reverse bool) {
		d, h, s := openDesktopLink(t, reverse, managedRequest(), desktopStep{route: desktopTransfer, body: manual, signature: sig, reply: loseReply})
		for range 2 {
			grant, err := h.Control(d.ctx, manual, sig)
			expectUnknown(t, err)
			if grant.Token != "" {
				t.Fatal("exposed unconfirmed token")
			}
		}
		_, err := h.Screenshot(d.ctx, s.Control.Token)
		expectUnknown(t, err)
	})
}

func TestDesktopSDKActionFaults(t *testing.T) {
	t.Parallel()
	frame, a := desktopPNG(t), observedAction()
	desktopPaths(t, func(t *testing.T, reverse bool) {
		denied := desktopJSON(t, 409, v1.Error{Code: "conflict", Message: "stale", Delivery: "not_delivered", Retry: new(false)})
		for fault, reply := range map[string]desktopReply{
			"confirmed refusal": denied,
			"legacy receipt":    desktopJSON(t, 204, nil),
			"unknown":           desktopJSON(t, 503, v1.Error{Code: "outcome_unknown", Message: "lost", Retry: new(false)}),
			"truncated rejection": func(w http.ResponseWriter, r *http.Request, body []byte) {
				w.Header().Set("Content-Length", "512")
				denied(w, r, body)
			},
			"trailer error": func(w http.ResponseWriter, r *http.Request, body []byte) {
				w.Header().Set("Trailer", "Gam-Error")
				denied(w, r, body)
				w.Header().Set("Gam-Error", "lost")
			},
			"abort before end": func(w http.ResponseWriter, r *http.Request, body []byte) {
				denied(w, r, body)
				panic(http.ErrAbortHandler)
			},
		} {
			t.Run(fault, func(t *testing.T) {
				d, h, s := openDesktopLink(t, reverse, managedRequest(), frameStep(t, a.ControlToken, a.ObservationID, frame), desktopStep{route: desktopAction, body: a, reply: reply})
				if _, err := h.Screenshot(d.ctx, s.Control.Token); err != nil {
					t.Fatal(err)
				}
				result, err := h.Action(d.ctx, a)
				if fault == "confirmed refusal" {
					var api *client.APIError
					if !errors.As(err, &api) || api.Status != 409 || api.Detail.Delivery != v1.DesktopDeliveryNotDelivered || errors.Is(err, client.ErrDesktopOutcomeUnknown) {
						t.Fatalf("lost confirmed refusal: %v", err)
					}
				} else {
					expectUnknown(t, err)
				}
				if result.OK || result.Delivery != "" {
					t.Fatal("published unconfirmed delivery")
				}
				if _, err := h.Action(d.ctx, a); err == nil {
					t.Fatal("reused observation after failed action")
				}
			})
		}
	})
}

func TestDesktopSDKInFlightCancellation(t *testing.T) {
	t.Parallel()
	frame, a := desktopPNG(t), observedAction()
	for _, mode := range []string{"direct cancel", "reverse cancel", "reverse disconnect"} {
		t.Run(mode, func(t *testing.T) {
			started := make(chan context.Context, 1)
			wait := func(_ http.ResponseWriter, r *http.Request, _ []byte) {
				started <- r.Context()
				select {
				case <-r.Context().Done():
				case <-t.Context().Done():
				}
			}
			req := managedRequest()
			d, h, s := openDesktopLink(t, mode != "direct cancel", req, frameStep(t, a.ControlToken, a.ObservationID, frame),
				desktopStep{route: desktopAction, body: a, reply: wait},
				desktopStep{route: desktopDiscover, reply: desktopJSON(t, 200, desktopOffer(req))},
			)
			if _, err := h.Screenshot(d.ctx, s.Control.Token); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(d.ctx)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := h.Action(ctx, a)
				result <- err
			}()
			var active context.Context
			select {
			case active = <-started:
			case <-d.ctx.Done():
				t.Fatal("action did not reach the handler")
			}
			if mode == "reverse disconnect" {
				if err := d.conn.Load().ws.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			select {
			case <-active.Done():
			case <-d.ctx.Done():
				t.Fatal("handler was not canceled")
			}
			err := <-result
			expectUnknown(t, err)
			if mode == "reverse disconnect" {
				d.conn.Store(d.hub.next(t, d.ctx))
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("lost cancellation cause: %v", err)
			}
			if _, err := d.sdk.DiscoverDesktops(d.ctx, "local"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The action cannot finish until the signed transfer reaches the handler on
// another stream of the same physical connection.
func TestDesktopTunnelConcurrentTakeover(t *testing.T) {
	t.Parallel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manual := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	sig := desktopSignature(t, key, manual)
	started, transfer, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	action := func(w http.ResponseWriter, r *http.Request, body []byte) {
		close(started)
		select {
		case <-transfer:
		case <-r.Context().Done():
			return
		}
		close(stopped)
		desktopJSON(t, 503, v1.Error{Code: v1.CodeOutcomeUnknown, Message: "interrupted", Retry: new(false)})(w, r, body)
	}
	take := func(w http.ResponseWriter, r *http.Request, body []byte) {
		close(transfer)
		select {
		case <-stopped:
		case <-r.Context().Done():
			return
		}
		desktopJSON(t, 200, v1.DesktopControlResult{ID: "s", Mode: "manual", ControlOwner: "manual", ControlEpoch: 2, Token: "t2", ObservationNeeded: true})(w, r, body)
	}
	frame, a := desktopPNG(t), observedAction()
	d, h, s := openDesktopLink(t, true, managedRequest(), frameStep(t, a.ControlToken, a.ObservationID, frame),
		desktopStep{route: desktopAction, body: a, reply: action},
		desktopStep{route: desktopTransfer, body: manual, signature: sig, reply: take},
		frameStep(t, "t2", "o2", frame),
	)
	if _, err := h.Screenshot(d.ctx, s.Control.Token); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := h.Action(d.ctx, a)
		result <- err
	}()
	select {
	case <-started:
	case <-d.ctx.Done():
		t.Fatal("action was never dispatched")
	}
	grant, err := h.Control(d.ctx, manual, sig)
	if err != nil || grant.ControlEpoch != 2 || grant.Token != "t2" {
		t.Fatalf("in-flight transfer failed: %v", err)
	}
	expectUnknown(t, <-result)
	if shot, err := h.Screenshot(d.ctx, grant.Token); err != nil || shot.ObservationID != "o2" {
		t.Fatalf("manual observation after interrupted action: %v", err)
	}
}
