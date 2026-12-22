package local

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client/local/localtest"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
)

func TestMissingLocalCredentialCannotAttachOrStop(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer srv.Close()
	now := time.Now().UTC()
	saved := v1.ConnectStatus{Version: 1, OperationRevision: v1.OperationWireRevision, InstanceID: "fixture", PID: 42, StartedAt: now, UpdatedAt: now, ProcessRunning: true, TunnelState: v1.TunnelDisconnected, LocalAPI: v1.LocalAPIStatus{Address: strings.TrimPrefix(srv.URL, "http://"), Listening: true}}
	dir := localtest.NewState(t, strings.Repeat("c", 64), saved)
	if err := os.Remove(filepath.Join(dir, connectstate.TokenFile)); err != nil {
		t.Fatal(err)
	}
	if got, err := Discover(t.Context(), dir); err == nil || got.Token() != "" || got.Status.InstanceID != "" {
		t.Fatal("discovery exposed an instance without a local credential")
	}
	if err := RequestShutdown(t.Context(), dir); err == nil {
		t.Fatal("shutdown accepted without local credential")
	}
	if _, err := LiveStatus(t.Context(), dir, saved); err == nil {
		t.Fatal("live status accepted without local credential")
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("sent %d requests with absent local credential", n)
	}
}
