package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const (
	tkEditor   = "gam.fixture.editor"
	idleEditor = "org.python.idle"
)

func desktopRequest(app string) v1.DesktopStrictCreate {
	return v1.DesktopStrictCreate{Width: 800, Height: 600, Require: v1.DesktopProfile{
		Target: "managed", InputPolicy: "isolated", AppID: app, Observations: []string{"screenshot"},
		Actions: []v1.DesktopActionSpec{
			{Kind: "click", CoordSpace: "frame", Button: "left"},
			{Kind: "type"},
			{Kind: "key", Key: "enter"},
			{Kind: "key", Key: "escape"},
		},
	}}
}

type desktopEndpoint struct {
	sdk   *client.Client
	url   string
	token string
	hub   *desktopHub
}

type strictFixture struct {
	desktopTestMachine
	ctx      context.Context
	local    *client.Client
	policy   string
	operator ed25519.PrivateKey
	latency  []time.Duration
}

// These disposable grants are valid only for the test container and its
// immutable content ID. They are not acceptance records for other machines.
func (f *strictFixture) authorize(t *testing.T, legacy bool, apps ...string) {
	t.Helper()
	doc := map[string]any{"version": 1}
	if legacy {
		doc["legacyMachines"] = []string{f.ID}
	}
	if len(apps) > 0 {
		var grants []map[string]any
		for _, app := range apps {
			grants = append(grants, map[string]any{
				"machineId": f.ID, "runtime": "docker", "imageId": f.Image, "workerVersion": "xvfb-1",
				"expiresAt": time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339), "accepted": desktopRequest(app).Require,
			})
		}
		doc["operatorPublicKey"], doc["managed"] = f.operator.Public(), grants
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WritePrivateFile(f.policy, data); err != nil {
		t.Fatal(err)
	}
}

func startDesktopTLS(t *testing.T, binary string, flags []string) *client.Client {
	t.Helper()
	args, token := computerServiceArgs(t)
	dir := privateTempDir(t)
	serverCA, clientCA := makeCA(t, dir, "server-ca"), makeCA(t, dir, "client-ca")
	sc, sk := issue(t, dir, "server", serverCA, true)
	cc, ck := issue(t, dir, "client", clientCA, false)
	args = append(args, "--tls-cert", sc, "--tls-key", sk, "--client-ca", clientCA.path)
	opts := client.RemoteTLS{ServerCAFile: serverCA.path, CertificateFile: cc, PrivateKeyFile: ck}
	p := startServiceWith(t, binary, append(args, flags...), "https", func(base string) (*client.Client, error) {
		return client.NewRemote(base, token, opts)
	})
	return p.client
}

