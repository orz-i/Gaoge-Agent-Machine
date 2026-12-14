package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestStrictDesktopControlInterruptsAction(t *testing.T) {
	f := newStrictFixture(t, "shared")
	f.driver.started = make(chan struct{})
	h, info := f.open(t, "shared")
	shot, err := h.Screenshot(t.Context(), info.Control.Token)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := h.Action(t.Context(), desktopType(info.Control.Token, 1, shot.ObservationID))
		result <- err
	}()
	waitDesktop(t, f.driver.started)
	// The running desktop must remain addressable throughout a different
	// machine's slow startup. The grant cannot depend on releasing startup.
	started, resume := make(chan struct{}), make(chan struct{})
	startup := make(chan error, 1)
	go func() {
		_, err := f.openComputer(desktopHTTP("POST", "/", nil, nil), privateMachine, "desktop", func(c *computerSession) error {
			close(started)
			select {
			case <-resume:
			case <-c.ctx.Done():
			}
			return v1.ErrCapabilityUnavailable
		})
		startup <- err
	}()
	defer func() {
		close(resume)
		if err := <-startup; !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Errorf("second desktop startup: %v", err)
		}
	}()
	waitDesktop(t, started)
	manual := f.transfer(t, h, info.ID, "manual", 1, "")
	if f.driver.stopped.Load() != 1 || f.driver.sent.Load() != 1 {
		t.Fatal("control grant did not wait for quiescence")
	}
	select {
	case err := <-result:
		if !errors.Is(err, client.ErrDesktopOutcomeUnknown) {
			t.Fatalf("interrupted action: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("action was still in flight after token rotation")
	}
	if _, err := h.Screenshot(t.Context(), manual.Token); err != nil {
		t.Fatal(err)
	}
}

func TestStrictDesktopManualDisconnect(t *testing.T) {
	for _, route := range []string{"actions", "screenshot", "write", "flush", "rejection flush", "grant flush", "handback flush", "reclaim flush"} {
		t.Run(route, func(t *testing.T) {
			f := newStrictFixture(t, "shared")
			started := make(chan struct{})
			switch route {
			case "actions":
				f.driver.started = started
			case "screenshot":
				f.driver.readStarted = started
			}
			h, info := f.open(t, "shared")
			base := localDesktops + "/" + info.ID
			var grant v1.DesktopControlResult
			if route != "grant flush" {
				grant = f.transfer(t, h, info.ID, "manual", 1, "")
			}
			switch route {
			case "actions", "screenshot":
				var body []byte
				if route == "actions" {
					frame, err := h.Screenshot(t.Context(), grant.Token)
					if err != nil {
						t.Fatal(err)
					}
					body = desktopJSON(t, desktopType(grant.Token, 2, frame.ObservationID))
				}
				f.disconnect(t, base+"/"+route, body, grant.Token, started)
			case "write", "flush", "rejection flush", "grant flush", "handback flush", "reclaim flush":
				w := &faultResponseWriter{}
				req := desktopHTTP("GET", base+"/screenshot", nil, http.Header{v1.DesktopControlTokenHeader: {grant.Token}})
				switch route {
				case "rejection flush":
					req = desktopHTTP("POST", base+"/actions", desktopJSON(t, desktopType(grant.Token, 2, "stale")), nil)
				case "grant flush":
					signed := http.Header{desktopauth.AuthorizationHeader: {f.sign(t, info.ID, "manual", 1)}}
					req = desktopHTTP("POST", base+"/control", []byte(`{"owner":"manual","expectedEpoch":1}`), signed)
				case "handback flush", "reclaim flush":
					owner := "agent"
					if route == "reclaim flush" {
						owner = "manual"
					}
					signed := http.Header{desktopauth.AuthorizationHeader: {f.sign(t, info.ID, owner, 1)}}
					body := desktopJSON(t, v1.DesktopStrictControl{Owner: owner, ExpectedEpoch: grant.ControlEpoch, ControlToken: grant.Token})
					req = desktopHTTP("POST", base+"/control", body, signed)
				}
				if route == "write" {
					w.writeErr = errors.New("connection gone")
				} else {
					w.flushErr = errors.New("flush failed")
				}
				f.ServeHTTP(w, req)
				if w.writes != 1 {
					t.Fatal("appended a second response on a failed write")
				}
				if (route == "handback flush" || route == "reclaim flush") && !strings.Contains(w.body.String(), `"code":"denied"`) {
					t.Fatal("invalid control signature was not rejected")
				}
				if route == "grant flush" {
					if err := v1.DecodeDesktopJSON(w.body.Bytes(), &grant); err != nil {
						t.Fatal(err)
					}
				}
			}
			state, err := h.Refresh(t.Context())
			if err != nil || state.ControlOwner != "manual" || state.ControlEpoch != 3 || state.Control.Token != "" || !state.ObservationNeeded || f.driver.stopped.Load() != 2 {
				t.Fatalf("disconnect did not leave an unclaimed manual lease: %+v %v, stops=%d", state, err, f.driver.stopped.Load())
			}
			stale := http.Header{v1.DesktopControlTokenHeader: {grant.Token}}
			desktopRejectionBody(t, f.request("GET", base+"/screenshot", nil, stale), 403, "denied")
			newGrant := f.transfer(t, h, info.ID, "manual", 3, "")
			if grant.Token == newGrant.Token {
				t.Fatal("manual reclaim reused disconnected credentials")
			}
			f.transfer(t, h, info.ID, "agent", 4, newGrant.Token)
		})
	}
}

func TestStrictDesktopLateHandbackDisconnect(t *testing.T) {
	f := newStrictFixture(t, "shared")
	h, info := f.open(t, "shared")
	first := f.transfer(t, h, info.ID, "manual", 1, "")
	path := localDesktops + "/" + info.ID + "/control"
	body := desktopJSON(t, v1.DesktopStrictControl{Owner: "agent", ExpectedEpoch: first.ControlEpoch, ControlToken: first.Token})
	// No signature. A successfully delivered denial keeps the current owner.
	checkDesktopNonDelivery(t, f.request("POST", path, body, nil), 403, "denied")
	if _, err := h.Screenshot(t.Context(), first.Token); err != nil {
		t.Fatal(err)
	}
	var next v1.DesktopControlResult
	w := &lateDisconnectWriter{beforeFailure: func() {
		next = f.transfer(t, h, info.ID, "manual", first.ControlEpoch, "")
	}}
	f.ServeHTTP(w, desktopHTTP("POST", path, body, nil))
	if _, err := h.Screenshot(t.Context(), next.Token); err != nil || next.ControlEpoch != 3 || f.driver.stopped.Load() != 2 {
		t.Fatalf("late disconnect touched new lease: %v, epoch=%d, stops=%d", err, next.ControlEpoch, f.driver.stopped.Load())
	}
}

func TestStrictDesktopManualReclaimWatchLifetime(t *testing.T) {
	f := newStrictFixture(t, "shared")
	h, state := f.open(t, "shared")
	first := f.transfer(t, h, state.ID, "manual", 1, "")
	path := localDesktops + "/" + state.ID + "/control"
	reclaim := func(epoch uint64, token string, signedEpoch uint64) *http.Request {
		body := desktopJSON(t, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: epoch, ControlToken: token})
		signed := http.Header{desktopauth.AuthorizationHeader: {f.sign(t, state.ID, "manual", signedEpoch)}}
		return desktopHTTP("POST", path, body, signed)
	}
	for _, req := range []*http.Request{reclaim(2, "", 1), reclaim(2, "wrong", 1), reclaim(1, first.Token, 1)} {
		w := &faultResponseWriter{flushErr: io.ErrClosedPipe}
		f.ServeHTTP(w, req)
		if w.flushes != 1 || f.driver.stopped.Load() != 1 {
			t.Fatal("unrelated failed rejection revoked manual control")
		}
	}
	var next v1.DesktopControlResult
	late := &lateDisconnectWriter{beforeFailure: func() {
		next = f.transfer(t, h, state.ID, "manual", 2, first.Token)
	}}
	f.ServeHTTP(late, reclaim(2, first.Token, 1))
	if _, err := h.Screenshot(t.Context(), next.Token); err != nil || f.driver.stopped.Load() != 2 {
		t.Fatalf("late failed denial affected the next claim: %v", err)
	}
	w := &faultResponseWriter{flushErr: io.ErrClosedPipe}
	f.ServeHTTP(w, reclaim(3, next.Token, 3))
	var grant v1.DesktopControlResult
	if err := v1.DecodeDesktopJSON(w.body.Bytes(), &grant); err != nil || grant.ControlEpoch != 4 {
		t.Fatalf("missing signed manual reclaim: %v", err)
	}
	current, err := h.Refresh(t.Context())
	if err != nil || current.ControlOwner != "manual" || current.ControlEpoch != 5 || f.driver.stopped.Load() != 4 {
		t.Fatalf("lost receipt did not revoke exactly the new grant: epoch=%d, stops=%d, err=%v", current.ControlEpoch, f.driver.stopped.Load(), err)
	}
}

