package machine

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/client"
)

func TestDockerAPIVersionNegotiation(t *testing.T) {
	for _, pin := range []string{"", "1.52"} {
		t.Run("pin="+pin, func(t *testing.T) {
			t.Setenv("DOCKER_API_VERSION", pin)
			t.Setenv("DOCKER_TLS_VERIFY", "")
			t.Setenv("DOCKER_CERT_PATH", "")
			var pings atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/_ping" {
					pings.Add(1)
					w.Header().Set("API-Version", "1.53")
					return
				}
				version := pin
				if version == "" {
					version = "1.53"
				}
				if r.URL.Path != "/v"+version+"/info" {
					t.Errorf("unexpected negotiated request: %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				writeDockerTestJSON(t, w, policyEngineInfo())
			}))
			defer server.Close()
			d, err := OpenDocker(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer closeDockerTest(t, d)
			if _, err := d.client.Info(context.Background(), client.InfoOptions{}); err != nil {
				t.Fatal(err)
			}
			wantPings := int32(0)
			if pin == "" {
				wantPings = 1
			}
			if pings.Load() != wantPings {
				t.Fatalf("negotiation pings: %d, want %d", pings.Load(), wantPings)
			}
		})
	}
}

func TestPrepareContainerExecKeepsStdinBoundedAtOperationLimit(t *testing.T) {
	_, input, err := prepareContainerExec(Command{Args: []string{"/bin/cat"}}, &syntheticReader{remaining: MaxOperationInput + 1})
	if !errors.Is(err, ErrUploadLimit) || input != nil {
		t.Fatalf("oversized command stdin = %d bytes, %v; want bounded error", len(input), err)
	}
}

func TestDockerExecAttachFailureIsNotReplayed(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		name := "run"
		if terminal {
			name = "terminal"
		}
		t.Run(name, func(t *testing.T) {
			cause := errors.New("attach dial failed")
			var creates, attaches atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch strings.TrimPrefix(r.URL.Path, "/v1.53") {
				case "/containers/" + scopeTestID + "/json":
					c := scopeTestMachine("")
					c.Config.Labels[guestCapabilityLabel] = "1"
					writeDockerTestJSON(t, w, c)
				case "/containers/" + scopeTestID + "/exec":
					creates.Add(1)
					writeDockerTestJSON(t, w, map[string]string{"Id": "exec-once"})
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			c, err := client.New(client.WithHost(server.URL), client.WithAPIVersion("1.53"),
				client.WithDialContext(func(ctx context.Context, network, address string) (net.Conn, error) {
					if creates.Load() != 0 {
						attaches.Add(1)
						return nil, cause
					}
					return (&net.Dialer{}).DialContext(ctx, network, address)
				}))
			if err != nil {
				t.Fatal(err)
			}
			defer closeDockerTest(t, c)
			d := &Docker{client: c}
			command := Command{Args: []string{"/bin/true"}}
			if terminal {
				var session *ContainerTerminal
				session, err = d.StartTerminal(context.Background(), scopeTestID, command, TerminalSize{Rows: 24, Cols: 80})
				if session != nil {
					t.Fatal("returned a session after failed attach")
				}
			} else {
				var result ContainerResult
				result, err = d.Run(context.Background(), scopeTestID, command, Streams{})
				if result.ID != "exec-once" || result.ExitCode != nil {
					t.Fatalf("lost uncertain exec identity: %+v", result)
				}
			}
			if !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, cause) {
				t.Fatalf("lost unknown outcome or transport cause: %v", err)
			}
			if creates.Load() != 1 || attaches.Load() != 1 {
				t.Fatalf("replayed uncertain exec: creates=%d attaches=%d", creates.Load(), attaches.Load())
			}
		})
	}
}
