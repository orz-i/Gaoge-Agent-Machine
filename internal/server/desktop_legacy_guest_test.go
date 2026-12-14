package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type tokenGuest struct {
	legacyMockDesktop
	started chan context.Context
	receipt chan error
	exited  chan struct{}
}

func (g *tokenGuest) Type(ctx context.Context, _ string) error {
	g.started <- ctx
	return <-g.receipt
}

func (g *tokenGuest) Done() <-chan struct{} { return g.exited }

func admitTokenGuest(t *testing.T, s *Server) (*computerSession, *tokenGuest, string) {
	t.Helper()
	g := &tokenGuest{started: make(chan context.Context, 1), receipt: make(chan error, 1), exited: make(chan struct{})}
	s.docker = &desktopAdmissionBackend{info: machine.ContainerInfo{Info: machine.Info{ID: privateMachine, State: machine.Running, Backend: "container"}, Desktop: true}}
	base := "/v1/machines/" + privateMachine + "/desktops"
	c, err := s.openComputer(desktopHTTP("POST", base, nil, nil), privateMachine, "desktop", func(c *computerSession) error {
		c.desktop = g
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(g.receipt) })
	return c, g, base + "/" + c.info.ID
}

func postTokenAction(s *Server, base, token string) <-chan *httptest.ResponseRecorder {
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		body := `{"kind":"type","control_token":"` + token + `","text":"pending"}`
		done <- authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(body))
	}()
	return done
}

func TestLegacyGuestTransferRevokesBeforeDrainingInput(t *testing.T) {
	s := newLocalTestServer(t)
	c, g, base := admitTokenGuest(t, s)
	old := desktopSessionInfo(c).Control.Token
	action := postTokenAction(s, base, old)
	op := <-g.started
	transfer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		transfer <- authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(`{"mode":"manual"}`))
	}()
	waitDesktop(t, op.Done())
	if len(transfer) != 0 || desktopSessionInfo(c).Control.Token != "" {
		t.Fatal("credential published before the in-flight command stopped")
	}
	click := `{"kind":"click","control_token":"` + old + `"}`
	if w := authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(click)); w.Code != 403 {
		t.Fatalf("revoked token returned HTTP %d", w.Code)
	}
	g.receipt <- nil // successful completion of the in-flight operation after revocation
	if detail := desktopRejectionBody(t, <-action, 503, v1.CodeOutcomeUnknown); detail.Retry == nil || *detail.Retry {
		t.Fatal("interrupted operation allowed retry")
	}
	var grant v1.DesktopControl
	w := <-transfer
	if err := json.Unmarshal(w.Body.Bytes(), &grant); err != nil || w.Code != 200 || grant.Token == "" || grant.Token == old || grant.Mode != "manual" || g.clicks != 0 {
		t.Fatalf("handoff HTTP %d, clicks %d, decode %v", w.Code, g.clicks, err)
	}
	for _, owner := range []string{"manual", "agent", "agent"} {
		previous := grant.Token
		w := authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(`{"mode":"`+owner+`"}`))
		if err := json.Unmarshal(w.Body.Bytes(), &grant); err != nil || w.Code != 200 || grant.Mode != owner || grant.Token == "" || grant.Token == previous || desktopSessionInfo(c).Control != grant {
			t.Fatalf("%s token rotation failed: HTTP %d, decode %v", owner, w.Code, err)
		}
	}
}

func TestLegacyGuestQueuedRequestDeadline(t *testing.T) {
	s := newLocalTestServer(t)
	c, g, base := admitTokenGuest(t, s)
	token := desktopSessionInfo(c).Control.Token
	action := postTokenAction(s, base, token)
	<-g.started
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	body := desktopJSON(t, v1.DesktopAction{Kind: "click", ControlToken: token})
	r := desktopHTTP("POST", base+"/actions", body, nil).WithContext(ctx)
	w := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() { s.ServeHTTP(w, r); close(finished) }()
	waitDesktop(t, finished)
	g.receipt <- nil
	if first := <-action; first.Code != 204 || w.Code < 400 || g.clicks != 0 {
		t.Fatalf("first HTTP %d, canceled HTTP %d, clicks %d", first.Code, w.Code, g.clicks)
	}
}

