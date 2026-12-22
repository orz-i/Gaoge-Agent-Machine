package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const discoveryToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type discoveryFixture struct {
	dir          string
	server       *httptest.Server
	saved, live  v1.ConnectStatus
	responseCode int
	responseBody string
	requests     atomic.Int32
}

func newDiscoveryFixture(t *testing.T) *discoveryFixture {
	t.Helper()
	f := &discoveryFixture{dir: filepath.Join(t.TempDir(), "gam"), responseCode: http.StatusOK}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+discoveryToken {
			t.Error("missing local management authentication")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/management/status":
			f.requests.Add(1)
			if r.Method != http.MethodGet {
				t.Error("management status must use GET")
			}
			w.Header().Set("Location", f.server.URL+"/redirect-target")
			w.WriteHeader(f.responseCode)
			if f.responseBody != "" {
				writeFixture(t, w, f.responseBody)
				return
			}
			encodeFixture(t, w, f.live)
		case "/v1/machines":
			writeFixture(t, w, `[{"id":"`+discoveryToken+`","state":"running"}]`)
		default:
			t.Error("unexpected discovery request (including redirect)")
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	now := time.Date(2026, 12, 10, 10, 11, 12, 0, time.UTC)
	f.saved = v1.ConnectStatus{
		OperationRevision: v1.OperationWireRevision, Version: 1, InstanceID: "instance-discovery", PID: 4242, ProcessRunning: true,
		LocalAPI:    v1.LocalAPIStatus{Listening: true, Address: strings.TrimPrefix(f.server.URL, "http://")},
		TunnelState: v1.TunnelDisconnected, StartedAt: now, UpdatedAt: now,
	}
	f.live = f.saved
	if err := platform.MkdirAllPrivate(f.dir); err != nil {
		t.Fatal(err)
	}
	f.writeRuntime(t)
	if err := platform.WritePrivateFile(filepath.Join(f.dir, connectstate.TokenFile), []byte(discoveryToken+"\n")); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *discoveryFixture) writeRuntime(t *testing.T) {
	t.Helper()
	data, err := json.Marshal(f.saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WritePrivateFile(filepath.Join(f.dir, connectstate.ManagementFile), data); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverLocalProfileKeepsTokenInSessionOnly(t *testing.T) {
	f := newDiscoveryFixture(t)
	// A poison path confirms discovery does not depend on tunnel credentials.
	if err := os.Mkdir(filepath.Join(f.dir, "tunnel-credentials.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := DiscoverLocalProfile(f.dir, "本机 GAM")
	if err != nil {
		t.Fatal(err)
	}
	if profile.Info().Endpoint != f.server.URL || profile.Info().Kind != LocalEndpoint || profile.token != discoveryToken {
		t.Fatal("discovered profile did not retain the authenticated local session")
	}
	api, err := NewGAM(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	snapshot := api.Read(context.Background())
	snapshot.Profile, snapshot.Configured = profile.Info(), true
	for _, value := range []any{profile, profile.Info(), snapshot} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), discoveryToken) {
			t.Fatal("serialized presentation data exposed local credential")
		}
		for _, format := range []string{"%v", "%+v", "%#v"} {
			if strings.Contains(fmt.Sprintf(format, value), discoveryToken) {
				t.Fatal("formatted presentation data exposed local credential")
			}
		}
	}
	after, err := os.ReadDir(f.dir)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("discovery created or modified state entries")
	}
}

func TestDiscoverLocalProfileRejectsInactiveOrInvalidMetadata(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*v1.ConnectStatus)
	}{
		{"version", func(s *v1.ConnectStatus) { s.Version = 2 }},
		{"stopped", func(s *v1.ConnectStatus) { s.ProcessRunning = false }},
		{"not listening", func(s *v1.ConnectStatus) { s.LocalAPI.Listening = false }},
		{"hostname", func(s *v1.ConnectStatus) { s.LocalAPI.Address = "localhost:43210" }},
		{"remote", func(s *v1.ConnectStatus) { s.LocalAPI.Address = "192.0.2.1:43210" }},
		{"wildcard", func(s *v1.ConnectStatus) { s.LocalAPI.Address = "0.0.0.0:43210" }},
		{"zero port", func(s *v1.ConnectStatus) { s.LocalAPI.Address = "127.0.0.1:0" }},
		{"missing identity", func(s *v1.ConnectStatus) { s.InstanceID = "" }},
		{"invalid pid", func(s *v1.ConnectStatus) { s.PID = 0 }},
		{"missing start", func(s *v1.ConnectStatus) { s.StartedAt = time.Time{} }},
		{"missing update", func(s *v1.ConnectStatus) { s.UpdatedAt = time.Time{} }},
		{"invalid tunnel", func(s *v1.ConnectStatus) { s.TunnelState = "future" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			tc.edit(&f.saved)
			f.writeRuntime(t)
			if profile, err := DiscoverLocalProfile(f.dir, "本机 GAM"); err == nil || profile != (Profile{}) {
				t.Fatal("invalid metadata produced a profile")
			}
			if f.requests.Load() != 0 {
				t.Fatal("invalid metadata sent the credential to an endpoint")
			}
		})
	}
}

