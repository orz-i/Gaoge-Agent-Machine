package tunnel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func TestTunnelURLPolicy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		url, path, want string
		insecure        bool
	}{
		{url: "https://example.com/", path: "/api/v1/machines/tunnel/connect", want: "wss://example.com/api/v1/machines/tunnel/connect"},
		{url: "http://127.0.0.1:8080", path: "/connect", want: "ws://127.0.0.1:8080/connect"},
		{url: "http://[::1]:8080", path: "/connect", want: "ws://[::1]:8080/connect"},
		{url: "http://192.0.2.1", path: "/connect", insecure: true, want: "ws://192.0.2.1/connect"},
		{url: "http://localhost", path: "/connect"},
		{url: "http://127.0.0.1.example.com", path: "/connect"},
		{url: "http://192.0.2.1", path: "/connect"},
		{url: "https://user:secret@example.com", path: "/connect"},
		{url: "https://example.com/path", path: "/connect"},
		{url: "https://example.com?query=x", path: "/connect"},
		{url: "https://example.com#fragment", path: "/connect"},
		{url: "ftp://example.com", path: "/connect", insecure: true},
		{url: "https://example.com", path: "https://evil.example/connect"},
		{url: "https://example.com", path: "//evil.example/connect"},
		{url: "https://example.com", path: "/connect?token=secret"},
	} {
		c := Credentials{ServerURL: tc.url, NodePublicID: "machnode_test", TunnelToken: "secret", TunnelPath: tc.path}
		got, err := c.websocketURL(tc.insecure)
		if tc.want == "" {
			if err == nil {
				t.Errorf("unsafe URL accepted: %s %s", tc.url, tc.path)
			}
		} else if err != nil || got != tc.want {
			t.Errorf("websocketURL(%s): %s, %v; want %s", tc.url, got, err, tc.want)
		}
	}
}

func TestCredentialsArePrivateAndAtomicallyReplaced(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "nested", "credentials.json")
	c := Credentials{ServerURL: "https://example.com", NodePublicID: "machnode_test", TunnelToken: "secret", TunnelPath: "/connect"}
	for _, token := range []string{"first-secret", "second-secret"} {
		c.TunnelToken = token
		if err := SaveCredentials(file, c); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := platform.CheckPrivateFile(f); err != nil {
			t.Error(err)
		}
		info, err := f.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Errorf("credentials permissions = %o", info.Mode().Perm())
		}
		data, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil || len(fields) != 4 || fields["serverURL"] == nil || fields["nodePublicID"] == nil || fields["tunnelToken"] == nil || fields["tunnelPath"] == nil {
			t.Fatalf("wrong persisted credential keys: %s %v", data, err)
		}
		got, err := LoadCredentials(file)
		if err != nil || !reflect.DeepEqual(got, c) {
			t.Fatalf("credentials round trip: %+v %v", got, err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil || len(entries) != 1 {
		t.Fatalf("temporary credential file leaked: %v %v", entries, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(file, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCredentials(file); err == nil {
			t.Fatal("public credentials accepted")
		}
	}
}

func TestPairWithCapabilitiesEnvironment(t *testing.T) {
	t.Parallel()
	for _, report := range []bool{false, true} {
		name := "without environment"
		capabilities := Capabilities{
			Backends: []string{"local"},
			Machines: []PairingMachine{{ID: "local", Backend: "local", State: "running", Terminal: true}},
		}
		if report {
			name = "with environment"
			capabilities.OS, capabilities.Arch, capabilities.DefaultShell = "windows", "arm64", "cmd.exe"
			capabilities.Machines[0].OS = capabilities.OS
			capabilities.Machines[0].Arch = capabilities.Arch
			capabilities.Machines[0].DefaultShell = capabilities.DefaultShell
		}
		t.Run(name, func(t *testing.T) {
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != pairingPath {
					t.Error("incorrect pairing route or method")
				}
				var request map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				if string(request["operationRevision"]) != "2" {
					t.Error("pairing did not advertise revision 2")
				}
				var machines []map[string]json.RawMessage
				if err := json.Unmarshal(request["machines"], &machines); err != nil || len(machines) != 1 {
					t.Errorf("pairing machine list: count=%d error=%v", len(machines), err)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				for _, object := range []map[string]json.RawMessage{request, machines[0]} {
					for key, want := range map[string]string{"os": capabilities.OS, "arch": capabilities.Arch, "defaultShell": capabilities.DefaultShell} {
						raw, present := object[key]
						if want == "" {
							if present {
								t.Errorf("empty pairing %s must be omitted", key)
							}
							continue
						}
						var got string
						if err := json.Unmarshal(raw, &got); err != nil || got != want {
							t.Errorf("pairing %s = %q, want %q (error=%v)", key, got, want, err)
						}
					}
				}
				if _, err := io.WriteString(w, `{"data":{"nodePublicID":"machnode_test","tunnelToken":"tunnel-secret","tunnelPath":"/connect"}}`); err != nil {
					t.Error(err)
				}
			}))
			defer hub.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			credentials, err := PairWithCapabilities(ctx, hub.URL, "pair-secret", "test PC", false, capabilities)
			if err != nil || credentials.NodePublicID != "machnode_test" {
				t.Fatalf("pairing failed: %v", err)
			}
		})
	}
}

func TestPairingRejectsErrorsRedirectsAndMalformedEnvelopes(t *testing.T) {
	t.Parallel()
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer target.Close()
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"server error", `{"data":{"tunnelToken":"do-not-log-secret"}}`, 500},
		{"missing data envelope", `{"nodePublicID":"id","tunnelToken":"do-not-log-secret","tunnelPath":"/connect"}`, 200},
		{"malformed JSON", `{"data":`, 200},
		{"extra JSON", `{"data":{}} {}`, 200},
		{"oversize", strings.Repeat("x", 65537), 200},
		{"redirect", ``, 307},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", target.URL)
				w.WriteHeader(tc.status)
				if _, err := io.WriteString(w, tc.body); err != nil && len(tc.body) <= 65536 {
					t.Errorf("write pairing fixture: %v", err)
				}
			}))
			defer hub.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := PairWithCapabilities(ctx, hub.URL, "pair-secret", "", false, Capabilities{OS: runtime.GOOS, Arch: runtime.GOARCH, DefaultShell: "test-shell"})
			if err == nil || strings.Contains(err.Error(), "do-not-log-secret") || strings.Contains(err.Error(), "pair-secret") {
				t.Fatalf("pair error: %v", err)
			}
		})
	}
	if redirected.Load() {
		t.Fatal("pairing followed a redirect with its one-time token")
	}
}
