package server

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type computerSocketHandler func(context.Context, *computerSession, func() (int, []byte, error), func(int, []byte) error, func() error)

func (s *Server) serveComputerSocket(ctx context.Context, c *computerSession, conn *websocket.Conn, serve computerSocketHandler) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	pingDone := make(chan struct{})
	go s.pingBrowserSocket(ctx, cancel, conn, pingDone)
	defer func() { cancel(); <-pingDone }()
	write := func(kind int, data []byte) error {
		if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		return conn.WriteMessage(kind, data)
	}
	serve(ctx, c, conn.ReadMessage, write, conn.Close)
}

func tunnelComputerRoute(path, kind string) (string, string, bool) {
	u, err := url.ParseRequestURI(path)
	if err != nil || u.RawQuery != "" || u.RawPath != "" || u.IsAbs() || u.Host != "" {
		return "", "", false
	}
	rest, ok := strings.CutPrefix(u.Path, "/v1/machines/")
	if !ok {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[1] != kind || parts[2] == "" || parts[3] != "screencast" {
		return "", "", false
	}
	if parts[0] != "local" && !resourceID.MatchString(parts[0]) {
		return "", "", false
	}
	return parts[0], parts[2], true
}