func TestDiscoverLocalProfileRequiresMatchingLiveRuntime(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*discoveryFixture)
	}{
		{"instance changed", func(f *discoveryFixture) { f.live.InstanceID += "-new" }},
		{"pid changed", func(f *discoveryFixture) { f.live.PID++ }},
		{"start changed", func(f *discoveryFixture) { f.live.StartedAt = f.live.StartedAt.Add(time.Second) }},
		{"address changed", func(f *discoveryFixture) { f.live.LocalAPI.Address = "127.0.0.1:1" }},
		{"version changed", func(f *discoveryFixture) { f.live.Version++ }},
		{"live process stopped", func(f *discoveryFixture) { f.live.ProcessRunning = false }},
		{"live listener stopped", func(f *discoveryFixture) { f.live.LocalAPI.Listening = false }},
		{"malformed live", func(f *discoveryFixture) { f.responseBody = `{"token":"` + discoveryToken + `"` }},
		{"incomplete live", func(f *discoveryFixture) { f.responseBody = `{"version":1}` }},
		{"untrusted diagnostic", func(f *discoveryFixture) {
			f.responseCode = http.StatusForbidden
			f.responseBody = `{"code":"denied","message":"` + discoveryToken + `"}`
		}},
		{"unauthenticated", func(f *discoveryFixture) { f.responseCode = http.StatusUnauthorized; f.responseBody = discoveryToken }},
		{"redirect", func(f *discoveryFixture) { f.responseCode = http.StatusFound }},
		{"crashed runtime", func(f *discoveryFixture) { f.server.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			tc.edit(f)
			profile, err := DiscoverLocalProfile(f.dir, "本机 GAM")
			if err == nil || profile != (Profile{}) {
				t.Fatal("unverified live runtime produced a profile")
			}
			if strings.Contains(err.Error(), discoveryToken) {
				t.Fatal("discovery error exposed credential")
			}
		})
	}
}

func TestDiscoverLocalProfileRejectsMissingOrMalformedFiles(t *testing.T) {
	for _, tc := range []struct {
		name, file, contents string
		missing              bool
	}{
		{"missing metadata", connectstate.ManagementFile, "", true},
		{"malformed metadata", connectstate.ManagementFile, "not JSON", false},
		{"missing token", connectstate.TokenFile, "", true},
		{"malformed token", connectstate.TokenFile, "not a local token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			path := filepath.Join(f.dir, tc.file)
			var err error
			if tc.missing {
				err = os.Remove(path)
			} else {
				err = platform.WritePrivateFile(path, []byte(tc.contents))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := DiscoverLocalProfile(f.dir, "本机 GAM"); err == nil {
				t.Fatal("missing or malformed state produced a profile")
			}
			if f.requests.Load() != 0 {
				t.Fatal("invalid state initiated authentication")
			}
		})
	}
	if _, err := DiscoverLocalProfile(filepath.Join(t.TempDir(), "missing"), "本机 GAM"); err == nil {
		t.Fatal("missing state directory produced a profile")
	}
}

func TestDiscoverLocalProfileRejectsNonPrivateState(t *testing.T) {
	for _, target := range []string{"", connectstate.ManagementFile, connectstate.TokenFile} {
		t.Run("private "+target, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			makeNonPrivate(t, filepath.Join(f.dir, target))
			if _, err := DiscoverLocalProfile(f.dir, "本机 GAM"); err == nil {
				t.Fatal("non-private state produced a profile")
			}
			if f.requests.Load() != 0 {
				t.Fatal("non-private state initiated authentication")
			}
		})
	}
}
