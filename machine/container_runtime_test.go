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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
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

	n, err := guestUploadWith(ctx, run, "cid", "a.txt", strings.NewReader("hello"))
	if err != nil || n != 5 {
		t.Fatalf("guestUploadWith = %d, %v", n, err)
	}
	var dl bytes.Buffer
	n, err = guestDownloadWith(ctx, run, "cid", "a.txt", &dl)
	if err != nil || n != 5 || dl.String() != "hello" {
		t.Fatalf("guestDownloadWith = %d %q %v", n, dl.String(), err)
	}

	// 2. Operation helpers: submit, conflict detection, output chunk decode.
	inspectRunning := func(context.Context, string) (string, error) { return "cid", nil }
	rec, err := guestSubmitOperationWith(ctx, inspectRunning, run, "cid", "op-1", OperationRequest{Command: Command{Args: []string{"true"}}})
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
