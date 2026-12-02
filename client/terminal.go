package client

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// Terminal is a connection-scoped PTY. One goroutine may read frames while
// writers are serialized. Call Close or cancel the context to release it.
type Terminal struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
	once    sync.Once
	stop    func() bool
	err     error
}

func (c *Client) OpenTerminal(ctx context.Context, id string, command machine.Command, size machine.TerminalSize) (*Terminal, error) {
	base := strings.Replace(c.base, "http", "ws", 1)
	dial := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	if c.tlsConfig != nil {
		dial.TLSClientConfig = c.tlsConfig.Clone()
	}
	conn, resp, err := dial.DialContext(ctx, base+v1.Prefix+mp(id)+"/terminal", http.Header{"Authorization": {"Bearer " + c.token}})
	if err != nil {
		if resp != nil {
			defer resp.Body.Close() //nolint:errcheck // Preserve the upgrade status when closing the failed handshake body.
			return nil, &APIError{Status: resp.StatusCode, Detail: v1.Error{Code: "terminal_upgrade_failed", Message: resp.Status}}
		}
		return nil, err
	}
	t := &Terminal{conn: conn}
	conn.SetReadLimit(256 << 10)
	t.stop = context.AfterFunc(ctx, func() {
		conn.Close() //nolint:errcheck // Cancellation must interrupt reads; the socket may already be closed.
	})
	if err = t.Send(v1.TerminalMessage{Type: "start", Command: &command, Rows: size.Rows, Cols: size.Cols}); err != nil {
		return nil, errors.Join(err, t.Close())
	}
	return t, nil
}

func (t *Terminal) Send(msg v1.TerminalMessage) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	if err := t.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return t.conn.WriteJSON(msg)
}

func (t *Terminal) Input(data []byte) error {
	return t.Send(v1.TerminalMessage{Type: "input", Data: data})
}

func (t *Terminal) Resize(rows, cols uint16) error {
	return t.Send(v1.TerminalMessage{Type: "resize", Rows: rows, Cols: cols})
}

func (t *Terminal) Next() (v1.TerminalMessage, error) {
	var msg v1.TerminalMessage
	err := t.conn.ReadJSON(&msg)
	if err == nil && msg.Type == "error" && msg.Error != nil {
		err = errors.New(msg.Error.Message)
	}
	return msg, err
}

func (t *Terminal) Close() error {
	t.once.Do(func() {
		if t.stop != nil {
			t.stop()
		}
		t.err = t.conn.Close()
	})
	return t.err
}
