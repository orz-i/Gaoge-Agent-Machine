package tunnel_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
)

const (
	desktopRoot     = "/v1/machines/local/desktops"
	desktopDiscover = "GET " + desktopRoot + "?include=capabilities"
	desktopCreate   = "POST " + desktopRoot + "/strict"
	desktopShot     = "GET " + desktopRoot + "/s/screenshot"
	desktopAction   = "POST " + desktopRoot + "/s/actions"
	desktopTransfer = "POST " + desktopRoot + "/s/control"
	desktopClose    = "DELETE " + desktopRoot + "/s"
)

type desktopReply func(http.ResponseWriter, *http.Request, []byte)

type desktopStep struct {
	route            string
	body             any
	token, signature string
	replaceBody      []byte // Simulate an intermediary changing the bytes after signing.
	reply            desktopReply
}

// Count both SDK attempts (including attempts on a broken tunnel) and actual
// handler dispatches. The same handler contract runs on both paths.
type desktopLink struct {
	t       *testing.T
	ctx     context.Context
	sdk     *client.Client
	hub     *mockHub
	conn    atomic.Pointer[mockHubConnection]
	steps   []desktopStep
	issued  atomic.Int32
	handled atomic.Int32
}

func desktopPaths(t *testing.T, run func(*testing.T, bool)) {
	t.Helper()
	for _, path := range []string{"direct", "reverse"} {
		t.Run(path, func(t *testing.T) { run(t, path == "reverse") })
	}
}

func newDesktopLink(t *testing.T, reverse bool, steps ...desktopStep) *desktopLink {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	d := &desktopLink{t: t, ctx: ctx, steps: steps}
	t.Cleanup(func() {
		cancel()
		if int(d.issued.Load()) != len(steps) || int(d.handled.Load()) != len(steps) {
			t.Errorf("expected %d requests, SDK issued %d, handler received %d", len(steps), d.issued.Load(), d.handled.Load())
		}
	})
	if reverse {
		d.hub = newMockHub(t)
		startTestTunnel(t, ctx, duplexConfig(d.hub, http.HandlerFunc(d.dispatch)))
		d.conn.Store(d.hub.next(t, ctx))
	}
	d.sdk = newDesktopSDK(t, d.ingress)
	return d
}

func newDesktopSDK(t *testing.T, handler http.HandlerFunc) *client.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	sdk, err := client.New(srv.URL, "sdk-token")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sdk.Close)
	return sdk
}

func (d *desktopLink) ingress(w http.ResponseWriter, r *http.Request) {
	n := int(d.issued.Add(1))
	if n > len(d.steps) || r.Method+" "+r.RequestURI != d.steps[n-1].route {
		d.t.Errorf("unexpected SDK request #%d: %s %s", n, r.Method, r.RequestURI)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !slices.Equal(r.Header.Values("Authorization"), []string{"Bearer sdk-token"}) {
		d.t.Error("missing or ambiguous SDK bearer")
	}
	if d.steps[0].route == desktopDiscover && (r.Proto != "HTTP/1.1" || !r.Close) {
		d.t.Error("negotiated SDK call did not use a fresh HTTP/1.1 connection")
	}
	if replacement := d.steps[n-1].replaceBody; replacement != nil {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			d.t.Error(err)
		}
		r.Body = io.NopCloser(bytes.NewReader(replacement))
		r.ContentLength = int64(len(replacement))
		r.Header.Set("Content-Length", strconv.Itoa(len(replacement)))
	}
	if h := d.conn.Load(); h != nil {
		d.forward(w, r, h, strconv.Itoa(n))
		return
	}
	d.dispatch(w, r)
}

// Bridge only the HTTP edge of the test hub. tunnel.Run handles the real
// WebSocket, framing, body pipes, header rewriting and cancellation.
func (d *desktopLink) forward(w http.ResponseWriter, r *http.Request, h *mockHubConnection, id string) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		d.t.Error(err)
		return
	}
	ch, err := h.sendDesktop(id, r.Method, r.RequestURI, r.Header, body)
	if err != nil {
		d.t.Error(err)
		panic(http.ErrAbortHandler)
	}
	res, err := receiveResponse(r.Context(), ch, h)
	if r.Context().Err() != nil {
		if err := h.control(controlFrame{Type: "req_cancel", StreamID: id}); err != nil {
			d.t.Error(err)
		}
		return
	}
	if err != nil || res.errText != "" {
		panic(http.ErrAbortHandler)
	}
	for key, values := range res.headers {
		w.Header()[key] = values
	}
	w.WriteHeader(res.status)
	if len(res.body) != 0 {
		if _, err := w.Write(res.body); err != nil {
			d.t.Error(err)
		}
	}
	for key, values := range res.trailers {
		w.Header()[key] = values
	}
}

func (h *mockHubConnection) sendDesktop(id, method, path string, headers http.Header, body []byte) (<-chan hubEvent, error) {
	ch, err := h.begin(id, method, path, headers)
	if err != nil {
		return nil, err
	}
	// Force even short JSON messages through multiple binary frames.
	mid := len(body) / 2
	for _, part := range [][]byte{body[:mid], body[mid:]} {
		if err := h.body(id, part); err != nil {
			return nil, err
		}
	}
	return ch, h.control(controlFrame{Type: "req_end", StreamID: id})
}

