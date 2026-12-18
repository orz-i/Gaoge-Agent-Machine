package android

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/mobile"
)

var readyPattern = regexp.MustCompile(`^READY pid=([0-9]+) uid=([0-9]+) version=([^ ]+) sdk=([0-9]+)(?: displayId=([0-9]+))?$`)

type driver struct {
	backend *Backend
	device  DeviceInfo
	target  DeviceTarget
	bound   v1.MobileProfile

	process    Process
	procCancel context.CancelFunc
	stdin      io.WriteCloser
	stdout     io.ReadCloser
	stderr     io.ReadCloser
	client     *AgentClient
	port       int
	serial     string

	expectedUID    int
	displayID      string
	workerVersion  string
	workerSHA256   string
	isolationID    string
	sharedChannels []string

	viewMu   sync.RWMutex
	view     string
	once     sync.Once
	closeErr error
}

type readyInfo struct {
	uid       int
	version   string
	sdk       int
	displayID string
}

// ConnectedSessionOptions starts a mobile session over an already-connected
// Android agent socket.
type ConnectedSessionOptions struct {
	Mobile        mobile.Options
	Device        DeviceInfo
	Conn          net.Conn
	AuthToken     string
	ExpectedUID   int
	WorkerVersion string
	WorkerSHA256  string
	DisplayID     string
}

// StartConnectedSession reuses the Android driver for an already-connected
// agent, including its handshake, binding, observation, action, and teardown.
func StartConnectedSession(ctx context.Context, cfg ConnectedSessionOptions) (*mobile.Session, v1.MobileSession, error) {
	if cfg.Conn == nil {
		return nil, v1.MobileSession{}, errors.New("connected Android agent socket is required")
	}
	d := &driver{
		device: cfg.Device, bound: copyMobileProfile(cfg.Mobile.Request.Require), client: nil,
		expectedUID: cfg.ExpectedUID, displayID: cfg.DisplayID,
		workerVersion: cfg.WorkerVersion, workerSHA256: cfg.WorkerSHA256,
	}
	if err := d.handshakeAgent(ctx, cfg.Conn, cfg.AuthToken); err != nil {
		ignoreError(cfg.Conn.Close())
		return nil, v1.MobileSession{}, err
	}
	return mobile.New(ctx, cfg.Mobile, d)
}

func newDriver(ctx context.Context, backend *Backend, device DeviceInfo, target DeviceTarget, request v1.MobileStrictCreate, root *RootAccess) (mobile.Driver, error) {
	remote, err := prepareDriver(ctx, backend, device, target)
	if err != nil {
		return nil, err
	}
	if err := backend.ensureRemote(ctx, device.Serial, remote, target.WorkerSHA256); err != nil {
		return nil, err
	}
	nonce, err := randomHex(16)
	if err != nil {
		return nil, err
	}
	authToken, authBytes, err := randomHexBytes(32)
	if err != nil {
		return nil, err
	}
	defer zeroBytes(authBytes)
	socketName := "gam-agent-" + nonce
	expectedUID, ok := UIDForPrivilegeTier(request.Require.PrivilegeTier)
	if !ok {
		return nil, v1.ErrCapabilityUnavailable
	}
	d := &driver{
		backend: backend, device: device, target: target,
		bound: copyMobileProfile(request.Require), expectedUID: expectedUID, displayID: "0",
		workerVersion: WorkerVersion, workerSHA256: backend.workerSHA256, serial: device.Serial,
	}
	displayDPI := 320
	if request.Require.Target == v1.MobileTargetManaged {
		if display, err := backend.readDisplay(ctx, device.Serial); err == nil && display.DPI >= 120 && display.DPI <= 640 {
			displayDPI = display.DPI
		}
		switch request.Require.InputPolicy {
		case v1.MobilePolicyShared:
			d.isolationID = "vd-" + nonce
			d.sharedChannels = []string{
				v1.MobileSharedChannelAudio,
				v1.MobileSharedChannelClipboard,
				v1.MobileSharedChannelNotifications,
			}
		case v1.MobilePolicyIsolated:
			d.isolationID = "exclusive-" + device.ID[:16]
		}
	}
	if err := startDriverProcess(ctx, d, request, root, displayDPI, remote, socketName, authToken); err != nil {
		return nil, err
	}
	if err := d.connectAgent(ctx, socketName, authToken); err != nil {
		d.cleanupStartup()
		return nil, err
	}
	return d, nil
}

