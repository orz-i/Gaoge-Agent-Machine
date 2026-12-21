//go:build windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	localmgmt "github.com/orz-i/Gaoge-Agent-Machine/client/local"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

var (
	testAttachConsole    = consoleKernel32.NewProc("AttachConsole")
	testGetConsoleWindow = consoleKernel32.NewProc("GetConsoleWindow")

	builtGAMOnce sync.Once
	builtGAMPath string
	builtGAMErr  error
)

func TestMain(m *testing.M) {
	switch os.Getenv("GAM_TEST_CONSOLE_HELPER") {
	case "probe":
		os.Exit(runConsoleProbeHelper())
	case "shared-parent":
		os.Exit(runSharedConsoleParentHelper())
	case "detached-pty":
		os.Exit(runDetachedPTYHelper())
	}
	code := m.Run()
	if builtGAMPath != "" {
		if err := os.RemoveAll(filepath.Dir(builtGAMPath)); err != nil {
			fmt.Fprintf(os.Stderr, "cleanup test binary: %v\n", err)
		}
	}
	os.Exit(code)
}

func runConsoleProbeHelper() int {
	pid, err := strconv.ParseUint(os.Getenv("GAM_TEST_TARGET_PID"), 10, 32)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid pid: %v\n", err)
		return 2
	}
	if r, _, callErr := testAttachConsole.Call(uintptr(pid)); r == 0 {
		var errno syscall.Errno
		if errors.As(callErr, &errno) {
			fmt.Printf("detached:%d\n", uint32(errno))
		} else {
			fmt.Printf("detached:%v\n", callErr)
		}
		return 0
	}
	hwnd, _, _ := testGetConsoleWindow.Call() //nolint:errcheck // GetConsoleWindow returns 0 when no console window is attached.
	var pids [4]uint32
	count, _, _ := procGetConsoleProcessList.Call( //nolint:errcheck // GetConsoleProcessList returns the attached process count or 0 on failure.
		uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)),
	)
	fmt.Printf("attached:%d:%d\n", hwnd, count)
	if r, _, err := procFreeConsole.Call(); r == 0 {
		fmt.Fprintf(os.Stderr, "free console: %v\n", err)
	}
	return 0
}

func runSharedConsoleParentHelper() int {
	binary := os.Getenv("GAM_TEST_BINARY")
	cfgPath := os.Getenv("GAM_TEST_CONFIG")
	pidFile := os.Getenv("GAM_TEST_PID_FILE")
	cmd := exec.Command(binary, "daemon", "run", "--config", cfgPath)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "start child: %v\n", err)
		return 2
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "write pid: %v\n", err)
		return 3
	}
	if err := cmd.Wait(); err != nil {
		fmt.Fprintf(os.Stderr, "wait child: %v\n", err)
		return 4
	}
	return 0
}

func runDetachedPTYHelper() int {
	workspace := os.Getenv("GAM_TEST_WORKSPACE")
	m, err := machine.OpenLocal(workspace)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open local: %v\n", err)
		return 2
	}
	defer func() {
		if closeErr := m.Close(); closeErr != nil {
			fmt.Fprintf(os.Stderr, "close local: %v\n", closeErr)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	term, err := m.StartTerminal(ctx, machine.Command{Args: []string{"cmd.exe", "/d", "/c", "echo", "pty-ok"}}, machine.TerminalSize{Cols: 80, Rows: 24})
	if err != nil {
		fmt.Fprintf(os.Stderr, "start terminal: %v\n", err)
		return 3
	}
	var out bytes.Buffer
	readDone := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(&out, term)
		readDone <- copyErr
	}()
	res, waitErr := term.Wait(ctx)
	closeErr := term.Close()
	<-readDone
	if waitErr != nil || closeErr != nil || res.ExitCode != 0 {
		fmt.Fprintf(os.Stderr, "terminal result=%+v wait=%v close=%v out=%q\n", res, waitErr, closeErr, out.String())
		return 4
	}
	if !strings.Contains(out.String(), "pty-ok") {
		fmt.Fprintf(os.Stderr, "missing marker in %q\n", out.String())
		return 5
	}
	hwnd, _, _ := testGetConsoleWindow.Call() //nolint:errcheck // GetConsoleWindow returns 0 when detached.
	var pids [2]uint32
	count, _, _ := procGetConsoleProcessList.Call( //nolint:errcheck // GetConsoleProcessList returns 0 when detached.
		uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)),
	)
	fmt.Printf("ok:%d:%d\n", hwnd, count)
	return 0
}

