package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/mobileauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/android"
)

const (
	testAndroidID       = "android-1111111111111111111111111111111111111111111111111111111111111111"
	testAndroidOtherID  = "android-2222222222222222222222222222222222222222222222222222222222222222"
	testAndroidTCPID    = "android-3333333333333333333333333333333333333333333333333333333333333333"
	testAndroidRootID   = "android-4444444444444444444444444444444444444444444444444444444444444444"
	testAndroidSHA256   = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	testAndroidGuestSHA = "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	testAndroidFP       = "google/panther/panther:14/UQ1A.240105.004/11206848:user/release-keys"
	testAndroidInstance = "inst-android-1"
)

type mockMobileDriver struct {
	binding       machine.StrictMobileBinding
	done          chan struct{}
	closed        chan struct{}
	closes        atomic.Int32
	sent          atomic.Int32
	beforeSend    atomic.Bool
	afterSend     atomic.Bool
	screenshotErr atomic.Pointer[error]
	snapshotErr   atomic.Pointer[error]
	bindingErr    atomic.Pointer[error]
	locked        atomic.Bool
	mu            sync.Mutex
	closeErr      error
	lastAction    v1.MobileStrictAction
}

func newMockMobileDriver(machineID string) *mockMobileDriver {
	return &mockMobileDriver{
		done:   make(chan struct{}),
		closed: make(chan struct{}),
		binding: machine.StrictMobileBinding{
			MachineID:     machineID,
			Instance:      testAndroidInstance,
			View:          "view-1",
			ActivePackage: "com.example.app",
			Display: v1.MobileDisplay{
				ID: "0", Name: "Built-in Screen", Primary: true,
				Width: 108, Height: 240, Rotation: 0, DPI: 420, ScaleFactor: 2.625,
			},
		},
	}
}

func (d *mockMobileDriver) Binding(ctx context.Context, _ machine.StrictMobileTarget) (machine.StrictMobileBinding, error) {
	if ep := d.bindingErr.Load(); ep != nil {
		return machine.StrictMobileBinding{}, *ep
	}
	b := d.binding
	b.Locked = d.locked.Load()
	return b, ctx.Err()
}

func (d *mockMobileDriver) Screenshot(context.Context) (v1.MobileScreenshotResult, error) {
	if ep := d.screenshotErr.Load(); ep != nil {
		return v1.MobileScreenshotResult{}, *ep
	}
	disp := d.binding.Display
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, disp.Width, disp.Height))); err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	return v1.MobileScreenshotResult{
		PNG: buf.Bytes(), DisplayID: disp.ID, Width: disp.Width, Height: disp.Height,
		Rotation: disp.Rotation, DPI: disp.DPI, ScaleFactor: disp.ScaleFactor,
	}, nil
}

func (d *mockMobileDriver) Snapshot(ctx context.Context, q v1.DesktopElementQuery) (v1.MobileSnapshot, error) {
	if ep := d.snapshotErr.Load(); ep != nil {
		return v1.MobileSnapshot{}, *ep
	}
	disp := d.binding.Display
	snap := v1.MobileSnapshot{
		DisplayID: disp.ID, Displays: []v1.MobileDisplay{disp},
		Width: disp.Width, Height: disp.Height, Rotation: disp.Rotation,
		ActivePackage: d.binding.ActivePackage,
		Windows: []v1.MobileWindow{{
			ID: "win:1", Title: "Main", PackageName: "com.example.app",
			DisplayID: disp.ID, Active: true, Focused: true,
			Bounds: v1.DesktopRect{Width: disp.Width, Height: disp.Height},
		}},
		ElementsWindowID: q.WindowID,
	}
	if q.IncludeTree {
		snap.Elements = []v1.MobileUIElement{{
			DesktopUIElement: v1.DesktopUIElement{
				WindowID: q.WindowID, Ref: "node-1", Role: "button",
				Name: "Submit", Enabled: true, Actions: []string{"invoke"},
			},
			ContentDesc: "Submit button",
		}}
	}
	return snap, ctx.Err()
}

func (d *mockMobileDriver) Execute(ctx context.Context, action v1.MobileStrictAction, dispatch machine.StrictMobileDispatch) (machine.StrictMobileReceipt, error) {
	if d.beforeSend.Load() {
		return machine.StrictMobileReceipt{}, errors.New(privateError)
	}
	if err := dispatch(func() error {
		d.sent.Add(1)
		d.mu.Lock()
		d.lastAction = action
		d.mu.Unlock()
		return nil
	}); err != nil {
		return machine.StrictMobileReceipt{}, err
	}
	if d.afterSend.Load() {
		return machine.StrictMobileReceipt{}, errors.New(privateError)
	}
	return machine.StrictMobileReceipt{EffectReadBack: true, ActivePackage: "com.example.app"}, ctx.Err()
}

func (d *mockMobileDriver) Stop(ctx context.Context) error { return ctx.Err() }
func (d *mockMobileDriver) Done() <-chan struct{}          { return d.done }
func (d *mockMobileDriver) Close() error {
	if d.closes.Add(1) == 1 {
		close(d.closed)
	}
	return d.closeErr
}

type mockAndroidBackend struct {
	mu           sync.Mutex
	devices      map[string]android.DeviceInfo
	offers       []v1.MobileProfile
	driver       *mockMobileDriver
	discoveries  atomic.Int32
	listErr      error
	guestSHA256  string
	guestErr     error
	discoverOpts android.DiscoverOptions
	closed       atomic.Bool
}

func (b *mockAndroidBackend) ListDevices(context.Context) ([]android.DeviceInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.listErr != nil {
		return nil, b.listErr
	}
	out := make([]android.DeviceInfo, 0, len(b.devices))
	for _, dev := range b.devices {
		out = append(out, dev)
	}
	return out, nil
}

func (b *mockAndroidBackend) InspectDevice(_ context.Context, id string) (android.DeviceInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	dev, ok := b.devices[id]
	if !ok {
		return android.DeviceInfo{}, os.ErrNotExist
	}
	return dev, nil
}

