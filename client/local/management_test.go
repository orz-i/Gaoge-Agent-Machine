package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func TestVerifiedDiscoveryAndOwnedShutdown(t *testing.T) {
	for _, tc := range []struct {
		name        string
		saved, live int
		replace     bool
	}{
		{"current", 2, 2, false}, {"old saved", 1, 2, false}, {"old live", 2, 1, false},
		{"future saved", 3, 2, false}, {"missing live", 2, 0, false}, {"replacement", 2, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "gam")
			if err := platform.MkdirAllPrivate(dir); err != nil {
				t.Fatal(err)
			}
			token := strings.Repeat("e", 64)
			if err := connectstate.PersistToken(dir, token); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			identity := v1.ConnectStatus{Version: 1, OperationRevision: tc.saved, InstanceID: "owned", PID: 1, StartedAt: now, UpdatedAt: now, ProcessRunning: true, TunnelState: v1.TunnelDisconnected}
			var replaced atomic.Bool
			var reads, stops atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("missing credential")
					return
				}
				switch r.URL.Path {
				case "/v1/management/status":
					reads.Add(1)
					live := identity
					live.OperationRevision = tc.live
					if replaced.Load() {
						live.InstanceID = "new"
						live.PID++
					}
					if tc.live == 0 {
						if _, err := w.Write([]byte("{}")); err != nil {
							t.Error(err)
						}
					} else if err := json.NewEncoder(w).Encode(live); err != nil {
						t.Error(err)
					}
				case "/v1/management/shutdown":
					if r.Header.Get("X-GAM-Instance-ID") != "owned" {
						t.Error("unfenced shutdown")
					}
					stops.Add(1)
					w.WriteHeader(http.StatusAccepted)
				default:
					t.Error("unexpected handler")
				}
			}))
			defer srv.Close()
			identity.LocalAPI = v1.LocalAPIStatus{Address: strings.TrimPrefix(srv.URL, "http://"), Listening: true}
			data, err := json.Marshal(identity)
			if err != nil {
				t.Fatal(err)
			}
			if err := platform.WritePrivateFile(filepath.Join(dir, connectstate.ManagementFile), data); err != nil {
				t.Fatal(err)
			}
			instance, err := Discover(t.Context(), dir)
			if tc.saved != 2 || tc.live != 2 {
				if !errors.Is(err, v1.ErrOperationRevision) || instance.Token() != "" || tc.saved != 2 && reads.Load() != 0 {
					t.Fatalf("invalid revision: err=%v, reads=%d", err, reads.Load())
				}
				if err := RequestShutdown(t.Context(), dir); err == nil || stops.Load() != 0 {
					t.Fatal("incompatible runtime accepted shutdown")
				}
				return
			}
			if err != nil || instance.Endpoint() != srv.URL || instance.Status.InstanceID != "owned" || instance.Token() != token {
				t.Fatalf("invalid verified identity, err=%v", err)
			}
			data, err = json.Marshal(instance)
			if err != nil || strings.Contains(string(data)+fmt.Sprintf("%v %#v", instance, instance), token) {
				t.Fatal("credential in published instance")
			}
			if _, err := LiveStatus(t.Context(), dir, identity); err != nil {
				t.Fatal(err)
			}
			replaced.Store(tc.replace)
			err = instance.Shutdown(t.Context())
			if tc.replace {
				if err == nil || stops.Load() != 0 {
					t.Fatal("replacement received shutdown")
				}
			} else if err != nil || stops.Load() != 1 {
				t.Fatalf("owned shutdown: %v", err)
			}
		})
	}
}
