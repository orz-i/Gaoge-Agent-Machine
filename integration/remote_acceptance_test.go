package integration

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// This entry never provisions a node or restarts a service. The operator owns
// the second device and confirms its dedicated service restart between phases.
type remoteAcceptanceConfig struct {
	BaseURL         string `json:"base_url"`
	TokenFile       string `json:"token_file"`
	ServerCAFile    string `json:"server_ca_file"`
	CertificateFile string `json:"certificate_file"`
	PrivateKeyFile  string `json:"private_key_file"`
	MachineID       string `json:"machine_id"`
	ExpectedOS      string `json:"expected_os"`
	ExpectedArch    string `json:"expected_arch"`
	RunID           string `json:"run_id"`
}

type remoteCheckpoint struct {
	Endpoint     string                   `json:"endpoint"`
	MachineID    string                   `json:"machine_id"`
	Receipt      machine.OperationReceipt `json:"receipt"`
	Stdout       string                   `json:"stdout"`
	Stderr       string                   `json:"stderr"`
	StdoutOffset int64                    `json:"stdout_offset"`
	StderrOffset int64                    `json:"stderr_offset"`
}

func privateAcceptanceFile(t *testing.T, file string) []byte {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil || !filepath.IsAbs(file) {
		t.Fatal("acceptance file must exist at an absolute path outside the repository")
	}
	repo, err := filepath.Abs("..") // go test runs this package in integration/.
	if err != nil {
		t.Fatal("cannot resolve repository")
	}
	repo, err = filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal("cannot resolve repository")
	}
	// Rel fails only for a path on another volume, which is outside the
	// repository.
	rel, err := filepath.Rel(repo, resolved)
	if err == nil && filepath.IsLocal(rel) {
		t.Fatal("acceptance files must be outside the repository")
	}
	f, err := os.Open(resolved)
	if err != nil {
		t.Fatal("cannot read acceptance file")
	}
	defer closeTestResource(t, f)
	// The mode bits on Unix, the owner and DACL on Windows: the rules gam
	// serve applies to its token.
	if platform.CheckPrivateFile(f) != nil {
		t.Fatal("acceptance files must be private regular files (0600)")
	}
	if platform.CheckPrivateDir(filepath.Dir(resolved)) != nil {
		t.Fatal("acceptance file directory must be private (0700)")
	}
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal("cannot read acceptance file")
	}
	return data
}

func (cfg remoteAcceptanceConfig) tlsOptions() client.RemoteTLS {
	return client.RemoteTLS{ServerCAFile: cfg.ServerCAFile, CertificateFile: cfg.CertificateFile, PrivateKeyFile: cfg.PrivateKeyFile}
}

func (cfg remoteAcceptanceConfig) connect(t *testing.T) *client.Client {
	t.Helper()
	token := strings.TrimSpace(string(privateAcceptanceFile(t, cfg.TokenFile)))
	c, err := client.NewRemote(cfg.BaseURL, token, cfg.tlsOptions())
	if err != nil {
		t.Fatal("cannot construct remote client; inspect protected configuration")
	}
	t.Cleanup(c.Close)
	return c
}

func (cfg remoteAcceptanceConfig) dir(phase string) string {
	return path.Join("remote-acceptance-"+cfg.RunID, phase)
}

func (cfg remoteAcceptanceConfig) request(phase string) machine.OperationRequest {
	wait := "90"
	if phase == "restart" {
		wait = "600"
	}
	return machine.OperationRequest{Commands: []machine.Command{{Dir: cfg.dir(phase), Args: acceptanceScript(cfg.ExpectedOS,
		"printf x >> count; uname -s; uname -m; printf out-before; printf err-before >&2; "+
			"i=0; while [ ! -f release ] && [ \"$i\" -lt "+wait+" ]; do sleep 1; i=$((i+1)); done; "+
			"test -f release || exit 99; printf out-after; printf err-after >&2; exit 7",
		"Add-Content -NoNewline -Path count -Value x; [Console]::Out.Write(\"Windows`n$env:PROCESSOR_ARCHITECTURE`n\"); "+
			"[Console]::Out.Write('out-before'); [Console]::Error.Write('err-before'); "+
			"$i = 0; while (-not (Test-Path release) -and $i -lt "+wait+") { Start-Sleep 1; $i++ }; "+
			"if (-not (Test-Path release)) { exit 99 }; [Console]::Out.Write('out-after'); [Console]::Error.Write('err-after'); exit 7")}}}
}