func (b *mockAndroidBackend) Discover(_ context.Context, id string, opts android.DiscoverOptions) (v1.MobileDiscovery, android.DeviceTarget, string, error) {
	b.discoveries.Add(1)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.discoverOpts = opts
	dev, ok := b.devices[id]
	if !ok {
		return v1.MobileDiscovery{}, android.DeviceTarget{}, "", os.ErrNotExist
	}
	target := android.DeviceTarget{
		MachineID:        dev.ID,
		BuildFingerprint: dev.BuildFingerprint,
		WorkerVersion:    android.WorkerVersion,
		WorkerSHA256:     testAndroidSHA256,
		Transport:        dev.Transport,
	}
	disp := b.driver.binding.Display
	return v1.MobileDiscovery{
		Mobiles:      []v1.MobileSession{},
		Capabilities: b.offers,
		Displays:     []v1.MobileDisplay{disp},
		Device: &v1.MobileDeviceInfo{
			Platform: "android", Model: dev.Model, OSVersion: dev.OSVersion,
			SDKInt: dev.SDKInt, Transport: dev.Transport, SerialSuffix: dev.SerialSuffix,
		},
	}, target, b.InstanceFingerprint(dev, 2000), nil
}

func (b *mockAndroidBackend) InstanceFingerprint(dev android.DeviceInfo, uid int) string {
	return dev.BootID + "-uid-" + fmt.Sprint(uid)
}

func (b *mockAndroidBackend) GuestSHA256(string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.guestErr != nil {
		return "", b.guestErr
	}
	if b.guestSHA256 != "" {
		return b.guestSHA256, nil
	}
	return testAndroidSHA256, nil
}

func (b *mockAndroidBackend) StartStrictSession(ctx context.Context, opts machine.StrictMobileOptions, _ android.DeviceInfo, _ android.DeviceTarget) (*machine.StrictMobileSession, v1.MobileSession, error) {
	b.mu.Lock()
	driver := b.driver
	driver.binding.MachineID = opts.Info.MachineID
	driver.binding.Bound = opts.Request.Require
	b.mu.Unlock()
	return machine.NewStrictMobileSession(ctx, opts, driver)
}

func (b *mockAndroidBackend) Close() error {
	b.closed.Store(true)
	return nil
}

type mockAndroidGuest struct {
	mu    sync.Mutex
	calls []string
}

func (g *mockAndroidGuest) record(name string) {
	g.mu.Lock()
	g.calls = append(g.calls, name)
	g.mu.Unlock()
}

func (g *mockAndroidGuest) called(name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, call := range g.calls {
		if call == name {
			return true
		}
	}
	return false
}

func (g *mockAndroidGuest) callCount(name string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	count := 0
	for _, call := range g.calls {
		if call == name {
			count++
		}
	}
	return count
}

func (g *mockAndroidGuest) List(context.Context, string, string) ([]machine.Entry, error) {
	g.record("list")
	return []machine.Entry{{Name: "android.txt"}}, nil
}

func (g *mockAndroidGuest) MkdirAll(context.Context, string, string) error {
	g.record("mkdir")
	return nil
}

func (g *mockAndroidGuest) RemoveFile(context.Context, string, string) error {
	g.record("remove")
	return nil
}

func (g *mockAndroidGuest) UploadWithLimit(_ context.Context, _, _ string, src io.Reader, _ int64) (int64, error) {
	g.record("upload")
	data, err := io.ReadAll(src)
	return int64(len(data)), err
}

func (g *mockAndroidGuest) UploadWithOptions(_ context.Context, _, _ string, src io.Reader, _ machine.UploadOptions) (int64, string, error) {
	g.record("checked-upload")
	data, err := io.ReadAll(src)
	return int64(len(data)), strings.Repeat("a", 64), err
}

func (g *mockAndroidGuest) Download(_ context.Context, _, _ string, dst io.Writer) (int64, error) {
	g.record("download")
	n, err := io.WriteString(dst, "android guest")
	return int64(n), err
}

func (g *mockAndroidGuest) SearchFiles(context.Context, string, machine.SearchFilesRequest) (machine.SearchFilesResponse, error) {
	g.record("search")
	return machine.SearchFilesResponse{Matches: []machine.SearchFileMatch{}}, nil
}

func (g *mockAndroidGuest) PatchFile(_ context.Context, _ string, req machine.PatchFileRequest) (machine.PatchFileResponse, error) {
	g.record("patch")
	return machine.PatchFileResponse{Path: req.Path, Replacements: 1}, nil
}

func (g *mockAndroidGuest) SubmitOperation(_ context.Context, _, id string, _ machine.OperationRequest) (machine.OperationReceipt, error) {
	g.record("submit")
	return machine.OperationReceipt{ID: id, State: machine.OperationRunning}, nil
}

func (g *mockAndroidGuest) QueryOperation(_ context.Context, _, id string) (machine.OperationReceipt, error) {
	g.record("query")
	return machine.OperationReceipt{ID: id, State: machine.OperationRunning}, nil
}

func (g *mockAndroidGuest) CancelOperation(_ context.Context, _, id string) (machine.OperationReceipt, error) {
	g.record("cancel")
	return machine.OperationReceipt{ID: id, State: machine.OperationCancelled}, nil
}

func (g *mockAndroidGuest) ReadOperationOutput(context.Context, string, string, string, int64, int) (machine.OutputChunk, error) {
	g.record("output")
	return machine.OutputChunk{Data: []byte("output"), NextOffset: 6, Complete: true}, nil
}

func (g *mockAndroidGuest) StartTerminal(context.Context, string, machine.Command, machine.TerminalSize) (*machine.ContainerTerminal, error) {
	g.record("terminal")
	return nil, nil
}

func testMobileSharedProfile() v1.MobileProfile {
	return v1.MobileProfile{
		Target:          v1.MobileTargetInteractive,
		InputPolicy:     v1.MobilePolicyShared,
		PrivilegeTier:   v1.MobilePrivilegeADBShell,
		AllowedPackages: []string{"com.example.app"},
		Observations:    []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions: []v1.MobileActionSpec{
			{Kind: "tap", CoordSpace: "frame"},
			{Kind: "type", TextChannel: v1.MobileTextChannelKeyEventsASCII},
			{Kind: "key", Key: "back"},
		},
	}
}

func testMobileReadOnlyProfile() v1.MobileProfile {
	return v1.MobileProfile{
		Target:        v1.MobileTargetInteractive,
		InputPolicy:   v1.MobilePolicyReadOnly,
		PrivilegeTier: v1.MobilePrivilegeADBShell,
		Observations:  []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions:       []v1.MobileActionSpec{},
	}
}

func testMobileRootProfile() v1.MobileProfile {
	return v1.MobileProfile{
		Target:          v1.MobileTargetInteractive,
		InputPolicy:     v1.MobilePolicyShared,
		PrivilegeTier:   v1.MobilePrivilegeRoot,
		AllowedPackages: []string{"com.example.app"},
		Observations:    []string{v1.MobileObservationScreenshot},
		Actions:         []v1.MobileActionSpec{{Kind: "uinput_tap", CoordSpace: "frame"}},
	}
}

