package tunnel_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

func (h *mockHubConnection) openWS(id, path string) (<-chan hubEvent, error) {
	ch := make(chan hubEvent, 256)
	h.mu.Lock()
	h.streams[id] = ch
	h.mu.Unlock()
	return ch, h.control(controlFrame{Type: "ws_open", StreamID: id, Path: path, Headers: http.Header{
		"Origin": {"https://upstream.example"}, "Authorization": {"Bearer upstream-secret"},
	}})
}

func (h *mockHubConnection) terminalMessage(id string, msg v1.TerminalMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	frame := make([]byte, 3+len(id)+len(data))
	frame[0] = 3
	binary.BigEndian.PutUint16(frame[1:3], uint16(len(id)))
	copy(frame[3:], id)
	copy(frame[3+len(id):], data)
	return h.write(websocket.BinaryMessage, frame)
}

func receiveWSEvent(t *testing.T, ctx context.Context, h *mockHubConnection, ch <-chan hubEvent) hubEvent {
	t.Helper()
	select {
	case event := <-ch:
		return event
	case <-ctx.Done():
		t.Fatal("waiting for duplex event: ", ctx.Err())
	case <-h.done:
		t.Fatal("tunnel disconnected: ", h.err)
	}
	return hubEvent{}
}

func openTerminalStream(t *testing.T, ctx context.Context, h *mockHubConnection, id string) <-chan hubEvent {
	t.Helper()
	ch, err := h.openWS(id, "/v1/machines/local/terminal")
	if err != nil {
		t.Fatal(err)
	}
	event := receiveWSEvent(t, ctx, h, ch)
	if event.typeName != "ws_ready" || event.ws.Status != 101 || event.ws.StreamID != id {
		t.Fatalf("terminal was not ready before start: %+v", event)
	}
	return ch
}

func terminalFromEvent(t *testing.T, event hubEvent) v1.TerminalMessage {
	t.Helper()
	var msg v1.TerminalMessage
	if event.typeName != "ws_message" || event.kind != 5 || json.Unmarshal(event.chunk, &msg) != nil {
		t.Fatalf("invalid terminal text frame: %+v", event)
	}
	if msg.Type == "error" {
		t.Fatalf("terminal error: %+v", msg.Error)
	}
	return msg
}

func awaitTerminalOutput(t *testing.T, ctx context.Context, h *mockHubConnection, ch <-chan hubEvent, marker string) string {
	t.Helper()
	var output strings.Builder
	for !strings.Contains(output.String(), marker) {
		msg := terminalFromEvent(t, receiveWSEvent(t, ctx, h, ch))
		if msg.Type != "output" {
			t.Fatalf("terminal ended before %q: %+v, output=%q", marker, msg, output.String())
		}
		output.Write(msg.Data)
	}
	return output.String()
}

func newDuplexService(t *testing.T) *server.Server {
	t.Helper()
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s, err := server.New(server.Config{Token: strings.Repeat("l", 64), Workspace: t.TempDir(), StateDir: filepath.Join(t.TempDir(), "state"), WorkerPath: worker})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func duplexConfig(hub *mockHub, service *server.Server) tunnel.Config {
	return tunnel.Config{
		Credentials: tunnel.Credentials{ServerURL: hub.http.URL, NodePublicID: "machnode_test", TunnelToken: "tunnel-secret", TunnelPath: "/api/v1/machines/tunnel/connect"},
		Handler:     service, LocalServerToken: strings.Repeat("l", 64),
	}
}

func TestDuplexTerminalAlongsideHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if runtime.GOOS != "windows" {
		t.Setenv("SHELL", "/bin/sh")
	}
	hub := newMockHub(t)
	service := newDuplexService(t)
	runner := startTestTunnel(t, ctx, duplexConfig(hub, service))
	h := hub.next(t, ctx)
	for _, tc := range []struct {
		name    string
		command *v1.Command
	}{
		{name: "omitted-command"},
		{name: "empty-command", command: &v1.Command{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch := openTerminalStream(t, ctx, h, tc.name)
			if err := h.terminalMessage(tc.name, v1.TerminalMessage{Type: "start", Command: tc.command, Rows: 24, Cols: 160}); err != nil {
				t.Fatal(err)
			}
			input, resizeProbe, lineEnd := "printf 'gam-%s\\n' ready\n", "stty size\n", "\n"
			resizeMarker := "31 91"
			if runtime.GOOS == "windows" {
				input, lineEnd = "echo ('gam-' + 'ready')\r", "\r"
				resizeProbe = "echo ('size:' + [Console]::WindowHeight + 'x' + [Console]::WindowWidth)\r"
				resizeMarker = "size:31x91"
			}
			if err := h.terminalMessage(tc.name, v1.TerminalMessage{Type: "input", Data: []byte(input)}); err != nil {
				t.Fatal(err)
			}
			awaitTerminalOutput(t, ctx, h, ch, "gam-ready")
			var wg sync.WaitGroup
			for i := range 8 {
				wg.Go(func() {
					response, err := hubGET(ctx, h, fmt.Sprintf("%s-http-%d", tc.name, i), "/v1/machines")
					if err != nil || response.status != 200 || !bytes.Contains(response.body, []byte(`"id":"local"`)) {
						t.Errorf("concurrent HTTP: %+v, %v", response, err)
					}
				})
			}
			if err := h.terminalMessage(tc.name, v1.TerminalMessage{Type: "resize", Rows: 31, Cols: 91}); err != nil {
				t.Fatal(err)
			}
			if err := h.terminalMessage(tc.name, v1.TerminalMessage{Type: "input", Data: []byte(resizeProbe)}); err != nil {
				t.Fatal(err)
			}
			awaitTerminalOutput(t, ctx, h, ch, resizeMarker)
			wg.Wait()
			if err := h.terminalMessage(tc.name, v1.TerminalMessage{Type: "input", Data: []byte("exit 7" + lineEnd)}); err != nil {
				t.Fatal(err)
			}
			for {
				msg := terminalFromEvent(t, receiveWSEvent(t, ctx, h, ch))
				if msg.Type == "exit" {
					if msg.Result == nil || msg.Result.ExitCode != 7 || msg.Result.Cancelled {
						t.Fatalf("unexpected process exit: %+v", msg.Result)
					}
					break
				}
			}
			event := receiveWSEvent(t, ctx, h, ch)
			if event.typeName != "ws_close" || event.ws.Status != 1000 || event.ws.Error != "" {
				t.Fatalf("unexpected terminal close: %+v", event)
			}
		})
	}
	runner.stop(t)
	assertNoTerminalGoroutines(t)
}

