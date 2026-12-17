package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type guestTerminalTestPTY struct {
	io.Reader
	write  func([]byte) (int, error)
	resize func(TerminalSize) error
	close  func() error
}

func (p guestTerminalTestPTY) Write(data []byte) (int, error) {
	if p.write != nil {
		return p.write(data)
	}
	return len(data), nil
}

func (p guestTerminalTestPTY) Resize(size TerminalSize) error {
	if p.resize != nil {
		return p.resize(size)
	}
	return nil
}

func (p guestTerminalTestPTY) Close() error {
	if p.close != nil {
		return p.close()
	}
	return nil
}

type guestTerminalReadResult struct {
	data []byte
	err  error
}

func (r guestTerminalReadResult) Read(data []byte) (int, error) {
	return copy(data, r.data), r.err
}

type guestTerminalTestWriter struct {
	bytes.Buffer
	err       error
	failAfter int
}

func (w *guestTerminalTestWriter) Write(data []byte) (int, error) {
	if w.failAfter == 0 {
		return 0, w.err
	}
	w.failAfter--
	return w.Buffer.Write(data)
}

func newGuestTerminalTestResource(pty terminalPTY, result ProcessResult, waitErr error) *Terminal {
	done := make(chan struct{})
	close(done)
	return &Terminal{
		pty: pty, done: done, result: result, waitErr: waitErr,
		cancel: func() {}, stopMachine: func() bool { return false }, releaseResource: func() {},
	}
}

func decodeGuestTerminalTestFrames(t *testing.T, data []byte) []guestTerminalFrame {
	t.Helper()
	var frames []guestTerminalFrame
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var frame guestTerminalFrame
		if err := dec.Decode(&frame); err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			return frames
		}
		frames = append(frames, frame)
	}
}