type mobileFixture struct {
	*Server
	backend    *mockAndroidBackend
	driver     *mockMobileDriver
	key        ed25519.PrivateKey
	policyPath string
	jarPath    string
	adbPath    string
}

func newMobileFixture(t *testing.T, withLocal, allowRoot, allowTCP bool) *mobileFixture {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	privDir := filepath.Join(root, "private")
	if err := platform.MkdirAllPrivate(privDir); err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(privDir, "mobile-policy.json")
	jarPath := filepath.Join(root, "gam-android-agent.jar")
	if err := os.WriteFile(jarPath, []byte("fake-jar-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	adbPath, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &mobileFixture{key: key, policyPath: policyPath, jarPath: jarPath, adbPath: adbPath}
	f.writePolicy(t,
		mobilePolicyGrant(testAndroidID, "usb", false, testMobileSharedProfile()),
		mobilePolicyGrant(testAndroidID, "usb", false, testMobileReadOnlyProfile()),
		mobilePolicyGrant(testAndroidTCPID, "tcp", true, testMobileReadOnlyProfile()),
		mobilePolicyGrant(testAndroidRootID, "usb", false, testMobileRootProfile()),
	)
	cfg := Config{
		Token:                   strings.Repeat("t", 32),
		AllowAndroid:            true,
		ADBExecutable:           adbPath,
		AndroidAgentJAR:         jarPath,
		MobilePolicyFile:        policyPath,
		AllowAndroidRoot:        allowRoot,
		AllowAndroidInsecureTCP: allowTCP,
	}
	if withLocal {
		cfg.Workspace = t.TempDir()
		cfg.StateDir = filepath.Join(root, "state")
		cfg.WorkerPath = adbPath
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	driver := newMockMobileDriver(testAndroidID)
	backend := &mockAndroidBackend{
		driver: driver,
		offers: []v1.MobileProfile{testMobileSharedProfile(), testMobileReadOnlyProfile(), testMobileRootProfile()},
		devices: map[string]android.DeviceInfo{
			testAndroidID: {
				ID: testAndroidID, Serial: "12345678", Transport: "usb", TransportID: "1",
				Arch: "arm64", Model: "Pixel 7", OSVersion: "14", SDKInt: 34,
				BuildFingerprint: testAndroidFP, SecurityPatch: "2024-01-05", BootID: "boot-1",
				SerialSuffix: "...5678", State: v1.Running,
			},
			testAndroidOtherID: {
				ID: testAndroidOtherID, Serial: "87654321", Transport: "usb", TransportID: "2",
				Arch: "arm64", Model: "Pixel 8", OSVersion: "14", SDKInt: 34,
				BuildFingerprint: testAndroidFP, SecurityPatch: "2024-01-05", BootID: "boot-2",
				SerialSuffix: "...4321", State: v1.Running,
			},
			testAndroidTCPID: {
				ID: testAndroidTCPID, Serial: "10.0.0.2:5555", Transport: "tcp", TransportID: "3",
				Arch: "arm64", Model: "Pixel TCP", OSVersion: "14", SDKInt: 34,
				BuildFingerprint: testAndroidFP, SecurityPatch: "2024-01-05", BootID: "boot-3",
				SerialSuffix: "...5555", State: v1.Running,
			},
			testAndroidRootID: {
				ID: testAndroidRootID, Serial: "99999999", Transport: "usb", TransportID: "4",
				Arch: "arm64", Model: "Pixel Root", OSVersion: "14", SDKInt: 34,
				BuildFingerprint: testAndroidFP, SecurityPatch: "2024-01-05", BootID: "boot-4",
				SerialSuffix: "...9999", State: v1.Running,
			},
		},
	}
	if err := s.android.Close(); err != nil {
		t.Fatal(err)
	}
	s.android = backend
	f.Server, f.backend, f.driver = s, backend, driver
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close server: %v", err)
		}
		if !backend.closed.Load() {
			t.Error("android backend was not closed")
		}
	})
	return f
}

func mobilePolicyGrant(id, transport string, allowTCP bool, profile v1.MobileProfile) map[string]any {
	g := map[string]any{
		"machineId":        id,
		"buildFingerprint": testAndroidFP,
		"workerVersion":    android.WorkerVersion,
		"workerSha256":     testAndroidSHA256,
		"transport":        transport,
		"expiresAt":        time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"accepted":         profile,
	}
	if allowTCP {
		g["allowInsecureTcp"] = true
	}
	return g
}

func mobileSandboxGrant(allowFiles, allowOperations, allowTerminal bool, guestSHA string) map[string]any {
	grant := mobilePolicyGrant(testAndroidID, "usb", false, testMobileSharedProfile())
	grant["allowFiles"] = allowFiles
	grant["allowOperations"] = allowOperations
	grant["allowTerminal"] = allowTerminal
	if guestSHA != "" {
		grant["guestSha256"] = guestSHA
	}
	return grant
}

func newAndroidSandboxFixture(
	t *testing.T, enabled, allowFiles, allowOperations, allowTerminal bool, policySHA string,
) (*mobileFixture, *mockAndroidGuest) {
	t.Helper()
	f := newMobileFixture(t, false, false, false)
	f.mobileFlags.AllowSandbox = enabled
	guest := &mockAndroidGuest{}
	if enabled {
		f.androidGuest = guest
	}
	f.backend.mu.Lock()
	f.backend.guestSHA256 = testAndroidGuestSHA
	f.backend.mu.Unlock()
	f.writePolicy(t, mobileSandboxGrant(allowFiles, allowOperations, allowTerminal, policySHA))
	return f, guest
}

func (f *mobileFixture) writePolicy(t *testing.T, grants ...map[string]any) {
	t.Helper()
	if grants == nil {
		grants = []map[string]any{}
	}
	doc := map[string]any{
		"version":           1,
		"operatorPublicKey": base64.StdEncoding.EncodeToString(f.key[ed25519.SeedSize:]),
		"devices":           grants,
	}
	if err := platform.WritePrivateFile(f.policyPath, desktopJSON(t, doc)); err != nil {
		t.Fatal(err)
	}
}

func (f *mobileFixture) req(method, path string, body []byte, headers http.Header) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.ServeHTTP(w, desktopHTTP(method, path, body, headers))
	return w
}

func (f *mobileFixture) openShared(t *testing.T) v1.MobileSession {
	return f.openProfile(t, testAndroidID, testMobileSharedProfile())
}

