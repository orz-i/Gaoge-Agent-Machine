package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const (
	localDesktops  = "/v1/machines/local/desktops"
	privateMachine = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	privateImage   = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	privateWorker  = "test-worker.1"
	privateError   = "private-data /secret/path/desktop.private"
)

func desktopRequirement(policy string) v1.DesktopStrictCreate {
	p := v1.DesktopProfile{Target: "interactive", InputPolicy: policy, Observations: []string{"screenshot"}, Actions: []v1.DesktopActionSpec{{Kind: "type"}}}
	switch policy {
	case "isolated":
		p.Target, p.AppID = "managed", "gam.fixture.editor"
		return v1.DesktopStrictCreate{Width: 320, Height: 240, Require: p}
	case "targeted":
		p.Observations = []string{"windows", "tree"}
		p.Actions = []v1.DesktopActionSpec{{Kind: "set_value", Mode: "accessibility"}}
	case "read_only":
		p.Observations = []string{"windows", "tree"}
		p.Actions = []v1.DesktopActionSpec{}
	}
	return v1.DesktopStrictCreate{DisplayID: "display-1", Require: p}
}

func desktopType(token string, epoch uint64, id string) v1.DesktopStrictAction {
	return v1.DesktopStrictAction{Kind: "type", Text: new("中文"), ControlToken: token, ExpectedEpoch: epoch, ObservationID: id}
}

type strictTestDriver struct {
	binding                                   machine.StrictDesktopBinding
	done                                      chan struct{}
	closed                                    chan struct{}
	shots, trees, sent, stopped, closes       atomic.Int32
	beforeSend, afterSend, failTree, failStop atomic.Bool
	replaced                                  atomic.Bool
	bindingFailure                            func(machine.StrictDesktopTarget) error
	closeErr                                  error
	verifies                                  bool
	started                                   chan struct{}
	readStarted                               chan struct{}
	actions                                   chan v1.DesktopStrictAction
}

func (d *strictTestDriver) Binding(ctx context.Context, target machine.StrictDesktopTarget) (machine.StrictDesktopBinding, error) {
	if d.bindingFailure != nil {
		if err := d.bindingFailure(target); err != nil {
			return machine.StrictDesktopBinding{}, err
		}
	}
	b := d.binding
	if d.replaced.Load() {
		b.Instance = "replacement"
	}
	return b, ctx.Err()
}

func (d *strictTestDriver) Screenshot(ctx context.Context) (v1.DesktopScreenshotResult, error) {
	d.shots.Add(1)
	if d.readStarted != nil {
		close(d.readStarted)
		<-ctx.Done()
		return v1.DesktopScreenshotResult{}, ctx.Err()
	}
	b := d.binding.Display
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, b.Width, b.Height))); err != nil {
		return v1.DesktopScreenshotResult{}, err
	}
	return v1.DesktopScreenshotResult{DisplayID: b.ID, Width: b.Width, Height: b.Height, DisplayWidth: b.Width, DisplayHeight: b.Height, ScaleFactor: b.ScaleFactor, PNG: buf.Bytes()}, nil
}

func (d *strictTestDriver) Snapshot(ctx context.Context, q v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	b := d.binding.Display
	state := v1.DesktopSnapshot{
		DisplayID: b.ID, Displays: []v1.DesktopDisplay{b}, Width: b.Width, Height: b.Height,
		Windows: []v1.DesktopWindow{{ID: "w:1", DisplayID: b.ID, PID: 42}}, ElementsWindowID: q.WindowID,
	}
	if q.IncludeTree {
		d.trees.Add(1)
		if d.failTree.Load() {
			return state, errors.New(privateError)
		}
		state.Elements = []v1.DesktopUIElement{{WindowID: q.WindowID, Ref: "native", Role: "textbox", Enabled: true, Actions: []string{"set_value"}}}
	}
	return state, ctx.Err()
}