func prepareDriver(ctx context.Context, backend *Backend, device DeviceInfo, target DeviceTarget) (string, error) {
	if backend == nil || backend.runner == nil || ctx == nil {
		return "", errors.New("android backend and startup context are required")
	}
	if err := validateSerial(device.Serial); err != nil {
		return "", err
	}
	if device.Transport == "tcp" && !backend.opts.AllowInsecureTCP {
		return "", errors.New("insecure Android TCP transport is disabled")
	}
	if target.MachineID != device.ID || target.BuildFingerprint != device.BuildFingerprint || target.Transport != device.Transport || target.WorkerVersion != WorkerVersion || target.WorkerSHA256 != backend.workerSHA256 {
		return "", errors.New("android worker target does not match the backend")
	}
	if backend.agentJAR == "" {
		return "", errors.New("android agent JAR is required")
	}
	actual, err := hashRegularFile(backend.agentJAR, "Android agent JAR", 16<<20)
	if err != nil {
		return "", err
	}
	if actual != target.WorkerSHA256 {
		return "", errors.New("android agent JAR changed after discovery")
	}
	return remoteAgentPath(target.WorkerSHA256)
}

func startDriverProcess(ctx context.Context, d *driver, request v1.MobileStrictCreate, root *RootAccess, displayDPI int, remote, socket, token string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The driver owns the adb shell process lifetime so session cancellation
	// during DELETE lets closeAgent complete the graceful close handshake
	// before terminating the worker process.
	args, err := agentLaunchArgs(d.device.Serial, remote, socket, request, root, displayDPI)
	if err != nil {
		return err
	}
	process, procCancel, err := launchDriverProcess(d, args)
	if err != nil {
		return err
	}
	d.process, d.procCancel = process, procCancel
	if err := d.prepareProcessStreams(token); err != nil {
		return err
	}
	ready, err := awaitReady(ctx, d.stdout)
	if err != nil {
		d.cleanupStartup()
		return err
	}
	return d.validateReady(request, ready)
}

func launchDriverProcess(d *driver, args []string) (Process, context.CancelFunc, error) {
	procCtx, procCancel := context.WithCancel(context.Background())
	process, err := d.backend.runner.Start(procCtx, args)
	if err != nil {
		procCancel()
		return nil, nil, err
	}
	return process, procCancel, nil
}

func (d *driver) prepareProcessStreams(token string) error {
	d.stdin, d.stdout, d.stderr = d.process.Stdin(), d.process.Stdout(), d.process.Stderr()
	if d.stdin == nil || d.stdout == nil {
		d.cleanupStartup()
		return errors.New("android agent process streams are unavailable")
	}
	if _, err := d.stdin.Write([]byte(token + "\n")); err != nil {
		d.cleanupStartup()
		return fmt.Errorf("authenticate android agent process: %w", err)
	}
	if d.stderr != nil {
		go drain(d.stderr)
	}
	return nil
}

func (d *driver) validateReady(request v1.MobileStrictCreate, ready readyInfo) error {
	if ready.uid != d.expectedUID || ready.version != WorkerVersion {
		d.cleanupStartup()
		return errors.New("android agent READY identity mismatch")
	}
	if d.bound.Target == v1.MobileTargetManaged && (ready.displayID == "" || ready.displayID == "0") {
		d.cleanupStartup()
		return errors.New("android agent READY display mismatch")
	}
	if d.bound.Target == v1.MobileTargetInteractive && ready.displayID != "" && ready.displayID != "0" {
		d.cleanupStartup()
		return errors.New("android agent READY display mismatch")
	}
	d.displayID = ready.displayID
	return nil
}

