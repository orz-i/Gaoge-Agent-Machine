package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestManagementFailureNeverConfirmsShutdown(t *testing.T) {
	now := time.Now().UTC()
	saved := v1.ConnectStatus{Version: 1, OperationRevision: v1.OperationWireRevision, InstanceID: "fixture", PID: 42, StartedAt: now, UpdatedAt: now, ProcessRunning: true, TunnelState: v1.TunnelDisconnected}
	var refuseProbe atomic.Bool
	var probes, stops atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/management/status":
			probes.Add(1)
			if refuseProbe.Load() {
				http.Error(w, "private-fixture-detail", http.StatusServiceUnavailable)
				return
			}
			if err := json.NewEncoder(w).Encode(saved); err != nil {
				t.Error(err)
			}
		case "/v1/management/shutdown":
			stops.Add(1)
			w.WriteHeader(http.StatusConflict)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	saved.LocalAPI = v1.LocalAPIStatus{Address: strings.TrimPrefix(srv.URL, "http://"), Listening: true}
	c, err := New(srv.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, tc := range []struct {
		name   string
		mutate func(*v1.ConnectStatus)
	}{
		{"missing identity", func(s *v1.ConnectStatus) { s.InstanceID = "" }},
		{"unknown tunnel", func(s *v1.ConnectStatus) { s.TunnelState = "unsupported" }},
		{"stopped", func(s *v1.ConnectStatus) { s.ProcessRunning = false }},
		{"unknown revision", func(s *v1.ConnectStatus) { s.OperationRevision++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := saved
			tc.mutate(&status)
			if err := c.ShutdownLocalInstance(t.Context(), status); err == nil || probes.Load() != 0 || stops.Load() != 0 {
				t.Fatalf("invalid metadata reached a live instance: err=%v, probes=%d, stops=%d", err, probes.Load(), stops.Load())
			}
		})
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.ShutdownLocalInstance(canceled, saved); !errors.Is(err, context.Canceled) || stops.Load() != 0 {
		t.Fatalf("canceled verification: err=%v stops=%d", err, stops.Load())
	}
	refuseProbe.Store(true)
	if err := c.ShutdownLocalInstance(t.Context(), saved); err == nil || strings.Contains(err.Error(), "private-fixture-detail") || stops.Load() != 0 {
		t.Fatalf("failed probe sent shutdown or disclosed response: %v", err)
	}
	refuseProbe.Store(false)
	if err := c.ShutdownLocalInstance(t.Context(), saved); err == nil || stops.Load() != 1 {
		t.Fatalf("declined shutdown was reported as a success: err=%v stops=%d", err, stops.Load())
	}
}