// GAM_STRICT_DESKTOP=1 requires a freshly built GAM_SERVER_BINARY and a
// preloaded GAM_DOCKER_DESKTOP_IMAGE. GAM_DOCKER_HOST selects the engine.
func TestStrictDesktopService(t *testing.T) {
	switch os.Getenv("GAM_STRICT_DESKTOP") {
	case "", "0":
		t.Skip("set GAM_STRICT_DESKTOP=1 for the dedicated Docker desktop acceptance")
	case "1":
	default:
		t.Fatal("GAM_STRICT_DESKTOP must be 0 or 1")
	}
	binary, image := os.Getenv("GAM_SERVER_BINARY"), os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if binary == "" || image == "" {
		t.Fatal("GAM_STRICT_DESKTOP=1 requires GAM_SERVER_BINARY and GAM_DOCKER_DESKTOP_IMAGE")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &strictFixture{ctx: ctx, operator: key, policy: filepath.Join(privateTempDir(t), "desktop.json")}
	f.authorize(t, false)
	args := append(f.dockerArgs(image), "--desktop-policy-file", f.policy)
	p, token, hub := startDesktopConnect(t, binary, args)
	f.local = p.client
	defer func() { f.remove(t, f.local) }()
	f.start(t, ctx, f.local, image)
	t.Logf("dedicated Linux container %s, image %s, worker xvfb-1", f.ID, f.Image)
	direct := desktopEndpoint{sdk: f.local, url: p.url, token: token}
	reverse := hub.edge(t, f.ID)
	f.denied(t, direct)
	f.authorize(t, false, tkEditor, idleEditor)
	for _, path := range []struct {
		name string
		ep   desktopEndpoint
	}{{"direct", direct}, {"reverse", reverse}} {
		if !t.Run(path.name, func(t *testing.T) {
			f.compatibility(t, path.ep)
			f.editors(t, path.ep)
			f.interrupt(t, path.ep)
		}) {
			return
		}
	}
	f.revoke(t, reverse)
	f.authorize(t, false, tkEditor, idleEditor)
	// Stop connect with a live tunneled editor. Reattach serve over mTLS to
	// the same scoped container, without restarting it or reusing credentials.
	previous := f.open(t, reverse, tkEditor)
	p.stop(t)
	f.local = nil
	f.local = startDesktopTLS(t, binary, args)
	f.retired(t, previous.state.ID)
	tls := desktopEndpoint{sdk: f.local}
	if !t.Run("mtls", func(t *testing.T) { f.editors(t, tls) }) {
		return
	}
	current := f.open(t, tls, idleEditor)
	f.memoryPeak(t)
	if err := f.local.StopMachine(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.local.StartMachine(ctx, f.ID); err != nil {
		t.Fatal(err)
	}
	f.retired(t, current.state.ID)
	next := f.open(t, tls, idleEditor)
	// Xvfb may reuse a display number. Credentials and observations must rotate.
	if next.state.ID == current.state.ID || next.state.Control.Token == current.state.Control.Token || next.frame.ObservationID == current.frame.ObservationID {
		t.Fatal("container restart reused the previous session, token or observation")
	}
	next.close(t)
	if n := len(f.latency); n > 0 {
		slices.Sort(f.latency)
		t.Logf("numbered input to changed SDK frame across transports: n=%d p95=%s max=%s", n, f.latency[(95*n-1)/100], f.latency[n-1])
	}
}

func (f *strictFixture) denied(t *testing.T, ep desktopEndpoint) {
	t.Helper()
	d, err := ep.sdk.DiscoverDesktops(f.ctx, f.ID)
	if err != nil || len(d.Capabilities)+len(d.Desktops) != 0 {
		t.Fatalf("revoked policy exposed desktops: %v", err)
	}
	if _, _, err := ep.sdk.OpenStrictDesktop(f.ctx, f.ID, desktopRequest(tkEditor)); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unexpected negotiation without a grant: %v", err)
	}
	_, err = ep.sdk.OpenDesktop(f.ctx, f.ID, v1.DesktopCreate{})
	checkStatus(t, err, 403)
}

func (f *strictFixture) post(t *testing.T, ep desktopEndpoint, suffix string, data []byte, headers http.Header) *http.Response {
	t.Helper()
	url := ep.url + v1.Prefix + "/machines/" + f.ID + "/desktops" + suffix
	req, err := http.NewRequestWithContext(f.ctx, "POST", url, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+ep.token)
	req.Header.Set("Content-Type", "application/json")
	for key, values := range headers {
		req.Header[key] = values
	}
	res, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// Exercise the actual wire rejection even when the SDK would stop locally.
func (f *strictFixture) rejectPost(t *testing.T, ep desktopEndpoint, suffix string, body any, headers http.Header, status int) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	res := f.post(t, ep, suffix, data, headers)
	defer closeTestResource(t, res.Body)
	var detail v1.Error
	if err := json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&detail); err != nil || res.StatusCode != status || detail.Delivery != "not_delivered" || detail.Retry == nil || *detail.Retry {
		t.Fatalf("%s expected HTTP %d not_delivered, got %d %s %s: %v", suffix, status, res.StatusCode, detail.Code, detail.Delivery, err)
	}
}