func (d *strictTestDriver) Execute(ctx context.Context, action v1.DesktopStrictAction, dispatch machine.StrictDesktopDispatch) (machine.StrictDesktopReceipt, error) {
	var receipt machine.StrictDesktopReceipt
	if d.beforeSend.Load() {
		return receipt, errors.New(privateError)
	}
	if err := dispatch(func() error {
		d.sent.Add(1)
		d.actions <- action
		return nil
	}); err != nil {
		return receipt, err
	}
	if d.started != nil {
		close(d.started)
		<-ctx.Done()
		return receipt, ctx.Err()
	}
	if d.afterSend.Load() {
		return receipt, errors.New(privateError)
	}
	receipt.EffectReadBack = d.verifies
	return receipt, nil
}

func (d *strictTestDriver) Stop(ctx context.Context) error {
	d.stopped.Add(1)
	if d.failStop.Load() {
		return errors.New(privateError)
	}
	return ctx.Err()
}

func (d *strictTestDriver) Done() <-chan struct{} { return d.done }

func (d *strictTestDriver) Close() error {
	if d.closes.Add(1) == 1 {
		close(d.closed)
	}
	return d.closeErr
}

type strictFixture struct {
	*Server
	api                                         *client.Client
	url, file                                   string
	key                                         ed25519.PrivateKey
	driver                                      *strictTestDriver
	offers                                      []v1.DesktopProfile
	queries, starts, legacyChecks, legacyStarts atomic.Int32
}

func newStrictFixture(t *testing.T, policies ...string) *strictFixture {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &strictFixture{key: key, driver: &strictTestDriver{
		done: make(chan struct{}), closed: make(chan struct{}), actions: make(chan v1.DesktopStrictAction, 16),
	}}
	f.driver.binding = machine.StrictDesktopBinding{
		MachineID: "local", Instance: "live", View: "one",
		Display: v1.DesktopDisplay{ID: "display-1", X: -320, Width: 320, Height: 240, DPI: 144, ScaleFactor: 1.5},
	}
	for _, purpose := range []string{"shared", "read_only", "targeted"} {
		f.offers = append(f.offers, desktopRequirement(purpose).Require)
	}
	if len(policies) != 0 {
		f.file = filepath.Join(t.TempDir(), "private", "desktop.json")
		f.authorize(t, policies...)
	}
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f.Server, err = New(Config{Token: strings.Repeat("t", 32), Workspace: t.TempDir(), StateDir: filepath.Join(t.TempDir(), "state"), WorkerPath: worker, AllowHostDesktop: true, DesktopPolicyFile: f.file})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); !errors.Is(err, f.driver.closeErr) {
			t.Errorf("server cleanup error = %v, expected %v", err, f.driver.closeErr)
		}
	})
	f.hostDesktopReady = func() bool { f.legacyChecks.Add(1); return true }
	f.newHostDesktop = func(context.Context, machine.HostDesktopOptions) (hostDesktopSurface, error) {
		f.legacyStarts.Add(1)
		return newMockDesktop(), nil
	}
	f.discoverHostDesktops = func(ctx context.Context, allowed func(string) bool) (v1.DesktopDiscovery, error) {
		f.queries.Add(1)
		if !allowed("shared") && !allowed("targeted") && !allowed("read_only") {
			return v1.DesktopDiscovery{}, errors.New("queried host without a purpose")
		}
		// Even an overbroad driver response must be filtered by the server.
		return v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: f.offers, Displays: []v1.DesktopDisplay{f.driver.binding.Display}}, ctx.Err()
	}
	f.startStrictHostDesktop = f.start
	httpServer := httptest.NewServer(f.Server)
	t.Cleanup(httpServer.Close)
	f.url = httpServer.URL
	f.api, err = client.New(f.url, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *strictFixture) start(ctx context.Context, opts machine.StrictDesktopOptions) (*machine.StrictDesktopSession, v1.DesktopSession, error) {
	f.starts.Add(1)
	f.driver.binding.Bound = opts.Request.Require
	return machine.NewStrictDesktopSession(ctx, opts, f.driver)
}

