package server

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	socketWriteTimeout = 5 * time.Second
	socketReadTimeout  = 60 * time.Second
)

// ServeHTTP authenticates before routing. Computer and preview upgrades use
// Gorilla's same-origin check. Terminals additionally reject all origins.
var sameOriginUpgrader = websocket.Upgrader{HandshakeTimeout: 5 * time.Second}

// The upgrader writes its own HTTP failures. Once upgraded, the session owns
// all further messages and releases the connection on return.
func upgradeSocket(w http.ResponseWriter, r *http.Request, upgrader *websocket.Upgrader, serve func(*websocket.Conn)) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err == nil {
		serve(conn)
	}
}

func respondUpgradeError(w http.ResponseWriter, err error) {
	if errors.Is(err, errDuplexShutdown) {
		fail(w, http.StatusServiceUnavailable, "shutdown", err, nil)
	} else if err != nil {
		respondError(w, err, nil)
	}
}

type websocketRelayConn interface {
	ReadMessage() (int, []byte, error)
	WriteMessage(int, []byte) error
	Close() error
}

type directSocket struct{ *websocket.Conn }

func (c directSocket) WriteMessage(kind int, data []byte) error {
	if err := c.SetWriteDeadline(time.Now().Add(socketWriteTimeout)); err != nil {
		return err
	}
	return c.Conn.WriteMessage(kind, data)
}

// Closing the transport interrupts even a reader waiting for its first frame.
func withDirectSocket(parent context.Context, conn *websocket.Conn, name string, limit int64, initial time.Duration, serve func(context.Context, func())) {
	closeConn := sync.OnceFunc(func() { closeConnResource(conn, name) })
	defer closeConn()
	conn.SetReadLimit(limit)
	if err := conn.SetReadDeadline(time.Now().Add(initial)); err != nil {
		return
	}
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(socketReadTimeout)) })
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ctx, closeConn)
	defer stop()
	var ping sync.WaitGroup
	ping.Go(func() { pingSocket(ctx, cancel, conn) })
	defer func() { cancel(); closeConn(); ping.Wait() }()
	serve(ctx, closeConn)
}

func pingSocket(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Gorilla permits control frames concurrently with the data writer.
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(socketWriteTimeout)); err != nil {
				cancel()
				return
			}
		}
	}
}