func (d *desktopLink) dispatch(w http.ResponseWriter, r *http.Request) {
	n := int(d.handled.Add(1))
	if n > len(d.steps) || r.Method+" "+r.URL.RequestURI() != d.steps[n-1].route || r.RequestURI != r.URL.RequestURI() {
		d.t.Errorf("unexpected dispatch #%d: %s %s (%s)", n, r.Method, r.RequestURI, r.URL.RequestURI())
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	step := d.steps[n-1]
	body, err := io.ReadAll(r.Body)
	if err != nil {
		d.t.Error(err)
		return
	}
	var expected []byte
	var digest, contentType string
	if step.body != nil {
		expected, err = json.Marshal(step.body)
		if err != nil {
			d.t.Error(err)
			return
		}
		contentType = "application/json"
		if step.route == desktopCreate {
			digest = v1.DesktopContentDigest(expected)
		}
	}
	if step.replaceBody != nil {
		expected = step.replaceBody
	}
	if !bytes.Equal(body, expected) || step.body != nil && r.ContentLength != int64(len(body)) {
		d.t.Errorf("%s: changed body or length", step.route)
	}
	bearer := "sdk-token"
	if d.hub != nil {
		bearer = strings.Repeat("l", 64)
		if r.Header.Get("Connection") != "" {
			d.t.Error("forwarded hop-by-hop Connection header")
		}
	}
	for key, value := range map[string]string{
		"Authorization": "Bearer " + bearer, "Content-Type": contentType,
		v1.ContentDigestHeader: digest, v1.DesktopControlTokenHeader: step.token,
		desktopauth.AuthorizationHeader: step.signature,
	} {
		var want []string
		if value != "" {
			want = []string{value}
		}
		if !slices.Equal(r.Header.Values(key), want) {
			d.t.Errorf("%s: unexpected %s header", step.route, key)
		}
	}
	step.reply(w, r, body)
}

// Send the LF-delimited example in docs/DESKTOP_ISOLATION.md without going
// through either JSON encoder. The real server has no desktop grants. Only
// an intact request can reach desktop admission and get a 403.
func TestDesktopTunnelServerAdmission(t *testing.T) {
	t.Parallel()
	const body = `{"width":800,"height":600,"require":{"target":"managed","inputPolicy":"isolated",
 "appId":"gam.fixture.editor","observations":["screenshot"],
 "actions":[{"kind":"click","coordSpace":"frame","button":"left"},{"kind":"type"}]}}`
	const digest = "sha-256=:knPG+k6wLFPUfFmYQrdLy7yGcphdJnMWj9eAScbhSL8=:"
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	hub := newMockHub(t)
	startTestTunnel(t, ctx, duplexConfig(hub, newDuplexService(t)))
	h := hub.next(t, ctx)
	bridge := desktopLink{t: t, steps: []desktopStep{{route: desktopDiscover}}}
	bridge.conn.Store(h)
	sdk := newDesktopSDK(t, bridge.ingress)
	created, _, err := sdk.OpenStrictDesktop(ctx, "local", managedRequest())
	var denied *client.APIError
	if created != nil || bridge.issued.Load() != 1 || !errors.As(err, &denied) || denied.Status != http.StatusForbidden {
		t.Fatalf("expected denied discovery only, got %d requests, err=%v", bridge.issued.Load(), err)
	}
	signed := http.Header{"content-digest": {digest}}
	for _, tc := range []struct {
		name, data string
		headers    http.Header
		status     int
	}{
		{"original", body, signed, 403},
		{"empty", "", signed, 400},
		{"missing-require", `{}`, http.Header{"Content-Digest": {v1.DesktopContentDigest([]byte(`{}`))}}, 400},
		{"missing-digest", body, nil, 400},
		{"duplicate-digest", body, http.Header{"Content-Digest": {digest}, "content-digest": {digest}}, 400},
		{"removed-action", strings.Replace(body, `,{"kind":"type"}`, "", 1), signed, 400},
		{"extra-lf", body + "\n", signed, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, err := h.sendDesktop(tc.name, "POST", desktopRoot+"/strict", tc.headers, []byte(tc.data))
			if err != nil {
				t.Fatal(err)
			}
			res, err := receiveResponse(ctx, ch, h)
			if err != nil || res.errText != "" || res.status != tc.status {
				t.Fatalf("server returned %d, transport error %q, err=%v", res.status, res.errText, err)
			}
			want := "invalid_request"
			if tc.status == http.StatusForbidden {
				want = "denied"
			}
			var detail v1.Error
			if err := v1.DecodeDesktopJSON(res.body, &detail); err != nil || detail.Code != want || detail.Delivery != v1.DesktopDeliveryNotDelivered || detail.Retry == nil || *detail.Retry {
				t.Fatalf("unexpected pre-dispatch receipt %s, err=%v", res.body, err)
			}
		})
	}
	ch, err := h.openWS("unavailable", desktopRoot+"/s/screencast")
	if err != nil {
		t.Fatal(err)
	}
	if first := receiveWSEvent(t, ctx, h, ch); first.typeName != "ws_close" || first.ws.Status != websocket.ClosePolicyViolation {
		t.Fatalf("unavailable desktop first event = %+v", first)
	}
	res, err := hubGET(ctx, h, "listing", desktopRoot+"?include=capabilities")
	var deniedDiscovery v1.Error
	if err != nil || res.errText != "" || res.status != http.StatusForbidden || v1.DecodeDesktopJSON(res.body, &deniedDiscovery) != nil || deniedDiscovery.Code != "denied" {
		t.Fatalf("expected denied discovery after refusals, got %d %s, err=%v", res.status, res.body, err)
	}
}
