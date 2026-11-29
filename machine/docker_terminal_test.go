package machine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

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
	defer term.Close()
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