func (f *mobileFixture) openProfile(t *testing.T, mid string, profile v1.MobileProfile) v1.MobileSession {
	t.Helper()
	body := desktopJSON(t, v1.MobileStrictCreate{DisplayID: "0", Require: profile})
	headers := http.Header{v1.ContentDigestHeader: {v1.MobileContentDigest(body)}}
	w := f.req(http.MethodPost, "/v1/machines/"+mid+"/mobiles/strict", body, headers)
	if w.Code != http.StatusCreated {
		t.Fatalf("open strict mobile: %d %s", w.Code, w.Body)
	}
	var session v1.MobileSession
	if err := v1.DecodeMobileJSON(w.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	return session
}

func TestAndroidConfigValidation(t *testing.T) {
	token := strings.Repeat("t", 32)
	if s, err := New(Config{Token: token, AllowAndroid: true}); err == nil {
		closeServerTestResource(t, s)
		t.Fatal("accepted AllowAndroid without MobilePolicyFile")
	}
	for _, cfg := range []Config{
		{Token: token, AllowAndroidRoot: true},
		{Token: token, AllowAndroidDeviceOwner: true},
		{Token: token, AllowAndroidInsecureTCP: true},
		{Token: token, ADBExecutable: "adb"},
		{Token: token, AndroidAgentJAR: "agent.jar"},
		{Token: token, MobilePolicyFile: "policy.json"},
	} {
		if s, err := New(cfg); err == nil {
			closeServerTestResource(t, s)
			t.Fatalf("accepted stray android config without AllowAndroid: %+v", cfg)
		}
	}
	for _, cfg := range []Config{
		{AllowAndroidVirtualDisplay: true},
		{AllowAndroidSandbox: true},
		{AndroidGuestDir: "guest"},
		{EmulatorExecutable: "emulator"},
	} {
		if err := validateAndroidConfig(cfg); err == nil {
			t.Errorf("accepted new Android config without AllowAndroid: %+v", cfg)
		}
	}
	// Sole Android backend succeeds without Workspace or DockerScope.
	f := newMobileFixture(t, false, false, false)
	if f.local != nil || f.docker != nil || f.android == nil {
		t.Fatal("expected Android as sole backend")
	}
}

func TestAndroidStrictUsesPerTierInstanceFingerprints(t *testing.T) {
	f := newMobileFixture(t, false, true, false)
	f.writePolicy(t,
		mobilePolicyGrant(testAndroidID, "usb", false, testMobileSharedProfile()),
		mobilePolicyGrant(testAndroidID, "usb", false, testMobileReadOnlyProfile()),
		mobilePolicyGrant(testAndroidID, "usb", false, testMobileRootProfile()),
	)
	shellSession := f.openShared(t)
	shellComputer := f.computerSessions(testAndroidID, "mobile")[0]
	dev, err := f.backend.InspectDevice(t.Context(), testAndroidID)
	if err != nil {
		t.Fatal(err)
	}
	shellInstance := f.backend.InstanceFingerprint(dev, 2000)
	if shellComputer.mobileGrant.instance != shellInstance {
		t.Fatalf("adb_shell instance = %q, want %q", shellComputer.mobileGrant.instance, shellInstance)
	}
	if w := f.req(http.MethodDelete, "/v1/machines/"+testAndroidID+"/mobiles/"+shellSession.ID, nil, nil); w.Code != http.StatusNoContent {
		t.Fatalf("close adb_shell session: %d %s", w.Code, w.Body)
	}

	rootSession := f.openProfile(t, testAndroidID, testMobileRootProfile())
	rootComputer := f.computerSessions(testAndroidID, "mobile")[0]
	rootInstance := f.backend.InstanceFingerprint(dev, 0)
	if rootComputer.mobileGrant.instance != rootInstance || rootInstance == shellInstance {
		t.Fatalf("root instance = %q, adb_shell instance = %q", rootComputer.mobileGrant.instance, shellInstance)
	}
	if !f.backend.discoverOpts.AllowRoot {
		t.Fatal("root Discover option was not enabled by the root policy grant")
	}
	listed := f.req(http.MethodGet, "/v1/machines/"+testAndroidID+"/mobiles?include=capabilities", nil, nil)
	if listed.Code != http.StatusOK {
		t.Fatalf("list root session: %d %s", listed.Code, listed.Body)
	}
	var discovery v1.MobileDiscovery
	if err := v1.DecodeMobileJSON(listed.Body.Bytes(), &discovery); err != nil || len(discovery.Mobiles) != 1 || discovery.Mobiles[0].ID != rootSession.ID {
		t.Fatalf("root session was not listed: %+v %v", discovery.Mobiles, err)
	}

	req := v1.MobileStrictCreate{DisplayID: "0", Require: testMobileRootProfile()}
	offers, err := f.mobileDiscovery(t.Context(), testAndroidID, true, &req)
	if err != nil {
		t.Fatal(err)
	}
	f.backend.mu.Lock()
	dev.BootID = "boot-root-changed"
	f.backend.devices[testAndroidID] = dev
	f.backend.mu.Unlock()
	if err := f.checkMobileRegistration(rootComputer, offers, req, rootSession); !errors.Is(err, machine.ErrMobileEvidenceLost) {
		t.Fatalf("registration accepted changed root instance: %v", err)
	}
	listed = f.req(http.MethodGet, "/v1/machines/"+testAndroidID+"/mobiles?include=capabilities", nil, nil)
	if listed.Code != http.StatusOK {
		t.Fatalf("list after root instance change: %d %s", listed.Code, listed.Body)
	}
	if err := v1.DecodeMobileJSON(listed.Body.Bytes(), &discovery); err != nil || len(discovery.Mobiles) != 0 {
		t.Fatalf("changed root instance remained listed: %+v %v", discovery.Mobiles, err)
	}
}

func TestAndroidSandboxAuthorizationFailures(t *testing.T) {
	disabled, _ := newAndroidSandboxFixture(t, false, true, true, true, testAndroidGuestSHA)
	desktopRejectionBody(t, disabled.req(http.MethodGet, "/v1/machines/"+testAndroidID+"/files", nil, nil), http.StatusConflict, "disabled")

	for _, tc := range []struct {
		name               string
		allowFiles         bool
		allowOperations    bool
		allowTerminal      bool
		method, path, body string
	}{
		{
			name: "files", allowFiles: false, allowOperations: true, allowTerminal: true,
			method: http.MethodGet, path: "/files",
		},
		{
			name: "operations", allowFiles: true, allowOperations: false, allowTerminal: true,
			method: http.MethodPut, path: "/operations/op1", body: `{"commands":[{"args":["true"]}]}`,
		},
		{
			name: "terminal", allowFiles: true, allowOperations: true, allowTerminal: false,
			method: http.MethodGet, path: "/terminal",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newAndroidSandboxFixture(t, true, tc.allowFiles, tc.allowOperations, tc.allowTerminal, testAndroidGuestSHA)
			desktopRejectionBody(t, f.req(tc.method, "/v1/machines/"+testAndroidID+tc.path, []byte(tc.body), nil), http.StatusForbidden, "denied")
		})
	}

	for _, tc := range []struct {
		name      string
		policySHA string
		guestErr  error
		status    int
		code      string
	}{
		{name: "mismatched guest digest", policySHA: "sha256:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", status: http.StatusForbidden, code: "denied"},
		{name: "missing guest digest", status: http.StatusForbidden, code: "denied"},
		{name: "guest digest unavailable", policySHA: testAndroidGuestSHA, guestErr: errors.New("guest missing"), status: http.StatusConflict, code: "disabled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newAndroidSandboxFixture(t, true, true, true, true, tc.policySHA)
			if tc.guestErr != nil {
				f.backend.mu.Lock()
				f.backend.guestErr = tc.guestErr
				f.backend.mu.Unlock()
			}
			w := f.req(http.MethodGet, "/v1/machines/"+testAndroidID+"/files", nil, nil)
			desktopRejectionBody(t, w, tc.status, tc.code)
		})
	}
}