func (f *strictFixture) authorize(t *testing.T, purposes ...string) {
	t.Helper()
	doc := map[string]any{"version": 1, "operatorPublicKey": base64.StdEncoding.EncodeToString(f.key[ed25519.SeedSize:])}
	var interactive []string
	for _, purpose := range purposes {
		switch purpose {
		case "legacy":
			doc["legacyMachines"] = []string{"local"}
		case "isolated":
			doc["managed"] = []any{map[string]any{
				"machineId": privateMachine, "runtime": "docker", "imageId": privateImage, "workerVersion": privateWorker,
				"expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "accepted": desktopRequirement(purpose).Require,
			}}
		default:
			interactive = append(interactive, purpose)
		}
	}
	if len(interactive) != 0 {
		doc["interactive"] = interactive
	}
	if err := platform.WritePrivateFile(f.file, desktopJSON(t, doc)); err != nil {
		t.Fatal(err)
	}
}

func desktopJSON(t *testing.T, body any) []byte {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (f *strictFixture) open(t *testing.T, policy string) (*client.StrictDesktop, v1.DesktopSession) {
	t.Helper()
	mid := "local"
	if policy == "isolated" {
		mid = privateMachine
	}
	h, info, err := f.api.OpenStrictDesktop(t.Context(), mid, desktopRequirement(policy))
	if err != nil || h == nil || info.Bound == nil || info.Bound.InputPolicy != policy {
		t.Fatalf("open %s: %v", policy, err)
	}
	return h, info
}

func (f *strictFixture) sign(t *testing.T, sid, owner string, epoch uint64) string {
	t.Helper()
	signature, err := client.SignDesktopControl(f.key, "local", sid, owner, epoch)
	if err != nil {
		t.Fatal(err)
	}
	return signature
}

func desktopHTTP(method, path string, body []byte, headers http.Header) *http.Request {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
	for key, values := range headers {
		for _, value := range values {
			r.Header.Add(key, value)
		}
	}
	return r
}

func (f *strictFixture) request(method, path string, body []byte, headers http.Header) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.ServeHTTP(w, desktopHTTP(method, path, body, headers))
	return w
}

func desktopRejectionBody(t *testing.T, w *httptest.ResponseRecorder, status int, code string) v1.Error {
	t.Helper()
	var e v1.Error
	if err := v1.DecodeDesktopJSON(w.Body.Bytes(), &e); err != nil || w.Code != status || e.Code != code || strings.Contains(e.Message, "private") {
		t.Fatalf("expected %d %s, got %d %q (%v)", status, code, w.Code, w.Body, err)
	}
	return e
}

func checkDesktopNonDelivery(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	e := desktopRejectionBody(t, w, status, code)
	if e.Delivery != v1.DesktopDeliveryNotDelivered || e.Retry == nil || *e.Retry {
		t.Fatalf("missing non-delivery receipt: %s", w.Body)
	}
}

func (f *strictFixture) rejectSockets(t *testing.T, path string) {
	t.Helper()
	path += "/screencast"
	conn, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.url, "http")+path, http.Header{"Authorization": {"Bearer " + strings.Repeat("t", 32)}})
	if response != nil {
		defer closeServerTestResource(t, response.Body)
	}
	if conn != nil {
		defer closeServerTestResource(t, conn)
	}
	if conn != nil || !errors.Is(err, websocket.ErrBadHandshake) || response == nil || response.StatusCode != http.StatusConflict {
		t.Fatalf("direct WS: %v, %v", response, err)
	}
	stream := newMemoryPreviewConn(t)
	var failure *tunnel.WSCloseError
	if err := f.HandleTunnelWS(stream.ctx, path, nil, stream); !errors.As(err, &failure) || failure.Status != websocket.ClosePolicyViolation {
		t.Fatalf("tunnel WS: %v", err)
	}
	select {
	case <-stream.ready:
		t.Fatal("negotiated desktop signaled Ready")
	default:
	}
}
