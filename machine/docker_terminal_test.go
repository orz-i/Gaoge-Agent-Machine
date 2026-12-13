package machine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

func writeDockerGuestTestFrame(w io.Writer, frame guestTerminalFrame) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	header := make([]byte, 8)
	header[0] = byte(stdcopy.Stdout)
	binary.BigEndian.PutUint32(header[4:], uint32(len(data)))
	_, err = io.Copy(w, bytes.NewReader(append(header, data...)))
	return err
}

func TestDockerTerminalCloseDrainsExitAfterClosingOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	local, guest := net.Pipe()
	defer closeDockerTest(t, guest)
	if err := guest.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	attach := client.ExecAttachResult{HijackedResponse: client.NewHijackedResponse(local, "")}
	term := newContainerTerminalWithTransport(ctx, &dockerTerminalTransport{attach: attach})
	defer closeDockerTest(t, term)
	finished := make(chan error, 1)
	go func() {
		if err := writeDockerGuestTestFrame(guest, guestTerminalFrame{Type: "output", Data: []byte("unread output")}); err != nil {
			finished <- err
			return
		}
		var control guestTerminalFrame
		if err := json.NewDecoder(guest).Decode(&control); err != nil {
			finished <- err
			return
		}
		if control.Type != "close" {
			finished <- errors.New("expected terminal close frame")
			return
		}
		finished <- writeDockerGuestTestFrame(guest, guestTerminalFrame{Type: "exit", Result: &ProcessResult{ExitCode: -1, Cancelled: true}})
	}()
	if err := term.Close(); err != nil {
		t.Fatalf("close discarded the final exit: %v", err)
	}
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != -1 || !result.Cancelled {
		t.Fatalf("physical exit after closing output: %+v %v", result, err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestDockerTerminalOutputFailurePreservesExit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	frames, input := io.Pipe()
	defer closeDockerTest(t, input)
	output, writer := io.Pipe()
	defer closeDockerTest(t, output)
	cause := errors.New("output consumer failed")
	if err := output.CloseWithError(cause); err != nil {
		t.Fatal(err)
	}
	term := &ContainerTerminal{frames: frames, done: make(chan struct{})}
	go term.receive(writer)
	finished := make(chan error, 1)
	go func() {
		enc := json.NewEncoder(input)
		if err := enc.Encode(guestTerminalFrame{Type: "output", Data: []byte("undelivered")}); err != nil {
			finished <- err
			return
		}
		finished <- enc.Encode(guestTerminalFrame{Type: "exit", Result: &ProcessResult{ExitCode: 17}})
	}()
	result, err := term.Wait(ctx)
	if result.ExitCode != 17 || !errors.Is(err, cause) || errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("output failure replaced the physical exit: %+v %v", result, err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestDockerTerminalTransportFailureRemainsUnknown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	frames, input := io.Pipe()
	output, writer := io.Pipe()
	defer closeDockerTest(t, output)
	term := &ContainerTerminal{frames: frames, done: make(chan struct{})}
	go term.receive(writer)
	cause := errors.New("lost guest transport")
	if err := input.CloseWithError(cause); err != nil {
		t.Fatal(err)
	}
	result, err := term.Wait(ctx)
	if !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, cause) || result.Cancelled {
		t.Fatalf("transport loss claimed a physical result: %+v %v", result, err)
	}
}

func TestDockerTerminalInputDoesNotBlockLease(t *testing.T) {
	image := os.Getenv("GAM_DOCKER_GUEST_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_GUEST_IMAGE for real guest terminal test")
	}
	ctx, d, ws := dockerPolicyWorkspace(t)
	m := dockerPolicyMachine(t, ctx, d, ContainerConfig{Image: image, Workspace: ws})
	if err := d.Start(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// A real raw PTY does not consume stdin during this command. Keep
	// control heartbeats active beyond the 15-second lease.
	term, err := d.StartTerminal(ctx, m.ID, Command{Args: []string{"/bin/sh", "-c", "stty raw -echo; printf ready; sleep 18; printf done"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeDockerTest(t, term)
	ready := make([]byte, 5)
	if _, err = io.ReadFull(term, ready); err != nil || string(ready) != "ready" {
		t.Fatalf("ready: %q %v", ready, err)
	}
	if n, err := term.Write(bytes.Repeat([]byte("a"), 64<<10)); err != nil || n != 64<<10 {
		t.Fatalf("input: %d %v", n, err)
	}
	output, err := io.ReadAll(term)
	if err != nil || string(output) != "done" {
		t.Fatalf("healthy lease lost: %q %v", output, err)
	}
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("exit: %+v %v", result, err)
	}
}

func TestDockerTerminalLease(t *testing.T) {
	image := os.Getenv("GAM_DOCKER_GUEST_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_GUEST_IMAGE for real guest terminal lease test")
	}
	ctx, d, ws := dockerPolicyWorkspace(t)
	m := dockerPolicyMachine(t, ctx, d, ContainerConfig{Image: image, Workspace: ws})
	if err := d.Start(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	created, err := d.client.ExecCreate(ctx, m.ID, client.ExecCreateOptions{
		Cmd: []string{guestCLI, "terminal-worker"}, WorkingDir: dockerWorkspacePath,
		AttachStdin: true, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	attach, err := d.client.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer attach.Close()
	stop := context.AfterFunc(ctx, func() { attach.Close() })
	defer stop()
	req := Command{Args: []string{"/bin/sh", "-c", "printf ready; sleep 30; printf late > lease-late"}}
	start := time.Now()
	if err = json.NewEncoder(attach.Conn).Encode(guestTerminalFrame{Type: "start", Command: &req, Size: TerminalSize{Rows: 24, Cols: 80}}); err != nil {
		t.Fatal(err)
	}
	// Deliberately keep the transport open but cease sending control frames.
	// The real guest lease must close the existing PTY without a host close.
	var out bytes.Buffer
	if _, err = stdcopy.StdCopy(&out, io.Discard, attach.Reader); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("guest did not enforce lease")
	}
	if time.Since(start) < guestTerminalLease-time.Second {
		t.Fatal("guest exited before lease expiry")
	}
	scan := bufio.NewScanner(&out)
	var result *ProcessResult
	var printed string
	for scan.Scan() {
		var f guestTerminalFrame
		if err = json.Unmarshal(scan.Bytes(), &f); err != nil {
			t.Fatal(err)
		}
		if f.Type == "output" {
			printed += string(f.Data)
		}
		if f.Type == "exit" {
			result = f.Result
		}
	}
	if result == nil || result.ExitCode == 0 || printed != "ready" {
		t.Fatalf("lease result: %+v output=%q", result, printed)
	}
	r, err := d.Run(ctx, m.ID, Command{Args: []string{"/bin/sh", "-c", "test ! -e lease-late"}}, Streams{})
	if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("lease side effects: %+v %v", r, err)
	}
}
