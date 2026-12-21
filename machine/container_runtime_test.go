package machine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httputil"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type pipeTerminalTransport struct {
	inW  *io.PipeWriter
	outR *io.PipeReader
}

func (p *pipeTerminalTransport) WriteFrame(data []byte, _ time.Duration) error {
	_, err := p.inW.Write(data)
	return err
}

func (p *pipeTerminalTransport) ReadFrames(dst *io.PipeWriter) {
	_, err := io.Copy(dst, p.outR)
	dst.CloseWithError(err)
}

func (p *pipeTerminalTransport) Close() error {
	return errors.Join(p.inW.Close(), p.outR.Close())
}

func TestContainerSharedGuestHelpers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	zero := 0
	one := 1

	writePayload := func(w io.Writer, body string) (ContainerResult, error) {
		if _, err := w.Write([]byte(body)); err != nil {
			return ContainerResult{}, err
		}
		return ContainerResult{ExitCode: &zero}, nil
	}

	// 1. File helpers: list, upload, download, path escape rejection.
	run := func(_ context.Context, _ string, req Command, streams Streams) (ContainerResult, error) {
		switch req.Args[1] {
		case "ls":
			return writePayload(streams.Stdout, `[{"name":"a.txt","directory":false,"mode":"-rw-r--r--","size":5}]`)
		case "write":
			if _, err := io.Copy(io.Discard, streams.Stdin); err != nil {
				return ContainerResult{}, err
			}
			return ContainerResult{ExitCode: &zero}, nil
		case "read":
			return writePayload(streams.Stdout, "hello")
		case "operation":
			switch req.Args[2] {
			case "submit":
				return writePayload(streams.Stdout, `{"id":"op-1","machine_id":"cid","state":"accepted","accepted_at":"2026-12-03T00:00:00Z","started_at":"0001-01-01T00:00:00Z","finished_at":"0001-01-01T00:00:00Z"}`)
			case "query":
				if _, err := streams.Stderr.Write([]byte(ErrOperationConflict.Error())); err != nil {
					return ContainerResult{}, err
				}
				return ContainerResult{ExitCode: &one}, nil
			case "output":
				return writePayload(streams.Stdout, `{"data":"aGk=","next_offset":2,"complete":true}`)
			}
		}
		return ContainerResult{ExitCode: &zero}, nil
	}

	entries, err := guestListWith(ctx, run, "cid", ".")
	if err != nil || len(entries) != 1 || entries[0].Name != "a.txt" {
		t.Fatalf("guestListWith = %v, %v", entries, err)
	}
	if _, err := guestListWith(ctx, run, "cid", "../escape"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath, got %v", err)
	}

	n, err := guestUploadWithLimit(ctx, run, "cid", "a.txt", strings.NewReader("hello"), MaxUploadBytes)
	if err != nil || n != 5 {
		t.Fatalf("guestUploadWithLimit = %d, %v", n, err)
	}
	var dl bytes.Buffer
	n, err = guestDownloadWith(ctx, run, "cid", "a.txt", &dl)
	if err != nil || n != 5 || dl.String() != "hello" {
		t.Fatalf("guestDownloadWith = %d %q %v", n, dl.String(), err)
	}

	// 2. Operation helpers: submit, conflict detection, output chunk decode.
	inspectRunning := func(context.Context, string) (string, error) { return "cid", nil }
	rec, err := guestSubmitOperationWith(ctx, inspectRunning, run, "cid", "op-1", OperationRequest{Commands: []Command{{Args: []string{"true"}}}})
	if err != nil || rec.ID != "op-1" || rec.State != OperationAccepted {
		t.Fatalf("guestSubmitOperationWith = %+v, %v", rec, err)
	}
	if _, err := guestQueryOperationWith(ctx, inspectRunning, run, "cid", "op-1"); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("expected ErrOperationConflict, got %v", err)
	}
	chunk, err := guestReadOperationOutputWith(ctx, inspectRunning, run, "cid", "op-1", "stdout", 0, 64)
	if err != nil || string(chunk.Data) != "hi" || !chunk.Complete {
		t.Fatalf("guestReadOperationOutputWith = %+v, %v", chunk, err)
	}
}