// acceptanceScript returns a command for the Machine under test: posix runs
// in /bin/sh, windows in Windows PowerShell, which every Windows 10/11 host
// has. Progress records are disabled so that they cannot reach stderr.
func acceptanceScript(goos, posix, windows string) []string {
	if goos == "windows" {
		return []string{"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", "$ProgressPreference = 'SilentlyContinue'; " + windows}
	}
	return []string{"/bin/sh", "-c", posix}
}

func (cfg remoteAcceptanceConfig) output() string {
	osName := map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[cfg.ExpectedOS]
	arch := "x86_64"
	if cfg.ExpectedOS == "windows" {
		// PROCESSOR_ARCHITECTURE: AMD64 or ARM64.
		arch = strings.ToUpper(cfg.ExpectedArch)
	} else if cfg.ExpectedArch == "arm64" {
		arch = map[string]string{"darwin": "arm64", "linux": "aarch64"}[cfg.ExpectedOS]
	}
	return osName + "\n" + arch + "\nout-beforeout-after"
}

func acceptanceIdentity(t *testing.T, original, got machine.OperationReceipt) {
	t.Helper()
	if original.ID != got.ID || original.MachineID != got.MachineID || original.Generation == "" || original.Generation != got.Generation || original.AcceptedAt.IsZero() || !original.AcceptedAt.Equal(got.AcceptedAt) {
		t.Fatal("operation identity, generation or acceptance time changed")
	}
}

// Consume both streams and retain exactly the offsets actually delivered.
func acceptancePrefix(t *testing.T, s *client.EventStream) (out, stderr string, stdoutOffset, stderrOffset int64) {
	t.Helper()
	for !strings.HasSuffix(out, "out-before") || stderr != "err-before" {
		e, err := s.Next()
		if err != nil || e.Error != nil {
			t.Fatal("cannot consume running operation output")
		}
		if e.Chunk != nil {
			switch e.Stream {
			case "stdout":
				if e.Chunk.NextOffset != stdoutOffset+int64(len(e.Chunk.Data)) {
					t.Fatal("noncontiguous stdout offset")
				}
				out += string(e.Chunk.Data)
				stdoutOffset = e.Chunk.NextOffset
			case "stderr":
				if e.Chunk.NextOffset != stderrOffset+int64(len(e.Chunk.Data)) {
					t.Fatal("noncontiguous stderr offset")
				}
				stderr += string(e.Chunk.Data)
				stderrOffset = e.Chunk.NextOffset
			}
		}
		if e.Receipt != nil && (e.Receipt.Terminal() || e.Receipt.State == machine.OperationUnknown) {
			t.Fatal("operation ended before disconnect; unknown outcomes must not be replayed")
		}
	}
	return
}

func acceptanceFinish(t *testing.T, ctx context.Context, cfg remoteAcceptanceConfig, c *client.Client, phase string, cp remoteCheckpoint) machine.OperationReceipt {
	t.Helper()
	if _, err := c.Upload(ctx, cfg.MachineID, path.Join(cfg.dir(phase), "release"), strings.NewReader("release")); err != nil {
		t.Fatal("cannot release test operation")
	}
	s, err := c.Events(ctx, cfg.MachineID, cp.Receipt.ID, cp.StdoutOffset, cp.StderrOffset)
	if err != nil {
		t.Fatal("cannot resume SSE")
	}
	defer closeTestResource(t, s)
	out, stderr, receipt := readToTerminal(t, s)
	acceptanceIdentity(t, cp.Receipt, receipt)
	if cp.Stdout+out != cfg.output() || cp.Stderr+stderr != "err-beforeerr-after" || receipt.State != machine.OperationFailed || receipt.ExitCode == nil || *receipt.ExitCode != 7 || receipt.StartedAt.IsZero() || receipt.FinishedAt.Before(receipt.StartedAt) {
		t.Fatal("resumed output, execution environment or exit receipt does not match")
	}
	var count bytes.Buffer
	if _, err := c.Download(ctx, cfg.MachineID, path.Join(cfg.dir(phase), "count"), &count); err != nil || count.String() != "x" {
		t.Fatal("operation side effect is missing or repeated")
	}
	return receipt
}

