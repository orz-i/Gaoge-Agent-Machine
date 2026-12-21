package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestMain(m *testing.M) {
	// Exercise the real detached operation worker path inside package server tests.
	if len(os.Args) == 6 && os.Args[1] == "operation-worker" && os.Args[2] == "--state-dir" && os.Args[4] == "--id" {
		lock, err := inheritedTestWorkerLock()
		if err == nil {
			err = machine.RunOperationWorker(os.Args[3], os.Args[5], lock)
		}
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func startLocalRootTestFixture(t *testing.T, workspace, stateDir string) (*Server, *client.Client, string) {
	t.Helper()
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.MkdirAllPrivate(stateDir); err != nil {
		t.Fatal(err)
	}
	const token = "local-roots-test-token-0123456789abcdef"
	srv, err := New(Config{
		Token:      token,
		Workspace:  workspace,
		StateDir:   stateDir,
		WorkerPath: worker,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeServerTestResource(t, srv) })

	httpServer := httptest.NewServer(srv)
	t.Cleanup(httpServer.Close)

	c, err := client.New(httpServer.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return srv, c, httpServer.URL
}

func waitForOperationTerminal(t *testing.T, ctx context.Context, c *client.Client, machineID, opID string) v1.OperationReceipt {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		receipt, err := c.QueryOperation(ctx, machineID, opID)
		if err != nil {
			t.Fatalf("QueryOperation(%s, %s): %v", machineID, opID, err)
		}
		if receipt.Terminal() {
			return receipt
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("operation %s on %s did not finish in time", opID, machineID)
	return v1.OperationReceipt{}
}

func pwdCommand() v1.Command {
	if runtime.GOOS == "windows" {
		return v1.Command{Args: []string{"cmd.exe", "/c", "cd"}}
	}
	return v1.Command{Args: []string{"/bin/sh", "-c", "pwd -P"}}
}

func TestLocalRootsLifecycleOperationsAndTerminal(t *testing.T) {
	defaultWS := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	extraDir := filepath.Join(t.TempDir(), "project-alpha")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	canonicalExtra, err := filepath.EvalSymlinks(extraDir)
	if err != nil {
		t.Fatal(err)
	}
	canonicalDefault, err := filepath.EvalSymlinks(defaultWS)
	if err != nil {
		t.Fatal(err)
	}

	_, c, _ := startLocalRootTestFixture(t, defaultWS, stateDir)
	ctx := context.Background()

	// Add dynamic root and verify ListLocalRoots + ListMachines + InspectMachine.
	added, err := c.AddLocalRoot(ctx, extraDir, "Alpha Workspace")
	if err != nil {
		t.Fatalf("AddLocalRoot: %v", err)
	}
	if !localRootID.MatchString(added.ID) || added.Name != "Alpha Workspace" || added.Path != canonicalExtra || added.Default || added.CreatedAt.IsZero() {
		t.Fatalf("unexpected added root: %+v", added)
	}

	roots, err := c.ListLocalRoots(ctx)
	if err != nil {
		t.Fatalf("ListLocalRoots: %v", err)
	}
	if len(roots) != 2 || roots[0].ID != "local" || !roots[0].Default || roots[0].Path != canonicalDefault || roots[1].ID != added.ID || roots[1].Default {
		t.Fatalf("unexpected ListLocalRoots response: %+v", roots)
	}

	machines, err := c.ListMachines(ctx)
	if err != nil {
		t.Fatalf("ListMachines: %v", err)
	}
	if len(machines) != 2 || machines[0].ID != "local" || machines[1].ID != added.ID {
		t.Fatalf("unexpected ListMachines order: %+v", machines)
	}
	if machines[1].Name != "Alpha Workspace" || machines[1].Workspace != added.ID || machines[1].Backend != "local" ||
		machines[1].State != v1.Running || !machines[1].Terminal || machines[1].Browser || machines[1].Desktop ||
		machines[1].LocalPath != canonicalExtra {
		t.Fatalf("unexpected dynamic machine record: %+v", machines[1])
	}

	inspected, err := c.InspectMachine(ctx, added.ID)
	if err != nil || inspected != machines[1] {
		t.Fatalf("InspectMachine(%s) = %+v, %v; want %+v", added.ID, inspected, err, machines[1])
	}

	// File operations on the added root must target extraDir and leave defaultWS untouched.
	if err := c.MkdirAll(ctx, added.ID, "nested"); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if _, err := c.Upload(ctx, added.ID, "nested/hello.txt", strings.NewReader("hello dynamic root\n")); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if _, err := os.Stat(filepath.Join(defaultWS, "nested", "hello.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("upload leaked into default workspace: err=%v", err)
	}

	entries, err := c.List(ctx, added.ID, "nested")
	if err != nil || len(entries) != 1 || entries[0].Name != "hello.txt" {
		t.Fatalf("List(nested) = %+v, %v", entries, err)
	}

	searchResp, err := c.SearchFiles(ctx, added.ID, v1.SearchFilesRequest{Query: "dynamic root"})
	if err != nil || len(searchResp.Matches) != 1 || searchResp.Matches[0].Path != "nested/hello.txt" {
		t.Fatalf("SearchFiles = %+v, %v", searchResp, err)
	}

	patchResp, err := c.PatchFile(ctx, added.ID, v1.PatchFileRequest{
		Path:    "nested/hello.txt",
		OldText: "dynamic root",
		NewText: "patched root",
	})
	if err != nil || patchResp.Replacements != 1 {
		t.Fatalf("PatchFile = %+v, %v", patchResp, err)
	}

	var downloaded bytes.Buffer
	if _, err := c.Download(ctx, added.ID, "nested/hello.txt", &downloaded); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if downloaded.String() != "hello patched root\n" {
		t.Fatalf("downloaded content = %q, want %q", downloaded.String(), "hello patched root\n")
	}

	// Durable operation executes inside the dynamic root and stores state under <StateDir>/roots/<rootID>/ops.
	receipt, err := c.SubmitOperation(ctx, added.ID, "check-cwd", v1.OperationRequest{Commands: []v1.Command{pwdCommand()}})
	if err != nil {
		t.Fatalf("SubmitOperation: %v", err)
	}
	if receipt.ID != "check-cwd" {
		t.Fatalf("unexpected initial receipt: %+v", receipt)
	}
	finalReceipt := waitForOperationTerminal(t, ctx, c, added.ID, "check-cwd")
	if finalReceipt.State != v1.OperationSucceeded || finalReceipt.ExitCode == nil || *finalReceipt.ExitCode != 0 {
		t.Fatalf("operation did not succeed: %+v", finalReceipt)
	}
	outChunk, err := c.ReadOutput(ctx, added.ID, "check-cwd", "stdout", 0, 4096)
	if err != nil {
		t.Fatalf("ReadOutput: %v", err)
	}
	gotCWD := strings.TrimSpace(string(outChunk.Data))
	if !sameLocalPath(gotCWD, canonicalExtra) {
		t.Fatalf("operation cwd = %q, want %q", gotCWD, canonicalExtra)
	}
	opsDir := filepath.Join(stateDir, "roots", added.ID, "ops")
	if info, err := os.Stat(opsDir); err != nil || !info.IsDir() {
		t.Fatalf("expected root ops dir %s to exist: %v", opsDir, err)
	}

	// Interactive PTY terminal starts in the dynamic root directory where PTY is supported.
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		termCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		term, err := c.OpenTerminal(termCtx, added.ID, pwdCommand(), v1.TerminalSize{Rows: 24, Cols: 80})
		if err != nil {
			t.Fatalf("OpenTerminal: %v", err)
		}
		defer closeServerTestResource(t, term)
		var termOut strings.Builder
		var exited bool
		for {
			msg, err := term.Next()
			if err != nil {
				t.Fatalf("terminal Next: %v", err)
			}
			switch msg.Type {
			case "output":
				termOut.Write(msg.Data)
			case "exit":
				if msg.Result == nil || msg.Result.ExitCode != 0 {
					t.Fatalf("unexpected terminal exit: %+v", msg.Result)
				}
				exited = true
			}
			if exited {
				break
			}
		}
		if !strings.Contains(termOut.String(), canonicalExtra) {
			t.Fatalf("terminal output %q did not contain root path %q", termOut.String(), canonicalExtra)
		}
	}
}

func TestLocalRootsPersistenceAndGracefulMissingSkip(t *testing.T) {
	defaultWS := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	keptDir := filepath.Join(t.TempDir(), "kept-root")
	vanishedDir := filepath.Join(t.TempDir(), "vanished-root")
	if err := os.MkdirAll(keptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vanishedDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srv1, c1, _ := startLocalRootTestFixture(t, defaultWS, stateDir)
	ctx := context.Background()

	kept, err := c1.AddLocalRoot(ctx, keptDir, "")
	if err != nil {
		t.Fatalf("AddLocalRoot(kept): %v", err)
	}
	if kept.Name != "kept-root" {
		t.Fatalf("default root name = %q, want %q", kept.Name, "kept-root")
	}
	vanished, err := c1.AddLocalRoot(ctx, vanishedDir, "Temp Root")
	if err != nil {
		t.Fatalf("AddLocalRoot(vanished): %v", err)
	}
	if _, err := c1.Upload(ctx, kept.ID, "persisted.txt", strings.NewReader("still here")); err != nil {
		t.Fatalf("Upload: %v", err)
	}

	// Shut down first server and remove one saved directory before restart.
	if err := srv1.Close(); err != nil {
		t.Fatalf("srv1.Close: %v", err)
	}
	if err := os.RemoveAll(vanishedDir); err != nil {
		t.Fatalf("RemoveAll(vanishedDir): %v", err)
	}

	// Restart with the same StateDir; kept root must reload and missing root must be skipped cleanly.
	_, c2, _ := startLocalRootTestFixture(t, defaultWS, stateDir)
	roots, err := c2.ListLocalRoots(ctx)
	if err != nil {
		t.Fatalf("ListLocalRoots after restart: %v", err)
	}
	if len(roots) != 2 || roots[0].ID != "local" || roots[1].ID != kept.ID || roots[1].Name != kept.Name || roots[1].Path != kept.Path {
		t.Fatalf("unexpected persisted roots after restart: %+v", roots)
	}
	var content bytes.Buffer
	if _, err := c2.Download(ctx, kept.ID, "persisted.txt", &content); err != nil || content.String() != "still here" {
		t.Fatalf("Download after restart = %q, %v", content.String(), err)
	}
	if _, err := c2.List(ctx, vanished.ID, "."); err == nil {
		t.Fatal("removed directory remained accessible after restart")
	}
}

func TestRestoreLocalRootValidatesAndNormalizesSavedEntries(t *testing.T) {
	defaultWS := t.TempDir()
	stateDir := filepath.Join(t.TempDir(), "state")
	extraDir := filepath.Join(t.TempDir(), "restored-root")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srv, _, _ := startLocalRootTestFixture(t, defaultWS, stateDir)
	if srv.localRoots == nil {
		srv.localRoots = make(map[string]*localRootEntry)
	}
	seenPaths := []string{srv.defaultLocalRoot().Path}

	if _, loaded := srv.restoreLocalRoot(v1.LocalRoot{ID: "invalid", Path: extraDir}, seenPaths); loaded {
		t.Fatal("saved root with invalid ID was restored")
	}
	if _, loaded := srv.restoreLocalRoot(v1.LocalRoot{ID: "local-root-0000000000000001", Path: defaultWS}, seenPaths); loaded {
		t.Fatal("saved root duplicated the default path")
	}

	id := "local-root-0000000000000002"
	path, loaded := srv.restoreLocalRoot(v1.LocalRoot{ID: id, Path: extraDir}, seenPaths)
	if !loaded || path == "" {
		t.Fatalf("valid saved root was not restored: path=%q loaded=%t", path, loaded)
	}
	restored := srv.localRoots[id].meta
	if restored.Name != "restored-root" || restored.Path != path || restored.CreatedAt.IsZero() || restored.Default {
		t.Fatalf("saved root defaults were not normalized: %+v", restored)
	}
	if _, loaded := srv.restoreLocalRoot(v1.LocalRoot{ID: id, Path: defaultWS}, seenPaths); loaded {
		t.Fatal("duplicate saved root ID was restored")
	}
}

func TestLocalRootsSecurityBoundariesIdempotencyAndRemoval(t *testing.T) {
	parentDir := t.TempDir()
	defaultWS := filepath.Join(parentDir, "default-ws")
	stateParent := filepath.Join(parentDir, "state-parent")
	stateDir := filepath.Join(stateParent, "state")
	insideState := filepath.Join(stateDir, "nested")
	extraDir := filepath.Join(parentDir, "extra")
	for _, dir := range []string{defaultWS, extraDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := platform.MkdirAllPrivate(stateDir); err != nil {
		t.Fatal(err)
	}
	if err := platform.MkdirAllPrivate(insideState); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(parentDir, "outside-secret.txt")
	if err := os.WriteFile(secretFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, c, _ := startLocalRootTestFixture(t, defaultWS, stateDir)
	ctx := context.Background()

	// Reject directories equal to, containing, or inside StateDir with 400 Bad Request.
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "state dir itself", path: stateDir},
		{name: "contains state dir", path: stateParent},
		{name: "inside state dir", path: insideState},
		{name: "non-existent path", path: filepath.Join(parentDir, "does-not-exist")},
		{name: "regular file", path: secretFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.AddLocalRoot(ctx, tc.path, "")
			var apiErr *client.APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
				t.Fatalf("AddLocalRoot(%q) err = %v, want 400 Bad Request", tc.path, err)
			}
		})
	}

	// Reject browser Origin header on POST and DELETE.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{method: http.MethodPost, path: "/v1/local/roots", body: `{"path":"` + filepath.ToSlash(extraDir) + `"}`},
		{method: http.MethodDelete, path: "/v1/local/roots/local-root-0123456789abcdef"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer local-roots-test-token-0123456789abcdef")
		req.Header.Set("Origin", "https://evil.example")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s %s with Origin: status = %d, want 403", tc.method, tc.path, w.Code)
		}
	}

	// Idempotent add of default workspace returns 200 OK with "local".
	postRoot := func(rawPath string) (int, v1.LocalRoot) {
		t.Helper()
		payload, err := json.Marshal(v1.AddLocalRootRequest{Path: rawPath})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/v1/local/roots", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer local-roots-test-token-0123456789abcdef")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		var out v1.LocalRoot
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode AddLocalRoot response (%d): %v (%s)", w.Code, err, w.Body.String())
		}
		return w.Code, out
	}

	status, localAgain := postRoot(defaultWS)
	if status != http.StatusOK || localAgain.ID != "local" || !localAgain.Default {
		t.Fatalf("re-adding default workspace: status=%d root=%+v, want 200 local", status, localAgain)
	}

	// First add returns 201 Created; second add of same path returns 200 OK with same ID.
	status, first := postRoot(extraDir)
	if status != http.StatusCreated || !localRootID.MatchString(first.ID) {
		t.Fatalf("first AddLocalRoot: status=%d root=%+v, want 201", status, first)
	}
	status, duplicate := postRoot(extraDir)
	if status != http.StatusOK || duplicate.ID != first.ID || duplicate.Path != first.Path {
		t.Fatalf("duplicate AddLocalRoot: status=%d root=%+v, want 200 with ID %s", status, duplicate, first.ID)
	}

	// Path traversal via ../ must be rejected on dynamic root.
	if _, err := c.Download(ctx, first.ID, "../outside-secret.txt", io.Discard); err == nil {
		t.Fatal("path traversal download unexpectedly succeeded")
	} else {
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
			t.Fatalf("path traversal err = %v, want 400 Bad Request", err)
		}
	}

	// Deleting "local" must return 400 Bad Request; deleting unknown root returns 404.
	if err := c.RemoveLocalRoot(ctx, "local"); err == nil {
		t.Fatal("RemoveLocalRoot(local) unexpectedly succeeded")
	} else {
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest {
			t.Fatalf("RemoveLocalRoot(local) err = %v, want 400", err)
		}
	}
	if err := c.RemoveLocalRoot(ctx, "local-root-0000000000000000"); err == nil {
		t.Fatal("RemoveLocalRoot(unknown) unexpectedly succeeded")
	} else {
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
			t.Fatalf("RemoveLocalRoot(unknown) err = %v, want 404", err)
		}
	}

	// Remove dynamic root and verify subsequent file access returns 404 Not Found.
	if err := c.RemoveLocalRoot(ctx, first.ID); err != nil {
		t.Fatalf("RemoveLocalRoot: %v", err)
	}
	_, err := c.List(ctx, first.ID, ".")
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Fatalf("List after removal err = %v, want 404", err)
	}
	roots, err := c.ListLocalRoots(ctx)
	if err != nil || len(roots) != 1 || roots[0].ID != "local" {
		t.Fatalf("ListLocalRoots after removal = %+v, %v", roots, err)
	}
}
