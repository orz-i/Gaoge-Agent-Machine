package machine

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/android"
)

type androidGuestTestRunner struct {
	mu            sync.Mutex
	calls         [][]string
	remoteHash    string
	binarySHA256  string
	terminalStart []string
	terminal      *androidGuestTestProcess
}

func (r *androidGuestTestRunner) Run(_ context.Context, args []string, _ io.Reader, stdout, _ io.Writer) (int, error) {
	r.mu.Lock()
	r.calls = append(r.calls, slices.Clone(args))
	r.mu.Unlock()
	switch {
	case slices.Equal(args, []string{"devices", "-l"}):
		_, err := io.WriteString(stdout, "List of devices attached\nSER001 device transport_id:1\n")
		return 0, err
	case len(args) == 4 && args[2] == "shell" && strings.Contains(args[3], "getprop ro.serialno"):
		_, err := io.WriteString(stdout, "SERIAL-1\n\nPixel\narm64-v8a\n15\n35\nfp/test\n2026-01-01\nboot-test\n")
		return 0, err
	case len(args) == 5 && args[2] == "shell" && args[3] == "sha256sum":
		if r.remoteHash == "" {
			return 1, nil
		}
		_, err := io.WriteString(stdout, r.remoteHash+"  "+args[4]+"\n")
		return 0, err
	case len(args) == 5 && args[2] == "push":
		r.remoteHash = r.binarySHA256
		return 0, nil
	case len(args) == 5 && args[2] == "shell" && args[3] == "-T":
		return r.runGuestCommand(args[4], stdout)
	default:
		if len(args) == 4 && args[2] == "shell" && strings.HasPrefix(args[3], "mkdir -p ") {
			return 0, nil
		}
		if len(args) == 6 && args[2] == "shell" && args[3] == "chmod" {
			return 0, nil
		}
		return 1, errors.New("unexpected Android guest test command")
	}
}

func (r *androidGuestTestRunner) runGuestCommand(joined string, stdout io.Writer) (int, error) {
	switch {
	case strings.Contains(joined, "'ls'"):
		_, err := io.WriteString(stdout, `[{"name":"notes.txt","directory":false,"mode":"-rw-------","size":4}]`)
		return 0, err
	case strings.Contains(joined, "'operation' 'submit'"):
		_, err := io.WriteString(stdout, `{"id":"op-1","state":"accepted"}`)
		return 0, err
	default:
		return 1, errors.New("unexpected guest command")
	}
}

func (r *androidGuestTestRunner) Start(_ context.Context, args []string) (android.Process, error) {
	r.mu.Lock()
	r.terminalStart = slices.Clone(args)
	r.terminal = newAndroidGuestTestProcess()
	process := r.terminal
	r.mu.Unlock()
	go process.serveTerminalFrames()
	return process, nil
}

type androidGuestTestProcess struct {
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stderrR *io.PipeReader
	stderrW *io.PipeWriter
	done    chan struct{}
	start   chan guestTerminalFrame
	once    sync.Once
	waitErr error
}

func newAndroidGuestTestProcess() *androidGuestTestProcess {
	stdinR, stdinW := io.Pipe()
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	return &androidGuestTestProcess{
		stdinR: stdinR, stdinW: stdinW, stdoutR: stdoutR, stdoutW: stdoutW,
		stderrR: stderrR, stderrW: stderrW, done: make(chan struct{}),
		start: make(chan guestTerminalFrame, 1),
	}
}

func (p *androidGuestTestProcess) Stdin() io.WriteCloser { return p.stdinW }
func (p *androidGuestTestProcess) Stdout() io.ReadCloser { return p.stdoutR }
func (p *androidGuestTestProcess) Stderr() io.ReadCloser { return p.stderrR }

func (p *androidGuestTestProcess) Kill() error {
	p.finish()
	return os.ErrProcessDone
}

func (p *androidGuestTestProcess) Wait() error {
	<-p.done
	return p.waitErr
}

func (p *androidGuestTestProcess) finish() {
	p.once.Do(func() {
		for _, closer := range []io.Closer{p.stdinR, p.stdoutW, p.stderrW} {
			if err := closer.Close(); err != nil && !errors.Is(err, os.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
				p.waitErr = errors.Join(p.waitErr, err)
			}
		}
		close(p.done)
	})
}

func (p *androidGuestTestProcess) serveTerminalFrames() {
	scanner := bufio.NewScanner(p.stdinR)
	if scanner.Scan() {
		var start guestTerminalFrame
		if err := json.Unmarshal(scanner.Bytes(), &start); err != nil {
			p.waitErr = err
			p.finish()
			return
		}
		p.start <- start
		if start.Type != "start" {
			p.waitErr = errors.New("terminal worker did not receive start frame")
			p.finish()
			return
		}
		encoder := json.NewEncoder(p.stdoutW)
		if err := encoder.Encode(guestTerminalFrame{Type: "output", Data: []byte("guest output")}); err != nil {
			p.waitErr = err
			p.finish()
			return
		}
		if err := encoder.Encode(guestTerminalFrame{Type: "exit", Result: &ProcessResult{ExitCode: 7}}); err != nil {
			p.waitErr = err
		}
	}
	p.finish()
}