func acceptanceAuth(t *testing.T, ctx context.Context, cfg remoteAcceptanceConfig, c *client.Client) {
	t.Helper()
	ms, err := c.ListMachines(ctx)
	if err != nil {
		t.Fatal("approved remote connection failed")
	}
	found := false
	for _, m := range ms {
		if m.ID == cfg.MachineID {
			found = true
		}
	}
	m, err := c.InspectMachine(ctx, cfg.MachineID)
	if err != nil || !found || !m.Terminal || m.State != machine.Running || m.Workspace == "" {
		t.Fatal("selected machine is absent, stopped or lacks required capabilities")
	}
	workspaces, err := c.ListWorkspaces(ctx)
	if err != nil {
		t.Fatal("workspace discovery failed")
	}
	found = false
	for _, w := range workspaces {
		found = found || w.ID == m.Workspace
	}
	if !found {
		t.Fatal("machine workspace is not in the authorized workspace list")
	}
	pem := privateAcceptanceFile(t, cfg.ServerCAFile)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		t.Fatal("invalid server CA")
	}
	pair, err := tls.LoadX509KeyPair(cfg.CertificateFile, cfg.PrivateKeyFile)
	if err != nil {
		t.Fatal("invalid client keypair")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil {
		t.Fatal("invalid acceptance endpoint")
	}
	dialer := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, RootCAs: pool, Certificates: []tls.Certificate{pair}}}
	conn, err := dialer.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		t.Fatal("TLS 1.3 handshake failed")
	}
	closeTestResource(t, conn)
	token := strings.TrimSpace(string(privateAcceptanceFile(t, cfg.TokenFile)))
	badToken, err := client.NewRemote(cfg.BaseURL, "invalid-acceptance-token", cfg.tlsOptions())
	if err != nil {
		t.Fatal("cannot construct negative token client")
	}
	defer badToken.Close()
	_, err = badToken.ListMachines(ctx)
	checkStatus(t, err, 401)
	dir := privateTempDir(t)
	untrusted := makeCA(t, dir, "untrusted")
	cert, key := issue(t, dir, "untrusted-client", untrusted, false)
	badCert, err := client.NewRemote(cfg.BaseURL, token, client.RemoteTLS{ServerCAFile: cfg.ServerCAFile, CertificateFile: cert, PrivateKeyFile: key})
	if err != nil {
		t.Fatal("cannot construct negative certificate client")
	}
	defer badCert.Close()
	var apiErr *client.APIError
	if _, err := badCert.ListMachines(ctx); err == nil || errors.As(err, &apiErr) {
		t.Fatal("untrusted client reached the HTTP API")
	}
	requirePeerCertificateRejection(t, ctx, u.Host, dialer.Config, cert, key)
	badServer, err := client.NewRemote(cfg.BaseURL, token, client.RemoteTLS{ServerCAFile: untrusted.path, CertificateFile: cfg.CertificateFile, PrivateKeyFile: cfg.PrivateKeyFile})
	if err != nil {
		t.Fatal("cannot construct negative server trust client")
	}
	defer badServer.Close()
	_, err = badServer.ListMachines(ctx)
	var trustErr x509.UnknownAuthorityError
	if !errors.As(err, &trustErr) {
		t.Fatal("untrusted server did not produce a certificate trust rejection")
	}
	if _, err = c.ListMachines(ctx); err != nil {
		t.Fatal("approved connection failed after negative authentication checks")
	}
	t.Log("A PASS: TLS 1.3, mTLS, bearer token, negative trust checks and machine/workspace discovery")
}