func buildTestGAMBinary(t *testing.T) string {
	t.Helper()
	builtGAMOnce.Do(func() {
		dir, err := os.MkdirTemp("", "gam-console-test-*")
		if err != nil {
			builtGAMErr = err
			return
		}
		builtGAMPath = filepath.Join(dir, "gam.exe")
		cmd := exec.Command("go", "build", "-o", builtGAMPath, ".")
		if out, err := cmd.CombinedOutput(); err != nil {
			builtGAMErr = fmt.Errorf("build gam.exe: %w\n%s", err, out)
		}
	})
	if builtGAMErr != nil {
		t.Fatal(builtGAMErr)
	}
	return builtGAMPath
}

type consoleProbeResult struct {
	attached bool
	hwnd     uintptr
	count    uint32
	detail   string
}

func probeProcessConsole(t *testing.T, pid int) consoleProbeResult {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^$")
	cmd.Env = append(os.Environ(), "GAM_TEST_CONSOLE_HELPER=probe", "GAM_TEST_TARGET_PID="+strconv.Itoa(pid))
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("console probe for pid %d failed: %v (%q)", pid, err, out)
	}
	line := strings.TrimSpace(string(out))
	if strings.HasPrefix(line, "detached:") {
		return consoleProbeResult{attached: false, detail: line}
	}
	parts := strings.Split(line, ":")
	if len(parts) != 3 || parts[0] != "attached" {
		t.Fatalf("unexpected probe output: %q", line)
	}
	hwnd, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil {
		t.Fatalf("parse hwnd %q: %v", line, err)
	}
	count, err := strconv.ParseUint(parts[2], 10, 32)
	if err != nil {
		t.Fatalf("parse count %q: %v", line, err)
	}
	return consoleProbeResult{attached: true, hwnd: uintptr(hwnd), count: uint32(count), detail: line}
}

