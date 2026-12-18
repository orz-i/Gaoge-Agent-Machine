package android

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/mobile"
)

type fakeProcess struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter
	killed  atomic.Bool
	killErr error
	waitErr error
	waitCh  chan struct{}
	once    sync.Once
}

func newFakeProcess() *fakeProcess {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errR, errW := io.Pipe()
	return &fakeProcess{
		stdinR: inR, stdinW: inW,
		stdoutR: outR, stdoutW: outW,
		stderrR: errR, stderrW: errW,
		waitCh: make(chan struct{}),
	}
}

func (p *fakeProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *fakeProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *fakeProcess) Stderr() io.ReadCloser { return p.stderrR }
func (p *fakeProcess) Kill() error {
	p.killed.Store(true)
	p.finish()
	return p.killErr
}

func (p *fakeProcess) Wait() error {
	<-p.waitCh
	return p.waitErr
}

func (p *fakeProcess) finish() {
	p.once.Do(func() {
		closeResource(p.stdoutW)
		closeResource(p.stderrW)
		closeResource(p.stdinR)
		close(p.waitCh)
	})
}

type fakeAgentHarness struct {
	jarPath     string
	backend     *Backend
	device      DeviceInfo
	target      DeviceTarget
	runner      *stubRunner
	proc        *fakeProcess
	listener    net.Listener
	port        int
	remoteHash  string
	remoteAfter string
	readyLine   string
	helloUID    int
	pushCount   atomic.Int32
	removeCount atomic.Int32
	removeErr   error
	stateUID    int
	expectedUID int
	displayID   string
	display     v1.MobileDisplay
	shotMode    string
	actionMode  string
	shotDisplay string
	actionStart chan struct{}
	stopSeen    chan struct{}
	stopOnce    sync.Once
	mu          sync.Mutex
	authedToken string
}

func newFakeAgentHarness(t *testing.T) *fakeAgentHarness {
	t.Helper()
	jarPath := writeTempJAR(t, []byte("fake-dex-jar-payload"))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { closeResource(ln) })
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("unexpected addr type %T", ln.Addr())
	}

	h := &fakeAgentHarness{
		jarPath:     jarPath,
		listener:    ln,
		port:        tcpAddr.Port,
		readyLine:   "READY pid=1234 uid=2000 version=" + WorkerVersion + " sdk=35\n",
		helloUID:    2000,
		stateUID:    2000,
		expectedUID: 2000,
		displayID:   "0",
		display: v1.MobileDisplay{
			ID: "0", Name: "Built-in Screen", Primary: true, Width: 1080, Height: 2400,
			DPI: 420, ScaleFactor: 2.625,
		},
		actionStart: make(chan struct{}, 1),
		stopSeen:    make(chan struct{}),
	}
	h.runner = &stubRunner{
		run:   h.handleADBRun,
		start: h.handleADBStart,
	}
	b, err := Open(Options{AgentJAR: jarPath, Runner: h.runner})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	h.backend = b
	hexDigest := strings.TrimPrefix(b.WorkerSHA256(), "sha256:")
	h.remoteAfter = hexDigest + "  /data/local/tmp/gam-agent.jar\n"
	h.device = DeviceInfo{
		ID:               "android-" + strings.Repeat("b", 64),
		Serial:           "SER001",
		Transport:        "usb",
		TransportID:      "1",
		BuildFingerprint: "google/dev:15",
		BootID:           "boot-1",
		State:            v1.Running,
	}
	h.target = DeviceTarget{
		MachineID:        h.device.ID,
		BuildFingerprint: h.device.BuildFingerprint,
		WorkerVersion:    WorkerVersion,
		WorkerSHA256:     b.WorkerSHA256(),
		Transport:        "usb",
	}
	go h.serve()
	return h
}