func TestAndroidSandboxRoutesAndRevocation(t *testing.T) {
	f, guest := newAndroidSandboxFixture(t, true, true, true, true, testAndroidGuestSHA)
	base := "/v1/machines/" + testAndroidID

	for _, path := range []string{base, "/v1/machines"} {
		w := f.req(http.MethodGet, path, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("inspect %s: %d %s", path, w.Code, w.Body)
		}
		var machines []v1.Machine
		if path == base {
			var m v1.Machine
			if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
				t.Fatal(err)
			}
			machines = append(machines, m)
		} else if err := json.Unmarshal(w.Body.Bytes(), &machines); err != nil {
			t.Fatal(err)
		}
		if len(machines) == 0 || !machines[0].Terminal {
			t.Fatalf("Android terminal capability not reflected by %s: %+v", path, machines)
		}
	}

	for _, tc := range []struct {
		method, path, body string
		headers            http.Header
		status             int
	}{
		{method: http.MethodGet, path: "/files?path=.", status: http.StatusOK},
		{method: http.MethodPut, path: "/file?path=upload.txt", body: "upload", headers: http.Header{"If-Match-SHA256": {strings.Repeat("a", 64)}}, status: http.StatusOK},
		{method: http.MethodGet, path: "/file?path=download.txt", status: http.StatusOK},
		{method: http.MethodPost, path: "/directories?path=new-dir", status: http.StatusNoContent},
		{method: http.MethodDelete, path: "/file?path=remove.txt", status: http.StatusNoContent},
		{method: http.MethodPost, path: "/files/search", body: `{"query":"needle"}`, status: http.StatusOK},
		{method: http.MethodPost, path: "/files/patch", body: `{"path":"code.go","old_text":"old","new_text":"new"}`, status: http.StatusOK},
		{method: http.MethodPut, path: "/operations/op1", body: `{"commands":[{"args":["echo","ok"]}]}`, status: http.StatusOK},
		{method: http.MethodGet, path: "/operations/op1", status: http.StatusOK},
		{method: http.MethodPost, path: "/operations/op1/cancel", status: http.StatusOK},
		{method: http.MethodGet, path: "/operations/op1/output", status: http.StatusOK},
	} {
		w := f.req(tc.method, base+tc.path, []byte(tc.body), tc.headers)
		if w.Code != tc.status {
			t.Fatalf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	for _, methodPath := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/start"},
		{http.MethodPost, "/stop"},
		{http.MethodDelete, ""},
	} {
		desktopRejectionBody(t, f.req(methodPath.method, base+methodPath.path, nil, nil), http.StatusForbidden, "denied")
	}

	machineInfo, err := f.terminalTarget(t.Context(), testAndroidID)
	if err != nil || !machineInfo.Terminal {
		t.Fatalf("terminal target = %+v, %v", machineInfo, err)
	}
	if _, err := f.startTerminal(t.Context(), machineInfo, machine.Command{Args: []string{"/system/bin/sh"}}, machine.TerminalSize{Rows: 24, Cols: 80}); err != nil {
		t.Fatalf("start Android guest terminal: %v", err)
	}
	for _, call := range []string{"list", "checked-upload", "download", "mkdir", "remove", "search", "patch", "submit", "query", "cancel", "output", "terminal"} {
		if !guest.called(call) {
			t.Errorf("Android guest did not receive %s", call)
		}
	}

	listCalls := guest.callCount("list")
	f.writePolicy(t, mobileSandboxGrant(false, false, false, testAndroidGuestSHA))
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, base + "/files", ""},
		{http.MethodPut, base + "/operations/op2", `{"commands":[{"args":["true"]}]}`},
		{http.MethodGet, base + "/terminal", ""},
	} {
		desktopRejectionBody(t, f.req(tc.method, tc.path, []byte(tc.body), nil), http.StatusForbidden, "denied")
	}
	if guest.callCount("list") != listCalls {
		t.Fatal("revoked Android file grant reached the guest")
	}
}