func agentLaunchArgs(serial, remote, socket string, request v1.MobileStrictCreate, root *RootAccess, displayDPI int) ([]string, error) {
	mode := "shell"
	if request.Require.PrivilegeTier == v1.MobilePrivilegeRoot {
		if root == nil {
			return nil, v1.ErrCapabilityUnavailable
		}
		mode = "root"
	}
	appArgs := []string{
		"app_process", "/data/local/tmp", "com.gaoge.gam.agent.Main",
		"--mode=" + mode, "--socket=" + socket,
	}
	if request.Require.Target == v1.MobileTargetManaged {
		appArgs = append(appArgs,
			"--display-width="+strconv.Itoa(request.Width),
			"--display-height="+strconv.Itoa(request.Height),
			"--display-dpi="+strconv.Itoa(displayDPI),
		)
	}
	shellArgs := []string{"-s", serial, "shell"}
	if mode == "shell" || root.ViaADBD {
		return append(append(shellArgs, "CLASSPATH="+remote), appArgs...), nil
	}
	agentCmd := append([]string{"env", "CLASSPATH=" + remote}, appArgs...)
	switch {
	case slices.Equal(root.SUArgs, []string{"su", "0"}):
		return append(append(shellArgs, "-T", "su", "0"), agentCmd...), nil
	case slices.Equal(root.SUArgs, []string{"su", "-c"}):
		joinedAgentCmd, err := posixJoin(agentCmd)
		if err != nil {
			return nil, err
		}
		return append(shellArgs, "-T", "su -c "+posixQuote(joinedAgentCmd)), nil
	default:
		return nil, errors.New("unsupported Android su invocation")
	}
}

func (d *driver) connectAgent(ctx context.Context, socket, token string) error {
	port, err := d.backend.forward(ctx, d.serial, socket)
	if err != nil {
		return err
	}
	d.port = port
	conn, err := d.backend.dial(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return fmt.Errorf("connect android agent: %w", err)
	}
	return d.handshakeAgent(ctx, conn, token)
}

func (d *driver) handshakeAgent(ctx context.Context, conn net.Conn, token string) error {
	d.client = NewAgentClient(conn)
	helloCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	hello, _, helloErr := d.client.Call(helloCtx, map[string]any{"op": "hello", "token": token})
	cancel()
	if helloErr != nil {
		return fmt.Errorf("android agent handshake: %w", helloErr)
	}
	if !headerBool(hello, "ok") || headerInt(hello, "uid") != d.expectedUID ||
		headerString(hello, "workerVersion") != d.agentWorkerVersion() || headerString(hello, "displayId") != d.displayID {
		return errors.New("android agent handshake identity mismatch")
	}
	return nil
}

func (d *driver) agentWorkerVersion() string {
	if d.workerVersion != "" {
		return d.workerVersion
	}
	return WorkerVersion
}

func (d *driver) agentWorkerSHA256() string {
	if d.workerSHA256 != "" {
		return d.workerSHA256
	}
	if d.backend != nil {
		return d.backend.workerSHA256
	}
	return ""
}

func (d *driver) instanceFingerprint() string {
	return instanceFingerprint(d.device, d.agentWorkerSHA256(), d.expectedUID)
}

func copyMobileProfile(profile v1.MobileProfile) v1.MobileProfile {
	profile.AllowedPackages = slices.Clone(profile.AllowedPackages)
	profile.Observations = slices.Clone(profile.Observations)
	profile.Actions = slices.Clone(profile.Actions)
	return profile
}

func randomHex(size int) (string, error) {
	value, _, err := randomHexBytes(size)
	return value, err
}

func randomHexBytes(size int) (string, []byte, error) {
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(data), data, nil
}

func zeroBytes(data []byte) {
	for i := range data {
		data[i] = 0
	}
}

func remoteAgentPath(workerSHA string) (string, error) {
	return remotePrefixedPath("/data/local/tmp/gam-agent-", ".jar", workerSHA)
}

func remotePrefixedPath(prefix, suffix, sha string) (string, error) {
	digest, ok := strings.CutPrefix(sha, "sha256:")
	if !ok || len(digest) != 64 {
		return "", errors.New("invalid Android worker SHA-256")
	}
	for _, r := range digest {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return "", errors.New("invalid Android worker SHA-256")
		}
	}
	return prefix + digest[:16] + suffix, nil
}