func TestDuplexDisconnectReapsProcessTree(t *testing.T) {
	for _, ending := range []string{"disconnect", "cancel", "ws_close"} {
		t.Run(ending, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			hub := newMockHub(t)
			service := newDuplexService(t)
			cfg := duplexConfig(hub, service)
			disconnected := make(chan struct{}, 1)
			cfg.OnDisconnect = func(error) { disconnected <- struct{}{} }
			runner := startTestTunnel(t, ctx, cfg)
			h := hub.next(t, ctx)
			ch := openTerminalStream(t, ctx, h, "active")
			worker, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			command := &v1.Command{Args: []string{worker, "-test.run=^TestTunnelPTYHelperProcess$", "--", "gam-tunnel-pty-helper", "parent"}}
			if err := h.terminalMessage("active", v1.TerminalMessage{Type: "start", Command: command, Rows: 24, Cols: 160}); err != nil {
				t.Fatal(err)
			}
			var output string
			pattern := regexp.MustCompile(`gam-pty-process:(\d+):(\d+)`)
			for pattern.FindStringSubmatch(output) == nil {
				msg := terminalFromEvent(t, receiveWSEvent(t, ctx, h, ch))
				output += string(msg.Data)
			}
			ids := pattern.FindStringSubmatch(output)
			checks := make([]func(), 0, 2)
			for _, raw := range ids[1:] {
				pid, err := strconv.Atoi(raw)
				if err != nil {
					t.Fatal(err)
				}
				checks = append(checks, watchTunnelProcess(t, pid))
			}
			// Also keep a session waiting for start. It must not hold shutdown open.
			openTerminalStream(t, ctx, h, "waiting")
			switch ending {
			case "disconnect":
				if err := h.ws.Close(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-disconnected:
				case <-ctx.Done():
					t.Fatal("connection cleanup did not finish")
				}
			case "ws_close":
				if err := h.control(controlFrame{Type: "ws_close", StreamID: "active", Status: 1000}); err != nil {
					t.Fatal(err)
				}
				event := receiveWSEvent(t, ctx, h, ch)
				if event.typeName != "ws_close" || event.ws.Status != 1000 {
					t.Fatalf("close acknowledgement: %+v", event)
				}
				if response, err := hubGET(ctx, h, "after-ws-close", "/healthz"); err != nil || response.status != 200 {
					t.Fatalf("stream close affected HTTP: %+v %v", response, err)
				}
			}
			runner.stop(t)
			for _, check := range checks {
				check()
			}
			assertNoTerminalGoroutines(t)
		})
	}
}

func assertNoTerminalGoroutines(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		stack := make([]byte, 1<<20)
		stack = stack[:runtime.Stack(stack, true)]
		leaked := false
		for _, name := range []string{"server.readTerminalInput", "server.readTerminalStart.func", "tunnel.(*connection).serveWS", "server.pingTerminal", "machine.(*Local).StartTerminal.func"} {
			leaked = leaked || bytes.Contains(stack, []byte(name))
		}
		if !leaked {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("terminal goroutines survived tunnel cleanup:\n%s", stack)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTunnelPTYHelperProcess(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "gam-tunnel-pty-helper" {
		return
	}
	if os.Args[len(os.Args)-1] == "parent" {
		worker, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := exec.Command(worker, "-test.run=^TestTunnelPTYHelperProcess$", "--", "gam-tunnel-pty-helper", "child")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(os.Stdout, "gam-pty-process:%d:%d\n", os.Getpid(), child.Process.Pid); err != nil {
			t.Fatal(err)
		}
	}
	for {
		time.Sleep(time.Hour)
	}
}