func TestLegacyGuestWorkerLossRemovesSession(t *testing.T) {
	for _, when := range []string{"idle", "in-flight"} {
		t.Run(when, func(t *testing.T) {
			s := newLocalTestServer(t)
			c, g, base := admitTokenGuest(t, s)
			if when == "idle" {
				close(g.exited)
			} else {
				action := postTokenAction(s, base, desktopSessionInfo(c).Control.Token)
				<-g.started
				g.receipt <- errors.Join(machine.ErrOutcomeUnknown, io.EOF)
				desktopRejectionBody(t, <-action, 503, v1.CodeOutcomeUnknown)
			}
			waitDesktop(t, c.ctx.Done())
			w := authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(`{"mode":"agent"}`))
			if w.Code != 404 || len(s.computerSessions(privateMachine, "desktop")) != 0 || desktopSessionInfo(c).Control.Token != "" {
				t.Fatalf("worker loss left a live guest, claim HTTP %d", w.Code)
			}
		})
	}
}

func TestLegacyGuestRequiresExactMachineDuringInput(t *testing.T) {
	f := newStrictFixture(t, "isolated", "legacy")
	root := "/v1/machines/" + privateMachine + "/desktops"
	// A negotiated grant for this guest and legacy access to local cannot
	// authorize the guest's unsigned token protocol.
	desktopRejectionBody(t, f.request("POST", root, nil, nil), 403, "denied")
	policy := desktopJSON(t, map[string]any{"version": 1, "legacyMachines": []string{privateMachine}})
	if err := platform.WritePrivateFile(f.file, policy); err != nil {
		t.Fatal(err)
	}
	c, g, base := admitTokenGuest(t, f.Server)
	grant := desktopSessionInfo(c).Control
	listed, err := f.api.ListDesktops(t.Context(), privateMachine)
	if err != nil || len(listed) != 1 || listed[0].Control != grant {
		t.Fatalf("legacy listing: %v", err)
	}
	discovery, err := f.api.DiscoverDesktops(t.Context(), privateMachine)
	if err != nil || len(discovery.Desktops) != 1 || discovery.Desktops[0].Control.Token != "" || len(discovery.Capabilities) != 0 {
		t.Fatalf("expanded listing exposed control or capabilities: %v", err)
	}
	action := postTokenAction(f.Server, base, grant.Token)
	op := <-g.started
	f.authorize(t, "isolated", "legacy")
	w := f.request("POST", base+"/control", []byte(`{"mode":"manual"}`), nil)
	if w.Code != 403 && w.Code != 404 {
		t.Fatalf("claim after removal from legacyMachines: HTTP %d", w.Code)
	}
	waitDesktop(t, op.Done())
	g.receipt <- errors.Join(machine.ErrOutcomeUnknown, context.Canceled)
	desktopRejectionBody(t, <-action, 503, v1.CodeOutcomeUnknown)
	if desktopSessionInfo(c).Control.Token != "" || len(f.computerSessions(privateMachine, "desktop")) != 0 {
		t.Fatal("guest remained live after revocation")
	}
}

func TestLegacyGuestCleanupFailureTakesPrecedence(t *testing.T) {
	w := httptest.NewRecorder()
	legacyDesktopFailure(w, errors.Join(machine.ErrConflict, &machine.DesktopCleanupError{Err: errors.New("private detail")}))
	detail := desktopRejectionBody(t, w, 503, v1.CodeOutcomeUnknown)
	if detail.Retry == nil || *detail.Retry {
		t.Fatal("unconfirmed rollback allowed retry")
	}
}

func TestLegacyGuestManualTransportLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newLocalTestServer(t)
		c, g, base := admitTokenGuest(t, s)
		claim := func() string {
			t.Helper()
			w := authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(`{"mode":"manual"}`))
			var grant v1.DesktopControl
			if err := v1.DecodeDesktopJSON(w.Body.Bytes(), &grant); err != nil || grant.Mode != "manual" || grant.Token == "" || w.Code != 200 {
				t.Fatalf("manual claim HTTP %d: %v", w.Code, err)
			}
			if w.Body.String() != `{"mode":"manual","token":"`+grant.Token+`"}`+"\n" {
				t.Fatal("legacy control receipt changed")
			}
			synctest.Wait() // normal HTTP request cancellation must be disarmed
			if grant != desktopSessionInfo(c).Control {
				t.Fatal("new token was revoked after a successful response")
			}
			return grant.Token
		}
		click := func(token string) *http.Request {
			return desktopHTTP("POST", base+"/actions", desktopJSON(t, v1.DesktopAction{Kind: "click", ControlToken: token}), nil)
		}
		old := claim()
		ctx, disconnect := context.WithCancel(t.Context())
		defer disconnect()
		post := func(req *http.Request) <-chan *httptest.ResponseRecorder {
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				s.ServeHTTP(w, req)
				done <- w
			}()
			return done
		}
		body := desktopJSON(t, v1.DesktopAction{Kind: "type", Text: "pending", ControlToken: old})
		input := post(desktopHTTP("POST", base+"/actions", body, nil).WithContext(ctx))
		<-g.started
		queued := post(click(old))
		synctest.Wait()
		if len(queued) != 0 {
			t.Fatal("click did not wait behind the current input")
		}
		disconnect()
		synctest.Wait()
		if len(queued) != 1 || g.clicks != 0 || desktopSessionInfo(c).Control != (v1.DesktopControl{Mode: "manual"}) {
			t.Fatal("pending input did not revoke same-generation tickets before release")
		}
		g.receipt <- nil
		desktopRejectionBody(t, <-input, 503, v1.CodeOutcomeUnknown)
		desktopRejectionBody(t, <-queued, 403, "denied")
		desktopRejectionBody(t, <-post(click(old)), 403, "denied")
		current := claim()
		s.ServeHTTP(&faultResponseWriter{flushErr: io.ErrClosedPipe}, click(old))
		if w := <-post(click(current)); w.Code != 204 || g.clicks != 1 || current == old {
			t.Fatalf("reclaimed click HTTP %d, dispatched %d", w.Code, g.clicks)
		}
		var next string
		s.ServeHTTP(&lateDisconnectWriter{beforeFailure: func() { next = claim() }}, click(current))
		if next == current || desktopSessionInfo(c).Control.Token != next {
			t.Fatal("late flush failure revoked the new manual grant")
		}
		s.ServeHTTP(&faultResponseWriter{flushErr: io.ErrClosedPipe}, click(next))
		if g.clicks != 3 || desktopSessionInfo(c).Control != (v1.DesktopControl{Mode: "manual"}) {
			t.Fatal("failed 204 flush retained authority or replayed the action")
		}
		lost := &faultResponseWriter{writeErr: io.ErrClosedPipe}
		s.ServeHTTP(lost, desktopHTTP("POST", base+"/control", []byte(`{"mode":"manual"}`), nil))
		if lost.writes != 1 || desktopSessionInfo(c).Control != (v1.DesktopControl{Mode: "manual"}) {
			t.Fatal("lost manual grant response left a token in the listing")
		}
	})
}

type legacyClaimBackend struct {
	*desktopAdmissionBackend
	checks chan context.Context
	resume chan struct{}
}

func (b *legacyClaimBackend) Inspect(ctx context.Context, _ string) (machine.ContainerInfo, error) {
	b.checks <- ctx
	<-b.resume // even a delayed backend must not allow an expired handoff
	return b.info, nil
}