// TLS 1.3 may report handshake success to the client before the server checks
// its certificate. An HTTP write can then race the peer's fatal alert and see
// a broken pipe instead. Read the alert on a fresh connection without writing
// an HTTP request: an EOF, reset, deadline or unrelated alert is not evidence.
func requirePeerCertificateRejection(t *testing.T, ctx context.Context, address string, trusted *tls.Config, cert, key string) {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatal("cannot read negative client certificate")
	}
	config := trusted.Clone()
	config.Certificates = []tls.Certificate{pair}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	dialer := tls.Dialer{Config: config}
	conn, err := dialer.DialContext(probe, "tcp", address)
	if err == nil {
		defer closeTestResource(t, conn)
		deadline, _ := probe.Deadline()
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		_, err = conn.Read(b[:])
	}
	var peer *net.OpError
	if !errors.As(err, &peer) || peer.Op != "remote error" {
		t.Fatalf("missing peer certificate rejection: %v", err)
	}
	switch peer.Err.Error() {
	case "tls: certificate required", "tls: unknown certificate authority", "tls: bad certificate":
	default:
		t.Fatalf("unexpected peer alert: %v", peer.Err)
	}
}

func acceptanceCleanup(t *testing.T, ctx context.Context, cfg remoteAcceptanceConfig, c *client.Client, phase string, files ...string) {
	t.Helper()
	for _, file := range files {
		if err := c.RemoveFile(ctx, cfg.MachineID, path.Join(cfg.dir(phase), file)); err != nil {
			t.Fatal("cannot remove owned acceptance file")
		}
	}
	if err := c.RemoveFile(ctx, cfg.MachineID, cfg.dir(phase)); err != nil {
		t.Fatal("cannot remove owned acceptance directory")
	}
	if err := c.RemoveFile(ctx, cfg.MachineID, path.Dir(cfg.dir(phase))); err != nil {
		t.Fatal("cannot remove empty acceptance root")
	}
}