func (b *Backend) ensureRemote(ctx context.Context, serial, remote, expected string) error {
	return b.ensureRemoteFile(ctx, serial, b.agentJAR, remote, "0400", "Android agent JAR", expected)
}

func (b *Backend) ensureRemoteFile(ctx context.Context, serial, localPath, remote, mode, label, expected string) error {
	if hash, err := b.remoteHashForLabel(ctx, serial, remote, label); err == nil && hash == expected {
		return nil
	}
	var stderr strings.Builder
	if err := b.run(ctx, []string{"-s", serial, "push", localPath, remote}, io.Discard, &stderr); err != nil {
		return fmt.Errorf("push %s: %w", label, err)
	}
	stderr.Reset()
	if err := b.run(ctx, []string{"-s", serial, "shell", "chmod", mode, remote}, io.Discard, &stderr); err != nil {
		return fmt.Errorf("protect %s: %w", label, err)
	}
	hash, err := b.remoteHashForLabel(ctx, serial, remote, label)
	if err != nil {
		return err
	}
	if hash != expected {
		return fmt.Errorf("remote %s SHA-256 mismatch", strings.ToLower(label[:1])+label[1:])
	}
	return nil
}

func (b *Backend) remoteHashForLabel(ctx context.Context, serial, remote, label string) (string, error) {
	var stdout, stderr strings.Builder
	if err := b.run(ctx, []string{"-s", serial, "shell", "sha256sum", remote}, &stdout, &stderr); err != nil {
		return "", err
	}
	fields := strings.Fields(stdout.String())
	if len(fields) == 0 || len(fields[0]) != 64 {
		return "", fmt.Errorf("invalid remote %s SHA-256", strings.ToLower(label[:1])+label[1:])
	}
	if _, err := hex.DecodeString(fields[0]); err != nil {
		return "", fmt.Errorf("invalid remote %s SHA-256", strings.ToLower(label[:1])+label[1:])
	}
	return "sha256:" + strings.ToLower(fields[0]), nil
}

func awaitReady(ctx context.Context, stdout io.Reader) (readyInfo, error) {
	result := make(chan struct {
		info readyInfo
		err  error
	}, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 1024), 64<<10)
		for scanner.Scan() {
			match := readyPattern.FindStringSubmatch(strings.TrimSpace(scanner.Text()))
			if len(match) != 6 {
				continue
			}
			uid, uidErr := strconv.Atoi(match[2])
			sdk, sdkErr := strconv.Atoi(match[4])
			if uidErr != nil || sdkErr != nil {
				result <- struct {
					info readyInfo
					err  error
				}{err: errors.New("invalid Android agent READY line")}
				return
			}
			displayID := match[5]
			if displayID == "" {
				displayID = "0"
			}
			result <- struct {
				info readyInfo
				err  error
			}{info: readyInfo{uid: uid, version: match[3], sdk: sdk, displayID: displayID}}
			return
		}
		err := scanner.Err()
		if err == nil {
			err = io.EOF
		}
		result <- struct {
			info readyInfo
			err  error
		}{err: err}
	}()
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	select {
	case ready := <-result:
		return ready.info, ready.err
	case <-ctx.Done():
		return readyInfo{}, ctx.Err()
	case <-timer.C:
		return readyInfo{}, fmt.Errorf("await android agent READY: %w", context.DeadlineExceeded)
	}
}

func (d *driver) cleanupStartup() {
	if d.procCancel != nil {
		defer d.procCancel()
	}
	if d.client != nil {
		ignoreError(d.client.Close())
	}
	if d.port > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		ignoreError(d.removeForward(ctx))
		cancel()
	}
	if d.stdin != nil {
		closeResource(d.stdin)
	}
	if d.process != nil {
		if err := d.process.Kill(); err != nil && !benignCleanupError(err) {
			ignoreError(err)
		}
		ignoreError(d.process.Wait())
	}
	if d.stdout != nil {
		closeResource(d.stdout)
	}
	if d.stderr != nil {
		closeResource(d.stderr)
	}
}