func (h *fakeAgentHarness) handleADBRun(_ context.Context, args []string, stdout, _ io.Writer) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(args) >= 4 && args[2] == "shell" && args[3] == "sha256sum" {
		if h.remoteHash == "" {
			return 1, nil
		}
		writeString(stdout, h.remoteHash)
		return 0, nil
	}
	if len(args) >= 3 && args[2] == "push" {
		h.pushCount.Add(1)
		h.remoteHash = h.remoteAfter
		return 0, nil
	}
	if len(args) >= 4 && args[2] == "shell" && args[3] == "chmod" {
		return 0, nil
	}
	if slices.Equal(args, []string{"-s", "SER001", "shell", displayScript}) {
		writeString(stdout, "Physical size: 1080x2400\nPhysical density: 420\n")
		return 0, nil
	}
	if len(args) >= 4 && args[2] == "forward" && args[3] == "tcp:0" {
		writeString(stdout, strconv.Itoa(h.port)+"\n")
		return 0, nil
	}
	if len(args) >= 5 && args[2] == "forward" && args[3] == "--remove" && args[4] == fmt.Sprintf("tcp:%d", h.port) {
		h.removeCount.Add(1)
		return 0, h.removeErr
	}
	return 1, fmt.Errorf("unexpected adb args: %v", args)
}

func (h *fakeAgentHarness) handleADBStart(ctx context.Context, _ []string) (Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	proc := newFakeProcess()
	context.AfterFunc(ctx, func() {
		proc.waitErr = errors.New("killed by context cancel")
		ignoreError(proc.Kill())
	})
	h.mu.Lock()
	h.proc = proc
	ready := h.readyLine
	h.mu.Unlock()
	go func() {
		line, err := bufio.NewReader(proc.stdinR).ReadString('\n')
		if err != nil {
			proc.finish()
			return
		}
		h.mu.Lock()
		h.authedToken = strings.TrimSpace(line)
		h.mu.Unlock()
		writeString(proc.stdoutW, ready)
	}()
	return proc, nil
}

func (h *fakeAgentHarness) serve() {
	for {
		conn, err := h.listener.Accept()
		if err != nil {
			return
		}
		go h.serveConn(conn)
	}
}

func (h *fakeAgentHarness) serveConn(conn net.Conn) {
	defer closeResource(conn)
	var heldActionID uint64
	for {
		frame, err := readFrame(conn)
		if err != nil {
			return
		}
		id, err := headerUint64(frame.raw, "id")
		if err != nil {
			return
		}
		h.mu.Lock()
		expectedToken := h.authedToken
		helloUID := h.helloUID
		stateUID := h.stateUID
		expectedUID := h.expectedUID
		displayID := h.displayID
		display := h.display
		shotMode := h.shotMode
		actionMode := h.actionMode
		h.mu.Unlock()
		switch headerString(frame.header, "op") {
		case "hello":
			ok := headerString(frame.header, "token") == expectedToken && helloUID == expectedUID
			ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": ok, "uid": helloUID, "workerVersion": WorkerVersion, "displayId": displayID}, nil))
		case "state":
			ignoreError(writeFrame(conn, map[string]any{
				"id": id, "ok": true, "uid": stateUID, "locked": false, "view": "v1", "activePackage": "com.example.app",
				"display": map[string]any{
					"id": display.ID, "name": display.Name, "primary": display.Primary,
					"width": display.Width, "height": display.Height, "rotation": display.Rotation,
					"dpi": display.DPI, "scaleFactor": display.ScaleFactor,
				},
				"windows": []any{},
			}, nil))
		case "screenshot":
			h.mu.Lock()
			h.shotDisplay = headerString(frame.header, "displayId")
			h.mu.Unlock()
			switch shotMode {
			case "secure":
				ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": false, "errorCode": "secure_window_blocked"}, nil))
			case "locked":
				ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": false, "errorCode": "mobile_locked"}, nil))
			case "empty":
				ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": true, "displayId": displayID, "width": display.Width, "height": display.Height}, nil))
			default:
				png := []byte{0x89, 'P', 'N', 'G'}
				ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": true, "displayId": displayID, "width": display.Width, "height": display.Height, "rotation": display.Rotation, "dpi": display.DPI, "scaleFactor": display.ScaleFactor, "payloadBytes": len(png)}, png))
			}
		case "snapshot":
			ignoreError(writeFrame(conn, map[string]any{
				"id": id, "ok": true, "uid": 2000, "activePackage": "com.example.app",
				"display":  map[string]any{"id": display.ID, "width": display.Width, "height": display.Height, "primary": true},
				"windows":  []any{map[string]any{"id": "1", "title": "Main", "active": true}},
				"elements": []any{map[string]any{"ref": "e0", "windowId": "1", "checked": true, "password": true, "value": "secret", "name": "pw", "contentDesc": "pw"}},
			}, nil))
		case "action":
			switch actionMode {
			case "not_delivered":
				ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": false, "delivered": false, "errorCode": "stale_view"}, nil))
			case "block_swipe":
				heldActionID = id
				select {
				case h.actionStart <- struct{}{}:
				default:
				}
			default:
				ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": true, "delivered": true, "effectReadBack": true, "activePackage": "com.example.app"}, nil))
			}
		case "stop":
			h.stopOnce.Do(func() { close(h.stopSeen) })
			ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": true, "released": true}, nil))
			if heldActionID != 0 {
				ignoreError(writeFrame(conn, map[string]any{"id": heldActionID, "ok": false, "delivered": true, "errorCode": "cancelled"}, nil))
				heldActionID = 0
			}
		case "close":
			ignoreError(writeFrame(conn, map[string]any{"id": id, "ok": true, "reclaimed": true}, nil))
			return
		}
	}
}

