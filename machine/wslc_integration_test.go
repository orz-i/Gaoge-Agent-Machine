//go:build windows

package machine_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestWSLCGuestLifecycleFilesOperationsAndPTY(t *testing.T) {
	image := os.Getenv("GAM_WSLC_GUEST_IMAGE")
	if image == "" {
		t.Skip("set GAM_WSLC_GUEST_IMAGE to run real Windows WSLC acceptance")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	scope := "gam-wslc-it"
	w, err := machine.OpenScopedWSLC(machine.WSLCOptions{WorkspaceVHDBytes: 64 << 20, AllowUnboundedPids: true}, scope)
	if err != nil {
		t.Fatalf("OpenScopedWSLC: %v", err)
	}
	defer func() {
		if err := w.Close(); err != nil {
			t.Errorf("WSLC.Close: %v", err)
		}
	}()

	ws, err := w.CreateWorkspace(ctx)
	if err != nil {
		t.Fatalf("CreateWorkspace (vhd): %v", err)
	}
	defer func() {
		if err := w.RemoveWorkspace(context.Background(), ws); err != nil {
			t.Errorf("RemoveWorkspace(%s): %v", ws, err)
		}
	}()

	info, err := w.Create(ctx, machine.ContainerConfig{Image: image, Workspace: ws})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	defer func() {
		if err := w.Stop(context.Background(), info.ID); err != nil {
			t.Logf("Stop(%s) cleanup: %v", info.ID, err)
		}
		if err := w.Remove(context.Background(), info.ID); err != nil {
			t.Errorf("Remove(%s): %v", info.ID, err)
		}
	}()

	if info.Backend != "wslc" || !info.Guest || info.Workspace != ws {
		t.Fatalf("unexpected ContainerInfo: %+v", info)
	}
	if err := w.Start(ctx, info.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Verify scoped ListWorkspaces and ListMachines against real wslc 3.0.5 NDJSON output (C-1 regression).
	wsList, err := w.ListWorkspaces(ctx)
	if err != nil {
		t.Fatalf("ListWorkspaces: %v", err)
	}
	foundWS := false
	for _, item := range wsList {
		if item == ws {
			foundWS = true
			break
		}
	}
	if !foundWS {
		t.Fatalf("ListWorkspaces = %v, missing %s", wsList, ws)
	}
	machineList, err := w.ListMachines(ctx)
	if err != nil {
		t.Fatalf("ListMachines: %v", err)
	}
	foundMachine := false
	for _, item := range machineList {
		if item.ID == info.ID && item.Backend == "wslc" && item.State == machine.Running {
			foundMachine = true
			break
		}
	}
	if !foundMachine {
		t.Fatalf("ListMachines = %+v, missing running %s", machineList, info.ID)
	}

	// 1. File API: mkdir, binary upload/download fidelity, list, rm-file, path confinement.
	if err := w.MkdirAll(ctx, info.ID, "nested/dir"); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	rawPayload := append([]byte{0x00, 0x0a, 0x0d, 0x0a, 0x1a, 0x7f, 0xff}, []byte("wslc-binary-ok")...)
	n, err := w.Upload(ctx, info.ID, "nested/dir/blob.bin", bytes.NewReader(rawPayload))
	if err != nil || n != int64(len(rawPayload)) {
		t.Fatalf("Upload = %d, %v", n, err)
	}
	entries, err := w.List(ctx, info.ID, "nested/dir")
	if err != nil || len(entries) != 1 || entries[0].Name != "blob.bin" {
		t.Fatalf("List = %+v, %v", entries, err)
	}
	var dl bytes.Buffer
	if _, err := w.Download(ctx, info.ID, "nested/dir/blob.bin", &dl); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if !bytes.Equal(dl.Bytes(), rawPayload) {
		t.Fatalf("downloaded bytes mismatch: got %x want %x", dl.Bytes(), rawPayload)
	}
	if _, err := w.List(ctx, info.ID, "../etc"); !errors.Is(err, machine.ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath, got %v", err)
	}
	if _, err := w.PatchFile(ctx, info.ID, machine.PatchFileRequest{Path: "nested/dir/blob.bin", OldText: "wslc"}); !errors.Is(err, machine.ErrInvalidFileRequest) {
		t.Fatalf("binary patch: %v", err)
	}
	if err := w.RemoveFile(ctx, info.ID, "nested/dir/blob.bin"); err != nil {
		t.Fatalf("RemoveFile: %v", err)
	}
	if _, err := w.Upload(ctx, info.ID, "nested/dir/code.go", strings.NewReader("hello old old\n")); err != nil {
		t.Fatal(err)
	}
	search, err := w.SearchFiles(ctx, info.ID, machine.SearchFilesRequest{Query: "OLD", IgnoreCase: true, Path: "nested", Glob: "*.go"})
	if err != nil || len(search.Matches) != 1 || search.Matches[0].Path != "nested/dir/code.go" {
		t.Fatalf("SearchFiles: %+v %v", search, err)
	}
	if _, err := w.PatchFile(ctx, info.ID, machine.PatchFileRequest{Path: "nested/dir/code.go", OldText: "old"}); !errors.Is(err, machine.ErrConflict) {
		t.Fatalf("ambiguous PatchFile: %v", err)
	}
	patch, err := w.PatchFile(ctx, info.ID, machine.PatchFileRequest{Path: "nested/dir/code.go", OldText: "old", NewText: "new", ReplaceAll: true})
	if err != nil || patch.Replacements != 2 || patch.Bytes != 14 {
		t.Fatalf("PatchFile: %+v %v", patch, err)
	}
	if err := w.RemoveFile(ctx, info.ID, "nested/dir/code.go"); err != nil {
		t.Fatal(err)
	}

	// 2. Durable Operation: verify PR_SET_NO_NEW_PRIVS, CapEff=0, Seccomp=2,
	// --network none, non-zero exit, dedupe & conflict. PID isolation is explicitly unsupported.
	secReq := machine.OperationRequest{
		Commands: []machine.Command{{
			Args: []string{"/bin/sh", "-c", `
grep -E "^(CapEff|NoNewPrivs|Seccomp):" /proc/self/status
echo "ROUTES=$(ip route | wc -l)"
printf "err-diag" >&2
exit 7
`},
		}},
	}
	rec, err := w.SubmitOperation(ctx, info.ID, "wslc-sec-check", secReq)
	if err != nil {
		t.Fatalf("SubmitOperation: %v", err)
	}
	if rec.ID != "wslc-sec-check" {
		t.Fatalf("unexpected receipt ID: %+v", rec)
	}
	// Duplicate submit deduplicates; conflicting submit returns ErrOperationConflict.
	if _, err := w.SubmitOperation(ctx, info.ID, "wslc-sec-check", secReq); err != nil {
		t.Fatalf("duplicate SubmitOperation: %v", err)
	}
	if _, err := w.SubmitOperation(ctx, info.ID, "wslc-sec-check", machine.OperationRequest{Commands: []machine.Command{{Args: []string{"true"}}}}); !errors.Is(err, machine.ErrOperationConflict) {
		t.Fatalf("expected ErrOperationConflict, got %v", err)
	}

	rec = waitWSLCOperation(t, ctx, w, info.ID, "wslc-sec-check")
	if rec.State != machine.OperationFailed || rec.ExitCode == nil || *rec.ExitCode != 7 {
		t.Fatalf("security op receipt = %+v, want failed/7", rec)
	}
	outChunk, err := w.ReadOperationOutput(ctx, info.ID, "wslc-sec-check", "stdout", 0, 64<<10)
	if err != nil {
		t.Fatalf("ReadOperationOutput stdout: %v", err)
	}
	outText := string(outChunk.Data)
	for _, want := range []string{"CapEff:\t0000000000000000", "NoNewPrivs:\t1", "Seccomp:\t2", "ROUTES=0"} {
		if !strings.Contains(outText, want) {
			t.Fatalf("security output missing %q:\n%s", want, outText)
		}
	}
	errChunk, err := w.ReadOperationOutput(ctx, info.ID, "wslc-sec-check", "stderr", 0, 64<<10)
	if err != nil || string(errChunk.Data) != "err-diag" || !errChunk.Complete {
		t.Fatalf("stderr chunk = %+v, %v", errChunk, err)
	}

	// 3. Durable Operation cancellation terminates process tree cleanly.
	longReq := machine.OperationRequest{Commands: []machine.Command{{Args: []string{"/bin/sh", "-c", "printf ready; sleep 45; printf late > cancel-late"}}}}
	if _, err := w.SubmitOperation(ctx, info.ID, "wslc-cancel", longReq); err != nil {
		t.Fatalf("SubmitOperation long: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ch, err := w.ReadOperationOutput(ctx, info.ID, "wslc-cancel", "stdout", 0, 64)
		if err == nil && strings.Contains(string(ch.Data), "ready") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancelled, err := w.CancelOperation(ctx, info.ID, "wslc-cancel")
	if err != nil {
		t.Fatalf("CancelOperation: %v", err)
	}
	if cancelled.State != machine.OperationCancelled || cancelled.ExitCode == nil || *cancelled.ExitCode != -1 {
		t.Fatalf("cancelled receipt = %+v", cancelled)
	}
	var psOut bytes.Buffer
	if _, err := w.Run(ctx, info.ID, machine.Command{Args: []string{"/bin/sh", "-c", "ps -ef | grep 'sleep 45' | grep -v grep || true"}}, machine.Streams{Stdout: &psOut}); err != nil {
		t.Fatalf("check orphans: %v", err)
	}
	if strings.TrimSpace(psOut.String()) != "" {
		t.Fatalf("orphan sleep survived cancel: %q", psOut.String())
	}

	// 4. Interactive Guest PTY: initial size, input echo, resize, PR_SET_NO_NEW_PRIVS, clean exit.
	term, err := w.StartTerminal(ctx, info.ID, machine.Command{
		Args: []string{"/bin/sh", "-c", `stty size; grep ^NoNewPrivs: /proc/self/status; read x; printf 'echo:%s\n' "$x"`},
	}, machine.TerminalSize{Rows: 31, Cols: 91})
	if err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	var termOut bytes.Buffer
	readDone := make(chan error, 1)
	go func() {
		_, err := termOut.ReadFrom(term)
		readDone <- err
	}()
	if _, err := term.Write([]byte("wslc-pty\n")); err != nil {
		t.Fatalf("term.Write: %v", err)
	}
	res, err := term.Wait(ctx)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("term.Wait = %+v, %v", res, err)
	}
	<-readDone
	if err := term.Close(); err != nil {
		t.Fatalf("term.Close: %v", err)
	}
	gotPTY := termOut.String()
	for _, want := range []string{"31 91", "NoNewPrivs:\t1", "echo:wslc-pty"} {
		if !strings.Contains(gotPTY, want) {
			t.Fatalf("PTY output missing %q:\n%s", want, gotPTY)
		}
	}
}

func waitWSLCOperation(t *testing.T, ctx context.Context, w *machine.WSLC, machineID, opID string) machine.OperationReceipt {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		r, err := w.QueryOperation(ctx, machineID, opID)
		if err != nil {
			t.Fatalf("QueryOperation(%s): %v", opID, err)
		}
		if r.Terminal() {
			return r
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("operation %s did not reach terminal state", opID)
	return machine.OperationReceipt{}
}