func (b *Backend) forward(ctx context.Context, serial, socket string) (int, error) {
	var stdout, stderr strings.Builder
	if err := b.run(ctx, []string{"-s", serial, "forward", "tcp:0", "localabstract:" + socket}, &stdout, &stderr); err != nil {
		return 0, fmt.Errorf("forward Android agent socket: %w", err)
	}
	port, err := strconv.Atoi(strings.TrimSpace(stdout.String()))
	if err != nil || port < 1 || port > 65535 {
		return 0, errors.New("adb returned an invalid forwarded port")
	}
	return port, nil
}

func (d *driver) callError(ctx context.Context, err error) error {
	if ctx != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return err
	}
	return errors.Join(mobile.ErrEvidenceLost, err)
}

func (d *driver) Binding(ctx context.Context, target mobile.Target) (mobile.Binding, error) {
	header, _, err := d.client.Call(ctx, map[string]any{"op": "state"})
	if err != nil {
		return mobile.Binding{}, d.callError(ctx, err)
	}
	if !headerBool(header, "ok") {
		return mobile.Binding{}, agentError(header)
	}
	envelope, err := decodeEnvelope(header)
	if err != nil {
		return mobile.Binding{}, errors.Join(mobile.ErrEvidenceLost, err)
	}
	if envelope.UID != d.expectedUID || envelope.Display.ID != d.displayID {
		return mobile.Binding{}, mobile.ErrEvidenceLost
	}
	d.viewMu.Lock()
	d.view = envelope.View
	d.viewMu.Unlock()
	return mobile.Binding{
		MachineID: d.device.ID, Instance: d.instanceFingerprint(),
		IsolationID: d.isolationID, SharedChannels: slices.Clone(d.sharedChannels), View: envelope.View,
		ActivePackage: envelope.ActivePackage, Locked: envelope.Locked, Bound: copyMobileProfile(d.bound),
		Display: mobileDisplay(envelope.Display),
	}, nil
}

func (d *driver) Screenshot(ctx context.Context) (v1.MobileScreenshotResult, error) {
	header, payload, err := d.client.Call(ctx, map[string]any{"op": "screenshot", "displayId": d.displayID})
	if err != nil {
		return v1.MobileScreenshotResult{}, d.callError(ctx, err)
	}
	if !headerBool(header, "ok") {
		return v1.MobileScreenshotResult{}, agentError(header)
	}
	if len(payload) == 0 {
		return v1.MobileScreenshotResult{}, errors.New("android agent returned an empty screenshot")
	}
	return v1.MobileScreenshotResult{
		PNG: payload, DisplayID: headerString(header, "displayId"), Width: headerInt(header, "width"),
		Height: headerInt(header, "height"), Rotation: headerInt(header, "rotation"),
		DPI: headerInt(header, "dpi"), ScaleFactor: headerFloat(header, "scaleFactor"),
	}, nil
}

func (d *driver) Snapshot(ctx context.Context, query v1.DesktopElementQuery) (v1.MobileSnapshot, error) {
	request := map[string]any{"op": "snapshot", "includeTree": query.IncludeTree}
	if query.WantsElements() {
		query = query.WithDefaults()
		request["windowId"], request["role"], request["name"], request["automationId"] = query.WindowID, query.Role, query.Name, query.AutomationID
		request["maxDepth"], request["maxElements"] = query.MaxDepth, query.MaxElements
	}
	header, _, err := d.client.Call(ctx, request)
	if err != nil {
		return v1.MobileSnapshot{}, d.callError(ctx, err)
	}
	if !headerBool(header, "ok") {
		return v1.MobileSnapshot{}, agentError(header)
	}
	snapshot, err := decodeBindingState(header)
	if err != nil {
		return v1.MobileSnapshot{}, err
	}
	snapshot.ElementsWindowID = ""
	if query.IncludeTree {
		snapshot.ElementsWindowID = query.WindowID
	}
	return snapshot, nil
}