func TestDriverLifecycleOperationsAndMidSwipeCancel(t *testing.T) {
	t.Parallel()
	h := newFakeAgentHarness(t)
	drv, err := newDriver(t.Context(), h.backend, h.device, h.target, v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeADBShell)}, nil)
	if err != nil {
		t.Fatalf("newDriver: %v", err)
	}
	if h.pushCount.Load() != 1 {
		t.Fatalf("expected 1 push on initial deploy, got %d", h.pushCount.Load())
	}

	binding, err := drv.Binding(t.Context(), mobile.Target{})
	if err != nil {
		t.Fatalf("Binding: %v", err)
	}
	if binding.MachineID != h.device.ID || binding.Instance != h.backend.InstanceFingerprint(h.device, 2000) || binding.View != "v1" {
		t.Fatalf("unexpected binding: %+v", binding)
	}
	if err := binding.Bound.Validate(); err != nil {
		t.Fatalf("read_only bound profile must preserve non-nil empty Actions: %v", err)
	}

	// Screenshot happy path + secure + locked + empty.
	shot, err := drv.Screenshot(t.Context())
	if err != nil || len(shot.PNG) == 0 || shot.Width != 1080 {
		t.Fatalf("Screenshot: shot=%+v err=%v", shot, err)
	}
	h.mu.Lock()
	h.shotMode = "secure"
	h.mu.Unlock()
	if _, err := drv.Screenshot(t.Context()); !errors.Is(err, mobile.ErrSecureWindowBlocked) {
		t.Fatalf("expected ErrSecureWindowBlocked, got %v", err)
	}
	h.mu.Lock()
	h.shotMode = "locked"
	h.mu.Unlock()
	if _, err := drv.Screenshot(t.Context()); !errors.Is(err, mobile.ErrLocked) {
		t.Fatalf("expected ErrLocked, got %v", err)
	}
	h.mu.Lock()
	h.shotMode = "empty"
	h.mu.Unlock()
	if _, err := drv.Screenshot(t.Context()); err == nil {
		t.Fatal("expected empty screenshot rejected")
	}

	// Snapshot with checked bool + password redaction.
	snap, err := drv.Snapshot(t.Context(), v1.DesktopElementQuery{IncludeTree: true, WindowID: "1"})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.Elements) != 1 || snap.Elements[0].Checked != "true" || snap.Elements[0].Value != "" || snap.Elements[0].Name != "" {
		t.Fatalf("unexpected snapshot elements: %+v", snap.Elements)
	}

	// Execute success & not-delivered & mid-swipe cancel.
	passthrough := func(batch func() error) error { return batch() }
	receipt, err := drv.Execute(t.Context(), v1.MobileStrictAction{Kind: "tap", X: new(5), Y: new(5)}, passthrough)
	if err != nil || !receipt.EffectReadBack {
		t.Fatalf("Execute tap: receipt=%+v err=%v", receipt, err)
	}
	h.mu.Lock()
	h.actionMode = "not_delivered"
	h.mu.Unlock()
	if _, err := drv.Execute(t.Context(), v1.MobileStrictAction{Kind: "tap", X: new(5), Y: new(5)}, passthrough); !errors.Is(err, mobile.ErrNotDelivered) || !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("expected ErrNotDelivered + ErrElementStale, got %v", err)
	}
	h.mu.Lock()
	h.actionMode = "block_swipe"
	h.mu.Unlock()
	swipeCtx, cancelSwipe := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		_, err := drv.Execute(swipeCtx, v1.MobileStrictAction{Kind: "swipe", StartX: new(0), StartY: new(0), EndX: new(100), EndY: new(100), DurationMS: new(500)}, passthrough)
		errCh <- err
	}()
	select {
	case <-h.actionStart:
	case <-time.After(time.Second):
		t.Fatal("swipe did not reach fake agent")
	}
	cancelSwipe()
	select {
	case err := <-errCh:
		if !errors.Is(err, mobile.ErrOutcomeUnknown) {
			t.Fatalf("expected ErrOutcomeUnknown on mid-swipe cancel, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Execute did not return after cancel")
	}
	select {
	case <-h.stopSeen:
	case <-time.After(time.Second):
		t.Fatal("expected stop op on mid-swipe cancel")
	}

	// Wrong state uid triggers ErrEvidenceLost.
	h.mu.Lock()
	h.stateUID = 0
	h.mu.Unlock()
	if _, err := drv.Binding(t.Context(), mobile.Target{}); !errors.Is(err, mobile.ErrEvidenceLost) {
		t.Fatalf("expected ErrEvidenceLost on uid drift, got %v", err)
	}

	// Close kills process and removes forward, idempotently.
	if err := drv.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := drv.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if !h.proc.killed.Load() || h.removeCount.Load() != 1 {
		t.Fatalf("expected process killed and forward removed once, killed=%v removed=%d", h.proc.killed.Load(), h.removeCount.Load())
	}

	// Second deploy with matching remote hash skips push.
	drv2, err := newDriver(t.Context(), h.backend, h.device, h.target, v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeADBShell)}, nil)
	if err != nil {
		t.Fatalf("second newDriver: %v", err)
	}
	if h.pushCount.Load() != 1 {
		t.Fatalf("expected push skipped when remote hash matches, got %d", h.pushCount.Load())
	}
	if err := drv2.Close(); err != nil {
		t.Fatalf("close drv2: %v", err)
	}

	// Cancelling the startup context (as DELETE does via c.cancel()) must not
	// prematurely kill adb before the graceful close handshake completes.
	startCtx, cancelStart := context.WithCancel(t.Context())
	drv3, err := newDriver(startCtx, h.backend, h.device, h.target, v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeADBShell)}, nil)
	if err != nil {
		t.Fatalf("third newDriver: %v", err)
	}
	cancelStart()
	if err := drv3.Close(); err != nil {
		t.Fatalf("close drv3 after startup ctx cancel: %v", err)
	}
}

