package integration

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type serviceProcess struct {
	cmd    *exec.Cmd
	client *client.Client
	url    string
	done   chan error
}

func closeTestResource(t *testing.T, resource io.Closer) {
	t.Helper()
	if err := resource.Close(); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, os.ErrClosed) {
		t.Errorf("close test resource: %v", err)
	}
}

func killTestProcess(t *testing.T, process *os.Process) {
	t.Helper()
	if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("kill test process: %v", err)
	}
}

func startService(t *testing.T, binary, token string, args []string) *serviceProcess {
	t.Helper()
	return startServiceWith(t, binary, args, "http", func(base string) (*client.Client, error) { return client.New(base, token) })
}

func startServiceWith(t *testing.T, binary string, args []string, scheme string, factory func(string) (*client.Client, error)) *serviceProcess {
	t.Helper()
	return startServiceCommand(t, binary, append([]string{"serve", "--listen", "127.0.0.1:0"}, args...), scheme, "", factory)
}

// serve prints the URL on the first line. connect prints it after the node banner.
func startServiceCommand(t *testing.T, binary string, args []string, scheme, prefix string, factory func(string) (*client.Client, error)) *serviceProcess {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Stderr = os.Stderr
	prepareInterrupt(cmd)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &serviceProcess{cmd: cmd, done: make(chan error, 1)}
	ready := make(chan string, 1)
	go func() {
		scan := bufio.NewScanner(out)
		defer close(ready)
		for scan.Scan() {
			if address, ok := strings.CutPrefix(scan.Text(), prefix); ok {
				ready <- address
				break
			}
		}
		for scan.Scan() {
		}
	}()
	go func() { p.done <- cmd.Wait() }()
	t.Cleanup(func() { p.stop(t) })
	select {
	case p.url = <-ready:
		if !strings.HasPrefix(p.url, scheme+"://127.0.0.1:") {
			t.Fatalf("invalid server ready address: %q", p.url)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("server startup timeout")
	}
	p.client, err = factory(p.url)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *serviceProcess) stop(t *testing.T) {
	t.Helper()
	if p.cmd == nil {
		return
	}
	cmd := p.cmd
	p.cmd = nil
	if p.client != nil {
		p.client.Close()
	}
	if err := interrupt(cmd); err != nil {
		t.Errorf("interrupt service: %v", err)
	}
	select {
	case err := <-p.done:
		if err != nil {
			t.Errorf("service exit: %v", err)
		}
	case <-time.After(12 * time.Second):
		killTestProcess(t, cmd.Process)
		<-p.done
		t.Error("service did not shut down")
	}
}

// privateTempDir returns a new directory that only the current user can
// access. Windows has no permission bits: files created by os.WriteFile
// inherit the parent ACL, and a temporary directory may grant other
// principals, so token files must be created below a protected DACL.
func privateTempDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := platform.MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func checkStatus(t *testing.T, err error, status int) {
	t.Helper()
	var e *client.APIError
	if !errors.As(err, &e) || e.Status != status {
		t.Fatalf("expected HTTP %d; got %v", status, err)
	}
}

func waitReceipt(t *testing.T, ctx context.Context, c *client.Client, mid, id string) machine.OperationReceipt {
	t.Helper()
	for {
		r, err := c.QueryOperation(ctx, mid, id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Terminal() || r.State == machine.OperationUnknown {
			return r
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func awaitOutput(t *testing.T, stream *client.EventStream, expect string) (int64, string) {
	t.Helper()
	var text string
	var offset int64
	for !strings.Contains(text, expect) {
		e, err := stream.Next()
		if err != nil {
			t.Fatal(err)
		}
		if e.Error != nil {
			t.Fatal(e.Error.Message)
		}
		if e.Stream == "stdout" && e.Chunk != nil {
			text += string(e.Chunk.Data)
			offset = e.Chunk.NextOffset
		}
	}
	return offset, text
}

func readToTerminal(t *testing.T, stream *client.EventStream) (string, string, machine.OperationReceipt) {
	t.Helper()
	var out, errOut strings.Builder
	for {
		e, err := stream.Next()
		if err != nil {
			t.Fatal(err)
		}
		if e.Error != nil {
			t.Fatal(e.Error.Message)
		}
		if e.Chunk != nil {
			switch e.Stream {
			case "stdout":
				out.Write(e.Chunk.Data)
			case "stderr":
				errOut.Write(e.Chunk.Data)
			}
		}
		if e.Receipt != nil && (e.Receipt.Terminal() || e.Receipt.State == machine.OperationUnknown) {
			return out.String(), errOut.String(), *e.Receipt
		}
	}
}

func testFiles(t *testing.T, ctx context.Context, c *client.Client, id string) {
	testFilesAt(t, ctx, c, id, "docs")
}

func testFilesAt(t *testing.T, ctx context.Context, c *client.Client, id, dir string) {
	t.Helper()
	file := path.Join(dir, "a b.txt")
	if err := c.MkdirAll(ctx, id, dir); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Upload(ctx, id, file, strings.NewReader("data")); err != nil || n != 4 {
		t.Fatalf("upload: %d %v", n, err)
	}
	var b bytes.Buffer
	if n, err := c.Download(ctx, id, file, &b); err != nil || n != 4 || b.String() != "data" {
		t.Fatalf("download: %q %d %v", b.String(), n, err)
	}
	entries, err := c.List(ctx, id, dir)
	if err != nil || len(entries) != 1 || entries[0].Name != "a b.txt" {
		t.Fatalf("list: %+v %v", entries, err)
	}
	if err = c.RemoveFile(ctx, id, file); err != nil {
		t.Fatal(err)
	}
	entries, err = c.List(ctx, id, dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("remove: %+v %v", entries, err)
	}
}

// testPTY and testPTYAt run shell commands for the Machine's operating
// system goos: cmd.exe on Windows, /bin/sh otherwise.
func testPTY(t *testing.T, ctx context.Context, c *client.Client, id, goos string) {
	testPTYAt(t, ctx, c, id, ".", goos)
}

func testPTYAt(t *testing.T, ctx context.Context, c *client.Client, id, dir, goos string) {
	t.Helper()
	term, err := c.OpenTerminal(ctx, id, machine.Command{Dir: dir, Args: machineScript(goos, "printf ready; read x; stty size; printf 'value:%s' \"$x\"",
		"echo ready& set /p x=& mode con& echo value:!x!")}, machine.TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, term)
	var out strings.Builder
	for !strings.Contains(out.String(), "ready") {
		msg, err := term.Next()
		if err != nil {
			t.Fatal(err)
		}
		out.Write(msg.Data)
	}
	if err = term.Resize(31, 91); err != nil {
		t.Fatal(err)
	}
	enter := "\n"
	if goos == "windows" {
		enter = "\r" // a console reads Enter as CR
	}
	if err = term.Input([]byte("hello" + enter)); err != nil {
		t.Fatal(err)
	}
	for {
		msg, err := term.Next()
		if err != nil {
			t.Fatal(err)
		}
		out.Write(msg.Data)
		if msg.Type == "exit" {
			if msg.Result == nil || msg.Result.ExitCode != 0 {
				t.Fatalf("PTY result: %+v", msg)
			}
			break
		}
	}
	text, size := out.String(), regexp.MustCompile(`31 91`)
	if goos == "windows" {
		// ConPTY repaints the screen with VT sequences; mode con prints
		// localized "Lines: 31" and "Columns: 91" rows.
		text = regexp.MustCompile("\x1b(\\[[0-9;?]*[A-Za-z]|\\][^\a]*\a)").ReplaceAllString(text, "")
		size = regexp.MustCompile(`:[\s\x{3000}]+31\r?\n[^\n]*:[\s\x{3000}]+91\b`)
	}
	if !size.MatchString(text) || !strings.Contains(text, "value:hello") {
		t.Fatalf("PTY output: %q", out.String())
	}
	liveArgs := []string{"/bin/sh", "-c", "printf '%s' \"$$\" > terminal-pid; printf ready; sleep 1; printf late > terminal-late"}
	if goos == "windows" {
		// Record the actual terminal process, so remote acceptance can prove
		// reclamation as well as the absence of a delayed file write.
		liveArgs = []string{
			"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command",
			"$ProgressPreference = 'SilentlyContinue'; Set-Content -NoNewline -Path terminal-pid -Value $PID; " +
				"[Console]::Out.Write('ready'); Start-Sleep 1; Set-Content -NoNewline -Path terminal-late -Value late",
		}
	}
	live, err := c.OpenTerminal(ctx, id, machine.Command{Dir: dir, Args: liveArgs}, machine.TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, live)
	var ready strings.Builder
	for !strings.Contains(ready.String(), "ready") {
		msg, err := live.Next()
		if err != nil {
			t.Fatalf("PTY ready: %v", err)
		}
		ready.Write(msg.Data)
	}
	closeTestResource(t, live)
	time.Sleep(1500 * time.Millisecond)
	if _, err = c.Download(ctx, id, path.Join(dir, "terminal-late"), io.Discard); err == nil {
		t.Fatal("disconnected PTY continued")
	}
	// The service and workspace must still be accessible.
	if _, err = c.List(ctx, id, "."); err != nil {
		t.Fatal(err)
	}
}

func shutdownPTY(t *testing.T, ctx context.Context, c *client.Client, id, goos string) *client.Terminal {
	t.Helper()
	term, err := c.OpenTerminal(ctx, id, machine.Command{Args: machineScript(goos, "printf ready; sleep 3; printf late > shutdown-late",
		"echo ready& ping -n 4 127.0.0.1 >nul& echo late>shutdown-late")}, machine.TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeTestResource(t, term) })
	var text strings.Builder
	for !strings.Contains(text.String(), "ready") {
		msg, err := term.Next()
		if err != nil {
			t.Fatal(err)
		}
		text.Write(msg.Data)
	}
	return term
}

func TestServerProcess(t *testing.T) {
	binary := os.Getenv("GAM_SERVER_BINARY")
	if binary == "" {
		t.Skip("set GAM_SERVER_BINARY to run cross-process service acceptance")
	}
	root := privateTempDir(t)
	ws := filepath.Join(root, "workspace")
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "state")
	tokenFile := filepath.Join(root, "token")
	var random [32]byte
	rand.Read(random[:])
	token := hex.EncodeToString(random[:])
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--token-file", tokenFile, "--workspace", ws, "--state-dir", state}
	image := os.Getenv("GAM_DOCKER_GUEST_IMAGE")
	if image != "" {
		scope := "server-test-" + token[:16]
		args = append(args, "--docker-scope", scope, "--image", image)
		if host := os.Getenv("GAM_DOCKER_HOST"); host != "" {
			args = append(args, "--docker-host", host)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	p := startService(t, binary, token, args)
	c := p.client
	bad, err := client.New(p.url, "wrong-token")
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	_, err = bad.ListMachines(ctx)
	checkStatus(t, err, 401)
	_, err = bad.OpenTerminal(ctx, "local", machine.Command{Args: []string{"true"}}, machine.TerminalSize{Rows: 24, Cols: 80})
	checkStatus(t, err, 401)
	ms, err := c.ListMachines(ctx)
	if err != nil || len(ms) != 1 || ms[0].ID != "local" || !ms[0].Terminal {
		t.Fatalf("machines: %+v %v", ms, err)
	}
	_, err = c.InspectMachine(ctx, "missing")
	checkStatus(t, err, 404)
	checkStatus(t, c.StopMachine(ctx, "local"), 403)
	_, err = c.Upload(ctx, "local", "../outside", strings.NewReader("bad"))
	checkStatus(t, err, 400)
	testFiles(t, ctx, c, "local")
	testPTY(t, ctx, c, "local", runtime.GOOS)

	req := machine.OperationRequest{Commands: []machine.Command{{Args: localScript("printf x >> count; printf first; sleep 2; printf second; printf error >&2; exit 7",
		">>count <nul set /p =x& <nul set /p =first& ping -n 3 127.0.0.1 >nul& <nul set /p =second& >&2 <nul set /p =error& exit 7")}}}
	r, err := c.SubmitOperation(ctx, "local", "reconnect", req)
	if err != nil || r.ID != "reconnect" {
		t.Fatalf("submit: %+v %v", r, err)
	}
	stream, err := c.Events(ctx, "local", "reconnect", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	offset, first := awaitOutput(t, stream, "first")
	closeTestResource(t, stream)
	active := shutdownPTY(t, ctx, c, "local", runtime.GOOS)
	p.stop(t)
	closeTestResource(t, active)
	p = startService(t, binary, token, args)
	c = p.client
	again, err := c.SubmitOperation(ctx, "local", "reconnect", req)
	if err != nil || !again.AcceptedAt.Equal(r.AcceptedAt) {
		t.Fatalf("dedupe: %+v %v", again, err)
	}
	stream, err = c.Events(ctx, "local", "reconnect", offset, 0)
	if err != nil {
		t.Fatal(err)
	}
	rest, errOut, receipt := readToTerminal(t, stream)
	closeTestResource(t, stream)
	if first+rest != "firstsecond" || errOut != "error" || receipt.ExitCode == nil || *receipt.ExitCode != 7 {
		t.Fatalf("SSE: %q %q %+v", first+rest, errOut, receipt)
	}
	data, err := os.ReadFile(filepath.Join(ws, "count"))
	if err != nil || string(data) != "x" {
		t.Fatalf("replayed work: %q %v", data, err)
	}
	_, err = c.SubmitOperation(ctx, "local", "reconnect", machine.OperationRequest{Commands: []machine.Command{{Args: []string{"true"}}}})
	checkStatus(t, err, 409)
	long := machine.OperationRequest{Commands: []machine.Command{{Args: localScript("printf ready; sleep 20", "<nul set /p =ready& ping -n 21 127.0.0.1 >nul")}}}
	if _, err = c.SubmitOperation(ctx, "local", "cancel", long); err != nil {
		t.Fatal(err)
	}
	stream, err = c.Events(ctx, "local", "cancel", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	awaitOutput(t, stream, "ready")
	closeTestResource(t, stream)
	r, err = c.CancelOperation(ctx, "local", "cancel")
	if err != nil || r.State != machine.OperationCancelled {
		t.Fatalf("cancel: %+v %v", r, err)
	}

	if _, err = c.Download(ctx, "local", "shutdown-late", io.Discard); err == nil {
		t.Fatal("local PTY survived service shutdown")
	}
	if image == "" {
		return
	}
	volume, err := c.CreateWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.CreateMachine(ctx, v1.CreateMachine{Image: image, Workspace: volume.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err = c.StopMachine(cleanup, m.ID); err != nil {
			t.Error(err)
		}
		if err = c.RemoveMachine(cleanup, m.ID); err != nil {
			t.Error(err)
		}
		if err = c.RemoveWorkspace(cleanup, volume.ID); err != nil {
			t.Error(err)
		}
	}()
	_, err = c.CreateMachine(ctx, v1.CreateMachine{Image: "unapproved", Workspace: volume.ID})
	checkStatus(t, err, 403)
	_, err = c.CreateMachine(ctx, v1.CreateMachine{Image: image, Workspace: volume.ID, NetworkMode: "bridge"})
	checkStatus(t, err, 403)
	if err = c.StartMachine(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	testFiles(t, ctx, c, m.ID)
	if !m.Terminal {
		t.Fatal("GAM guest terminal capability missing")
	}
	testPTY(t, ctx, c, m.ID, "linux")
	dockerReq := machine.OperationRequest{Commands: []machine.Command{{Args: []string{"/bin/sh", "-c", "printf guest; sleep 1; printf done"}}}}
	if _, err = c.SubmitOperation(ctx, m.ID, "guest", dockerReq); err != nil {
		t.Fatal(err)
	}
	active = shutdownPTY(t, ctx, c, m.ID, "linux")
	p.stop(t)
	closeTestResource(t, active)
	p = startService(t, binary, token, args)
	c = p.client
	got, err := c.InspectMachine(ctx, m.ID)
	if err != nil || got.State != machine.Running {
		t.Fatalf("machine after restart: %+v %v", got, err)
	}
	ms, err = c.ListMachines(ctx)
	if err != nil || len(ms) != 2 {
		t.Fatalf("persisted scope: %+v %v", ms, err)
	}
	vols, err := c.ListWorkspaces(ctx)
	if err != nil || len(vols) != 2 {
		t.Fatalf("persisted workspaces: %+v %v", vols, err)
	}
	r = waitReceipt(t, ctx, c, m.ID, "guest")
	if r.State != machine.OperationSucceeded {
		t.Fatalf("guest: %+v", r)
	}
	chunk, err := c.ReadOutput(ctx, m.ID, "guest", "stdout", 0, 64)
	if err != nil || string(chunk.Data) != "guestdone" || !chunk.Complete {
		t.Fatalf("guest output: %+v %v", chunk, err)
	}
	if _, err = c.Download(ctx, m.ID, "shutdown-late", io.Discard); err == nil {
		t.Fatal("guest PTY survived service shutdown")
	}
	t.Log("cross-process local and Docker service acceptance passed")
}

func TestClientRejectsPlainRemoteHTTP(t *testing.T) {
	if _, err := client.New("http://192.0.2.1:8787", "token"); err == nil {
		t.Fatal("plain remote HTTP accepted")
	}
}
