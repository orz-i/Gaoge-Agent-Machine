package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestHealthPublicAndBounded(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"status":"ok","os":"linux","arch":"amd64","defaultShell":"sh"}`, true},
		{`{"status":"ok"}`, false},
		{strings.Repeat("x", 16<<10+1), false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" || r.Header.Get("Authorization") != "" {
				t.Error("health sent a credential or used a private route")
			}
			if _, err := w.Write([]byte(tc.body)); err != nil {
				t.Error(err)
			}
		}))
		c, err := New(srv.URL, "secret")
		if err != nil {
			t.Fatal(err)
		}
		result, err := c.Health(context.Background())
		c.Close()
		srv.Close()
		if tc.ok != (err == nil) || tc.ok && result.DefaultShell != "sh" {
			t.Fatalf("health = %+v, %v", result, err)
		}
	}
}

func TestShutdownIsFencedByVerifiedInstance(t *testing.T) {
	now := time.Now().UTC()
	live := v1.ConnectStatus{OperationRevision: v1.OperationWireRevision, Version: 1, InstanceID: "instance", PID: 123, StartedAt: now, UpdatedAt: now, ProcessRunning: true, TunnelState: v1.TunnelStopped}
	shutdowns := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Error("missing management credential")
		}
		switch r.URL.Path {
		case "/v1/management/status":
			if err := json.NewEncoder(w).Encode(live); err != nil {
				t.Error(err)
			}
		case "/v1/management/shutdown":
			if r.Method != "POST" || r.Header.Get("X-GAM-Instance-ID") != "instance" || r.Header.Get("X-GAM-PID") != "123" || r.Header.Get("X-GAM-Started-At") != now.Format(time.RFC3339Nano) {
				t.Error("shutdown missing verified identity")
			}
			shutdowns++
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Errorf("unknown route %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	live.LocalAPI = v1.LocalAPIStatus{Listening: true, Address: strings.TrimPrefix(srv.URL, "http://")}
	c, err := New(srv.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stale := live
	stale.InstanceID = "old"
	if err := c.ShutdownLocalInstance(t.Context(), stale); err == nil || shutdowns != 0 {
		t.Fatal("stale instance reached shutdown")
	}
	stale = live
	stale.LocalAPI.Address = "192.0.2.1:123"
	if err := c.ShutdownLocalInstance(t.Context(), stale); err == nil || shutdowns != 0 {
		t.Fatal("non-loopback instance reached shutdown")
	}
	if err := c.ShutdownLocalInstance(t.Context(), live); err != nil || shutdowns != 1 {
		t.Fatalf("shutdowns=%d, err=%v", shutdowns, err)
	}
}

func TestProbeRequiresExactAuthenticatedDocument(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
	}{
		{"candidate", `{"operation_revision":2}`, true},
		{"missing", `{}`, false},
		{"earlier", `{"operation_revision":1}`, false},
		{"future", `{"operation_revision":3}`, false},
		{"wrong type", `{"operation_revision":"2"}`, false},
		{"duplicate", `{"operation_revision":2,"operation_revision":2}`, false},
		{"trailing", `{"operation_revision":2}{}`, false},
		{"oversize", strings.Repeat(" ", 16<<10) + `{"operation_revision":2}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/management/protocol" || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("expected authenticated protocol admission")
				}
				if _, err := w.Write([]byte(tc.body)); err != nil {
					t.Error(err)
				}
			}))
			defer srv.Close()
			c, err := New(srv.URL, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			p, err := c.ProbeOperationProtocol(t.Context())
			if (err == nil) != tc.ok || tc.ok && p.OperationRevision != v1.OperationWireRevision {
				t.Fatalf("report %+v, err %v", p, err)
			}
		})
	}
}