func TestGuestUploadStreamsMoreThan64MiB(t *testing.T) {
	const size = 70 << 20
	zero := 0
	run := func(_ context.Context, _ string, req Command, streams Streams) (ContainerResult, error) {
		if !slices.Contains(req.Args, "--chunked") || !slices.Contains(req.Args, strconv.FormatInt(size, 10)) {
			return ContainerResult{}, errors.New("guest upload arguments missing configured limit or chunked mode")
		}
		decoded := httputil.NewChunkedReader(streams.Stdin)
		n, err := io.Copy(io.Discard, decoded)
		if err != nil || n != size {
			return ContainerResult{}, fmt.Errorf("consume upload stream: %d, %w", n, err)
		}
		return ContainerResult{ExitCode: &zero}, nil
	}
	n, err := guestUploadWithLimit(context.Background(), run, "cid", "large", &syntheticReader{remaining: size}, size)
	if err != nil || n != size {
		t.Fatalf("guest streaming upload = %d, %v", n, err)
	}
}

func TestGuestOperationContinueOnErrorRoundTrip(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	zero, seven := 0, 7
	req := OperationRequest{Commands: []Command{{Args: []string{"first"}}, {Args: []string{"second"}, Dir: "sub"}}, ContinueOnError: true, TimeoutMS: 1000, Input: []byte("input")}
	want := OperationReceipt{
		ID: "batch", MachineID: "cid", State: OperationFailed, AcceptedAt: now, StartedAt: now, FinishedAt: now, ExitCode: &seven,
		Results: []CommandResult{
			{Index: 0, State: OperationFailed, StartedAt: now, FinishedAt: now, ExitCode: &seven, Signal: "signal", Error: "error", Stdout: "out", Stderr: "err", StdoutTruncated: true, StderrTruncated: true},
			{Index: 1, State: OperationSucceeded, StartedAt: now, FinishedAt: now, ExitCode: &zero, Stdout: "second"},
		},
	}
	run := func(_ context.Context, id string, cmd Command, streams Streams) (ContainerResult, error) {
		if id != "cid" || !slices.Contains(cmd.Args, "--request-json") {
			t.Fatalf("guest request: %s, %q", id, cmd.Args)
		}
		var got OperationRequest
		if err := json.NewDecoder(streams.Stdin).Decode(&got); err != nil {
			t.Fatal(err)
		}
		normalized, err := normalizeOperation(req)
		if err != nil || !reflect.DeepEqual(got, normalized) || !got.ContinueOnError {
			t.Fatalf("guest request lost fields: %+v, %v", got, err)
		}
		return ContainerResult{ExitCode: &zero}, json.NewEncoder(streams.Stdout).Encode(want)
	}
	inspect := func(context.Context, string) (string, error) { return "cid", nil }
	got, err := guestSubmitOperationWith(context.Background(), inspect, run, "cid", "batch", req)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("guest receipt lost fields: %+v, %v", got, err)
	}
}

func TestGuestUploadWithOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, hash string
		limit            int64
		kind             error
	}{
		{"match", "file", testSHA256("old"), 0, nil},
		{"uppercase", "file", strings.ToUpper(testSHA256("old")), 0, nil},
		{"unchecked", "new", "", 0, nil},
		{"mismatch", "file", testSHA256("stale"), 0, ErrConflict},
		{"missing", "missing", testSHA256("old"), 0, ErrConflict},
		{"invalid", "file", "bad", 0, ErrInvalidFileRequest},
		{"limit", "file", testSHA256("old"), 2, ErrUploadLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := codingMachine(t, map[string]string{"file": "old"})
			calls := 0
			run := func(_ context.Context, _ string, req Command, streams Streams) (ContainerResult, error) {
				calls++
				if req.Args[1] != "write" || !slices.Contains(req.Args, "--result-json") || !slices.Contains(req.Args, "--chunked") {
					t.Fatalf("guest flags: %q", req.Args)
				}
				hash := req.Args[slices.Index(req.Args, "--if-match-sha256")+1]
				if hash != strings.ToLower(tc.hash) {
					t.Fatalf("guest hash: %q", hash)
				}
				limit, err := strconv.ParseInt(req.Args[slices.Index(req.Args, "--max-upload-bytes")+1], 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				n, digest, uploadErr := m.UploadWithOptions(req.Args[len(req.Args)-1], httputil.NewChunkedReader(streams.Stdin), UploadOptions{MaxBytes: limit, IfMatchSHA256: hash})
				code := 0
				if uploadErr != nil {
					code = 1
					err = json.NewEncoder(streams.Stderr).Encode(v1.Error{Code: FileErrorCode(uploadErr), Message: uploadErr.Error()})
				} else {
					err = json.NewEncoder(streams.Stdout).Encode(v1.Transfer{Bytes: n, SHA256: digest})
				}
				return ContainerResult{ExitCode: &code}, err
			}
			n, digest, err := guestUploadWithOptions(context.Background(), run, "cid", tc.path, strings.NewReader("new"), UploadOptions{MaxBytes: tc.limit, IfMatchSHA256: tc.hash})
			if tc.kind != nil {
				if !errors.Is(err, tc.kind) || digest != "" {
					t.Fatalf("guest upload: %d, %q, %v; want %v", n, digest, err, tc.kind)
				}
			} else if err != nil || n != 3 || digest != testSHA256("new") {
				t.Fatalf("guest upload: %d, %q, %v", n, digest, err)
			}
			if errors.Is(tc.kind, ErrInvalidFileRequest) && calls != 0 {
				t.Fatal("invalid hash reached guest")
			}
		})
	}
}

func TestContainerTerminalWithGenericTransport(t *testing.T) {
	t.Parallel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	transport := &pipeTerminalTransport{inW: inW, outR: outR}
	workerErr := make(chan error, 1)

	// Simulated guest terminal worker on the far end of the pipe transport.
	go func() {
		var err error
		defer func() {
			err = errors.Join(err, outW.Close(), inR.Close())
			workerErr <- err
		}()
		scan := bufio.NewScanner(inR)
		enc := json.NewEncoder(outW)
		for scan.Scan() {
			var f guestTerminalFrame
			if err = json.Unmarshal(scan.Bytes(), &f); err != nil {
				return
			}
			switch f.Type {
			case "start":
				if err = enc.Encode(guestTerminalFrame{Type: "output", Data: []byte("ready:")}); err != nil {
					return
				}
			case "input":
				if err = enc.Encode(guestTerminalFrame{Type: "output", Data: f.Data}); err != nil {
					return
				}
			case "resize":
				if err = enc.Encode(guestTerminalFrame{Type: "output", Data: []byte("resized")}); err != nil {
					return
				}
			case "close":
				err = enc.Encode(guestTerminalFrame{Type: "exit", Result: &ProcessResult{ExitCode: 0}})
				return
			}
		}
		err = scan.Err()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	term, err := startContainerTerminalWithTransport(ctx, transport, Command{Args: []string{"/bin/sh"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("startContainerTerminalWithTransport: %v", err)
	}

	if _, err := term.Write([]byte("hi")); err != nil {
		t.Fatalf("term.Write: %v", err)
	}
	if err := term.Resize(TerminalSize{Rows: 30, Cols: 100}); err != nil {
		t.Fatalf("term.Resize: %v", err)
	}

	buf := make([]byte, 64)
	var got bytes.Buffer
	for !strings.Contains(got.String(), "resized") {
		n, err := term.Read(buf)
		if n > 0 {
			got.Write(buf[:n])
		}
		if err != nil {
			t.Fatalf("term.Read: %v (got %q)", err, got.String())
		}
	}
	if got.String() != "ready:hiresized" {
		t.Fatalf("terminal output = %q, want %q", got.String(), "ready:hiresized")
	}
	if err := term.Close(); err != nil {
		t.Fatalf("term.Close: %v", err)
	}
	res, err := term.Wait(ctx)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("term.Wait = %+v, %v", res, err)
	}
	if err := <-workerErr; err != nil {
		t.Fatalf("worker error: %v", err)
	}
}

func TestApplyGuestNoNewPrivsNoOpWhenUnset(t *testing.T) {
	t.Setenv(GuestNoNewPrivsEnv, "")
	if err := applyGuestNoNewPrivs(); err != nil {
		t.Fatalf("applyGuestNoNewPrivs when unset: %v", err)
	}
}
