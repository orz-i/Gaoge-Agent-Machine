package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func computerServiceArgs(t *testing.T) ([]string, string) {
	t.Helper()
	root := privateTempDir(t)
	var raw [32]byte
	rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	file := filepath.Join(root, "token")
	if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return append([]string{"--token-file", file}, computerWorkspaceArgs(t, root)...), token
}

func computerWorkspaceArgs(t *testing.T, root string) []string {
	t.Helper()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	return []string{"--workspace", workspace, "--state-dir", filepath.Join(root, "state")}
}

func checkPNG(t *testing.T, data []byte, width, height int) {
	t.Helper()
	info, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("PNG: %v", err)
	}
	if info.Width <= 0 || info.Height <= 0 || (width > 0 && info.Width != width) || (height > 0 && info.Height != height) {
		t.Fatalf("screenshot dimensions: %dx%d", info.Width, info.Height)
	}
}

func TestBrowserService(t *testing.T) {
	binary, chrome := os.Getenv("GAM_SERVER_BINARY"), os.Getenv("GAM_BROWSER_EXECUTABLE")
	if binary == "" || chrome == "" {
		t.Skip("set GAM_SERVER_BINARY and GAM_BROWSER_EXECUTABLE")
	}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if _, err := io.WriteString(w, `<!doctype html><title>GAM local fixture</title><input id="name"><button id="apply" onclick="document.getElementById('result').textContent=document.getElementById('name').value">Apply</button><p id="result">Ready</p>`); err != nil {
			t.Errorf("write browser fixture: %v", err)
		}
	}))
	defer fixture.Close()
	args, token := computerServiceArgs(t)
	args = append(args, "--browser-executable", chrome, "--browser-origin", fixture.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	p := startService(t, binary, token, args)
	c := p.client
	m, err := c.InspectMachine(ctx, "local")
	if err != nil || !m.Browser || m.Desktop {
		t.Fatalf("browser capability: %+v %v", m, err)
	}
	bad, err := client.New(p.url, "bad-token")
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	_, err = bad.OpenBrowser(ctx, "local")
	checkStatus(t, err, 401)
	session, err := c.OpenBrowser(ctx, "local")
	if err != nil || session.ID == "" || session.MachineID != "local" || session.Kind != "browser" {
		t.Fatalf("open: %+v %v", session, err)
	}
	_, err = c.OpenBrowser(ctx, "local")
	if err == nil {
		t.Fatal("duplicate session accepted")
	}
	checkStatus(t, c.BrowserAction(ctx, "local", session.ID, v1.BrowserAction{Kind: "navigate", URL: "https://example.invalid/"}), 403)
	if err = c.BrowserAction(ctx, "local", session.ID, v1.BrowserAction{Kind: "navigate", URL: fixture.URL}); err != nil {
		t.Fatal(err)
	}
	if err = c.BrowserAction(ctx, "local", session.ID, v1.BrowserAction{Kind: "fill", Selector: "#name", Value: "GAM browser"}); err != nil {
		t.Fatal(err)
	}
	if err = c.BrowserAction(ctx, "local", session.ID, v1.BrowserAction{Kind: "click", Selector: "#apply"}); err != nil {
		t.Fatal(err)
	}
	page, err := c.BrowserPage(ctx, "local", session.ID)
	if err != nil || page.Title != "GAM local fixture" || !strings.Contains(page.Text, "GAM browser") {
		t.Fatalf("page: %+v %v", page, err)
	}
	data, err := c.BrowserScreenshot(ctx, "local", session.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkPNG(t, data, 0, 0)
	if err = c.CloseBrowser(ctx, "local", session.ID); err != nil {
		t.Fatal(err)
	}
	_, err = c.BrowserPage(ctx, "local", session.ID)
	checkStatus(t, err, 404)
	next, err := c.OpenBrowser(ctx, "local")
	if err != nil || next.ID == session.ID {
		t.Fatalf("reopen: %+v %v", next, err)
	}
	p.stop(t)
	p = startService(t, binary, token, args)
	_, err = p.client.BrowserPage(ctx, "local", next.ID)
	checkStatus(t, err, 404)
	t.Log("browser service: private profile, local fixture, actions, screenshot, close and restart passed")
}

type desktopTestMachine struct {
	v1.Machine
	scope  string
	volume string
}

func (m *desktopTestMachine) dockerArgs(image string) []string {
	m.scope = "desktop-test-" + rand.Text()
	args := []string{"--docker-scope", m.scope, "--image", image, "--disable-browser"}
	if host := os.Getenv("GAM_DOCKER_HOST"); host != "" {
		args = append(args, "--docker-host", host)
	}
	return args
}

func (m *desktopTestMachine) start(t *testing.T, ctx context.Context, c *client.Client, image string) {
	t.Helper()
	ws, err := c.CreateWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m.volume = ws.ID
	m.Machine, err = c.CreateMachine(ctx, v1.CreateMachine{Image: image, Workspace: ws.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.ID) != 64 || m.Backend != "container" || ws.ID == "" || m.Workspace != ws.ID {
		t.Fatal("invalid desktop test container identity")
	}
	if err = c.StartMachine(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
}

func (m *desktopTestMachine) remove(t *testing.T, c *client.Client) {
	t.Helper()
	// A startup failure between stopping one service and attaching the next
	// leaves no HTTP listener. Only clean up this scope's exact resource IDs.
	if c == nil {
		d, err := machine.OpenScopedDocker(os.Getenv("GAM_DOCKER_HOST"), m.scope)
		if err != nil {
			t.Error(err)
			return
		}
		defer closeTestResource(t, d)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := errors.Join(d.Stop(ctx, m.ID), d.Remove(ctx, m.ID), d.RemoveWorkspace(ctx, m.volume)); err != nil {
			t.Error(err)
		}
		return
	}
	if m.ID != "" && m.ID != "local" && m.Workspace == m.volume {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if err := c.StopMachine(cleanup, m.ID); err != nil {
			t.Errorf("stop desktop test machine: %v", err)
		}
		if err := c.RemoveMachine(cleanup, m.ID); err != nil {
			t.Error(err)
		}
	}
	if m.volume != "" {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err := c.RemoveWorkspace(cleanup, m.volume); err != nil {
			t.Error(err)
		}
	}
}

func TestDesktopService(t *testing.T) {
	binary, image := os.Getenv("GAM_SERVER_BINARY"), os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if binary == "" || image == "" {
		t.Skip("set GAM_SERVER_BINARY and GAM_DOCKER_DESKTOP_IMAGE")
	}
	args, token := computerServiceArgs(t)
	var m desktopTestMachine
	args = append(args, m.dockerArgs(image)...)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	p := startService(t, binary, token, args)
	c := p.client
	defer func() { m.remove(t, c) }()
	m.start(t, ctx, c, image)
	if !m.Desktop {
		t.Fatal("desktop capability missing")
	}
	session, err := c.OpenDesktop(ctx, m.ID, v1.DesktopCreate{Width: 800, Height: 600})
	if err != nil || session.ID == "" || session.Control.Mode != "agent" || session.Control.Token == "" {
		t.Fatalf("desktop: %+v %v", session, err)
	}
	screen, err := c.DesktopScreenshot(ctx, m.ID, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkPNG(t, screen, 800, 600)
	manual, err := c.TransferDesktopControl(ctx, m.ID, session.ID, "manual")
	if err != nil || manual.Token == session.Control.Token || manual.Mode != "manual" {
		t.Fatalf("manual: %+v %v", manual, err)
	}
	checkStatus(t, c.DesktopAction(ctx, m.ID, session.ID, v1.DesktopAction{Kind: "click", X: 10, Y: 10, ControlToken: session.Control.Token}), 403)
	if err = c.DesktopAction(ctx, m.ID, session.ID, v1.DesktopAction{Kind: "click", X: 10, Y: 10, ControlToken: manual.Token}); err != nil {
		t.Fatal(err)
	}
	agent, err := c.TransferDesktopControl(ctx, m.ID, session.ID, "agent")
	if err != nil || agent.Token == manual.Token {
		t.Fatalf("agent: %+v %v", agent, err)
	}
	checkStatus(t, c.DesktopAction(ctx, m.ID, session.ID, v1.DesktopAction{Kind: "click", X: 10, Y: 10, ControlToken: manual.Token}), 403)
	for _, a := range []v1.DesktopAction{{Kind: "type", Text: "GAM service"}, {Kind: "key", Key: "enter"}} {
		a.ControlToken = agent.Token
		if err = c.DesktopAction(ctx, m.ID, session.ID, a); err != nil {
			t.Fatalf("%s: %v", a.Kind, err)
		}
	}
	if err = c.CloseDesktop(ctx, m.ID, session.ID); err != nil {
		t.Fatal(err)
	}
	_, err = c.DesktopScreenshot(ctx, m.ID, session.ID)
	checkStatus(t, err, 404)
	next, err := c.OpenDesktop(ctx, m.ID, v1.DesktopCreate{Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	// Server shutdown must reclaim the graphical session even when the
	// underlying Machine is left running.
	p.stop(t)
	c = nil
	p = startService(t, binary, token, args)
	c = p.client
	_, err = c.DesktopScreenshot(ctx, m.ID, next.ID)
	checkStatus(t, err, 404)
	r, err := c.SubmitOperation(ctx, m.ID, "verify-desktop-cleanup", machine.OperationRequest{Command: machine.Command{Args: []string{"/bin/sh", "-c", "for d in /tmp/gam-desktop-* /tmp/xvfb-run.*; do test ! -d \"$d\" || exit 2; done; for f in /proc/[0-9]*/comm; do read n < \"$f\" 2>/dev/null || continue; case \"$n\" in Xvfb|wish|wish8.6) exit 1;; esac; done; exit 0"}}})
	if err != nil {
		t.Fatal(err)
	}
	r = waitReceipt(t, ctx, c, m.ID, r.ID)
	if r.State != machine.OperationSucceeded {
		t.Fatalf("desktop resources survived server restart: %+v", r)
	}
	next, err = c.OpenDesktop(ctx, m.ID, v1.DesktopCreate{Width: 800, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.StopMachine(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if err = c.StartMachine(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	_, err = c.DesktopScreenshot(ctx, m.ID, next.ID)
	checkStatus(t, err, 404)
	t.Log("desktop service: PNG, control transfer, old-token rejection, click/type/key, close and stop/restart passed")
}