func prepareLocalDaemonConfig(t *testing.T, binary string) (configPath, stateDir string) {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	stateDir = filepath.Join(root, "state")
	if err := platform.MkdirAllPrivate(stateDir); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(stateDir, "gam-connect.log")
	if err := platform.WritePrivateFile(logPath, nil); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(root, "config")
	manager, err := daemon.NewManager(daemon.ManagerOptions{
		GOOS:          "windows",
		HomeDir:       root,
		UserConfigDir: configDir,
		Runner:        &daemonTestRunner{},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := daemon.Config{
		Executable: binary,
		Workspace:  workspace,
		StateDir:   stateDir,
		LocalOnly:  true,
		Runtime: &daemon.RuntimeOptions{
			LocalListen:      "127.0.0.1:0",
			ContainerRuntime: "docker",
			DisableBrowser:   true,
		},
	}
	if err := manager.Install(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(configDir, "gam", "daemon.json"), stateDir
}

type startedCmd struct {
	cmd     *exec.Cmd
	done    chan struct{}
	waitErr error
}

func startTrackedCmd(t *testing.T, cmd *exec.Cmd) *startedCmd {
	t.Helper()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sc := &startedCmd{cmd: cmd, done: make(chan struct{})}
	go func() {
		sc.waitErr = cmd.Wait()
		close(sc.done)
	}()
	t.Cleanup(func() { sc.cleanup(t) })
	return sc
}

func (sc *startedCmd) cleanup(t *testing.T) {
	t.Helper()
	select {
	case <-sc.done:
		return
	default:
	}
	if sc.cmd.Process != nil {
		killErr := sc.cmd.Process.Kill()
		if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			select {
			case <-sc.done:
				return
			default:
				t.Logf("kill process %d: %v", sc.cmd.Process.Pid, killErr)
			}
		}
	}
	select {
	case <-sc.done:
	case <-time.After(5 * time.Second):
		t.Errorf("process %d did not exit during cleanup", sc.cmd.Process.Pid)
	}
}

func waitForDaemonLive(t *testing.T, ctx context.Context, stateDir string, sc *startedCmd) {
	t.Helper()
	for {
		if saved, err := connectstate.LoadRuntime(stateDir); err == nil && saved.LocalAPI.Listening {
			if _, liveErr := localmgmt.LiveStatus(ctx, stateDir, saved); liveErr == nil {
				return
			}
		}
		select {
		case <-sc.done:
			logData, _ := os.ReadFile(filepath.Join(stateDir, "gam-connect.log")) //nolint:errcheck // Best-effort test diagnostic.
			t.Fatalf("daemon exited before becoming live: %v (log=%q)", sc.waitErr, logData)
		case <-ctx.Done():
			t.Fatal("timed out waiting for daemon local API")
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func waitForHTTPReady(t *testing.T, ctx context.Context, url, token string, sc *startedCmd) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err == nil {
			closeErr := resp.Body.Close()
			if closeErr != nil {
				t.Fatal(closeErr)
			}
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		select {
		case <-sc.done:
			t.Fatalf("serve exited before becoming ready: %v", sc.waitErr)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", url)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func reserveLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func prepareServeFixtures(t *testing.T) (tokenFile, token, workspace, stateDir string) {
	t.Helper()
	root := t.TempDir()
	tokenDir := filepath.Join(root, "secret")
	if err := platform.MkdirAllPrivate(tokenDir); err != nil {
		t.Fatal(err)
	}
	token = strings.Repeat("t", 64)
	tokenFile = filepath.Join(tokenDir, "token")
	if err := platform.WritePrivateFile(tokenFile, []byte(token)); err != nil {
		t.Fatal(err)
	}
	workspace = filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	stateDir = filepath.Join(root, "state")
	if err := platform.MkdirAllPrivate(stateDir); err != nil {
		t.Fatal(err)
	}
	return tokenFile, token, workspace, stateDir
}

func TestDaemonRunDetachesDedicatedConsole(t *testing.T) {
	binary := buildTestGAMBinary(t)
	cfgPath, stateDir := prepareLocalDaemonConfig(t, binary)

	cmd := exec.Command(binary, "daemon", "run", "--config", cfgPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	sc := startTrackedCmd(t, cmd)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	waitForDaemonLive(t, ctx, stateDir, sc)

	probe := probeProcessConsole(t, cmd.Process.Pid)
	if probe.attached {
		t.Fatalf("daemon run kept its dedicated console: %s", probe.detail)
	}
	if err := localmgmt.RequestShutdown(ctx, stateDir); err != nil {
		t.Fatalf("RequestShutdown failed: %v", err)
	}
	select {
	case <-sc.done:
		if sc.waitErr != nil {
			t.Fatalf("daemon run exited with error after shutdown: %v", sc.waitErr)
		}
	case <-ctx.Done():
		t.Fatal("daemon run did not exit after RequestShutdown")
	}
}

func TestDaemonRunPreservesRedirectedStderrPipe(t *testing.T) {
	binary := buildTestGAMBinary(t)
	missing := filepath.Join(t.TempDir(), "missing.json")

	cmd := exec.Command(binary, "daemon", "run", "--config", missing)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		t.Fatal("expected daemon run with missing config to fail")
	}
	if strings.TrimSpace(stderr.String()) == "" {
		t.Fatalf("stderr pipe was empty after failure (err=%v)", err)
	}
}

func TestDaemonRunKeepsSharedConsole(t *testing.T) {
	binary := buildTestGAMBinary(t)
	cfgPath, stateDir := prepareLocalDaemonConfig(t, binary)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	parent := exec.Command(self, "-test.run=^$")
	parent.Env = append(os.Environ(),
		"GAM_TEST_CONSOLE_HELPER=shared-parent",
		"GAM_TEST_BINARY="+binary,
		"GAM_TEST_CONFIG="+cfgPath,
		"GAM_TEST_PID_FILE="+pidFile,
	)
	parent.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	sc := startTrackedCmd(t, parent)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	waitForDaemonLive(t, ctx, stateDir, sc)

	rawPID, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read child pid: %v", err)
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil {
		t.Fatalf("parse child pid %q: %v", rawPID, err)
	}
	probe := probeProcessConsole(t, childPID)
	// Parent + child + probe helper = 3 processes sharing the console.
	if !probe.attached || probe.count < 3 {
		t.Fatalf("daemon run detached from shared console: %s", probe.detail)
	}
	if err := localmgmt.RequestShutdown(ctx, stateDir); err != nil {
		t.Fatalf("RequestShutdown failed: %v", err)
	}
	select {
	case <-sc.done:
		if sc.waitErr != nil {
			t.Fatalf("shared-console parent exited with error: %v", sc.waitErr)
		}
	case <-ctx.Done():
		t.Fatal("shared-console parent did not exit after RequestShutdown")
	}
}

func TestServeDetachConsoleUnredirected(t *testing.T) {
	binary := buildTestGAMBinary(t)
	tokenFile, token, workspace, stateDir := prepareServeFixtures(t)
	addr := reserveLoopbackAddr(t)

	cmd := exec.Command(binary, "serve", "--detach-console", "--disable-browser",
		"--listen", addr, "--token-file", tokenFile, "--workspace", workspace, "--state-dir", stateDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	sc := startTrackedCmd(t, cmd)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	waitForHTTPReady(t, ctx, "http://"+addr+"/v1/machines", token, sc)

	probe := probeProcessConsole(t, cmd.Process.Pid)
	if probe.attached {
		t.Fatalf("serve --detach-console kept its dedicated console: %s", probe.detail)
	}
}

func TestServeDetachConsolePreservesStdoutPipe(t *testing.T) {
	binary := buildTestGAMBinary(t)
	tokenFile, _, workspace, stateDir := prepareServeFixtures(t)

	cmd := exec.Command(binary, "serve", "--detach-console", "--disable-browser",
		"--listen", "127.0.0.1:0", "--token-file", tokenFile, "--workspace", workspace, "--state-dir", stateDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	startTrackedCmd(t, cmd)

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "http://127.0.0.1:") {
		t.Fatalf("serve stdout pipe = (%q, %v)", line, err)
	}
	probe := probeProcessConsole(t, cmd.Process.Pid)
	if probe.attached {
		t.Fatalf("serve --detach-console with pipe kept its dedicated console: %s", probe.detail)
	}
}

func TestServeWithoutDetachKeepsConsole(t *testing.T) {
	binary := buildTestGAMBinary(t)
	tokenFile, _, workspace, stateDir := prepareServeFixtures(t)

	cmd := exec.Command(binary, "serve", "--disable-browser",
		"--listen", "127.0.0.1:0", "--token-file", tokenFile, "--workspace", workspace, "--state-dir", stateDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	startTrackedCmd(t, cmd)

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "http://127.0.0.1:") {
		t.Fatalf("serve stdout pipe = (%q, %v)", line, err)
	}
	probe := probeProcessConsole(t, cmd.Process.Pid)
	if !probe.attached || probe.hwnd == 0 {
		t.Fatalf("serve without --detach-console lost its console: %s", probe.detail)
	}
}

func TestDetachedProcessCanRunConPTYWithoutAcquiringConsole(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^$")
	cmd.Env = append(os.Environ(),
		"GAM_TEST_CONSOLE_HELPER=detached-pty",
		"GAM_TEST_WORKSPACE="+t.TempDir(),
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("detached ConPTY helper failed: %v (%q)", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "ok:0:0" {
		t.Fatalf("detached ConPTY helper output = %q, want %q", got, "ok:0:0")
	}
}