func TestGuestTerminalStartFrames(t *testing.T) {
	readFailure := errors.New("control transport read failed")
	for _, tt := range []struct {
		name  string
		input io.Reader
		want  error
	}{
		{"eof", strings.NewReader(""), io.EOF},
		{"read failure", guestTerminalReadResult{err: readFailure}, readFailure},
		{"malformed", strings.NewReader("{\n"), nil},
		{"oversized", strings.NewReader(strings.Repeat("x", 128<<10)), nil},
		{"wrong type", strings.NewReader("{\"type\":\"heartbeat\"}\n"), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := RunGuestTerminal(context.Background(), tt.input, io.Discard)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("start failure = %v, want %v", err, tt.want)
			}
		})
	}
	t.Run("ordered start and heartbeat", func(t *testing.T) {
		frames := make(chan guestTerminalMessage, 1)
		go readGuestTerminalFrames(context.Background(), strings.NewReader("{\"type\":\"start\",\"command\":{\"Args\":[\"shell\"]}}\n{\"type\":\"heartbeat\"}\n"), frames)
		start, err := awaitGuestTerminalStart(context.Background(), frames)
		if err != nil || start.Command == nil || start.Command.Args[0] != "shell" {
			t.Fatalf("start = %+v, %v", start, err)
		}
		if next := <-frames; next.err != nil || next.frame.Type != "heartbeat" {
			t.Fatalf("following frame = %+v", next)
		}
		if _, ok := <-frames; ok {
			t.Fatal("control stream did not close")
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := awaitGuestTerminalStart(ctx, make(chan guestTerminalMessage)); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestRunGuestTerminalInWorkspaceUsesSuppliedPath(t *testing.T) {
	t.Parallel()
	if err := RunGuestTerminalInWorkspace(context.Background(), "", strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("empty workspace was accepted")
	}

	workspace := filepath.Join(t.TempDir(), "custom-workspace")
	input := strings.NewReader("{\"type\":\"start\",\"command\":{\"args\":[\"true\"]},\"size\":{\"rows\":24,\"cols\":80}}\n")
	var output bytes.Buffer
	err := RunGuestTerminalInWorkspace(context.Background(), workspace, input, &output)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing supplied workspace error = %v", err)
	}
	var frame guestTerminalFrame
	if decodeErr := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &frame); decodeErr != nil {
		t.Fatalf("decode workspace error frame: %v", decodeErr)
	}
	if frame.Type != "error" || !strings.Contains(frame.Error, workspace) {
		t.Fatalf("workspace error frame = %+v", frame)
	}
}

func TestGuestTerminalOutputOrder(t *testing.T) {
	data := bytes.Repeat([]byte("terminal output\r\n"), 3000)
	result := ProcessResult{ExitCode: 7, StartedAt: time.Now(), FinishedAt: time.Now()}
	term := newGuestTerminalTestResource(guestTerminalTestPTY{Reader: bytes.NewReader(data)}, result, nil)
	defer closeTerminalTestResource(t, term)
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	var output bytes.Buffer
	if err := writeGuestTerminalOutput(ctx, cancel, term, json.NewEncoder(&output)); err != nil {
		t.Fatal(err)
	}
	frames := decodeGuestTerminalTestFrames(t, output.Bytes())
	var received []byte
	for i, frame := range frames {
		if i == len(frames)-1 {
			if frame.Type != "exit" || frame.Result == nil || frame.Result.ExitCode != result.ExitCode || frame.Error != "" {
				t.Fatalf("last frame = %+v", frame)
			}
			continue
		}
		if frame.Type != "output" || len(frame.Data) > 16<<10 {
			t.Fatalf("output frame = %+v", frame)
		}
		received = append(received, frame.Data...)
	}
	if !bytes.Equal(received, data) {
		t.Fatal("terminal output was lost or reordered before exit")
	}
}

func TestGuestTerminalOutputErrors(t *testing.T) {
	readFailure := errors.New("PTY read failed")
	waitFailure := errors.New("process wait failed")
	encodeFailure := errors.New("output transport failed")
	for _, tt := range []struct {
		name      string
		readErr   error
		waitErr   error
		failAfter int
		want      []error
		wantExit  bool
	}{
		{"read", readFailure, nil, -1, []error{readFailure}, true},
		{"read and wait", readFailure, waitFailure, -1, []error{readFailure, waitFailure}, false},
		{"output frame", readFailure, nil, 0, []error{readFailure, encodeFailure}, false},
		{"exit frame", readFailure, nil, 1, []error{readFailure, encodeFailure}, false},
		{"EOF and output failure", io.EOF, nil, 0, []error{encodeFailure}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			term := newGuestTerminalTestResource(guestTerminalTestPTY{Reader: guestTerminalReadResult{data: []byte("last output"), err: tt.readErr}}, ProcessResult{ExitCode: 2}, tt.waitErr)
			defer closeTerminalTestResource(t, term)
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			output := &guestTerminalTestWriter{err: encodeFailure, failAfter: tt.failAfter}
			err := writeGuestTerminalOutput(ctx, cancel, term, json.NewEncoder(output))
			for _, want := range tt.want {
				if !errors.Is(err, want) {
					t.Fatalf("output failure = %v, missing %v", err, want)
				}
			}
			frames := decodeGuestTerminalTestFrames(t, output.Bytes())
			gotExit := len(frames) > 0 && frames[len(frames)-1].Type == "exit"
			if gotExit != tt.wantExit {
				t.Fatalf("exit frame = %v, want %v", gotExit, tt.wantExit)
			}
			if gotExit && !strings.Contains(frames[len(frames)-1].Error, readFailure.Error()) {
				t.Fatal("exit frame omitted the PTY read failure")
			}
		})
	}
	t.Run("startup and error frame", func(t *testing.T) {
		output := &guestTerminalTestWriter{err: encodeFailure}
		err := reportGuestTerminalError(json.NewEncoder(output), waitFailure)
		if !errors.Is(err, waitFailure) || !errors.Is(err, encodeFailure) {
			t.Fatalf("startup failure = %v", err)
		}
	})
}

type guestTerminalBlockingReader struct{ closed <-chan struct{} }

func (r guestTerminalBlockingReader) Read([]byte) (int, error) {
	<-r.closed
	return 0, os.ErrClosed
}