func TestAndroidMachinesAndNonMobileGuards(t *testing.T) {
	f := newMobileFixture(t, false, false, false)
	w := f.req(http.MethodGet, "/v1/machines", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/machines: %d %s", w.Code, w.Body)
	}
	var machines []v1.Machine
	if err := json.Unmarshal(w.Body.Bytes(), &machines); err != nil {
		t.Fatal(err)
	}
	if len(machines) != 1 {
		t.Fatalf("expected only 1 authorized device, got %+v", machines)
	}
	m := machines[0]
	if m.ID != testAndroidID || m.Backend != "android" || m.Terminal || m.Desktop || m.Browser || m.OS != "android" || m.Arch != "arm64" || m.DefaultShell != "/system/bin/sh" || m.State != v1.Running {
		t.Fatalf("unexpected android machine record: %+v", m)
	}
	if w := f.req(http.MethodGet, "/v1/machines/"+testAndroidOtherID, nil, nil); w.Code != http.StatusNotFound {
		t.Fatalf("unauthorized device inspect: %d %s", w.Code, w.Body)
	}
	if DefaultShellForBackend("android") != "/system/bin/sh" {
		t.Fatalf("DefaultShellForBackend(android) = %q", DefaultShellForBackend("android"))
	}

	base := "/v1/machines/" + testAndroidID
	for _, tc := range []struct {
		method, path, body string
		status             int
		code               string
	}{
		{http.MethodGet, "/files", "", 409, "disabled"},
		{http.MethodPost, "/files/search", `{"query":"a"}`, 409, "disabled"},
		{http.MethodPost, "/files/patch", `{"path":"a","old_text":"x","new_text":"y"}`, 409, "disabled"},
		{http.MethodGet, "/file?path=a", "", 409, "disabled"},
		{http.MethodPut, "/file?path=a", "hi", 409, "disabled"},
		{http.MethodDelete, "/file?path=a", "", 409, "disabled"},
		{http.MethodPost, "/directories?path=a", "", 409, "disabled"},
		{http.MethodPut, "/operations/op1", `{"command":"echo hi"}`, 409, "disabled"},
		{http.MethodGet, "/operations/op1", "", 409, "disabled"},
		{http.MethodPost, "/operations/op1/cancel", "", 409, "disabled"},
		{http.MethodGet, "/operations/op1/output", "", 409, "disabled"},
		{http.MethodGet, "/operations/op1/events", "", 409, "disabled"},
		{http.MethodGet, "/terminal", "", 409, "disabled"},
		{http.MethodPost, "/browsers", `{}`, 409, "disabled"},
		{http.MethodGet, "/ports", "", 409, "disabled"},
		{http.MethodPost, "/start", "", 403, "denied"},
		{http.MethodPost, "/stop", "", 403, "denied"},
		{http.MethodDelete, "", "", 403, "denied"},
	} {
		resp := f.req(tc.method, base+tc.path, []byte(tc.body), nil)
		desktopRejectionBody(t, resp, tc.status, tc.code)
	}
	if response := f.req(http.MethodPost, base+"/desktops", []byte(`{}`), nil); response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("unversioned desktop creation route remains available: HTTP %d %s", response.Code, response.Body)
	}

	// Non-android machine returns empty discovery without hitting Android backend.
	fl := newMobileFixture(t, true, false, false)
	w = fl.req(http.MethodGet, "/v1/machines/local/mobiles?include=capabilities", nil, nil)
	if w.Code != http.StatusOK || fl.backend.discoveries.Load() != 0 {
		t.Fatalf("local mobiles: %d discoveries=%d body=%s", w.Code, fl.backend.discoveries.Load(), w.Body)
	}
	var disc v1.MobileDiscovery
	if err := v1.DecodeMobileJSON(w.Body.Bytes(), &disc); err != nil || len(disc.Mobiles) != 0 || len(disc.Capabilities) != 0 {
		t.Fatalf("unexpected local discovery: %+v %v", disc, err)
	}
	if w := fl.req(http.MethodGet, "/v1/machines/missing/mobiles", nil, nil); w.Code != http.StatusNotFound {
		t.Fatalf("missing machine mobiles: %d", w.Code)
	}
}

func TestAndroidStrictLifecycle(t *testing.T) {
	f := newMobileFixture(t, false, false, false)
	base := "/v1/machines/" + testAndroidID

	// Discover capabilities.
	w := f.req(http.MethodGet, base+"/mobiles?include=capabilities", nil, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("discover: %d %s", w.Code, w.Body)
	}
	var disc v1.MobileDiscovery
	if err := v1.DecodeMobileJSON(w.Body.Bytes(), &disc); err != nil {
		t.Fatal(err)
	}
	if len(disc.Capabilities) != 2 || len(disc.Displays) != 1 || disc.Device == nil || disc.Device.Model != "Pixel 7" {
		t.Fatalf("unexpected discovery: %+v", disc)
	}

	// Open strict session.
	session := f.openShared(t)
	if session.Control.Token == "" || session.ControlEpoch != 1 || session.ControlOwner != "agent" {
		t.Fatalf("unexpected session: %+v", session)
	}
	sbase := base + "/mobiles/" + session.ID

	// Listing redacts control token.
	for _, suffix := range []string{"", "?include=capabilities"} {
		lw := f.req(http.MethodGet, base+"/mobiles"+suffix, nil, nil)
		if lw.Code != http.StatusOK || strings.Contains(lw.Body.String(), session.Control.Token) {
			t.Fatalf("listing%s leaked token or failed: %d %s", suffix, lw.Code, lw.Body)
		}
	}

	// Screenshot verifies X-Mobile-* headers.
	tokenHdr := http.Header{v1.MobileControlTokenHeader: {session.Control.Token}}
	sw := f.req(http.MethodGet, sbase+"/screenshot", nil, tokenHdr)
	if sw.Code != http.StatusOK || sw.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("screenshot: %d ct=%q body=%s", sw.Code, sw.Header().Get("Content-Type"), sw.Body)
	}
	obsID := sw.Header().Get(v1.MobileObservationIDHeader)
	if obsID == "" ||
		sw.Header().Get(v1.MobileDisplayIDHeader) != "0" ||
		sw.Header().Get(v1.MobileWidthHeader) != "108" ||
		sw.Header().Get(v1.MobileHeightHeader) != "240" ||
		sw.Header().Get(v1.MobileRotationHeader) != "0" ||
		sw.Header().Get(v1.MobileDPIHeader) != "420" ||
		sw.Header().Get(v1.MobileScaleFactorHeader) != "2.625" {
		t.Fatalf("missing screenshot headers: %v", sw.Header())
	}

	// Snapshot verifies windows, tree, and X-Mobile-* headers.
	nw := f.req(http.MethodGet, sbase+"/snapshot?includeTree=true&windowId=win:1", nil, tokenHdr)
	if nw.Code != http.StatusOK || nw.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("snapshot: %d %s", nw.Code, nw.Body)
	}
	var snap v1.MobileSnapshot
	if err := v1.DecodeMobileJSON(nw.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Windows) != 1 || len(snap.Elements) != 1 || nw.Header().Get(v1.MobileObservationIDHeader) != snap.ObservationID || nw.Header().Get(v1.MobileRotationHeader) != "0" {
		t.Fatalf("unexpected snapshot: %+v headers=%v", snap, nw.Header())
	}

	// Re-take screenshot so tap uses the latest observation.
	sw = f.req(http.MethodGet, sbase+"/screenshot", nil, tokenHdr)
	if sw.Code != http.StatusOK {
		t.Fatalf("screenshot 2: %d", sw.Code)
	}
	obsID = sw.Header().Get(v1.MobileObservationIDHeader)

	// Action.
	act := v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(10), Y: new(20),
		ControlToken: session.Control.Token, ExpectedEpoch: 1, ObservationID: obsID,
	}
	aw := f.req(http.MethodPost, sbase+"/actions", desktopJSON(t, act), nil)
	if aw.Code != http.StatusOK {
		t.Fatalf("action: %d %s", aw.Code, aw.Body)
	}
	var receipt v1.MobileActionResult
	if err := v1.DecodeMobileJSON(aw.Body.Bytes(), &receipt); err != nil || !receipt.OK || receipt.Delivery != v1.DesktopDeliveryVerified {
		t.Fatalf("unexpected action receipt: %+v %v", receipt, err)
	}

	// Control transfer using mobileauth.SignControl.
	ctrlReq := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	sig, err := mobileauth.SignControl(f.key, testAndroidID, session.ID, "manual", 1)
	if err != nil {
		t.Fatal(err)
	}
	cw := f.req(http.MethodPost, sbase+"/control", desktopJSON(t, ctrlReq), http.Header{mobileauth.AuthorizationHeader: {sig}})
	if cw.Code != http.StatusOK {
		t.Fatalf("control: %d %s", cw.Code, cw.Body)
	}
	var grant v1.DesktopControlResult
	if err := v1.DecodeMobileJSON(cw.Body.Bytes(), &grant); err != nil || grant.ControlOwner != "manual" || grant.ControlEpoch != 2 || grant.Token == "" {
		t.Fatalf("unexpected control receipt: %+v %v", grant, err)
	}

	// Close.
	dw := f.req(http.MethodDelete, sbase, nil, nil)
	if dw.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", dw.Code, dw.Body)
	}

	// Also confirm client.StrictMobile interoperability end-to-end.
	f.backend.driver = newMockMobileDriver(testAndroidID)
	ts := httptest.NewServer(f.Server)
	t.Cleanup(ts.Close)
	api, err := client.New(ts.URL, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	handle, info, err := api.OpenStrictMobile(t.Context(), testAndroidID, v1.MobileStrictCreate{DisplayID: "0", Require: testMobileSharedProfile()})
	if err != nil {
		t.Fatalf("client OpenStrictMobile: %v", err)
	}
	if _, err := handle.Screenshot(t.Context(), info.Control.Token); err != nil {
		t.Fatalf("client Screenshot: %v", err)
	}
	if err := handle.Close(t.Context()); err != nil {
		t.Fatalf("client Close: %v", err)
	}
}

