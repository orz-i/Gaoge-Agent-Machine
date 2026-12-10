package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

// Real GAM client, authentication, URL routing and WebSocket JSON framing;
// no independent PTY or local shell is used by this fixture.
func terminalFixture(t *testing.T, serve func(*websocket.Conn)) *client.Client {
	t.Helper()
	var handlers sync.WaitGroup
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		if r.URL.Path != "/v1/machines/m-1/terminal" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Errorf("unexpected terminal request: %s, auth matches: %v", r.URL.Path, r.Header.Get("Authorization") == "Bearer fixture-token")
			http.Error(w, "unexpected request", http.StatusUnauthorized)
			return
		}
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer closeFixture(t, conn)
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Error(err)
			return
		}
		serve(conn)
	}))
	t.Cleanup(func() {
		server.Close()
		handlers.Wait() // Upgraded WebSockets are not joined by httptest.Server.Close.
	})
	c, err := client.New(server.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for terminal lifecycle")
		var zero T
		return zero
	}
}

func TestTerminalWebSocketStreamAndObservedExit(t *testing.T) {
	frames := make(chan v1.TerminalMessage, 3)
	serverErr := make(chan error, 1)
	input := bytes.Repeat([]byte{0, '\r', 0x1b, 0xff, 'x'}, 7000)
	output := []byte("\x1b[31m你好\x1b[0m\r\n\x00\xff")
	result := v1.ProcessResult{StartedAt: time.Now().UTC().Truncate(time.Second), FinishedAt: time.Now().UTC().Truncate(time.Second), ExitCode: 23, Signal: "TERM", Cancelled: true}
	c := terminalFixture(t, func(ws *websocket.Conn) {
		var start v1.TerminalMessage
		if err := ws.ReadJSON(&start); err != nil {
			serverErr <- err
			return
		}
		frames <- start
		var received []byte
		for len(received) < len(input) {
			var msg v1.TerminalMessage
			if err := ws.ReadJSON(&msg); err != nil {
				serverErr <- err
				return
			}
			if msg.Type != "input" || len(msg.Data) > 16<<10 {
				t.Errorf("input frame = %+v", msg)
			}
			received = append(received, msg.Data...)
		}
		if !bytes.Equal(received, input) {
			t.Error("WebSocket input bytes changed")
		}
		var resize v1.TerminalMessage
		if err := ws.ReadJSON(&resize); err != nil {
			serverErr <- err
			return
		}
		frames <- resize
		for _, msg := range []v1.TerminalMessage{
			{Type: "output"},
			{Type: "output", Data: output[:7]},
			{Type: "output", Data: output[7:]},
			{Type: "exit", Result: &result},
		} {
			if err := ws.WriteJSON(msg); err != nil {
				serverErr <- err
				return
			}
		}
		serverErr <- nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := OpenTerminal(ctx, c, "m-1", 103, 29)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFixture(t, conn)
	start := await(t, frames)
	if start.Type != "start" || start.Cols != 103 || start.Rows != 29 || start.Command == nil || len(start.Command.Args) != 0 || start.Command.Dir != "" {
		t.Fatalf("initial frame = %+v", start)
	}
	if n, err := conn.Write(nil); n != 0 || err != nil {
		t.Fatalf("zero write = %d, %v", n, err)
	}
	if n, err := conn.Write(input); n != len(input) || err != nil {
		t.Fatalf("input = %d, %v", n, err)
	}
	if err := conn.Resize(141, 37); err != nil {
		t.Fatal(err)
	}
	resize := await(t, frames)
	if resize.Type != "resize" || resize.Rows != 37 || resize.Cols != 141 {
		t.Fatalf("resize frame = %+v", resize)
	}
	if n, err := conn.Read(nil); n != 0 || err != nil {
		t.Fatalf("zero read = %d, %v", n, err)
	}
	var received []byte
	buf := make([]byte, 2) // split UTF-8, control bytes and frames deliberately
	for {
		n, err := conn.Read(buf)
		received = append(received, buf[:n]...)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
		if n == 0 {
			t.Fatal("nonempty read made no progress")
		}
	}
	if !bytes.Equal(received, output) {
		t.Fatalf("output = %q, want %q", received, output)
	}
	if err := await(t, serverErr); err != nil {
		t.Fatal(err)
	}
	outcome := conn.Outcome()
	if outcome.Err != nil || outcome.Closed || !reflect.DeepEqual(outcome.Result, &result) {
		t.Fatalf("observed outcome = %+v", outcome)
	}
	outcome.Result.ExitCode = 0
	closeFixture(t, conn)
	if conn.Outcome().Result.ExitCode != 23 || conn.Outcome().Closed {
		t.Fatal("caller or transport Close overwrote observed process result")
	}
}

func TestTerminalWebSocketDisconnectAndServerError(t *testing.T) {
	for _, ending := range []string{"disconnect", "error", "invalid-exit", "oversize"} {
		t.Run(ending, func(t *testing.T) {
			c := terminalFixture(t, func(ws *websocket.Conn) {
				var start v1.TerminalMessage
				if err := ws.ReadJSON(&start); err != nil {
					t.Error(err)
					return
				}
				switch ending {
				case "error":
					if err := ws.WriteJSON(v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "failed", Message: "fixture failed"}}); err != nil {
						t.Error(err)
					}
				case "invalid-exit":
					if err := ws.WriteJSON(v1.TerminalMessage{Type: "exit"}); err != nil {
						t.Error(err)
					}
				case "oversize":
					if err := ws.WriteJSON(v1.TerminalMessage{Type: "output", Data: make([]byte, 256<<10)}); err != nil {
						// The reader rejects the frame header before the oversized payload
						// finishes writing, so a socket write failure is expected.
						var networkErr net.Error
						if !errors.As(err, &networkErr) {
							t.Error(err)
						}
					}
				}
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, err := OpenTerminal(ctx, c, "m-1", 80, 24)
			if err != nil {
				t.Fatal(err)
			}
			defer closeFixture(t, conn)
			if _, err := io.ReadAll(conn); err == nil {
				t.Fatal("unexpected disconnect/error became successful EOF")
			}
			outcome := conn.Outcome()
			if outcome.Result != nil || outcome.Err == nil || outcome.Closed {
				t.Fatalf("disconnect invented process outcome: %+v", outcome)
			}
		})
	}
}

func TestTerminalWebSocketCloseAndCancelInterruptReads(t *testing.T) {
	for _, action := range []string{"close", "cancel"} {
		t.Run(action, func(t *testing.T) {
			started, serverClosed := make(chan struct{}), make(chan error, 1)
			c := terminalFixture(t, func(ws *websocket.Conn) {
				var start v1.TerminalMessage
				if err := ws.ReadJSON(&start); err != nil {
					t.Error(err)
				}
				close(started)
				_, _, err := ws.ReadMessage()
				serverClosed <- err
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			conn, err := OpenTerminal(ctx, c, "m-1", 80, 24)
			if err != nil {
				t.Fatal(err)
			}
			await(t, started)
			read := make(chan error, 1)
			go func() { _, err := conn.Read(make([]byte, 16)); read <- err }()
			if action == "close" {
				// A concurrent WebSocket reader may report the expected local
				// close as "use of closed network connection"; prompt closure,
				// not that transport detail, is the contract under test.
				closeFixture(t, conn)
			} else {
				cancel()
			}
			if err := await(t, read); err == nil {
				t.Fatal("read did not end")
			}
			if err := await(t, serverClosed); err == nil {
				t.Fatal("server WebSocket was not closed")
			}
			closeFixture(t, conn)
			if outcome := conn.Outcome(); outcome.Result != nil || (action == "close" && !outcome.Closed) {
				t.Fatalf("local termination invented exit: %+v", outcome)
			}
			if n, err := conn.Write([]byte("never replay")); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("closed write = %d, %v", n, err)
			}
		})
	}
}

type fakeTerminalStream struct {
	next   func() (v1.TerminalMessage, error)
	input  func([]byte) error
	resize func(uint16, uint16) error
	closed atomic.Int32
}

func (s *fakeTerminalStream) Next() (v1.TerminalMessage, error) { return s.next() }
func (s *fakeTerminalStream) Input(p []byte) error              { return s.input(p) }
func (s *fakeTerminalStream) Resize(r, c uint16) error          { return s.resize(r, c) }
func (s *fakeTerminalStream) Close() error                      { s.closed.Add(1); return nil }

func fakeConn(s *fakeTerminalStream) *TerminalConn {
	ctx, cancel := context.WithCancel(context.Background())
	return newTerminalConn(ctx, cancel, s)
}

func TestTerminalDimensionsAndWriteFailureCounts(t *testing.T) {
	for _, dims := range [][2]int{{0, 24}, {80, 0}, {-1, 24}, {80, -1}, {65536, 24}, {80, 65536}} {
		if _, err := OpenTerminal(context.Background(), nil, "m-1", dims[0], dims[1]); err == nil {
			t.Fatalf("accepted initial dimensions %v", dims)
		}
	}
	sentinel := errors.New("write failed")
	writes := 0
	s := &fakeTerminalStream{input: func([]byte) error {
		writes++
		if writes == 2 {
			return sentinel
		}
		return nil
	}, resize: func(r, c uint16) error {
		if r != 1 || c != 65535 {
			t.Errorf("GAM dimensions = %d,%d", r, c)
		}
		return nil
	}}
	conn := fakeConn(s)
	defer closeFixture(t, conn)
	for _, dims := range [][2]int{{0, 24}, {80, 0}, {-1, 24}, {80, -1}, {65536, 24}, {80, 65536}} {
		if err := conn.Resize(dims[0], dims[1]); err == nil {
			t.Fatalf("accepted resize %v", dims)
		}
	}
	if err := conn.Resize(65535, 1); err != nil {
		t.Fatal(err)
	}
	if n, err := conn.Write(make([]byte, 40000)); n != 16<<10 || !errors.Is(err, sentinel) {
		t.Fatalf("partial failure = %d, %v", n, err)
	}
	if outcome := conn.Outcome(); outcome.Result != nil || !errors.Is(outcome.Err, sentinel) {
		t.Fatalf("write outcome = %+v", outcome)
	}
	if n, err := conn.Write([]byte("x")); n != 0 || err == nil {
		t.Fatalf("retry = %d, %v", n, err)
	}
	if writes != 2 {
		t.Fatalf("replayed input: %d writes", writes)
	}
}

func TestTerminalPullReadsAndDataWithError(t *testing.T) {
	sentinel := errors.New("read failed after data")
	calls := 0
	s := &fakeTerminalStream{next: func() (v1.TerminalMessage, error) {
		calls++
		return v1.TerminalMessage{Type: "output", Data: []byte("abc")}, sentinel
	}}
	conn := fakeConn(s)
	defer closeFixture(t, conn)
	if n, err := conn.Read(nil); n != 0 || err != nil || calls != 0 {
		t.Fatal("zero read pulled a frame")
	}
	buf := make([]byte, 2)
	if n, err := conn.Read(buf); n != 2 || err != nil || string(buf) != "ab" {
		t.Fatalf("partial read = %d %q %v", n, buf, err)
	}
	if calls != 1 {
		t.Fatal("read ahead instead of bounded pull")
	}
	if n, err := conn.Read(buf); n != 1 || !errors.Is(err, sentinel) || buf[0] != 'c' {
		t.Fatalf("data+error = %d %q %v", n, buf, err)
	}
	if n, err := conn.Read(buf); n != 0 || !errors.Is(err, sentinel) || calls != 1 {
		t.Fatalf("ended read = %d %v (%d pulls)", n, err, calls)
	}
}

func TestTerminalObservedExitSurvivesConcurrentTransportFailure(t *testing.T) {
	conn := fakeConn(&fakeTerminalStream{})
	defer closeFixture(t, conn)
	sentinel := errors.New("writer disconnected")
	conn.finish(TerminalOutcome{Err: sentinel})
	conn.finish(TerminalOutcome{Result: &v1.ProcessResult{ExitCode: 31}})
	if got := conn.Outcome(); got.Result == nil || got.Result.ExitCode != 31 || !errors.Is(got.Err, sentinel) {
		t.Fatalf("observed exit or transport evidence lost: %+v", got)
	}
}

func TestTerminalCloseUnblocksWriteAndResizeFailures(t *testing.T) {
	for _, action := range []string{"write", "resize"} {
		t.Run(action, func(t *testing.T) {
			sentinel := errors.New("network failed")
			s := &fakeTerminalStream{input: func([]byte) error { return sentinel }, resize: func(uint16, uint16) error { return sentinel }}
			conn := fakeConn(s)
			if action == "write" {
				if n, err := conn.Write([]byte("x")); n != 0 || !errors.Is(err, sentinel) {
					t.Fatalf("write = %d %v", n, err)
				}
			} else if err := conn.Resize(80, 24); !errors.Is(err, sentinel) {
				t.Fatal(err)
			}
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() { closeFixture(t, conn) })
			}
			wg.Wait()
			if s.closed.Load() != 1 || conn.Outcome().Result != nil {
				t.Fatal("close was not idempotent or invented exit")
			}
		})
	}
}
