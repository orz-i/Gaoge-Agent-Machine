package workbench

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

// Runs the real beta.9 emulator, renderer and input through GAM's WebSocket
// adapter, using MyGo's in-memory Tester. Library/download/ABI failures fail
// the test; it never starts a GUI or a local shell.
func TestNativeTerminalViewOverGAMWebSocket(t *testing.T) {
	frames := make(chan v1.TerminalMessage, 32)
	output := make(chan v1.TerminalMessage, 4)
	serverClosed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/machines/m-1/terminal" || r.Header.Get("Authorization") != "Bearer view-token" {
			http.Error(w, "unexpected request", http.StatusUnauthorized)
			return
		}
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if err := ws.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				t.Error(err)
			}
		}()
		if err := ws.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		go func() {
			defer close(serverClosed)
			for {
				var msg v1.TerminalMessage
				if err := ws.ReadJSON(&msg); err != nil {
					return
				}
				select {
				case frames <- msg:
				case <-r.Context().Done():
					return
				}
			}
		}()
		for {
			select {
			case msg := <-output:
				if err := ws.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
					t.Error(err)
					return
				}
				if err := ws.WriteJSON(msg); err != nil {
					return
				}
			case <-serverClosed:
				return
			}
		}
	}))
	defer server.Close()
	c, err := client.New(server.URL, "view-token")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := app.OpenTerminal(ctx, c, "m-1", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	}()
	state := ui.NewSignalFunc(app.Snapshot{
		Configured: true, SelectedMachine: "m-1",
		Machines: []app.Machine{{ID: "m-1", State: "running", Terminal: true}},
		Terminal: app.TerminalState{MachineID: "m-1", Conn: conn},
	}, nil)
	selected := ui.NewSignal("m-1")
	actions := &terminalTestActions{}
	var binding *terminalBinding
	tt := ui.NewTester(func() {
		uictx := ui.Current()
		binding = bindTerminal(state, actions)
		terminalPanel(state, selected, actions, binding)
		go func() {
			<-conn.Done()
			uictx.Post(func() {
				snapshot := state.Peek()
				snapshot.Terminal.Outcome = conn.Outcome()
				state.Set(snapshot)
			})
		}()
	}, 900, 500)
	defer tt.Close()
	waitNative := func(match func() bool) {
		t.Helper()
		deadline := time.After(8 * time.Second)
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			tt.Frame()
			if binding.error.Peek() != "" {
				t.Fatal(binding.error.Peek())
			}
			if match() {
				return
			}
			select {
			case <-deadline:
				t.Fatalf("native terminal timed out; texts=%q", tt.Texts())
			case <-tick.C:
			}
		}
	}
	readFrame := func(match func(v1.TerminalMessage) bool) v1.TerminalMessage {
		t.Helper()
		for {
			select {
			case msg := <-frames:
				if match(msg) {
					return msg
				}
			case <-ctx.Done():
				t.Fatal("timed out waiting for GAM WebSocket frame")
				return v1.TerminalMessage{}
			}
		}
	}
	start := readFrame(func(msg v1.TerminalMessage) bool { return msg.Type == "start" })
	if start.Rows != 24 || start.Cols != 80 || start.Command == nil || len(start.Command.Args) != 0 {
		t.Fatalf("initial GAM terminal frame = %+v", start)
	}
	waitNative(func() bool { return binding.term.Peek() != nil })
	term := binding.term.Peek()
	output <- v1.TerminalMessage{Type: "output", Data: []byte("\x1b[32mGAM 终端输出\x1b[0m\r\n")}
	waitNative(func() bool { return strings.Contains(term.Text(), "GAM 终端输出") })
	if err := tt.Focus("GAM 机器终端"); err != nil {
		t.Fatal(err)
	}
	tt.Type("输入")
	tt.Key(0, ui.KeyEnter)
	var input string
	for input != "输入\r" {
		msg := readFrame(func(msg v1.TerminalMessage) bool { return msg.Type == "input" })
		input += string(msg.Data)
		if !strings.HasPrefix("输入\r", input) {
			t.Fatalf("native keyboard bytes = %q", input)
		}
	}
	oldCols, oldRows := term.Size()
	tt.Resize(1100, 650)
	waitNative(func() bool { cols, rows := term.Size(); return cols != oldCols && rows != oldRows })
	cols, rows := term.Size()
	readFrame(func(msg v1.TerminalMessage) bool {
		return msg.Type == "resize" && int(msg.Cols) == cols && int(msg.Rows) == rows
	})
	output <- v1.TerminalMessage{Type: "exit", Result: &v1.ProcessResult{ExitCode: 17}}
	waitNative(func() bool { return tt.HasText("进程已退出 · 退出码 17") })
	if strings.Contains(term.Text(), "[Disconnected]") || conn.Outcome().Result == nil {
		t.Fatal("MyGo transport completion obscured GAM observed exit")
	}
}