func TestAndroidStrictNegativeAndIsolation(t *testing.T) {
	f := newMobileFixture(t, false, false, false)
	base := "/v1/machines/" + testAndroidID

	// Missing and bad Content-Digest rejected.
	body := desktopJSON(t, v1.MobileStrictCreate{DisplayID: "0", Require: testMobileSharedProfile()})
	desktopRejectionBody(t, f.req(http.MethodPost, base+"/mobiles/strict", body, nil), 400, "invalid_request")
	desktopRejectionBody(t, f.req(http.MethodPost, base+"/mobiles/strict", body, http.Header{v1.ContentDigestHeader: {"sha-256=:AAAA:"}}), 400, "invalid_request")

	// No legacy POST /mobiles route.
	if w := f.req(http.MethodPost, base+"/mobiles", body, nil); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("legacy POST /mobiles: %d", w.Code)
	}

	// Root and TCP devices filtered out when runtime flags are false, and Discover is never called.
	f.backend.discoveries.Store(0)
	for _, blocked := range []string{testAndroidRootID, testAndroidTCPID, testAndroidOtherID} {
		w := f.req(http.MethodGet, "/v1/machines/"+blocked+"/mobiles?include=capabilities", nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("blocked %s discovery: %d %s", blocked, w.Code, w.Body)
		}
		var d v1.MobileDiscovery
		if err := v1.DecodeMobileJSON(w.Body.Bytes(), &d); err != nil || len(d.Capabilities) != 0 || len(d.Displays) != 0 {
			t.Fatalf("blocked %s exposed capabilities: %+v %v", blocked, d, err)
		}
	}
	if f.backend.discoveries.Load() != 0 {
		t.Fatalf("Discover called %d times for unpermitted devices", f.backend.discoveries.Load())
	}

	// With AllowAndroidRoot and AllowAndroidInsecureTCP enabled, both become discoverable.
	fp := newMobileFixture(t, false, true, true)
	w := fp.req(http.MethodGet, "/v1/machines", nil, nil)
	var machines []v1.Machine
	if err := json.Unmarshal(w.Body.Bytes(), &machines); err != nil || len(machines) != 3 {
		t.Fatalf("expected 3 devices with root+tcp enabled, got %d (%v)", len(machines), err)
	}

	// Domain separation: desktopauth.SignControl rejected on mobile control transfer.
	session := f.openShared(t)
	sbase := base + "/mobiles/" + session.ID
	desktopSig, err := desktopauth.SignControl(f.key, testAndroidID, session.ID, "manual", 1)
	if err != nil {
		t.Fatal(err)
	}
	ctrlBody := desktopJSON(t, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1})
	checkDesktopNonDelivery(t, f.req(http.MethodPost, sbase+"/control", ctrlBody, http.Header{mobileauth.AuthorizationHeader: {desktopSig}}), 403, "denied")

	// Stray X-Desktop-* header rejected on mobile screenshot.
	badHdr := http.Header{v1.MobileControlTokenHeader: {session.Control.Token}, "X-Desktop-Control-Token": {session.Control.Token}}
	desktopRejectionBody(t, f.req(http.MethodGet, sbase+"/screenshot", nil, badHdr), 400, "invalid_request")

	// No screencast route over HTTP or tunnel WS.
	if w := f.req(http.MethodGet, sbase+"/screencast", nil, nil); w.Code != http.StatusNotFound {
		t.Fatalf("GET screencast: %d", w.Code)
	}
	stream := newMemoryPreviewConn(t)
	var wsErr *tunnel.WSCloseError
	if err := f.HandleTunnelWS(stream.ctx, sbase+"/screencast", nil, stream); !errors.As(err, &wsErr) || wsErr.Status != websocket.ClosePolicyViolation {
		t.Fatalf("tunnel mobile WS: %v", err)
	}

	// secure_window_blocked & mobile_locked return 409 with exact codes.
	tokenHdr := http.Header{v1.MobileControlTokenHeader: {session.Control.Token}}
	secErr := machine.ErrMobileSecureWindow
	f.driver.screenshotErr.Store(&secErr)
	desktopRejectionBody(t, f.req(http.MethodGet, sbase+"/screenshot", nil, tokenHdr), 409, v1.CodeSecureWindowBlocked)
	f.driver.screenshotErr.Store(nil)

	f.driver.locked.Store(true)
	desktopRejectionBody(t, f.req(http.MethodGet, sbase+"/screenshot", nil, tokenHdr), 409, v1.CodeMobileLocked)
	f.driver.locked.Store(false)

	// Valid screenshot, then failed action after dispatch -> 503 outcome_unknown + retry:false.
	sw := f.req(http.MethodGet, sbase+"/screenshot", nil, tokenHdr)
	if sw.Code != http.StatusOK {
		t.Fatalf("screenshot: %d %s", sw.Code, sw.Body)
	}
	obsID := sw.Header().Get(v1.MobileObservationIDHeader)
	f.driver.afterSend.Store(true)
	act := v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(1), Y: new(2),
		ControlToken: session.Control.Token, ExpectedEpoch: 1, ObservationID: obsID,
	}
	aw := f.req(http.MethodPost, sbase+"/actions", desktopJSON(t, act), nil)
	e := desktopRejectionBody(t, aw, 503, v1.CodeOutcomeUnknown)
	if e.Retry == nil || *e.Retry || e.Delivery != "" {
		t.Fatalf("expected retry:false without delivery, got %+v", e)
	}

	// Policy revocation mid-session cancels and hides the session on listMobiles.
	f.writePolicy(t)
	lw := f.req(http.MethodGet, base+"/mobiles?include=capabilities", nil, nil)
	if lw.Code != http.StatusOK {
		t.Fatalf("list after revoke: %d %s", lw.Code, lw.Body)
	}
	var after v1.MobileDiscovery
	if err := v1.DecodeMobileJSON(lw.Body.Bytes(), &after); err != nil || len(after.Mobiles) != 0 {
		t.Fatalf("revoked session still listed: %+v %v", after, err)
	}
}