func (f *strictFixture) compatibility(t *testing.T, ep desktopEndpoint) {
	t.Helper()
	c := ep.sdk
	_, err := c.OpenDesktop(f.ctx, f.ID, v1.DesktopCreate{})
	checkStatus(t, err, 403)
	f.authorize(t, true, tkEditor, idleEditor)
	defer f.authorize(t, false, tkEditor, idleEditor)
	req := desktopRequest(tkEditor)
	f.rejectPost(t, ep, "", req, nil, 400)
	f.rejectPost(t, ep, "/strict", req, nil, 400)
	f.rejectPost(t, ep, "/strict", req, http.Header{v1.ContentDigestHeader: {v1.DesktopContentDigest([]byte("{}"))}}, 400)
	if _, _, err := c.OpenStrictDesktop(f.ctx, f.ID, desktopRequest("not.authorized")); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unlisted app negotiation: %v", err)
	}
	f.reclaimed(t)
	old, err := c.OpenDesktop(f.ctx, f.ID, v1.DesktopCreate{Width: 800, Height: 600})
	if err != nil || old.Control.Token == "" || old.Bound != nil {
		t.Fatalf("legacy open: %v", err)
	}
	a := desktopType("must not reach the legacy editor")
	a.ExpectedEpoch, a.ObservationID, a.ControlToken = 1, "foreign", old.Control.Token
	f.rejectPost(t, ep, "/"+old.ID+"/actions", a, nil, 400)
	control := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	f.rejectPost(t, ep, "/"+old.ID+"/control", control, nil, 400)
	for _, a := range []v1.DesktopAction{{Kind: "click", X: 80, Y: 80}, {Kind: "type", Text: "legacy"}, {Kind: "click", X: 60, Y: 24}} {
		a.ControlToken = old.Control.Token
		if err := c.DesktopAction(f.ctx, f.ID, old.ID, a); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.saved(t); got != "legacy" {
		t.Fatalf("unexpected legacy draft: %q", got)
	}
	if err := c.CloseDesktop(f.ctx, f.ID, old.ID); err != nil {
		t.Fatal(err)
	}
	f.reclaimed(t)
}

func (f *strictFixture) revoke(t *testing.T, ep desktopEndpoint) {
	t.Helper()
	s := f.open(t, ep, tkEditor)
	a := s.prepare(desktopType("revoked"))
	f.authorize(t, false)
	// No request should be needed to trigger revocation and worker teardown.
	start := time.Now()
	f.reclaimed(t)
	t.Logf("idle revocation to observed guest cleanup: %s", time.Since(start))
	_, err := s.handle.Action(f.ctx, a)
	checkStatus(t, err, 404)
	f.denied(t, ep)
}

func (f *strictFixture) retired(t *testing.T, sid string) {
	t.Helper()
	_, err := f.local.DesktopScreenshot(f.ctx, f.ID, sid)
	checkStatus(t, err, 404)
	list, err := f.local.ListDesktops(f.ctx, f.ID)
	if err != nil || len(list) != 0 {
		t.Fatalf("retired desktop still listed: %v", err)
	}
	f.reclaimed(t)
}

func (f *strictFixture) editors(t *testing.T, ep desktopEndpoint) {
	t.Helper()
	for _, app := range []string{tkEditor, idleEditor} {
		if !t.Run(app, func(t *testing.T) {
			s := f.open(t, ep, app)
			s.edit(t)
			s.close(t)
		}) {
			t.FailNow()
		}
	}
}

type strictEditor struct {
	*strictFixture
	ep     desktopEndpoint
	handle *client.StrictDesktop
	state  v1.DesktopSession
	frame  v1.DesktopScreenshotResult
}

func (f *strictFixture) open(t *testing.T, ep desktopEndpoint, app string) *strictEditor {
	t.Helper()
	start := time.Now()
	req := desktopRequest(app)
	h, state, err := ep.sdk.OpenStrictDesktop(f.ctx, f.ID, req)
	if err != nil || state.Bound == nil || !req.Require.Covers(*state.Bound) || !state.Bound.Covers(req.Require) {
		t.Fatalf("open %s: %v", app, err)
	}
	s := &strictEditor{strictFixture: f, ep: ep, handle: h, state: state}
	s.observe(t)
	t.Logf("%s discovery through first validated PNG: %s", app, time.Since(start))
	return s
}

func (s *strictEditor) close(t *testing.T) {
	t.Helper()
	if err := s.handle.Close(s.ctx); err != nil {
		t.Fatal(err)
	}
	s.retired(t, s.state.ID)
}