func TestStrictDesktopDeleteRevokesBeforeAdmission(t *testing.T) {
	for _, fail := range []bool{false, true} {
		f := newStrictFixture(t, "shared")
		if fail {
			f.driver.closeErr = errors.New(privateError)
		}
		h, state := f.open(t, "shared")
		base := localDesktops + "/" + state.ID
		if w := f.request("DELETE", base, []byte("invalid"), nil); w.Code != 400 {
			t.Fatalf("malformed delete HTTP %d", w.Code)
		}
		if w := f.request("DELETE", "/v1/machines/"+privateMachine+"/desktops/"+state.ID, nil, nil); w.Code != 404 {
			t.Fatalf("cross-Machine delete HTTP %d", w.Code)
		}
		frame, err := h.Screenshot(t.Context(), state.Control.Token)
		if err != nil {
			t.Fatal(err)
		}
		c := f.computerByID(state.ID)
		other, err := f.openComputer(desktopHTTP("POST", "/", nil, nil), privateMachine, "desktop", func(other *computerSession) error {
			other.desktop = newMockDesktop()
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		// Block admission like a slow unrelated startup. Force background
		// retirement to win so DELETE must use the cached close result.
		deleted := make(chan *httptest.ResponseRecorder, 1)
		func() {
			f.computerAdmission.Lock()
			defer f.computerAdmission.Unlock()
			go func() { deleted <- f.request("DELETE", base, nil, nil) }()
			waitDesktop(t, c.ctx.Done())
			if _, err := h.Action(t.Context(), desktopType(state.Control.Token, 1, frame.ObservationID)); err == nil || f.driver.sent.Load() != 0 {
				t.Fatal("action dispatched after accepted DELETE")
			}
			if !other.live() || f.computerByID(other.info.ID) != other {
				t.Fatal("DELETE affected another Machine")
			}
			f.recordComputerCloseError(f.closeComputerLocked(c))
		}()
		w := <-deleted
		if fail {
			desktopRejectionBody(t, w, 503, v1.CodeOutcomeUnknown)
		} else if w.Code != 204 {
			t.Fatalf("confirmed close HTTP %d", w.Code)
		}
		if f.driver.closes.Load() != 1 || !other.live() || !errors.Is(f.Close(), f.driver.closeErr) {
			t.Fatal("close replayed, closed another session or lost the error")
		}
	}
}

type failingLegacyHost struct {
	*mockDesktopController
	err error
}

func (h *failingLegacyHost) Close() error { return errors.Join(h.mockDesktopController.Close(), h.err) }

func TestDesktopLegacyHostRollbackRetainsCleanupFailure(t *testing.T) {
	f := newStrictFixture(t, "legacy")
	f.driver.closeErr = errors.New(privateError)
	host := &failingLegacyHost{newMockDesktop(), f.driver.closeErr}
	f.newHostDesktop = func(context.Context, machine.HostDesktopOptions) (hostDesktopSurface, error) {
		f.authorize(t, "shared")
		return host, nil
	}
	w := f.request("POST", localDesktops, nil, nil)
	detail := desktopRejectionBody(t, w, 503, v1.CodeOutcomeUnknown)
	var cleanup *machine.DesktopCleanupError
	if detail.Retry == nil || *detail.Retry || host.closed != 1 || !errors.As(f.Close(), &cleanup) || !errors.Is(cleanup, host.err) {
		t.Fatal("rollback lost its failure type or permitted retry")
	}
}

type shortCreationWriter struct{ faultResponseWriter }

func (w *shortCreationWriter) Write(data []byte) (int, error) {
	return w.faultResponseWriter.Write(data[:len(data)/2])
}

func TestStrictDesktopCreationDeliveryFailure(t *testing.T) {
	for _, failure := range []string{"zero", "short", "flush"} {
		t.Run(failure, func(t *testing.T) {
			f := newStrictFixture(t, "shared")
			f.driver.closeErr = errors.New(privateError)
			var opened *machine.StrictDesktopSession
			f.startStrictHostDesktop = func(ctx context.Context, opts machine.StrictDesktopOptions) (*machine.StrictDesktopSession, v1.DesktopSession, error) {
				s, created, err := f.start(ctx, opts)
				opened = s
				return s, created, err
			}
			w := &faultResponseWriter{}
			var dst http.ResponseWriter = w
			cause := io.ErrClosedPipe
			switch failure {
			case "zero":
				w.writeErr = cause
			case "short":
				short := &shortCreationWriter{}
				dst, w, cause = short, &short.faultResponseWriter, io.ErrShortWrite
			case "flush":
				w.flushErr = cause
			}
			body := desktopJSON(t, desktopRequirement("shared"))
			f.ServeHTTP(dst, desktopHTTP("POST", localDesktops+"/strict", body, digestHeaders(body)))
			if len(w.statuses) != 1 || w.statuses[0] != 201 || w.writes != 1 || f.starts.Load() != 1 || opened == nil {
				t.Fatal("failed 201 was retried or did not exercise creation")
			}
			if !errors.Is(opened.Cause(), cause) || len(f.computerSessions("local", "desktop")) != 0 || f.driver.closes.Load() != 1 || !errors.Is(f.Close(), f.driver.closeErr) {
				t.Fatalf("failed creation leaked session or lost transport or cleanup failure: %v", opened.Cause())
			}
		})
	}
}

func TestStrictDesktopLateCreationFailureLeavesReplacement(t *testing.T) {
	f := newStrictFixture(t, "shared", "legacy")
	var replacement *computerSession
	w := &lateDisconnectWriter{beforeFailure: func() {
		first := f.computerSessions("local", "desktop")[0]
		if deleted := f.request("DELETE", localDesktops+"/"+first.info.ID, nil, nil); deleted.Code != 204 {
			t.Fatalf("delete HTTP %d", deleted.Code)
		}
		if opened := f.request("POST", localDesktops, nil, nil); opened.Code != 201 {
			t.Fatalf("replacement HTTP %d", opened.Code)
		}
		replacement = f.computerSessions("local", "desktop")[0]
	}}
	body := desktopJSON(t, desktopRequirement("shared"))
	f.ServeHTTP(w, desktopHTTP("POST", localDesktops+"/strict", body, digestHeaders(body)))
	if replacement == nil || !replacement.live() || f.computerByID(replacement.info.ID) != replacement || f.driver.closes.Load() != 1 {
		t.Fatal("late creation failure closed the replacement or replayed cleanup")
	}
}

func TestStrictDesktopRollbackFailure(t *testing.T) {
	for _, stage := range []string{"binding", "activation", "registration"} {
		t.Run(stage, func(t *testing.T) {
			f := newStrictFixture(t, "shared")
			f.driver.closeErr = errors.New(privateError)
			f.startStrictHostDesktop = func(ctx context.Context, opts machine.StrictDesktopOptions) (*machine.StrictDesktopSession, v1.DesktopSession, error) {
				if stage == "binding" {
					f.driver.binding.Instance = ""
				}
				s, created, err := f.start(ctx, opts)
				if err != nil {
					return nil, created, err
				}
				if stage == "activation" {
					return nil, v1.DesktopSession{}, errors.Join(v1.ErrCapabilityUnavailable, s.Close())
				}
				created.ID = "wrong-session"
				return s, created, nil
			}
			h, state, err := f.api.OpenStrictDesktop(t.Context(), "local", desktopRequirement("shared"))
			var api *client.APIError
			if h != nil || state.Control.Token != "" || !errors.As(err, &api) || !errors.Is(err, client.ErrDesktopOutcomeUnknown) || strings.Contains(err.Error(), privateError) {
				t.Fatalf("unsafe creation receipt: %v", err)
			}
			if api.Status != 503 || api.Detail.Code != v1.CodeOutcomeUnknown || api.Detail.Delivery != "" || api.Detail.Retry == nil || *api.Detail.Retry {
				t.Fatalf("incorrect rollback status: %+v", api)
			}
			if f.starts.Load() != 1 || f.driver.closes.Load() != 1 || len(f.computerSessions("local", "desktop")) != 0 {
				t.Fatal("replayed startup or leaked a session")
			}
			if err := f.Close(); !errors.Is(err, f.driver.closeErr) {
				t.Fatalf("server lost rollback error: %v", err)
			}
		})
	}
}

func (f *strictFixture) disconnect(t *testing.T, path string, body []byte, token string, started <-chan struct{}) {
	t.Helper()
	finished := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		f.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, server.URL+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
	if body == nil {
		req.Header.Set(v1.DesktopControlTokenHeader, token)
	}
	result := make(chan error, 1)
	go func() {
		response, err := server.Client().Do(req)
		if response != nil {
			err = errors.Join(err, response.Body.Close())
		}
		result <- err
	}()
	waitDesktop(t, started)
	cancel()
	waitDesktop(t, finished)
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight request was not canceled: %v", err)
	}
}

func TestStrictDesktopStopFailure(t *testing.T) {
	f := newStrictFixture(t, "shared")
	f.driver.failStop.Store(true)
	h, info := f.open(t, "shared")
	change := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	grant, err := h.Control(t.Context(), change, f.sign(t, info.ID, "manual", 1))
	var e *client.APIError
	if !errors.Is(err, client.ErrDesktopOutcomeUnknown) || !errors.As(err, &e) || e.Status != 503 || e.Detail.Delivery != "" || e.Detail.Retry == nil || *e.Detail.Retry || strings.Contains(err.Error(), "private") || grant.Token != "" {
		t.Fatalf("failed handoff issued authority or leaked a private error: %v", err)
	}
	waitDesktop(t, f.driver.closed)
	if f.driver.stopped.Load() != 1 || len(f.computerSessions("local", "desktop")) != 0 {
		t.Fatal("frozen session remained usable")
	}
}

func TestStrictDesktopLegacyPolicyAndStreams(t *testing.T) {
	for _, revoke := range []string{"idle", "request", "socket"} {
		t.Run(revoke, func(t *testing.T) {
			f := newStrictFixture(t, "legacy")
			w := f.request("POST", localDesktops, nil, nil)
			var info v1.DesktopSession
			if err := json.Unmarshal(w.Body.Bytes(), &info); err != nil || w.Code != 201 || info.Bound != nil || info.Control.Token == "" {
				t.Fatalf("legacy open: %d %v", w.Code, err)
			}
			c := f.computerSessions("local", "desktop")[0]
			base := localDesktops + "/" + info.ID
			change := []byte(`{"owner":"manual","expectedEpoch":1}`)
			checkDesktopNonDelivery(t, f.request("POST", base+"/control", change, nil), 400, "invalid_request")
			checkDesktopNonDelivery(t, f.request("POST", base+"/control", []byte(`{"owner":"manual"}`), http.Header{desktopauth.AuthorizationHeader: {"private-signature"}}), 400, "invalid_request")
			checkDesktopNonDelivery(t, f.request("POST", base+"/actions", desktopJSON(t, desktopType(info.Control.Token, 1, "observation")), nil), 400, "invalid_request")
			if w := f.request("POST", base+"/actions", []byte(`{"kind":"type","text":"legacy"}`), nil); w.Code != 200 {
				t.Fatalf("legacy host action: %d %s", w.Code, w.Body)
			}
			stream := newMemoryPreviewConn(t)
			finished := make(chan error, 1)
			go func() { finished <- f.HandleTunnelWS(stream.ctx, base+"/screencast", nil, stream) }()
			waitDesktop(t, stream.ready)
			readBrowserMessageType(t, stream, "frame")
			f.authorize(t, "read_only")
			switch revoke {
			case "request":
				if w := f.request("POST", base+"/control", []byte(`{"owner":"manual"}`), nil); w.Code != 403 && w.Code != 404 {
					t.Fatalf("legacy handoff allowed after revocation: %d", w.Code)
				}
			case "socket":
				stream.send(t, websocket.TextMessage, []byte(`{"type":"control","owner":"manual"}`))
			}
			waitDesktop(t, c.ctx.Done())
			waitDesktop(t, stream.ctx.Done())
			if err := <-finished; err != nil {
				t.Fatal(err)
			}
			if desktopSessionInfo(c).ControlOwner != "agent" {
				t.Fatal("revoked stream transferred control")
			}
			fresh := newMemoryPreviewConn(t)
			var denial *tunnel.WSCloseError
			if err := f.HandleTunnelWS(fresh.ctx, base+"/screencast", nil, fresh); !errors.As(err, &denial) {
				t.Fatalf("revoked stream reopened: %v", err)
			}
			select {
			case <-fresh.ready:
				t.Fatal("sent Ready after revocation")
			default:
			}
		})
	}
}