func newRunningGuestTerminalTestResource(pty guestTerminalTestPTY, closed chan struct{}) *Terminal {
	term := newGuestTerminalTestResource(pty, ProcessResult{ExitCode: -1, Cancelled: true}, nil)
	term.done = make(chan struct{})
	term.cancel = func() { close(term.done) }
	term.pty = guestTerminalTestPTY{
		Reader: pty.Reader, write: pty.write, resize: pty.resize,
		close: func() error {
			close(closed)
			return pty.Close()
		},
	}
	return term
}

func TestGuestTerminalControlWhileInputBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	closed, writing := make(chan struct{}), make(chan struct{})
	var writeOnce sync.Once
	var resized TerminalSize
	closeFailure := errors.New("PTY close failed")
	pty := guestTerminalTestPTY{
		Reader: guestTerminalBlockingReader{closed: closed},
		write: func([]byte) (int, error) {
			writeOnce.Do(func() { close(writing) })
			<-closed
			return 0, os.ErrClosed
		},
		resize: func(size TerminalSize) error { resized = size; return nil },
		close:  func() error { return closeFailure },
	}
	term := newRunningGuestTerminalTestResource(pty, closed)
	frames := make(chan guestTerminalMessage)
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- serveGuestTerminal(ctx, term, frames, json.NewEncoder(&output)) }()
	send := func(frame guestTerminalFrame) {
		t.Helper()
		select {
		case frames <- guestTerminalMessage{frame: frame}:
		case <-ctx.Done():
			t.Fatal("control blocked behind PTY input")
		}
	}
	send(guestTerminalFrame{Type: "input", Data: []byte("blocked input")})
	select {
	case <-writing:
	case <-ctx.Done():
		t.Fatal("PTY input did not start")
	}
	send(guestTerminalFrame{Type: "heartbeat"})
	size := TerminalSize{Rows: 31, Cols: 91}
	send(guestTerminalFrame{Type: "resize", Size: size})
	send(guestTerminalFrame{Type: "close"})
	select {
	case err := <-done:
		if !errors.Is(err, closeFailure) || errors.Is(err, os.ErrClosed) {
			t.Fatalf("close failure = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("close did not release the blocked PTY")
	}
	if resized != size {
		t.Fatalf("resize = %+v, want %+v", resized, size)
	}
	assertGuestTerminalCancelledExit(t, output.Bytes(), "")
}

func assertGuestTerminalCancelledExit(t *testing.T, output []byte, fault string) {
	t.Helper()
	frames := decodeGuestTerminalTestFrames(t, output)
	if len(frames) != 1 || frames[0].Type != "exit" || frames[0].Result == nil || !frames[0].Result.Cancelled {
		t.Fatalf("cancelled terminal frames = %+v", frames)
	}
	if fault == "" && frames[0].Error != "" {
		t.Fatalf("cancellation reported a transport error: %s", frames[0].Error)
	}
	if fault != "" && !strings.Contains(frames[0].Error, fault) {
		t.Fatalf("exit fault = %q, missing %q", frames[0].Error, fault)
	}
}

func TestGuestTerminalSessionCancellation(t *testing.T) {
	for _, action := range []string{"parent", "eof", "close"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			closed := make(chan struct{})
			term := newRunningGuestTerminalTestResource(guestTerminalTestPTY{Reader: guestTerminalBlockingReader{closed: closed}}, closed)
			frames := make(chan guestTerminalMessage, 1)
			switch action {
			case "parent":
				cancel()
			case "eof":
				close(frames)
			case "close":
				frames <- guestTerminalMessage{frame: guestTerminalFrame{Type: "close"}}
			}
			var output bytes.Buffer
			if err := serveGuestTerminal(ctx, term, frames, json.NewEncoder(&output)); err != nil {
				t.Fatal(err)
			}
			assertGuestTerminalCancelledExit(t, output.Bytes(), "")
		})
	}
}

type guestTerminalWriteFunc func([]byte) (int, error)

func (write guestTerminalWriteFunc) Write(data []byte) (int, error) { return write(data) }