func (d *driver) Execute(ctx context.Context, action v1.MobileStrictAction, dispatch mobile.Dispatch) (mobile.Receipt, error) {
	if err := ctx.Err(); err != nil {
		return mobile.Receipt{}, errors.Join(mobile.ErrNotDelivered, err)
	}
	select {
	case <-d.client.Done():
		return mobile.Receipt{}, errors.Join(mobile.ErrNotDelivered, mobile.ErrEvidenceLost)
	default:
	}
	request := actionRequest(action, d.currentView())
	var (
		id       uint64
		response <-chan AgentResponse
	)
	if err := dispatch(func() error {
		var err error
		id, response, err = d.client.sendContext(ctx, request)
		return err
	}); err != nil {
		return mobile.Receipt{}, err
	}
	if response == nil {
		return mobile.Receipt{}, mobile.ErrNotDelivered
	}
	return d.awaitAction(ctx, id, response)
}

func (d *driver) awaitAction(ctx context.Context, id uint64, response <-chan AgentResponse) (mobile.Receipt, error) {
	select {
	case result := <-response:
		if result.Err != nil {
			return mobile.Receipt{}, errors.Join(mobile.ErrOutcomeUnknown, result.Err)
		}
		if !headerBool(result.Header, "ok") {
			err := agentError(result.Header)
			if headerBool(result.Header, "delivered") {
				return mobile.Receipt{}, errors.Join(mobile.ErrOutcomeUnknown, err)
			}
			return mobile.Receipt{}, errors.Join(mobile.ErrNotDelivered, err)
		}
		return mobile.Receipt{EffectReadBack: headerBool(result.Header, "effectReadBack"), ActivePackage: headerString(result.Header, "activePackage")}, nil
	case <-ctx.Done():
		d.client.removePending(id)
		stopCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		stopErr := d.Stop(stopCtx)
		cancel()
		return mobile.Receipt{}, errors.Join(mobile.ErrOutcomeUnknown, ctx.Err(), stopErr)
	case <-d.client.Done():
		d.client.removePending(id)
		return mobile.Receipt{}, errors.Join(mobile.ErrOutcomeUnknown, mobile.ErrEvidenceLost)
	}
}

func actionRequest(action v1.MobileStrictAction, view string) map[string]any {
	request := map[string]any{"op": "action", "kind": action.Kind, "expectedView": view}
	putText(request, "coordSpace", action.CoordSpace)
	putText(request, "mode", action.Mode)
	putText(request, "textChannel", action.TextChannel)
	putText(request, "key", action.Key)
	putText(request, "packageName", action.PackageName)
	putText(request, "windowId", action.WindowID)
	putText(request, "ref", action.Ref)
	putText(request, "namespace", action.Namespace)
	putText(request, "settingKey", action.SettingKey)
	if action.X != nil {
		request["x"] = *action.X
	}
	if action.Y != nil {
		request["y"] = *action.Y
	}
	if action.StartX != nil {
		request["startX"] = *action.StartX
	}
	if action.StartY != nil {
		request["startY"] = *action.StartY
	}
	if action.EndX != nil {
		request["endX"] = *action.EndX
	}
	if action.EndY != nil {
		request["endY"] = *action.EndY
	}
	if action.DurationMS != nil {
		request["durationMs"] = *action.DurationMS
	}
	if action.Text != nil {
		request["text"] = *action.Text
	}
	if action.SettingValue != nil {
		request["settingValue"] = *action.SettingValue
	}
	return request
}

func putText(request map[string]any, key, value string) {
	if value != "" {
		request[key] = value
	}
}

func (d *driver) currentView() string {
	d.viewMu.RLock()
	defer d.viewMu.RUnlock()
	return d.view
}

func (d *driver) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	stopCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	header, _, err := d.client.Call(stopCtx, map[string]any{"op": "stop"})
	if err != nil {
		return err
	}
	if !headerBool(header, "ok") || !headerBool(header, "released") {
		return agentError(header)
	}
	return nil
}

func (d *driver) Done() <-chan struct{} {
	if d.client == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return d.client.Done()
}

func (d *driver) Close() error {
	d.once.Do(func() {
		d.closeErr = d.closeResources()
	})
	return d.closeErr
}