func TestAndroidGuestListAndSubmitOperation(t *testing.T) {
	t.Parallel()
	backend, runner := newAndroidGuestTestBackend(t)
	guest := NewAndroidGuest(backend)
	devices, err := backend.ListDevices(t.Context())
	if err != nil || len(devices) != 1 {
		t.Fatalf("ListDevices = %v, %v", devices, err)
	}
	id := devices[0].ID

	entries, err := guest.List(t.Context(), id, ".")
	if err != nil || len(entries) != 1 || entries[0].Name != "notes.txt" {
		t.Fatalf("AndroidGuest.List = %v, %v", entries, err)
	}
	receipt, err := guest.SubmitOperation(t.Context(), id, "op-1", OperationRequest{
		Command: Command{Args: []string{"true"}},
	})
	if err != nil || receipt.ID != "op-1" || receipt.State != OperationAccepted {
		t.Fatalf("SubmitOperation = %+v, %v", receipt, err)
	}

	var operationCall []string
	for _, call := range runner.snapshotCalls() {
		if len(call) == 5 && call[2] == "shell" && call[3] == "-T" && strings.Contains(call[4], "'operation' 'submit'") {
			operationCall = call
		}
	}
	if len(operationCall) == 0 {
		t.Fatal("SubmitOperation did not invoke the guest CLI")
	}
	command := operationCall[4]
	for _, want := range []string{
		"'--generation' 'boot-test'",
		"'--state-dir' '" + android.GuestStateDirPath + "'",
		"'--workspace' '" + android.GuestWorkspacePath + "'",
	} {
		if !strings.Contains(command, want) {
			t.Errorf("operation command %q missing %q", command, want)
		}
	}
}

func TestAndroidGuestStartTerminalFrames(t *testing.T) {
	t.Parallel()
	backend, runner := newAndroidGuestTestBackend(t)
	guest := NewAndroidGuest(backend)
	devices, err := backend.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	term, err := guest.StartTerminal(t.Context(), devices[0].ID, Command{
		Args: []string{"printf", "hello"},
	}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	output, err := io.ReadAll(term)
	if err != nil || string(output) != "guest output" {
		t.Fatalf("terminal output = %q, %v", output, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != 7 {
		t.Fatalf("terminal exit = %+v, %v", result, err)
	}
	if err := term.Close(); err != nil {
		t.Fatalf("terminal Close: %v", err)
	}
	start := <-runner.terminal.start
	if start.Type != "start" || start.Command == nil || !slices.Equal(start.Command.Args, []string{"printf", "hello"}) {
		t.Fatalf("terminal start frame = %+v", start)
	}
	runner.mu.Lock()
	args := slices.Clone(runner.terminalStart)
	runner.mu.Unlock()
	if len(args) != 5 || args[0] != "-s" || args[1] != "SER001" || args[2] != "shell" || args[3] != "-T" {
		t.Fatalf("terminal process argv = %v", args)
	}
	for _, want := range []string{
		"'terminal-worker'",
		"'--workspace' '" + android.GuestWorkspacePath + "'",
	} {
		if !strings.Contains(args[4], want) {
			t.Errorf("terminal process command %q missing %q", args[4], want)
		}
	}
}

func newAndroidGuestTestBackend(t *testing.T) (*android.Backend, *androidGuestTestRunner) {
	t.Helper()
	binaryPath := filepath.Join(t.TempDir(), "gam-linux-arm64")
	binary := []byte("test Android guest binary")
	if err := os.WriteFile(binaryPath, binary, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(binary)
	runner := &androidGuestTestRunner{binarySHA256: hex.EncodeToString(digest[:])}
	jarPath := filepath.Join(t.TempDir(), "gam-android-agent.jar")
	if err := os.WriteFile(jarPath, []byte("test Android agent"), 0o600); err != nil {
		t.Fatal(err)
	}
	backend, err := android.Open(android.Options{
		AgentJAR: jarPath, GuestBinaries: map[string]string{"arm64": binaryPath},
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("android.Open: %v", err)
	}
	return backend, runner
}

func (r *androidGuestTestRunner) snapshotCalls() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	calls := make([][]string, len(r.calls))
	for i, call := range r.calls {
		calls[i] = slices.Clone(call)
	}
	return calls
}

var _ android.ADBRunner = (*androidGuestTestRunner)(nil)