func acceptanceCore(t *testing.T, ctx context.Context, cfg remoteAcceptanceConfig) {
	t.Helper()
	c := cfg.connect(t)
	acceptanceAuth(t, ctx, cfg, c)
	dir, mid, id := cfg.dir("core"), cfg.MachineID, cfg.RunID+"-stream"
	if err := c.MkdirAll(ctx, mid, dir); err != nil {
		t.Fatal("cannot create acceptance directory")
	}
	testFilesAt(t, ctx, c, mid, path.Join(dir, "docs"))
	t.Log("B PASS: directory creation, upload/download equality, listing and file removal")
	req := cfg.request("core")
	r, err := c.SubmitOperation(ctx, mid, id, req)
	if err != nil {
		t.Fatal("cannot submit stable operation; query the same ID before further action")
	}
	// On test failure request cancellation only for the exact test-owned IDs.
	pending := map[string]bool{id: true}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		for owned := range pending {
			_, err := c.CancelOperation(cleanup, mid, owned)
			var apiErr *client.APIError
			// A failure before submission leaves no operation to cancel.
			if err != nil && (!errors.As(err, &apiErr) || apiErr.Status != 404) {
				t.Errorf("cancel owned acceptance operation: %v", err)
			}
		}
	})
	s, err := c.Events(ctx, mid, id, 0, 0)
	if err != nil {
		t.Fatal("cannot open operation SSE")
	}
	defer closeTestResource(t, s)
	out, stderr, stdoutOffset, stderrOffset := acceptancePrefix(t, s)
	running, err := c.QueryOperation(ctx, mid, id)
	if err != nil || running.State != machine.OperationRunning {
		t.Fatal("test command is not running")
	}
	acceptanceIdentity(t, r, running)
	again, err := c.SubmitOperation(ctx, mid, id, req)
	if err != nil {
		t.Fatal("identical operation submission failed")
	}
	acceptanceIdentity(t, r, again)
	_, err = c.SubmitOperation(ctx, mid, id, machine.OperationRequest{Commands: []machine.Command{{Args: []string{"/bin/sh", "-c", ":"}}}})
	checkStatus(t, err, 409)
	closeTestResource(t, s)
	c.Close()
	c = cfg.connect(t)
	queried, err := c.QueryOperation(ctx, mid, id)
	if err != nil {
		t.Fatal("new client cannot query original operation")
	}
	acceptanceIdentity(t, r, queried)
	receipt := acceptanceFinish(t, ctx, cfg, c, "core", remoteCheckpoint{Receipt: r, Stdout: out, Stderr: stderr, StdoutOffset: stdoutOffset, StderrOffset: stderrOffset})
	delete(pending, id) // Its terminal receipt proves that cancellation is no longer needed.
	again, err = c.SubmitOperation(ctx, mid, id, req)
	if err != nil || !reflect.DeepEqual(receipt, again) {
		t.Fatal("terminal operation was not deduplicated")
	}
	acceptanceIdentity(t, receipt, again)
	t.Logf("C/D PASS: remote=%s/%s, exit=7, stable ID, conflict=409, one side effect, fresh client and both SSE offsets", cfg.ExpectedOS, cfg.ExpectedArch)
	long := machine.OperationRequest{Commands: []machine.Command{{Dir: dir, Args: acceptanceScript(cfg.ExpectedOS,
		"printf '%s' \"$$\" > cancel-pid; printf ready; sleep 5; printf late > cancel-late",
		"Set-Content -NoNewline -Path cancel-pid -Value $PID; [Console]::Out.Write('ready'); Start-Sleep 5; Set-Content -NoNewline -Path cancel-late -Value late")}}}
	pending[cfg.RunID+"-cancel"] = true
	if _, err = c.SubmitOperation(ctx, mid, cfg.RunID+"-cancel", long); err != nil {
		t.Fatal("cannot submit cancellation test")
	}
	s, err = c.Events(ctx, mid, cfg.RunID+"-cancel", 0, 0)
	if err != nil {
		t.Fatal("cannot observe cancellation readiness")
	}
	defer closeTestResource(t, s)
	awaitOutput(t, s, "ready")
	closeTestResource(t, s)
	cancelled, err := c.CancelOperation(ctx, mid, cfg.RunID+"-cancel")
	// Windows has no signals: a Job Object termination reports none.
	if err != nil || cancelled.State != machine.OperationCancelled || cancelled.ExitCode == nil || *cancelled.ExitCode != -1 || (cancelled.Signal == "") != (cfg.ExpectedOS == "windows") {
		t.Fatal("cancellation did not return an observed process termination")
	}
	delete(pending, cfg.RunID+"-cancel")
	select {
	case <-ctx.Done():
		t.Fatal("cancellation verification timed out")
	case <-time.After(5500 * time.Millisecond):
	}
	_, err = c.Download(ctx, mid, path.Join(dir, "cancel-late"), io.Discard)
	checkStatus(t, err, 404)
	testPTYAt(t, ctx, c, mid, dir, cfg.ExpectedOS)
	checkReq := machine.OperationRequest{Commands: []machine.Command{{Dir: dir, Args: acceptanceScript(cfg.ExpectedOS,
		"! kill -0 \"$(cat cancel-pid)\" 2>/dev/null && ! kill -0 \"$(cat terminal-pid)\" 2>/dev/null && test ! -e cancel-late && test ! -e terminal-late",
		"foreach ($file in @('cancel-pid', 'terminal-pid')) { "+
			"if (Get-Process -Id ([int](Get-Content $file)) -ErrorAction SilentlyContinue) { exit 1 } }; "+
			"if ((Test-Path cancel-late) -or (Test-Path terminal-late)) { exit 1 }; exit 0")}}}
	if _, err = c.SubmitOperation(ctx, mid, cfg.RunID+"-reaped", checkReq); err != nil {
		t.Fatal("cannot check test process reclamation")
	}
	checked := waitReceipt(t, ctx, c, mid, cfg.RunID+"-reaped")
	if checked.State != machine.OperationSucceeded || checked.ExitCode == nil || *checked.ExitCode != 0 {
		t.Fatal("a cancelled or disconnected PTY process is still present")
	}
	again, err = c.QueryOperation(ctx, mid, cfg.RunID+"-cancel")
	if err != nil || !reflect.DeepEqual(cancelled, again) {
		t.Fatal("original cancellation receipt changed")
	}
	acceptanceIdentity(t, cancelled, again)
	t.Log("C/E PASS: cancellation exit=-1, no delayed side effect, PTY input/resize/exit and process reclamation")
	acceptanceCleanup(t, ctx, cfg, c, "core", "docs", "count", "release", "cancel-pid", "terminal-pid")
}

