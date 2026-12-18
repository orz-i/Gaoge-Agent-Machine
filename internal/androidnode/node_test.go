package androidnode

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/android"
)

const (
	testMachineID   = "android-1111111111111111111111111111111111111111111111111111111111111111"
	testWorkerSHA   = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	testAuthToken   = "3333333333333333333333333333333333333333333333333333333333333333"
	testServerToken = "4444444444444444444444444444444444444444444444444444444444444444"
	testFingerprint = "google/panther/panther:15/AP3A.241005.015/123456:user/release-keys"
	testUID         = 10234
)

func testIdentity() Identity {
	return Identity{
		MachineID:        testMachineID,
		SerialSuffix:     "...abcd",
		Model:            "Pixel 7",
		OSVersion:        "15",
		SDKInt:           35,
		Arch:             "arm64",
		BuildFingerprint: testFingerprint,
		SecurityPatch:    "2026-11-05",
		BootID:           "boot-uuid-1234",
		WorkerVersion:    WorkerVersion,
		WorkerSHA256:     testWorkerSHA,
		UID:              testUID,
	}
}

func testDataDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "gam")
}

func testConfig(t *testing.T, addr string) Config {
	t.Helper()
	return Config{
		DataDir:           testDataDir(t),
		Identity:          testIdentity(),
		SocketNetwork:     "tcp",
		SocketAddress:     addr,
		AuthToken:         testAuthToken,
		AllowInsecureHTTP: true,
		Readiness: Readiness{
			AccessibilityReady: true,
			CanScreenshot:      true,
			DisplayWidth:       1080,
			DisplayHeight:      2400,
			DisplayDPI:         420,
			DisplayRotation:    0,
		},
	}
}