func TestDriverRejectsTamperingAndWrongUID(t *testing.T) {
	t.Parallel()
	// Local JAR tampering.
	h := newFakeAgentHarness(t)
	if err := os.WriteFile(h.jarPath, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newDriver(t.Context(), h.backend, h.device, h.target, v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeADBShell)}, nil); err == nil {
		t.Fatal("expected tampered local JAR rejected")
	}

	// Wrong READY uid.
	h2 := newFakeAgentHarness(t)
	h2.readyLine = "READY pid=1234 uid=0 version=" + WorkerVersion + " sdk=35\n"
	if _, err := newDriver(t.Context(), h2.backend, h2.device, h2.target, v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeADBShell)}, nil); err == nil {
		t.Fatal("expected wrong READY uid rejected")
	}
	if !h2.proc.killed.Load() {
		t.Fatal("expected process killed after READY uid mismatch")
	}

	// Wrong handshake uid removes forward and kills process.
	h3 := newFakeAgentHarness(t)
	h3.helloUID = 0
	if _, err := newDriver(t.Context(), h3.backend, h3.device, h3.target, v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeADBShell)}, nil); err == nil {
		t.Fatal("expected wrong hello uid rejected")
	}
	if !h3.proc.killed.Load() || h3.removeCount.Load() != 1 {
		t.Fatalf("expected cleanup on hello failure, killed=%v removed=%d", h3.proc.killed.Load(), h3.removeCount.Load())
	}

	// Remote hash mismatch after push.
	h4 := newFakeAgentHarness(t)
	h4.remoteAfter = strings.Repeat("0", 64) + "  /data/local/tmp/gam-agent.jar\n"
	if _, err := newDriver(t.Context(), h4.backend, h4.device, h4.target, v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeADBShell)}, nil); err == nil {
		t.Fatal("expected remote SHA-256 mismatch rejected")
	}
}