func acceptancePrepareRestart(t *testing.T, ctx context.Context, cfg remoteAcceptanceConfig, checkpoint string) {
	t.Helper()
	if _, err := os.Lstat(checkpoint); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("checkpoint already exists or is inaccessible; preserve it and query the original operation")
	}
	c := cfg.connect(t)
	if err := c.MkdirAll(ctx, cfg.MachineID, cfg.dir("restart")); err != nil {
		t.Fatal("cannot create restart test directory")
	}
	r, err := c.SubmitOperation(ctx, cfg.MachineID, cfg.RunID+"-restart", cfg.request("restart"))
	if err != nil {
		t.Fatal("restart submission uncertain; query the same ID, never replay with a new ID")
	}
	s, err := c.Events(ctx, cfg.MachineID, r.ID, 0, 0)
	if err != nil {
		t.Fatal("cannot observe restart operation; preserve the original ID")
	}
	defer closeTestResource(t, s)
	out, stderr, stdoutOffset, stderrOffset := acceptancePrefix(t, s)
	running, err := c.QueryOperation(ctx, cfg.MachineID, r.ID)
	if err != nil || running.State != machine.OperationRunning {
		t.Fatal("restart test has not reached actual execution")
	}
	acceptanceIdentity(t, r, running)
	cp := remoteCheckpoint{Endpoint: cfg.BaseURL, MachineID: cfg.MachineID, Receipt: running, Stdout: out, Stderr: stderr, StdoutOffset: stdoutOffset, StderrOffset: stderrOffset}
	data, err := json.MarshalIndent(cp, "", "  ")
	if err != nil {
		t.Fatal("cannot encode private restart checkpoint")
	}
	f, err := os.OpenFile(checkpoint, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal("cannot reserve private restart checkpoint; preserve operation ID")
	}
	_, writeErr := f.Write(data)
	if err = errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		t.Fatal("cannot persist restart checkpoint; preserve original operation")
	}
	t.Log("F PREPARED: actual running operation and both consumed offsets saved privately; operator must restart only the dedicated GAM server within 10 minutes")
}

func acceptanceVerifyRestart(t *testing.T, ctx context.Context, cfg remoteAcceptanceConfig, checkpoint string) {
	t.Helper()
	var cp remoteCheckpoint
	if err := json.Unmarshal(privateAcceptanceFile(t, checkpoint), &cp); err != nil || cp.Endpoint != cfg.BaseURL || cp.MachineID != cfg.MachineID || cp.Receipt.ID != cfg.RunID+"-restart" {
		t.Fatal("restart checkpoint does not match this configured run")
	}
	c := cfg.connect(t)
	r, err := c.QueryOperation(ctx, cfg.MachineID, cp.Receipt.ID)
	if err != nil {
		t.Fatal("cannot query original operation after restart; do not resubmit")
	}
	acceptanceIdentity(t, cp.Receipt, r)
	if r.State != machine.OperationRunning {
		t.Fatal("original operation is no longer running; preserve unknown/terminal facts and do not replay")
	}
	again, err := c.SubmitOperation(ctx, cfg.MachineID, r.ID, cfg.request("restart"))
	if err != nil {
		t.Fatal("identical submission after restart failed")
	}
	acceptanceIdentity(t, r, again)
	receipt := acceptanceFinish(t, ctx, cfg, c, "restart", cp)
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil || os.WriteFile(checkpoint+".receipt", data, 0o600) != nil {
		t.Fatal("cannot retain private final restart receipt")
	}
	acceptanceCleanup(t, ctx, cfg, c, "restart", "count", "release")
	t.Log("F PASS: operator-confirmed server restart, same AcceptedAt/generation, original execution, both SSE offsets, exit=7 and exactly one side effect")
}

