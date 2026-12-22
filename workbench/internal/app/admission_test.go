package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Both first connection and replacement must fail *before* the first machine
// or control request. No untrusted server diagnostics get past the adapter.
func TestManualAdmissionRejectsBeforeSession(t *testing.T) {
	valid := newDiscoveryFixture(t)
	report := func(running, listening bool) string {
		t.Helper()
		status := valid.live
		status.ProcessRunning, status.LocalAPI.Listening = running, listening
		data, err := json.Marshal(status)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, tc := range []struct {
		name, report string
		status       int
		want         error
		bare         bool
	}{
		{"missing", "{}", 200, v1.ErrOperationRevision, false},
		{"old", `{"operation_revision":1}`, 200, v1.ErrOperationRevision, false},
		{"future", `{"operation_revision":3}`, 200, v1.ErrOperationRevision, false},
		{"malformed", `{"operation_revision":2}`, 200, errAdmissionStatus, false},
		{"stopped", report(false, true), 200, errAdmissionStopped, false},
		{"not-listening", report(true, false), 200, errAdmissionNotListening, false},
		{"unauthenticated", discoveryToken, 401, errAdmissionAuth, false},
		{"forbidden", discoveryToken, 403, errAdmissionAuth, false},
		{"bare-old", `{"operation_revision":1}`, 200, v1.ErrOperationRevision, true},
		{"bare-missing", `{}`, 200, v1.ErrOperationRevision, true},
		{"bare-future", `{"operation_revision":3}`, 200, v1.ErrOperationRevision, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			candidate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer "+discoveryToken {
					t.Error("unexpected admission method or authentication")
				}
				if tc.bare && r.URL.Path == "/v1/management/status" {
					http.NotFound(w, r)
					return
				}
				expected := "/v1/management/status"
				if tc.bare {
					expected = "/v1/management/protocol"
				}
				if r.URL.Path != expected {
					t.Errorf("inadmissible candidate received %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				writeFixture(t, w, tc.report)
			}))
			defer candidate.Close()
			p, err := NewProfile("candidate", candidate.URL, discoveryToken)
			if err != nil {
				t.Fatal(err)
			}
			states := make(chan Snapshot, 16)
			c := NewController(t.Context(), func(s Snapshot) { states <- s })
			defer c.Close()
			if err := c.SetRefreshSeconds(0); err != nil {
				t.Fatal(err)
			}
			reject := func() {
				t.Helper()
				before := controllerSnapshot(t, c)
				err := c.Connect(p)
				message := ConnectionErrorMessage(err)
				if !errors.Is(err, tc.want) || strings.Contains(err.Error(), discoveryToken) || strings.Contains(message, discoveryToken) {
					t.Fatalf("unexpected admission error: %v", err)
				}
				if (errors.Is(tc.want, errAdmissionStopped) && !strings.Contains(message, "进程已停止")) ||
					(errors.Is(tc.want, errAdmissionNotListening) && !strings.Contains(message, "API 未监听")) {
					t.Fatalf("missing inactive-service diagnostic: %q", message)
				}
				after := controllerSnapshot(t, c)
				if after.Configured != before.Configured || after.Profile != before.Profile || after.ProfileGeneration != before.ProfileGeneration {
					t.Fatal("rejection changed the active session")
				}
			}
			reject()
			profile, err := NewProfile("existing", valid.server.URL, discoveryToken)
			if err != nil {
				t.Fatal(err)
			}
			if err = c.Connect(profile); err != nil {
				t.Fatal(err)
			}
			waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == 1 })
			reject()
			c.Refresh()
			waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == 2 && s.Profile == profile.Info() })
			want := int32(2)
			if tc.bare {
				want = 4
			}
			if calls.Load() != want {
				t.Fatalf("candidate received %d requests, want %d", calls.Load(), want)
			}
		})
	}
}

func TestDiscoveryReportsIncompatibleRevision(t *testing.T) {
	for _, saved := range []bool{false, true} {
		f := newDiscoveryFixture(t)
		if saved {
			f.saved.OperationRevision = 1
			f.writeRuntime(t)
		} else {
			f.live.OperationRevision = 3
		}
		states := make(chan Snapshot, 8)
		c := NewController(t.Context(), func(s Snapshot) { states <- s })
		c.DiscoverLocalAt(f.dir)
		s := waitSnapshot(t, states, func(s Snapshot) bool { return !s.Discovering })
		c.Close()
		if s.Configured || s.DiscoveryMessage != ConnectionErrorMessage(v1.ErrOperationRevision) {
			t.Fatalf("unclear discovery result for saved=%v: %s", saved, s.DiscoveryMessage)
		}
	}
}

// Even a client that finishes successfully after cancellation cannot replace the
// newer choice. The inactive candidate is closed and never starts polling.
func TestManualAdmissionSuperseded(t *testing.T) {
	for _, action := range []string{"disconnect", "replace", "close"} {
		t.Run(action, func(t *testing.T) {
			c := NewController(t.Context(), func(Snapshot) {})
			defer c.Close()
			pending := make(chan struct{})
			release := make(chan struct{})
			old := &pendingAdmission{controllerTestAPI: controllerTestAPI{closed: make(chan struct{})}, pending: pending, release: release}
			c.factory = func(p Profile) (API, error) {
				if p.Info().Name == "obsolete" {
					return old, nil
				}
				return &controllerTestAPI{}, nil
			}
			result := make(chan error, 1)
			c.ConnectAsync(testProfile(t, "obsolete"), func(err error) { result <- err })
			await(t, pending)
			if controllerSnapshot(t, c).Configured {
				t.Fatal("published unverified candidate")
			}
			switch action {
			case "disconnect":
				c.Disconnect()
			case "replace":
				if err := c.Connect(testProfile(t, "newer")); err != nil {
					t.Fatal(err)
				}
			case "close":
				c.Close()
			}
			close(release)
			if !errors.Is(await(t, result), context.Canceled) {
				t.Fatal("superseded candidate reported success")
			}
			await(t, old.closed)
			s := controllerSnapshot(t, c)
			if s.Configured != (action == "replace") || (s.Configured && s.Profile.Name != "newer") {
				t.Fatal("obsolete result changed session")
			}
		})
	}
}

type pendingAdmission struct {
	controllerTestAPI
	pending, release chan struct{}
}

func (p *pendingAdmission) VerifyAdmission(context.Context) error {
	close(p.pending)
	<-p.release
	return nil
}