func (s *strictEditor) observe(t *testing.T) {
	t.Helper()
	frame, err := s.handle.Screenshot(s.ctx, s.state.Control.Token)
	if err != nil || frame.ObservationID == "" || frame.ObservationID == s.frame.ObservationID || frame.DisplayID != s.state.DisplayID {
		t.Fatalf("invalid full frame or observation: %v", err)
	}
	checkPNG(t, frame.PNG, 800, 600)
	s.frame = frame
}

func desktopType(text string) v1.DesktopStrictAction {
	return v1.DesktopStrictAction{Kind: "type", Text: &text}
}

func desktopClick(x, y int) v1.DesktopStrictAction {
	return v1.DesktopStrictAction{Kind: "click", CoordSpace: "frame", Button: "left", X: &x, Y: &y}
}

func (s *strictEditor) prepare(a v1.DesktopStrictAction) v1.DesktopStrictAction {
	a.ExpectedEpoch, a.ControlToken, a.ObservationID = s.state.ControlEpoch, s.state.Control.Token, s.frame.ObservationID
	return a
}

func (s *strictEditor) act(t *testing.T, a v1.DesktopStrictAction, delivery string) {
	t.Helper()
	before := s.frame.PNG
	start := time.Now()
	result, err := s.handle.Action(s.ctx, s.prepare(a))
	if delivery == "not_delivered" {
		var api *client.APIError
		if !errors.As(err, &api) || api.Detail.Delivery != delivery || api.Detail.Retry == nil || *api.Detail.Retry {
			t.Fatalf("expected rejected %s behind popup: %v", a.Kind, err)
		}
	} else if err != nil || result.Delivery != delivery || result.Retry == nil || *result.Retry {
		t.Fatalf("%s delivery %q, expected %q: %v", a.Kind, result.Delivery, delivery, err)
	}
	s.observe(t)
	if a.Kind == "type" && delivery == "verified" {
		if bytes.Equal(before, s.frame.PNG) {
			t.Fatal("numbered input did not change the frame")
		}
		s.latency = append(s.latency, time.Since(start))
	}
}