func (d *driver) closeResources() error {
	var errs []error
	reclaimed := d.closeAgent(&errs)
	d.closeProcess(&errs, reclaimed)
	d.closeStreams(&errs)
	d.removeForwardCleanup(&errs)
	return errors.Join(errs...)
}

func (d *driver) closeAgent(errs *[]error) bool {
	if d.client == nil {
		return false
	}
	reclaimed := false
	select {
	case <-d.client.Done():
	default:
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		header, _, err := d.client.Call(ctx, map[string]any{"op": "close"})
		cancel()
		if err != nil && !errors.Is(err, io.EOF) {
			addCleanupError(errs, err)
		}
		if err == nil && (!headerBool(header, "ok") || !headerBool(header, "reclaimed")) {
			addCleanupError(errs, errors.New("android agent did not reclaim input"))
		} else if err == nil {
			reclaimed = true
		}
	}
	addCleanupError(errs, d.client.Close())
	return reclaimed
}

func (d *driver) closeProcess(errs *[]error, reclaimed bool) {
	if d.procCancel != nil {
		defer d.procCancel()
	}
	if d.stdin != nil {
		addCleanupError(errs, d.stdin.Close())
	}
	if d.process == nil {
		return
	}
	done := make(chan error, 1)
	go func() { done <- d.process.Wait() }()
	if reclaimed && waitGracefulExit(done, errs) {
		return
	}
	killErr := d.process.Kill()
	waitErr := <-done
	if waitErr == nil {
		return
	}
	if killErr == nil {
		if exitErr := new(exec.ExitError); errors.As(waitErr, &exitErr) {
			return
		}
	}
	if !processGoneError(killErr) {
		addCleanupError(errs, killErr)
	}
	addCleanupError(errs, waitErr)
}

func waitGracefulExit(done <-chan error, errs *[]error) bool {
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	select {
	case waitErr := <-done:
		addCleanupError(errs, waitErr)
		return true
	case <-timer.C:
		return false
	}
}

func (d *driver) closeStreams(errs *[]error) {
	if d.stdout != nil {
		addCleanupError(errs, d.stdout.Close())
	}
	if d.stderr != nil {
		addCleanupError(errs, d.stderr.Close())
	}
}

func (d *driver) removeForwardCleanup(errs *[]error) {
	if d.port <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	addCleanupError(errs, d.removeForwardContext(ctx))
	cancel()
}

func (d *driver) removeForwardContext(ctx context.Context) error {
	if d.backend == nil || d.port <= 0 {
		return nil
	}
	var stderr strings.Builder
	return d.backend.run(ctx, []string{"-s", d.serial, "forward", "--remove", "tcp:" + strconv.Itoa(d.port)}, io.Discard, &stderr)
}

func (d *driver) removeForward(ctx context.Context) error {
	return d.removeForwardContext(ctx)
}

func addCleanupError(errs *[]error, err error) {
	if err != nil && !benignCleanupError(err) {
		*errs = append(*errs, err)
	}
}

func benignCleanupError(err error) bool {
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, os.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}

func headerFloat(header map[string]any, key string) float64 {
	value, ok := header[key].(float64)
	if !ok {
		return 0
	}
	return value
}

func drain(reader io.Reader) {
	if _, err := io.Copy(io.Discard, reader); err != nil {
		return
	}
}

func ignoreError(err error) {
	if err != nil {
		return
	}
}

func agentError(header map[string]any) error {
	code := headerString(header, "errorCode")
	message := headerString(header, "error")
	var base error
	switch code {
	case "mobile_locked":
		base = mobile.ErrLocked
	case "secure_window_blocked":
		base = mobile.ErrSecureWindowBlocked
	case "orientation_changed":
		base = mobile.ErrOrientationChanged
	case "element_stale", "stale_view":
		base = v1.ErrElementStale
	case "action_unsupported":
		base = errors.New("action_unsupported")
	case "permission_denied":
		base = errors.New("permission_denied")
	case "":
		base = errors.New("android agent request failed")
	default:
		base = errors.New(code)
	}
	if message == "" {
		return base
	}
	return fmt.Errorf("%w: %s", base, message)
}