func TestConfigAndIdentityValidation(t *testing.T) {
	t.Parallel()
	base := testConfig(t, "127.0.0.1:4321")
	base.Identity.WorkerVersion = ""
	base.SocketNetwork = ""
	base.SocketAddress = filepath.Join(base.DataDir, "b.sock")
	if err := base.Validate(); err != nil {
		t.Fatalf("expected valid default config, got %v", err)
	}
	if base.Identity.WorkerVersion != WorkerVersion {
		t.Fatalf("WorkerVersion default = %q, want %q", base.Identity.WorkerVersion, WorkerVersion)
	}
	if base.SocketNetwork != "unix" {
		t.Fatalf("SocketNetwork default = %q, want unix", base.SocketNetwork)
	}

	loopback := testConfig(t, "[::1]:9999")
	if err := loopback.Validate(); err != nil {
		t.Fatalf("expected IPv6 loopback tcp config to pass, got %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Config)
	}{
		{"bad machineId", func(c *Config) { c.Identity.MachineID = "android-short" }},
		{"bad workerSha256", func(c *Config) { c.Identity.WorkerSHA256 = "sha256:ZZZZ" }},
		{"negative uid", func(c *Config) { c.Identity.UID = -1 }},
		{"empty dataDir", func(c *Config) { c.DataDir = "" }},
		{"relative dataDir", func(c *Config) { c.DataDir = "relative/path" }},
		{"control char dataDir", func(c *Config) { c.DataDir += "\n" }},
		{"unsupported socketNetwork", func(c *Config) { c.SocketNetwork = "udp" }},
		{"empty socketAddress", func(c *Config) { c.SocketAddress = "" }},
		{"non-loopback tcp IP", func(c *Config) { c.SocketAddress = "10.0.0.1:8080" }},
		{"hostname tcp", func(c *Config) { c.SocketAddress = "localhost:8080" }},
		{"bad authToken length", func(c *Config) { c.AuthToken = "abcd" }},
		{"uppercase authToken", func(c *Config) { c.AuthToken = strings.Repeat("A", 64) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t, "127.0.0.1:8080")
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}

	sanitized := sanitizeError(errors.New("failed auth="+testAuthToken+" Authorization: Bearer secret-bearer tunnelToken=tok123"), testAuthToken)
	for _, leaked := range []string{testAuthToken, "secret-bearer", "tok123"} {
		if strings.Contains(sanitized, leaked) {
			t.Fatalf("sanitizeError leaked %q in %q", leaked, sanitized)
		}
	}
}

func TestSavePolicyAndTemplate(t *testing.T) {
	t.Parallel()
	dir := testDataDir(t)
	initial, err := ReadPolicy(dir)
	if err != nil {
		t.Fatalf("ReadPolicy initial: %v", err)
	}
	if initial != defaultPolicyContent {
		t.Fatalf("initial policy = %q, want %q", initial, defaultPolicyContent)
	}

	tmpl, err := PolicyTemplate(testIdentity())
	if err != nil {
		t.Fatalf("PolicyTemplate: %v", err)
	}
	grants, err := SavePolicy(dir, tmpl)
	if err != nil {
		t.Fatalf("SavePolicy valid template: %v", err)
	}
	if grants != 1 {
		t.Fatalf("grants = %d, want 1", grants)
	}
	if runtime.GOOS != "windows" {
		info, statErr := os.Stat(PolicyPath(dir))
		if statErr != nil {
			t.Fatalf("stat policy: %v", statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("policy mode = %o, want 600", info.Mode().Perm())
		}
	}

	if _, err := SavePolicy(dir, `{"version":999,"devices":[]}`); err == nil {
		t.Fatal("expected SavePolicy to reject invalid version")
	}
	if _, err := SavePolicy(dir, `{invalid json`); err == nil {
		t.Fatal("expected SavePolicy to reject malformed JSON")
	}
	after, err := ReadPolicy(dir)
	if err != nil {
		t.Fatalf("ReadPolicy after failure: %v", err)
	}
	if after != tmpl {
		t.Fatalf("invalid SavePolicy modified existing policy")
	}
	if _, err := os.Stat(PolicyPath(dir) + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected temporary policy file to be removed, err=%v", err)
	}
}

func TestPairAndCredentials(t *testing.T) {
	t.Parallel()
	const pairToken = "one-time-pair-secret-token"
	const tunnelToken = "issued-tunnel-secret-token"
	var received struct {
		PairingToken string                  `json:"pairingToken"`
		Name         string                  `json:"name"`
		Backends     []string                `json:"backends"`
		OS           string                  `json:"os"`
		Arch         string                  `json:"arch"`
		Machines     []tunnel.PairingMachine `json:"machines"`
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/machines/tunnel/pair" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(`{"data":{"nodePublicID":"node-pub-1","tunnelToken":"` + tunnelToken + `","tunnelPath":"/api/v1/tunnel/ws"}}`)); err != nil {
			t.Errorf("write pair response: %v", err)
		}
	}))
	defer ts.Close()

	dir := testDataDir(t)
	idJSON, err := json.Marshal(testIdentity())
	if err != nil {
		t.Fatal(err)
	}
	rawResp := HandlePair(dir, ts.URL, pairToken, "My Pixel", true, string(idJSON))
	if strings.Contains(rawResp, tunnelToken) || strings.Contains(rawResp, pairToken) {
		t.Fatalf("HandlePair leaked token in response: %s", rawResp)
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			ServerURL    string `json:"serverUrl"`
			NodePublicID string `json:"nodePublicId"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(rawResp), &env); err != nil {
		t.Fatalf("unmarshal HandlePair response: %v", err)
	}
	if !env.OK || env.Data.ServerURL != ts.URL || env.Data.NodePublicID != "node-pub-1" {
		t.Fatalf("unexpected HandlePair envelope: %+v", env)
	}
	if received.PairingToken != pairToken || !slices.Equal(received.Backends, []string{"android"}) || received.OS != "android" || len(received.Machines) != 1 || received.Machines[0].ID != testMachineID {
		t.Fatalf("unexpected pairing request: %+v", received)
	}

	paired, serverURL, nodePublicID := LoadCredentialsSummary(dir)
	if !paired || serverURL != ts.URL || nodePublicID != "node-pub-1" {
		t.Fatalf("unexpected credentials summary: paired=%v url=%q id=%q", paired, serverURL, nodePublicID)
	}
	if _, err := os.Stat(CredentialsPath(dir)); err != nil {
		t.Fatalf("expected credentials file: %v", err)
	}
	if err := ClearCredentials(dir); err != nil {
		t.Fatalf("ClearCredentials: %v", err)
	}
	if err := ClearCredentials(dir); err != nil {
		t.Fatalf("second ClearCredentials should succeed: %v", err)
	}
	if paired, _, _ := LoadCredentialsSummary(dir); paired {
		t.Fatal("expected credentials to be cleared")
	}
}

func startFakeAgentServer(t *testing.T, authToken string, uid int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			t.Errorf("close fake agent listener: %v", closeErr)
		}
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			wg.Add(1)
			go func(c net.Conn) {
				defer wg.Done()
				defer func() {
					if closeErr := c.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
						t.Errorf("close fake agent conn: %v", closeErr)
					}
				}()
				serveFakeAgentConn(c, authToken, uid)
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func readTestFrame(r io.Reader) (map[string]any, error) {
	var prefix [4]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil {
		return nil, err
	}
	buf := make([]byte, binary.BigEndian.Uint32(prefix[:]))
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	var header map[string]any
	if err := json.Unmarshal(buf, &header); err != nil {
		return nil, err
	}
	return header, nil
}

func writeTestFrame(w io.Writer, header map[string]any) error {
	data, err := json.Marshal(header)
	if err != nil {
		return err
	}
	var prefix [4]byte
	binary.BigEndian.PutUint32(prefix[:], uint32(len(data)))
	if _, err := w.Write(prefix[:]); err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func serveFakeAgentConn(conn net.Conn, authToken string, uid int) {
	display := map[string]any{
		"id":          "0",
		"name":        "Built-in Screen",
		"primary":     true,
		"width":       1080,
		"height":      2400,
		"rotation":    0,
		"dpi":         420,
		"scaleFactor": 2.625,
	}
	for {
		req, err := readTestFrame(conn)
		if err != nil {
			return
		}
		op, ok := req["op"].(string)
		if !ok {
			return
		}
		var resp map[string]any
		switch op {
		case "hello":
			token, ok := req["token"].(string)
			if !ok || token != authToken {
				return
			}
			resp = map[string]any{
				"id":            req["id"],
				"ok":            true,
				"workerVersion": WorkerVersion,
				"uid":           uid,
				"pid":           1234,
				"sdkInt":        35,
				"displayId":     "0",
			}
		case "state", "snapshot":
			resp = map[string]any{
				"id":            req["id"],
				"ok":            true,
				"uid":           uid,
				"locked":        false,
				"secure":        false,
				"activePackage": "com.example.app",
				"view":          "view-1",
				"display":       display,
				"windows": []map[string]any{{
					"id":          "w1",
					"title":       "Home",
					"packageName": "com.example.app",
					"displayId":   "0",
					"active":      true,
					"focused":     true,
					"bounds":      map[string]any{"x": 0, "y": 0, "width": 1080, "height": 2400},
				}},
				"elements":          []any{},
				"elementsTruncated": false,
			}
		case "stop":
			resp = map[string]any{"id": req["id"], "ok": true, "released": true}
		case "close":
			resp = map[string]any{"id": req["id"], "ok": true, "reclaimed": true}
			_ = writeTestFrame(conn, resp) //nolint:errcheck // Best-effort close reply in fake test agent.
			return
		default:
			return
		}
		if writeTestFrame(conn, resp) != nil {
			return
		}
	}
}

func TestBackendDiscoverAndFingerprint(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t, "127.0.0.1:1")
	cfg.Readiness.AccessibilityReady = false
	backend := NewBackend(cfg)

	if _, err := backend.GuestSHA256("arm64"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("GuestSHA256 err = %v, want os.ErrNotExist", err)
	}
	devices, err := backend.ListDevices(t.Context())
	if err != nil || len(devices) != 1 || devices[0].State != v1.Stopped || devices[0].Transport != v1.MobileTransportOnDevice {
		t.Fatalf("unexpected stopped device list: %+v err=%v", devices, err)
	}
	if _, _, _, err := backend.Discover(t.Context(), testMachineID, android.DiscoverOptions{}); err == nil {
		t.Fatal("expected Discover error when accessibility is disabled")
	}

	raw := strings.Join([]string{
		cfg.Identity.BootID,
		cfg.Identity.BuildFingerprint,
		cfg.Identity.SecurityPatch,
		"",
		cfg.Identity.WorkerSHA256,
		strconv.Itoa(testUID),
	}, "\n")
	sum := sha256.Sum256([]byte(raw))
	wantFP := hex.EncodeToString(sum[:])
	if got := backend.InstanceFingerprint(devices[0], -1); got != wantFP {
		t.Fatalf("InstanceFingerprint(-1) = %q, want %q", got, wantFP)
	}
	if got := backend.InstanceFingerprint(devices[0], testUID); got != wantFP {
		t.Fatalf("InstanceFingerprint(uid) = %q, want %q", got, wantFP)
	}

	backend.UpdateReadiness(Readiness{AccessibilityReady: true, CanScreenshot: false, DisplayWidth: 0, DisplayHeight: 0})
	if _, _, _, err := backend.Discover(t.Context(), testMachineID, android.DiscoverOptions{}); err == nil {
		t.Fatal("expected Discover error when display geometry is unavailable")
	}

	backend.UpdateReadiness(Readiness{AccessibilityReady: true, CanScreenshot: false, DisplayWidth: 1080, DisplayHeight: 2400, DisplayDPI: 420})
	offersNoShot, _, _, err := backend.Discover(t.Context(), testMachineID, android.DiscoverOptions{AllowedPackages: []string{"com.example.app"}})
	if err != nil {
		t.Fatalf("Discover without screenshot: %v", err)
	}
	if err := offersNoShot.Validate(); err != nil {
		t.Fatalf("offersNoShot invalid: %v", err)
	}
	for _, profile := range offersNoShot.Capabilities {
		if slices.Contains(profile.Observations, v1.MobileObservationScreenshot) {
			t.Fatalf("profile %s advertised screenshot when CanScreenshot=false", profile.InputPolicy)
		}
		for _, action := range profile.Actions {
			if action.Kind == "tap" || action.Kind == "long_press" || action.Kind == "swipe" {
				t.Fatalf("profile %s advertised coordinate action %s without screenshot", profile.InputPolicy, action.Kind)
			}
		}
	}

	backend.UpdateReadiness(Readiness{AccessibilityReady: true, CanScreenshot: true, DisplayWidth: 1080, DisplayHeight: 2400, DisplayDPI: 420})
	offers, target, fp, err := backend.Discover(t.Context(), testMachineID, android.DiscoverOptions{
		AllowedPackages: []string{"com.example.app"},
		AllowRoot:       true,
	})
	if err != nil {
		t.Fatalf("Discover with screenshot: %v", err)
	}
	if err := offers.Validate(); err != nil {
		t.Fatalf("offers invalid: %v", err)
	}
	if target.Transport != v1.MobileTransportOnDevice || fp != wantFP {
		t.Fatalf("unexpected target=%+v fp=%q", target, fp)
	}
	if len(offers.Capabilities) != 3 {
		t.Fatalf("expected 3 capabilities, got %d", len(offers.Capabilities))
	}
	var sharedKeys []string
	for _, profile := range offers.Capabilities {
		if profile.PrivilegeTier != v1.MobilePrivilegeAppSandbox || profile.Target != v1.MobileTargetInteractive {
			t.Fatalf("unexpected profile tier/target: %+v", profile)
		}
		if !slices.Contains(profile.Observations, v1.MobileObservationScreenshot) {
			t.Fatalf("expected screenshot observation in %s", profile.InputPolicy)
		}
		for _, action := range profile.Actions {
			if strings.HasPrefix(action.Kind, "uinput_") {
				t.Fatalf("unexpected uinput action %s", action.Kind)
			}
			if action.Kind == "type" && action.TextChannel != v1.MobileTextChannelAccessibility {
				t.Fatalf("unexpected textChannel %q", action.TextChannel)
			}
			if profile.InputPolicy == v1.MobilePolicyShared && action.Kind == "key" {
				sharedKeys = append(sharedKeys, action.Key)
			}
		}
	}
	if !slices.Equal(sharedKeys, []string{"back", "home", "recents"}) {
		t.Fatalf("shared keys = %v, want [back home recents]", sharedKeys)
	}

	rootReq := machine.StrictMobileOptions{
		Request: v1.MobileStrictCreate{
			DisplayID: "0",
			Require: v1.MobileProfile{
				Target:        v1.MobileTargetInteractive,
				InputPolicy:   v1.MobilePolicyReadOnly,
				PrivilegeTier: v1.MobilePrivilegeRoot,
				Observations:  []string{v1.MobileObservationWindows},
				Actions:       []v1.MobileActionSpec{},
			},
		},
	}
	if _, _, err := backend.StartStrictSession(t.Context(), rootReq, devices[0], target); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("StartStrictSession(root) err = %v, want ErrCapabilityUnavailable", err)
	}
}

func TestBackendServerEndToEnd(t *testing.T) {
	t.Parallel()
	addr := startFakeAgentServer(t, testAuthToken, testUID)
	cfg := testConfig(t, addr)
	if err := EnsureDataDir(cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	policyDoc := map[string]any{
		"version": 1,
		"devices": []map[string]any{
			{
				"machineId":        testMachineID,
				"buildFingerprint": testFingerprint,
				"workerVersion":    WorkerVersion,
				"workerSha256":     testWorkerSHA,
				"transport":        v1.MobileTransportOnDevice,
				"expiresAt":        expires,
				"accepted": map[string]any{
					"target":        v1.MobileTargetInteractive,
					"inputPolicy":   v1.MobilePolicyReadOnly,
					"privilegeTier": v1.MobilePrivilegeAppSandbox,
					"observations":  []string{v1.MobileObservationWindows, v1.MobileObservationTree},
					"actions":       []any{},
				},
			},
			{
				"machineId":        testMachineID,
				"buildFingerprint": testFingerprint,
				"workerVersion":    WorkerVersion,
				"workerSha256":     testWorkerSHA,
				"transport":        v1.MobileTransportOnDevice,
				"expiresAt":        expires,
				"accepted": map[string]any{
					"target":        v1.MobileTargetInteractive,
					"inputPolicy":   v1.MobilePolicyReadOnly,
					"privilegeTier": v1.MobilePrivilegeRoot,
					"observations":  []string{v1.MobileObservationWindows},
					"actions":       []any{},
				},
			},
		},
	}
	rawPolicy, err := json.Marshal(policyDoc)
	if err != nil {
		t.Fatal(err)
	}
	if grants, err := SavePolicy(cfg.DataDir, string(rawPolicy)); err != nil || grants != 2 {
		t.Fatalf("SavePolicy: grants=%d err=%v", grants, err)
	}
	backend := NewBackend(cfg)
	srv, err := server.New(server.Config{
		Token:            testServerToken,
		AllowAndroid:     true,
		AllowAndroidRoot: true,
		MobilePolicyFile: PolicyPath(cfg.DataDir),
		AndroidBackend:   backend,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := srv.Close(); closeErr != nil {
			t.Errorf("srv.Close: %v", closeErr)
		}
	})

	doReq := func(method, path string, body []byte, headers http.Header) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testServerToken)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for key, values := range headers {
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	openBody, err := v1.EncodeMobileJSON(v1.MobileStrictCreate{
		DisplayID: "0",
		Require: v1.MobileProfile{
			Target:        v1.MobileTargetInteractive,
			InputPolicy:   v1.MobilePolicyReadOnly,
			PrivilegeTier: v1.MobilePrivilegeAppSandbox,
			Observations:  []string{v1.MobileObservationWindows, v1.MobileObservationTree},
			Actions:       []v1.MobileActionSpec{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	openRec := doReq(http.MethodPost, "/v1/machines/"+testMachineID+"/mobiles/strict", openBody, http.Header{
		v1.ContentDigestHeader: {v1.MobileContentDigest(openBody)},
	})
	if openRec.Code != http.StatusCreated {
		t.Fatalf("open strict mobile = %d: %s", openRec.Code, openRec.Body.String())
	}
	var session v1.MobileSession
	if err := v1.DecodeMobileJSON(openRec.Body.Bytes(), &session); err != nil {
		t.Fatalf("decode session: %v", err)
	}

	snapRec := doReq(http.MethodGet, "/v1/machines/"+testMachineID+"/mobiles/"+session.ID+"/snapshot", nil, nil)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("snapshot = %d: %s", snapRec.Code, snapRec.Body.String())
	}
	var snapshot v1.MobileSnapshot
	if err := v1.DecodeMobileJSON(snapRec.Body.Bytes(), &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snapshot.ActivePackage != "com.example.app" {
		t.Fatalf("snapshot.ActivePackage = %q, want com.example.app", snapshot.ActivePackage)
	}

	delRec := doReq(http.MethodDelete, "/v1/machines/"+testMachineID+"/mobiles/"+session.ID, nil, nil)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("delete session = %d: %s", delRec.Code, delRec.Body.String())
	}

	rootBody, err := v1.EncodeMobileJSON(v1.MobileStrictCreate{
		DisplayID: "0",
		Require: v1.MobileProfile{
			Target:        v1.MobileTargetInteractive,
			InputPolicy:   v1.MobilePolicyReadOnly,
			PrivilegeTier: v1.MobilePrivilegeRoot,
			Observations:  []string{v1.MobileObservationWindows},
			Actions:       []v1.MobileActionSpec{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rootRec := doReq(http.MethodPost, "/v1/machines/"+testMachineID+"/mobiles/strict", rootBody, http.Header{
		v1.ContentDigestHeader: {v1.MobileContentDigest(rootBody)},
	})
	if rootRec.Code != http.StatusConflict {
		t.Fatalf("root open status = %d, want 409 (%s)", rootRec.Code, rootRec.Body.String())
	}
	var errResp v1.Error
	if err := json.Unmarshal(rootRec.Body.Bytes(), &errResp); err != nil || errResp.Code != v1.CodeCapabilityUnavailable {
		t.Fatalf("root open error = %+v (err=%v), want %q", errResp, err, v1.CodeCapabilityUnavailable)
	}
}

func TestNodeLifecycleAndBridge(t *testing.T) {
	const tunnelToken = "lifecycle-tunnel-token-secret"
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	connected := make(chan struct{}, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/tunnel/ws" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+tunnelToken || r.Header.Get("X-GAM-Node-ID") != "node-life-1" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			_ = conn.Close() //nolint:errcheck // Closing fake WebSocket connection on test teardown.
		}()
		select {
		case connected <- struct{}{}:
		default:
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer wsServer.Close()

	cfg := testConfig(t, "127.0.0.1:1")
	cfg.Readiness = Readiness{AccessibilityReady: false, CanScreenshot: false, DisplayWidth: 1080, DisplayHeight: 2400, DisplayDPI: 420}
	if err := EnsureDataDir(cfg.DataDir); err != nil {
		t.Fatal(err)
	}

	node := New()
	if err := node.Start(cfg); err == nil || !strings.Contains(err.Error(), "device is not paired") {
		t.Fatalf("expected unpaired error, got %v", err)
	}
	if st := node.Status(cfg.DataDir); st.Running || st.Paired || !strings.Contains(st.LastError, "device is not paired") {
		t.Fatalf("unexpected stopped unpaired status: %+v", st)
	}

	creds := tunnel.Credentials{
		ServerURL:    wsServer.URL,
		NodePublicID: "node-life-1",
		TunnelToken:  tunnelToken,
		TunnelPath:   "/api/v1/tunnel/ws",
	}
	if err := tunnel.SaveCredentials(CredentialsPath(cfg.DataDir), creds); err != nil {
		t.Fatal(err)
	}
	if err := node.Start(cfg); err != nil {
		t.Fatalf("node.Start: %v", err)
	}
	if err := node.Start(cfg); err == nil {
		t.Fatal("expected second Start to fail")
	}

	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for tunnel websocket connection")
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		st := node.Status(cfg.DataDir)
		if st.Running && st.Paired && st.TunnelState == string(v1.TunnelConnected) {
			if st.PrivilegeTier != v1.MobilePrivilegeAppSandbox || st.MachineID != testMachineID {
				t.Fatalf("unexpected connected status: %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for connected status, last=%+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}

	node.UpdateReadiness(Readiness{AccessibilityReady: true, CanScreenshot: true, DisplayWidth: 1080, DisplayHeight: 2400, DisplayDPI: 420})
	if st := node.Status(cfg.DataDir); !st.AccessibilityReady || !st.CanScreenshot {
		t.Fatalf("readiness update not reflected in status: %+v", st)
	}

	if err := node.Stop(); err != nil {
		t.Fatalf("node.Stop: %v", err)
	}
	if err := node.Stop(); err != nil {
		t.Fatalf("second node.Stop should be idempotent: %v", err)
	}
	if st := node.Status(cfg.DataDir); st.Running || st.TunnelState != string(v1.TunnelStopped) || !st.Paired {
		t.Fatalf("unexpected stopped status: %+v", st)
	}

	// Verify bridge rejects invalid JSON and clearing credentials while running.
	if resp := HandleStart("{bad"); !strings.Contains(resp, `"ok":false`) {
		t.Fatalf("expected invalid JSON error, got %s", resp)
	}
	if resp := HandleUpdateReadiness("{bad"); !strings.Contains(resp, `"ok":false`) {
		t.Fatalf("expected invalid readiness JSON error, got %s", resp)
	}
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if resp := HandleStart(string(cfgJSON)); !strings.Contains(resp, `"ok":true`) {
		t.Fatalf("HandleStart failed: %s", resp)
	}
	t.Cleanup(func() {
		_ = HandleStop()
	})
	if resp := HandleClearCredentials(cfg.DataDir); !strings.Contains(resp, `"ok":false`) || !strings.Contains(resp, "stop node before clearing credentials") {
		t.Fatalf("expected HandleClearCredentials to reject while running, got %s", resp)
	}
	if resp := HandleStop(); !strings.Contains(resp, `"ok":true`) {
		t.Fatalf("HandleStop failed: %s", resp)
	}
}