func (s *strictEditor) signature(t *testing.T, owner string, epoch uint64) string {
	t.Helper()
	sig, err := client.SignDesktopControl(s.operator, s.ID, s.state.ID, owner, epoch)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func (s *strictEditor) transfer(t *testing.T, owner string) time.Duration {
	t.Helper()
	control := v1.DesktopStrictControl{Owner: owner, ExpectedEpoch: s.state.ControlEpoch}
	if owner == "agent" {
		control.ControlToken = s.state.Control.Token
	}
	sig := s.signature(t, owner, control.ExpectedEpoch)
	start := time.Now()
	grant, err := s.handle.Control(s.ctx, control, sig)
	elapsed := time.Since(start)
	if err != nil || grant.ControlOwner != owner || grant.ControlEpoch != control.ExpectedEpoch+1 || !grant.ObservationNeeded || grant.Token == "" || grant.Token == s.state.Control.Token {
		t.Fatalf("signed transfer to %s: %v", owner, err)
	}
	stale := s.prepare(desktopType("stale"))
	s.state.Control = v1.DesktopControl{Mode: owner, Token: grant.Token}
	s.state.ControlOwner, s.state.ControlEpoch = owner, grant.ControlEpoch
	if s.ep.url != "" {
		path := "/" + s.state.ID
		s.rejectPost(t, s.ep, path+"/actions", stale, nil, 403)
		s.rejectPost(t, s.ep, path+"/actions", s.prepare(desktopType("unobserved")), nil, 409)
		s.rejectPost(t, s.ep, path+"/control", control, http.Header{desktopauth.AuthorizationHeader: {sig}}, 403)
	}
	s.observe(t)
	return elapsed
}

func (s *strictEditor) edit(t *testing.T) {
	t.Helper()
	c, id := s.ep.sdk, s.state.ID
	plain, err := s.local.ListDesktops(s.ctx, s.ID)
	if err != nil || len(plain) != 1 || plain[0].ID != id || plain[0].Control.Token != "" || plain[0].Bound != nil {
		t.Fatalf("unexpected ordinary listing: %v", err)
	}
	expanded, err := c.DiscoverDesktops(s.ctx, s.ID)
	if err != nil || len(expanded.Desktops) != 1 || expanded.Desktops[0].ID != id || expanded.Desktops[0].Control.Token != "" || expanded.Desktops[0].Bound == nil {
		t.Fatalf("unexpected negotiated listing: %v", err)
	}
	checkStatus(t, c.DesktopAction(s.ctx, s.ID, id, v1.DesktopAction{Kind: "type", Text: "legacy", ControlToken: s.state.Control.Token}), 400)
	_, err = c.TransferDesktopControl(s.ctx, s.ID, id, "manual")
	checkStatus(t, err, 400)
	claim := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: s.state.ControlEpoch}
	if s.ep.url != "" {
		s.rejectScreencast(t)
		s.rejectPost(t, s.ep, "/"+id+"/control", claim, nil, 403)
	}
	_, err = s.handle.Control(s.ctx, claim, s.signature(t, "manual", claim.ExpectedEpoch+1))
	checkStatus(t, err, 403)
	s.observe(t)
	s.act(t, desktopClick(80, 80), "unverified")
	var want strings.Builder
	for i := 1; i <= 4; i++ {
		line := fmt.Sprintf("[%03d] Agent 编号%03d 你好，GAM!\n", i, i)
		a := desktopType(line)
		used := s.prepare(a)
		s.act(t, a, "verified")
		want.WriteString(line)
		if i == 1 && s.ep.url != "" {
			s.rejectPost(t, s.ep, "/"+id+"/actions", used, nil, 409)
		}
	}
	before := s.frame.PNG
	s.act(t, desktopClick(180, 24), "unverified")
	if bytes.Equal(before, s.frame.PNG) {
		t.Fatal("About popup did not change the frame")
	}
	s.act(t, desktopType("wrong window"), "not_delivered")
	s.act(t, desktopClick(60, 24), "not_delivered")
	s.act(t, v1.DesktopStrictAction{Kind: "key", Key: "escape"}, "unverified")
	s.transfer(t, "manual")
	if s.ep.url != "" {
		bad := v1.DesktopStrictControl{Owner: "agent", ExpectedEpoch: s.state.ControlEpoch, ControlToken: rand.Text()}
		sig := s.signature(t, bad.Owner, bad.ExpectedEpoch)
		s.rejectPost(t, s.ep, "/"+id+"/control", bad, http.Header{desktopauth.AuthorizationHeader: {sig}}, 403)
	}
	manual := "[005] Manual 手动接管"
	s.act(t, desktopType(manual), "verified")
	s.act(t, v1.DesktopStrictAction{Kind: "key", Key: "enter"}, "unverified")
	s.transfer(t, "agent")
	agent := "[006] Agent 交还"
	s.act(t, desktopType(agent), "verified")
	want.WriteString(manual + "\n" + agent)
	if hub := s.ep.hub; hub != nil {
		// Lose only the HTTP reply at the Hub edge, after a real guest commit.
		line := "\n[007] No replay 禁止重放"
		count := hub.actions.Load()
		hub.dropAction.Store(true)
		_, err := s.handle.Action(s.ctx, s.prepare(desktopType(line)))
		checkDesktopUnknown(t, err)
		if hub.dropAction.Load() || hub.actions.Load() != count+1 {
			t.Fatal("lost action response was replayed or never dispatched")
		}
		s.observe(t)
		want.WriteString(line)
	}
	s.act(t, desktopClick(60, 24), "verified")
	if got := s.saved(t); got != want.String() {
		t.Fatalf("saved UTF-8 bytes differ: got %q, want %q", got, want.String())
	}
	t.Logf("exact draft readback: %d bytes", want.Len())
}

func checkDesktopUnknown(t *testing.T, err error) {
	t.Helper()
	var api *client.APIError
	if !errors.Is(err, client.ErrDesktopOutcomeUnknown) || !errors.As(err, &api) || api.Status != 503 || api.Detail.Code != v1.CodeOutcomeUnknown || api.Detail.Retry == nil || *api.Detail.Retry {
		t.Fatalf("expected non-retryable outcome_unknown: %v", err)
	}
}