func TestDriverCloseReportsForwardErrorAndSkipsDuplicateClose(t *testing.T) {
	t.Parallel()
	h := newFakeAgentHarness(t)
	h.removeErr = errors.New("adb forward remove failed")
	drv, err := newDriver(t.Context(), h.backend, h.device, h.target, v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeADBShell)}, nil)
	if err != nil {
		t.Fatalf("newDriver: %v", err)
	}
	// Caller-cancelled Binding does not report ErrEvidenceLost.
	cCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := drv.Binding(cCtx, mobile.Target{}); !errors.Is(err, context.Canceled) || errors.Is(err, mobile.ErrEvidenceLost) {
		t.Fatalf("cancelled Binding: got %v", err)
	}
	if err := drv.Close(); !errors.Is(err, h.removeErr) {
		t.Fatalf("expected forward remove error, got %v", err)
	}
	if !slices.Contains(h.runner.calls[len(h.runner.calls)-1], "--remove") {
		t.Fatalf("expected forward --remove call, got %v", h.runner.calls[len(h.runner.calls)-1])
	}
}

func TestDriverRootLaunchAndUIDIdentity(t *testing.T) {
	t.Parallel()
	h := newFakeAgentHarness(t)
	h.expectedUID, h.helloUID, h.stateUID = 0, 0, 0
	h.readyLine = "READY pid=1234 uid=0 version=" + WorkerVersion + " sdk=35\n"
	rootProfile := readOnlyProfile(v1.MobilePrivilegeRoot)
	drv, err := newDriver(t.Context(), h.backend, h.device, h.target,
		v1.MobileStrictCreate{Require: rootProfile}, &RootAccess{ViaADBD: true})
	if err != nil {
		t.Fatalf("root newDriver: %v", err)
	}
	defer func() {
		if err := drv.Close(); err != nil {
			t.Errorf("root driver Close: %v", err)
		}
	}()
	binding, err := drv.Binding(t.Context(), mobile.Target{})
	if err != nil {
		t.Fatalf("root Binding: %v", err)
	}
	if binding.Instance != h.backend.InstanceFingerprint(h.device, 0) {
		t.Fatalf("root fingerprint used the wrong UID: %q", binding.Instance)
	}
	launch := findLaunchCall(h.runner, "--mode=root")
	wantPrefix := []string{"-s", h.device.Serial, "shell", "CLASSPATH=" + remotePathForTest(h), "app_process", "/data/local/tmp", "com.gaoge.gam.agent.Main", "--mode=root"}
	if len(launch) < len(wantPrefix) || !slices.Equal(launch[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("root launch = %v, want prefix %v", launch, wantPrefix)
	}

	h2 := newFakeAgentHarness(t)
	h2.expectedUID, h2.helloUID, h2.stateUID = 0, 0, 0
	h2.readyLine = "READY pid=1234 uid=2000 version=" + WorkerVersion + " sdk=35\n"
	if _, err := newDriver(t.Context(), h2.backend, h2.device, h2.target,
		v1.MobileStrictCreate{Require: rootProfile}, &RootAccess{ViaADBD: true}); err == nil {
		t.Fatal("root driver accepted a shell-UID READY identity")
	}
	if !h2.proc.killed.Load() {
		t.Fatal("root UID mismatch did not terminate the worker")
	}
}

func TestAgentLaunchArgsUsesQuotedSuCommand(t *testing.T) {
	t.Parallel()
	request := v1.MobileStrictCreate{Require: readOnlyProfile(v1.MobilePrivilegeRoot)}
	agentCmd := []string{
		"env", "CLASSPATH=/data/local/tmp/gam-agent-0123456789abcdef.jar",
		"app_process", "/data/local/tmp", "com.gaoge.gam.agent.Main",
		"--mode=root", "--socket=gam-agent-0123456789abcdef0123456789abcdef",
	}
	joined, err := posixJoin(agentCmd)
	if err != nil {
		t.Fatal(err)
	}
	got, err := agentLaunchArgs("SER001", "/data/local/tmp/gam-agent-0123456789abcdef.jar",
		"gam-agent-0123456789abcdef0123456789abcdef", request,
		&RootAccess{SUArgs: []string{"su", "-c"}}, 320)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-s", "SER001", "shell", "-T", "su -c " + posixQuote(joined)}
	if !slices.Equal(got, want) {
		t.Fatalf("su -c argv = %#v, want %#v", got, want)
	}
}

func TestManagedDriverUsesVirtualDisplayEvidence(t *testing.T) {
	t.Parallel()
	h := newFakeAgentHarness(t)
	h.displayID = "5"
	h.display = v1.MobileDisplay{
		ID: "5", Name: "Managed Display", Width: 720, Height: 1280,
		DPI: 420, ScaleFactor: 2.625,
	}
	h.readyLine = "READY pid=1234 uid=2000 version=" + WorkerVersion + " sdk=35 displayId=5\n"
	profile := sharedProfile(v1.MobileTargetManaged, v1.MobilePolicyShared,
		v1.MobilePrivilegeADBShell, []string{"com.example.app"})
	request := v1.MobileStrictCreate{Width: 720, Height: 1280, Require: profile}
	drv, err := newDriver(t.Context(), h.backend, h.device, h.target, request, nil)
	if err != nil {
		t.Fatalf("managed newDriver: %v", err)
	}
	defer func() {
		if err := drv.Close(); err != nil {
			t.Errorf("managed driver Close: %v", err)
		}
	}()
	binding, err := drv.Binding(t.Context(), mobile.Target{})
	if err != nil {
		t.Fatalf("managed Binding: %v", err)
	}
	if binding.Display.ID != "5" || binding.IsolationID == "" || !strings.HasPrefix(binding.IsolationID, "vd-") {
		t.Fatalf("managed binding omitted virtual display evidence: %+v", binding)
	}
	if want := []string{
		v1.MobileSharedChannelAudio, v1.MobileSharedChannelClipboard, v1.MobileSharedChannelNotifications,
	}; !slices.Equal(binding.SharedChannels, want) {
		t.Fatalf("managed shared channels = %v, want %v", binding.SharedChannels, want)
	}
	launch := findLaunchCall(h.runner, "--mode=shell")
	for _, want := range []string{"--display-width=720", "--display-height=1280", "--display-dpi=420"} {
		if !slices.Contains(launch, want) {
			t.Errorf("managed launch args %v do not include %q", launch, want)
		}
	}
	shot, err := drv.Screenshot(t.Context())
	if err != nil || shot.DisplayID != "5" {
		t.Fatalf("managed Screenshot = %+v, %v", shot, err)
	}
	h.mu.Lock()
	gotShotDisplay := h.shotDisplay
	h.mu.Unlock()
	if gotShotDisplay != "5" {
		t.Fatalf("screenshot requested display %q, want 5", gotShotDisplay)
	}
}

func TestActionRequestForwardsSettingsPut(t *testing.T) {
	t.Parallel()
	value := "0"
	request := actionRequest(v1.MobileStrictAction{
		Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSecure,
		SettingKey: "screen_brightness", SettingValue: &value,
	}, "view-1")
	for key, want := range map[string]string{
		"namespace":    v1.MobileSettingsNamespaceSecure,
		"settingKey":   "screen_brightness",
		"settingValue": "0",
	} {
		if got, ok := request[key].(string); !ok || got != want {
			t.Errorf("%s = %#v, want %q", key, request[key], want)
		}
	}
}

func findLaunchCall(runner *stubRunner, mode string) []string {
	runner.mu.Lock()
	defer runner.mu.Unlock()
	for _, call := range runner.calls {
		if slices.Contains(call, mode) {
			return slices.Clone(call)
		}
	}
	return nil
}

func remotePathForTest(h *fakeAgentHarness) string {
	remote, err := remoteAgentPath(h.target.WorkerSHA256)
	if err != nil {
		panic(err)
	}
	return remote
}

func TestStartConnectedSession(t *testing.T) {
	t.Parallel()
	dev := DeviceInfo{
		ID:               "android-" + strings.Repeat("a", 64),
		Transport:        v1.MobileTransportOnDevice,
		BuildFingerprint: "google/test/test:14/A/1:user/release-keys",
		BootID:           "boot-pipe",
		State:            v1.Running,
	}
	req := v1.MobileStrictCreate{
		DisplayID: "0",
		Require: v1.MobileProfile{
			Target:        v1.MobileTargetInteractive,
			InputPolicy:   v1.MobilePolicyReadOnly,
			PrivilegeTier: v1.MobilePrivilegeAppSandbox,
			Observations:  []string{v1.MobileObservationWindows},
			Actions:       []v1.MobileActionSpec{},
		},
	}
	workerSHA := "sha256:" + strings.Repeat("b", 64)
	if _, _, err := StartConnectedSession(t.Context(), ConnectedSessionOptions{}); err == nil {
		t.Fatal("expected nil Conn to fail")
	}
	for _, tc := range []struct {
		name    string
		uid     int
		version string
		wantErr bool
	}{
		{name: "uid_mismatch", uid: 99999, version: "android-app-1", wantErr: true},
		{name: "version_mismatch", uid: 10123, version: "wrong", wantErr: true},
		{name: "ok", uid: 10123, version: "android-app-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer closeResource(serverConn)
				for {
					frame, err := readFrame(serverConn)
					if err != nil {
						return
					}
					id, err := headerUint64(frame.raw, "id")
					if err != nil {
						return
					}
					switch headerString(frame.header, "op") {
					case "hello":
						ignoreError(writeFrame(serverConn, map[string]any{
							"id": id, "ok": true, "uid": tc.uid, "workerVersion": tc.version, "displayId": "0",
						}, nil))
					case "state", "snapshot":
						ignoreError(writeFrame(serverConn, map[string]any{
							"id": id, "ok": true, "uid": 10123, "locked": false, "view": "v-od", "activePackage": "com.demo.app",
							"display": map[string]any{"id": "0", "name": "Built-in", "primary": true, "width": 720, "height": 1600, "rotation": 0},
							"windows": []map[string]any{},
						}, nil))
					case "close":
						ignoreError(writeFrame(serverConn, map[string]any{"id": id, "ok": true, "reclaimed": true}, nil))
						return
					}
				}
			}()
			now := time.Now().UTC()
			opts := ConnectedSessionOptions{
				Mobile: mobile.Options{
					Info: v1.ComputerSession{
						ID: "ms-1", MachineID: dev.ID, Kind: "mobile",
						ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
					},
					Request: req,
					Discovery: v1.MobileDiscovery{
						Mobiles:      []v1.MobileSession{},
						Capabilities: []v1.MobileProfile{req.Require},
						Displays:     []v1.MobileDisplay{{ID: "0", Name: "Built-in", Primary: true, Width: 720, Height: 1600, Rotation: 0}},
						Device:       &v1.MobileDeviceInfo{Platform: "android", Transport: v1.MobileTransportOnDevice},
					},
					Reauthorize: func(context.Context) error { return nil },
				},
				Device: dev, Conn: clientConn, AuthToken: strings.Repeat("c", 64),
				ExpectedUID: 10123, WorkerVersion: "android-app-1", WorkerSHA256: workerSHA, DisplayID: "0",
			}
			sess, info, err := StartConnectedSession(t.Context(), opts)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected handshake failure")
				}
				<-done
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if info.DisplayID != "0" || info.Width != 720 {
				t.Fatalf("unexpected session info: %+v", info)
			}
			if _, err := sess.Snapshot(t.Context(), "", v1.DesktopElementQuery{}); err != nil {
				t.Fatal(err)
			}
			if err := sess.Close(); err != nil {
				t.Fatal(err)
			}
			<-done
		})
	}
}