func TestRemoteAcceptance(t *testing.T) {
	file := os.Getenv("GAM_REMOTE_ACCEPTANCE_CONFIG")
	if file == "" {
		t.Skip("set GAM_REMOTE_ACCEPTANCE_CONFIG for an operator-provisioned second physical device")
	}
	var cfg remoteAcceptanceConfig
	decoder := json.NewDecoder(bytes.NewReader(privateAcceptanceFile(t, file)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		t.Fatal("invalid private acceptance JSON")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || u.Scheme != "https" || net.ParseIP(u.Hostname()) == nil || !net.ParseIP(u.Hostname()).IsPrivate() || net.ParseIP(u.Hostname()).IsLoopback() || u.Port() == "" {
		t.Fatal("external acceptance requires an explicit non-loopback private HTTPS IP and port")
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`).MatchString(cfg.RunID) || cfg.MachineID == "" || (cfg.ExpectedOS != "darwin" && cfg.ExpectedOS != "linux" && cfg.ExpectedOS != "windows") || (cfg.ExpectedArch != "arm64" && cfg.ExpectedArch != "amd64") {
		t.Fatal("set a safe run_id, machine_id and expected darwin/linux/windows arm64/amd64 environment")
	}
	for _, credential := range []string{cfg.TokenFile, cfg.ServerCAFile, cfg.CertificateFile, cfg.PrivateKeyFile} {
		privateAcceptanceFile(t, credential)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	t.Logf("client=%s/%s; external private endpoint; physical separation must be recorded by both operators", runtime.GOOS, runtime.GOARCH)
	switch os.Getenv("GAM_REMOTE_ACCEPTANCE_PHASE") {
	case "core":
		acceptanceCore(t, ctx, cfg)
	case "prepare-restart":
		acceptancePrepareRestart(t, ctx, cfg, file+".checkpoint")
	case "verify-restart":
		if os.Getenv("GAM_REMOTE_RESTART_CONFIRMED") != "1" {
			t.Fatal("the remote operator must confirm the dedicated service restart before verification")
		}
		acceptanceVerifyRestart(t, ctx, cfg, file+".checkpoint")
	default:
		t.Fatal("select core, prepare-restart or verify-restart phase")
	}
}

// This checks the acceptance harness itself. It is explicitly a local fixture
// and is never evidence of physical two-device acceptance.
func TestRemoteAcceptanceFixture(t *testing.T) {
	binary := os.Getenv("GAM_SERVER_BINARY")
	if binary == "" {
		t.Skip("set GAM_SERVER_BINARY to check the acceptance harness locally")
	}
	args, token := computerServiceArgs(t)
	dir := privateTempDir(t)
	serverCA, clientCA := makeCA(t, dir, "server-ca"), makeCA(t, dir, "client-ca")
	sc, sk := issue(t, dir, "server", serverCA, true)
	cc, ck := issue(t, dir, "client", clientCA, false)
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	args = append(args, "--tls-cert", sc, "--tls-key", sk, "--client-ca", clientCA.path)
	cfg := remoteAcceptanceConfig{TokenFile: tokenFile, ServerCAFile: serverCA.path, CertificateFile: cc, PrivateKeyFile: ck, MachineID: "local", ExpectedOS: runtime.GOOS, ExpectedArch: runtime.GOARCH, RunID: "fixture"}
	p := startServiceWith(t, binary, args, "https", func(base string) (*client.Client, error) { return client.NewRemote(base, token, cfg.tlsOptions()) })
	cfg.BaseURL = p.url
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()
	acceptanceCore(t, ctx, cfg)
	checkpoint := filepath.Join(dir, "checkpoint")
	acceptancePrepareRestart(t, ctx, cfg, checkpoint)
	p.stop(t)
	p = startServiceWith(t, binary, args, "https", func(base string) (*client.Client, error) { return client.NewRemote(base, token, cfg.tlsOptions()) })
	// The fixture uses an ephemeral port. Real acceptance retains the endpoint.
	var cp remoteCheckpoint
	if err := json.Unmarshal(privateAcceptanceFile(t, checkpoint), &cp); err != nil {
		t.Fatal(err)
	}
	cfg.BaseURL, cp.Endpoint = p.url, p.url
	data, err := json.Marshal(cp)
	if err != nil || os.WriteFile(checkpoint, data, 0o600) != nil {
		t.Fatal("cannot update local fixture checkpoint")
	}
	acceptanceVerifyRestart(t, ctx, cfg, checkpoint)
}