func TestAndroidTunnelResponseHeadersPreserved(t *testing.T) {
	f := newMobileFixture(t, false, false, false)
	session := f.openShared(t)
	path := "/v1/machines/" + testAndroidID + "/mobiles/" + session.ID + "/screenshot"

	type resStart struct {
		Type     string      `json:"type"`
		StreamID string      `json:"streamID"`
		Status   int         `json:"status"`
		Headers  http.Header `json:"headers"`
	}
	got := make(chan resStart, 1)
	errCh := make(chan error, 1)
	upgrader := websocket.Upgrader{}
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			errCh <- err
			return
		}
		defer closeServerTestResource(t, conn)
		start := map[string]any{
			"type": "req_start", "streamID": "s1", "method": http.MethodGet, "path": path,
			"headers": http.Header{v1.MobileControlTokenHeader: {session.Control.Token}},
		}
		if err := conn.WriteJSON(start); err != nil {
			errCh <- err
			return
		}
		if err := conn.WriteJSON(map[string]any{"type": "req_end", "streamID": "s1"}); err != nil {
			errCh <- err
			return
		}
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				errCh <- err
				return
			}
			if kind != websocket.TextMessage {
				continue
			}
			var frame resStart
			if err := json.Unmarshal(data, &frame); err == nil && frame.Type == "res_start" {
				got <- frame
				return
			}
		}
	}))
	t.Cleanup(hub.Close)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- tunnel.Run(ctx, tunnel.Config{
			Credentials: tunnel.Credentials{
				ServerURL: hub.URL, NodePublicID: "node-1", TunnelToken: "tok-1", TunnelPath: "/tunnel",
			},
			Handler:           f.Server,
			LocalServerToken:  strings.Repeat("t", 32),
			AllowInsecureHTTP: true,
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	select {
	case frame := <-got:
		if frame.Status != http.StatusOK {
			t.Fatalf("tunnel screenshot status = %d", frame.Status)
		}
		for key, want := range map[string]string{
			v1.MobileDisplayIDHeader:   "0",
			v1.MobileWidthHeader:       "108",
			v1.MobileHeightHeader:      "240",
			v1.MobileRotationHeader:    "0",
			v1.MobileDPIHeader:         "420",
			v1.MobileScaleFactorHeader: "2.625",
		} {
			if frame.Headers.Get(key) != want {
				t.Errorf("tunnel header %s = %q, want %q", key, frame.Headers.Get(key), want)
			}
		}
		if frame.Headers.Get(v1.MobileObservationIDHeader) == "" {
			t.Error("tunnel dropped X-Mobile-Observation-Id")
		}
	case err := <-errCh:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for tunnel res_start")
	}
}

func TestServerInjectedAndroidBackendAndOnDevice(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	privDir := filepath.Join(root, "private")
	if err := platform.MkdirAllPrivate(privDir); err != nil {
		t.Fatal(err)
	}
	policyPath := filepath.Join(privDir, "mobile-policy.json")
	profile := testMobileReadOnlyProfile()
	profile.PrivilegeTier = v1.MobilePrivilegeAppSandbox
	rawPolicy, err := json.Marshal(map[string]any{
		"version": 1,
		"devices": []any{mobilePolicyGrant(testAndroidID, v1.MobileTransportOnDevice, false, profile)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WritePrivateFile(policyPath, rawPolicy); err != nil {
		t.Fatal(err)
	}
	driver := newMockMobileDriver(testAndroidID)
	onDevice := android.DeviceInfo{
		ID: testAndroidID, Transport: v1.MobileTransportOnDevice, Arch: "arm64",
		BuildFingerprint: testAndroidFP, BootID: "boot-od", State: v1.Running,
	}
	backend := &mockAndroidBackend{driver: driver, devices: map[string]android.DeviceInfo{testAndroidID: onDevice}}
	base := Config{
		Token:            strings.Repeat("t", 32),
		AllowAndroid:     true,
		MobilePolicyFile: policyPath,
		AndroidBackend:   backend,
	}
	for _, bad := range []func(*Config){
		func(c *Config) { c.ADBExecutable = "/bin/adb" },
		func(c *Config) { c.AndroidAgentJAR = "/tmp/agent.jar" },
		func(c *Config) { c.AllowAndroidSandbox = true },
	} {
		cfg := base
		bad(&cfg)
		if _, err := New(cfg); err == nil {
			t.Fatal("expected conflicting AndroidBackend flag to fail")
		}
	}
	s, err := New(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	out, err := s.mobileDiscovery(t.Context(), testAndroidID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := out.instances[v1.MobilePrivilegeAppSandbox]; got != "boot-od-uid--1" {
		t.Fatalf("app_sandbox instance = %q, want boot-od-uid--1", got)
	}
}