func TestGuestTerminalBlockedOutputReleasesPTY(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closed, writing, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseOutput := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseOutput()
	var writes int
	output := guestTerminalWriteFunc(func(data []byte) (int, error) {
		writes++
		if writes == 1 {
			close(writing)
			<-release
		} else {
			close(finished)
		}
		return len(data), nil
	})
	pty := guestTerminalTestPTY{Reader: io.MultiReader(strings.NewReader("output"), guestTerminalBlockingReader{closed: closed})}
	term := newRunningGuestTerminalTestResource(pty, closed)
	done := make(chan error, 1)
	go func() {
		done <- serveGuestTerminal(ctx, term, make(chan guestTerminalMessage), json.NewEncoder(output))
	}()
	select {
	case <-writing:
	case <-time.After(5 * time.Second):
		t.Fatal("output write did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked transport cancellation = %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("blocked output kept the worker alive beyond its drain window")
	}
	select {
	case <-closed:
	default:
		t.Fatal("PTY remained open after transport cancellation")
	}
	releaseOutput()
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("output goroutine did not finish after releasing the transport")
	}
}

func TestGuestTerminalWaitsForExitBeforeDrainWindow(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closed := make(chan struct{})
	term := newRunningGuestTerminalTestResource(guestTerminalTestPTY{Reader: guestTerminalBlockingReader{closed: closed}}, closed)
	// Closing the PTY can precede reaping its process. Hold that result past
	// the transport drain window to ensure it is still delivered normally.
	term.cancel = func() {}
	var exitOnce sync.Once
	finishProcess := func() { exitOnce.Do(func() { close(term.done) }) }
	defer finishProcess()
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- serveGuestTerminal(ctx, term, make(chan guestTerminalMessage), json.NewEncoder(&output))
	}()
	cancel()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not close the PTY")
	}
	select {
	case err := <-done:
		t.Fatalf("worker returned before the process exited: %v", err)
	case <-time.After(2100 * time.Millisecond):
	}
	finishProcess()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("healthy transport lost the delayed process result: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not deliver the reaped process result")
	}
	assertGuestTerminalCancelledExit(t, output.Bytes(), "")
}

func TestGuestTerminalSessionFaults(t *testing.T) {
	failure := errors.New("terminal operation failed")
	for _, operation := range []string{"write", "short write", "resize", "read", "decode", "oversized input", "queue full"} {
		t.Run(operation, func(t *testing.T) {
			closed := make(chan struct{})
			pty := guestTerminalTestPTY{Reader: guestTerminalBlockingReader{closed: closed}}
			message := guestTerminalMessage{frame: guestTerminalFrame{Type: "input", Data: []byte("input")}}
			want := failure
			switch operation {
			case "write":
				pty.write = func([]byte) (int, error) { return 0, failure }
			case "short write":
				pty.write = func([]byte) (int, error) { return 1, nil }
				want = io.ErrShortWrite
			case "resize":
				pty.resize = func(TerminalSize) error { return failure }
				message.frame = guestTerminalFrame{Type: "resize", Size: TerminalSize{Rows: 24, Cols: 80}}
			case "read":
				pty.Reader = guestTerminalReadResult{err: failure}
			case "decode":
				message.err = failure
			case "oversized input":
				message.frame.Data = make([]byte, (16<<10)+1)
				want = nil
			case "queue full":
				pty.write = func([]byte) (int, error) { <-closed; return 0, os.ErrClosed }
				want = nil
			}
			term := newRunningGuestTerminalTestResource(pty, closed)
			frames := make(chan guestTerminalMessage, 16)
			count := 1
			if operation == "queue full" {
				count = cap(frames)
			}
			for range count {
				frames <- message
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var output bytes.Buffer
			err := serveGuestTerminal(ctx, term, frames, json.NewEncoder(&output))
			if err == nil || (want != nil && !errors.Is(err, want)) {
				t.Fatalf("session fault = %v, want %v", err, want)
			}
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("session fault failed to cancel promptly: %v", err)
			}
			assertGuestTerminalCancelledExit(t, output.Bytes(), err.Error())
		})
	}
}

func TestGuestTerminalLeaseExpires(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	var active atomic.Int64
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchGuestTerminalLease(ctx, cancel, time.Now().Add(-guestTerminalLease), &active)
	}()
	select {
	case <-ctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("expired lease did not cancel the session")
	}
	<-done
	if err := guestTerminalFault(ctx); err != nil {
		t.Fatalf("lease cancellation replaced the process result with %v", err)
	}
}