func TestLegacyGuestHandoffBoundsMachineCheck(t *testing.T) {
	for _, fault := range []string{"none", "mismatch", "timeout"} {
		t.Run(fault, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newLocalTestServer(t)
				c, g, base := admitTokenGuest(t, s)
				old := desktopSessionInfo(c).Control
				text := strings.Repeat("x", 4096)
				body := `{"kind":"type","control_token":"` + old.Token + `","text":"` + text + `"}`
				input := make(chan *httptest.ResponseRecorder, 1)
				go func() { input <- authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(body)) }()
				op := <-g.started
				backend := &legacyClaimBackend{desktopAdmissionBackend: &desktopAdmissionBackend{}, checks: make(chan context.Context, 1), resume: make(chan struct{})}
				backend.info.Info = machine.Info{ID: privateMachine, Backend: "container", State: machine.Running}
				if fault == "mismatch" {
					backend.info.ID = "other"
				}
				s.docker = backend
				for _, invalid := range []string{`{"mode":"manual","mode":"manual"}`, `{"mode":"manual","owner":"agent"}`, `{"mode":"manual","expectedEpoch":1}`} {
					w := authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(invalid))
					desktopRejectionBody(t, w, 400, "invalid_request")
				}
				wrong := strings.Replace(base, privateMachine, "local", 1)
				w := authenticatedPreviewRequest(s, "POST", wrong+"/control", strings.NewReader(`{"mode":"manual"}`))
				if w.Code != 404 || op.Err() != nil || len(backend.checks) != 0 || desktopSessionInfo(c).Control != old {
					t.Fatal("invalid control checked a Machine or interrupted the current input")
				}
				transfer := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					transfer <- authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(`{"owner":"manual"}`))
				}()
				synctest.Wait()
				if op.Err() == nil || desktopSessionInfo(c).Control.Token != "" {
					t.Fatal("old token or dispatched batch remained live behind Inspect")
				}
				g.receipt <- nil
				check := <-backend.checks
				desktopRejectionBody(t, <-input, 503, v1.CodeOutcomeUnknown)
				deadline, bounded := check.Deadline()
				if !bounded || time.Until(deadline) > 5*time.Second || len(transfer) != 0 || desktopSessionInfo(c).Control.Token != "" {
					t.Fatal("unbounded Machine check or premature grant")
				}
				if fault == "timeout" {
					time.Sleep(5 * time.Second)
					synctest.Wait()
					if check.Err() == nil || len(transfer) != 1 || c.live() {
						t.Error("timed out Machine check kept the session or request live")
					}
				}
				close(backend.resume)
				result := <-transfer
				synctest.Wait()
				if fault != "none" {
					desktopRejectionBody(t, result, 503, v1.CodeOutcomeUnknown)
					if desktopSessionInfo(c).Control.Token != "" || c.live() {
						t.Fatal("failed Machine check left guest control live")
					}
				} else if result.Code != 200 || desktopSessionInfo(c).Control.Token == "" {
					t.Fatalf("confirmed Machine check HTTP %d", result.Code)
				}
			})
		})
	}
}

func TestLegacyGuestExpiresAtPublishedSecond(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newLocalTestServer(t)
		time.Sleep(750 * time.Millisecond)
		c, g, base := admitTokenGuest(t, s)
		state := desktopSessionInfo(c)
		expires, err := time.Parse(time.RFC3339, state.ExpiresAt)
		deadline, ok := c.ctx.Deadline()
		if err != nil || !ok || !expires.Equal(deadline) {
			t.Fatalf("published expiry %q, lease deadline %v", state.ExpiresAt, deadline)
		}
		time.Sleep(time.Until(expires))
		synctest.Wait()
		body := `{"kind":"click","control_token":"` + state.Control.Token + `"}`
		w := authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(body))
		if w.Code != 404 || g.clicks != 0 {
			t.Fatalf("at expiry: HTTP %d, dispatched %d", w.Code, g.clicks)
		}
	})
}
