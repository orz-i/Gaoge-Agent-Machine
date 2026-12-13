package machine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/volume"
	"github.com/moby/moby/client"
)

const (
	scopeTestID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	scopeTestWS = "gam-workspace-owned"
)

type scopeTestTransport func(*http.Request) (*http.Response, error)

func (f scopeTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Exercise SDK encoding without opening a listener or contacting a daemon.
func scopeTestDocker(t *testing.T, scope string, serve http.HandlerFunc) *Docker {
	t.Helper()
	c, err := client.New(client.WithHost("http://docker.invalid"), client.WithAPIVersion("1.53"),
		client.WithHTTPClient(&http.Client{Transport: scopeTestTransport(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			w.Header().Set("Content-Type", "application/json")
			r.URL.Path = strings.TrimPrefix(r.URL.Path, "/v1.53")
			serve(w, r)
			return w.Result(), nil
		})}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return &Docker{client: c, scope: scope}
}

func scopeTestMachine(scope string) container.InspectResponse {
	return container.InspectResponse{
		ID:     scopeTestID,
		State:  &container.State{Status: "running"},
		Config: &container.Config{Image: "test-image", Labels: (&Docker{scope: scope}).resourceLabels(dockerMachineLabel)},
		Mounts: []container.MountPoint{{Type: mount.TypeVolume, Name: scopeTestWS, Destination: dockerWorkspacePath}},
	}
}

func scopeTestVolume(scope string) volume.Volume {
	return volume.Volume{Name: scopeTestWS, Driver: "local", Labels: (&Docker{scope: scope}).resourceLabels(dockerWorkspaceLabel)}
}

func TestOpenScopedDocker(t *testing.T) {
	for _, scope := range []string{"", " ", " scope", "scope ", "scope\n", "-scope", "_scope", ".scope", "a/b", "a:b", "a=b", "é", strings.Repeat("s", 64)} {
		t.Run("invalid_"+scope, func(t *testing.T) {
			d, err := OpenScopedDocker("invalid-host", scope)
			if err == nil || d != nil || !strings.Contains(err.Error(), "invalid Docker scope") {
				t.Fatalf("scope %q: %v, %v", scope, d, err)
			}
		})
	}
	for _, scope := range []string{"a", "Team_01.alpha-beta", strings.Repeat("s", 63)} {
		d, err := OpenScopedDocker("unix:///var/run/docker.sock", scope)
		if err != nil {
			t.Fatal(err)
		}
		if d.scope != scope {
			t.Fatalf("scope was normalized: %q", d.scope)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if d, err := OpenScopedDocker("invalid-host", "valid"); err == nil || d != nil {
		t.Fatalf("invalid host accepted: %v, %v", d, err)
	}
}

func TestDockerScopeCreationLabels(t *testing.T) {
	for _, scope := range []string{"", "scope-A"} {
		t.Run(scope, func(t *testing.T) {
			createdWorkspace, createdMachine := false, false
			c := scopeTestMachine(scope)
			v := scopeTestVolume(scope)
			wantMachineLabels := map[string]string{dockerOwnerLabel: dockerMachineLabel}
			wantVolumeLabels := map[string]string{dockerOwnerLabel: dockerWorkspaceLabel}
			if scope != "" {
				wantMachineLabels["org.gaoge.gam.scope"] = scope
				wantVolumeLabels["org.gaoge.gam.scope"] = scope
			}
			d := scopeTestDocker(t, scope, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /volumes/create":
					var req client.VolumeCreateOptions
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Fatal(err)
					}
					if req.Driver != "local" || !strings.HasPrefix(req.Name, "gam-workspace-") || !reflect.DeepEqual(req.Labels, wantVolumeLabels) {
						t.Fatalf("workspace creation: %+v", req)
					}
					createdWorkspace = true
					writeDockerTestJSON(t, w, volume.Volume{Name: req.Name, Driver: req.Driver, Labels: req.Labels})
				case "GET /volumes/" + scopeTestWS:
					writeDockerTestJSON(t, w, v)
				case "GET /info":
					writeDockerTestJSON(t, w, policyEngineInfo())
				case "GET /images/test-image/json":
					writeDockerTestString(t, w, `{"Id":"sha256:test-image","Os":"linux","Config":{}}`)
				case "POST /containers/create":
					var req container.Config
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(req.Labels, wantMachineLabels) {
						t.Fatalf("machine labels: %v", req.Labels)
					}
					createdMachine = true
					w.WriteHeader(http.StatusCreated)
					writeDockerTestJSON(t, w, map[string]string{"Id": scopeTestID})
				case "GET /containers/" + scopeTestID + "/json":
					writeDockerTestJSON(t, w, c)
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
			})
			if _, err := d.CreateWorkspace(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Create(context.Background(), ContainerConfig{Image: "test-image", Workspace: scopeTestWS}); err != nil {
				t.Fatal(err)
			}
			if !createdWorkspace || !createdMachine {
				t.Fatal("missing creation request")
			}
		})
	}
}

// Every public machine consumer must fail before dispatching a use/delete call.
func scopeTestActions() map[string]func(context.Context, *Docker, string) error {
	return map[string]func(context.Context, *Docker, string) error{
		"inspect": func(ctx context.Context, d *Docker, id string) error { _, err := d.Inspect(ctx, id); return err },
		"start":   func(ctx context.Context, d *Docker, id string) error { return d.Start(ctx, id) },
		"stop":    func(ctx context.Context, d *Docker, id string) error { return d.Stop(ctx, id) },
		"remove":  func(ctx context.Context, d *Docker, id string) error { return d.Remove(ctx, id) },
		"run": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.Run(ctx, id, Command{Args: []string{"/bin/true"}}, Streams{})
			return err
		},
		"terminal": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.StartTerminal(ctx, id, Command{Args: []string{"/bin/true"}}, TerminalSize{Rows: 24, Cols: 80})
			return err
		},
		"desktop": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.StartDesktop(ctx, id, DesktopOptions{})
			return err
		},
		"list files": func(ctx context.Context, d *Docker, id string) error { _, err := d.List(ctx, id, "."); return err },
		"mkdir":      func(ctx context.Context, d *Docker, id string) error { return d.MkdirAll(ctx, id, "dir") },
		"remove file": func(ctx context.Context, d *Docker, id string) error {
			return d.RemoveFile(ctx, id, "file")
		},
		"upload": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.Upload(ctx, id, "file", strings.NewReader("data"))
			return err
		},
		"download": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.Download(ctx, id, "file", io.Discard)
			return err
		},
		"submit": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.SubmitOperation(ctx, id, "operation", OperationRequest{Command: Command{Args: []string{"/bin/true"}}})
			return err
		},
		"query": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.QueryOperation(ctx, id, "operation")
			return err
		},
		"cancel": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.CancelOperation(ctx, id, "operation")
			return err
		},
		"output": func(ctx context.Context, d *Docker, id string) error {
			_, err := d.ReadOperationOutput(ctx, id, "operation", "stdout", 0, 100)
			return err
		},
	}
}

func TestDockerScopeMachineOwnership(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*container.InspectResponse, *volume.Volume)
	}{
		{"foreign machine", func(c *container.InspectResponse, _ *volume.Volume) { c.Config.Labels[dockerScopeLabel] = "other" }},
		{"legacy machine", func(c *container.InspectResponse, _ *volume.Volume) { delete(c.Config.Labels, dockerScopeLabel) }},
		{"wrong machine kind", func(c *container.InspectResponse, _ *volume.Volume) {
			c.Config.Labels[dockerOwnerLabel] = dockerWorkspaceLabel
		}},
		{"no config", func(c *container.InspectResponse, _ *volume.Volume) { c.Config = nil }},
		{"different full ID", func(c *container.InspectResponse, _ *volume.Volume) { c.ID = strings.Repeat("b", 64) }},
		{"foreign workspace", func(_ *container.InspectResponse, v *volume.Volume) { v.Labels[dockerScopeLabel] = "other" }},
		{"legacy workspace", func(_ *container.InspectResponse, v *volume.Volume) { delete(v.Labels, dockerScopeLabel) }},
		{"wrong workspace kind", func(_ *container.InspectResponse, v *volume.Volume) { v.Labels[dockerOwnerLabel] = dockerMachineLabel }},
		{"different volume name", func(_ *container.InspectResponse, v *volume.Volume) { v.Name = "gam-workspace-other" }},
		{"nonlocal volume", func(_ *container.InspectResponse, v *volume.Volume) { v.Driver = "other" }},
		{"volume options", func(_ *container.InspectResponse, v *volume.Volume) {
			v.Options = map[string]string{"device": "/external"}
		}},
		{"missing workspace", func(c *container.InspectResponse, _ *volume.Volume) { c.Mounts = nil }},
		{"bind workspace", func(c *container.InspectResponse, _ *volume.Volume) { c.Mounts[0].Type = mount.TypeBind }},
		{"duplicate workspace", func(c *container.InspectResponse, _ *volume.Volume) { c.Mounts = append(c.Mounts, c.Mounts[0]) }},
		{"extra foreign volume", func(c *container.InspectResponse, _ *volume.Volume) {
			c.Mounts = append(c.Mounts, container.MountPoint{Type: mount.TypeVolume, Name: "gam-workspace-foreign", Destination: "/data"})
		}},
		{"extra bind", func(c *container.InspectResponse, _ *volume.Volume) {
			c.Mounts = append(c.Mounts, container.MountPoint{Type: mount.TypeBind, Destination: "/data"})
		}},
		{"unknown SDK mount", func(c *container.InspectResponse, _ *volume.Volume) {
			c.Mounts = append(c.Mounts, container.MountPoint{Type: mount.Type("future-mount"), Destination: "/data"})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, v := scopeTestMachine("owned"), scopeTestVolume("owned")
			tt.change(&c, &v)
			d := scopeTestDocker(t, "owned", func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /containers/" + scopeTestID + "/json":
					writeDockerTestJSON(t, w, c)
				case "GET /volumes/" + scopeTestWS:
					writeDockerTestJSON(t, w, v)
				case "GET /volumes/gam-workspace-foreign":
					foreign := scopeTestVolume("other")
					foreign.Name = "gam-workspace-foreign"
					writeDockerTestJSON(t, w, foreign)
				default:
					t.Fatalf("unauthorized dispatch: %s %s", r.Method, r.URL)
				}
			})
			for name, action := range scopeTestActions() {
				t.Run(name, func(t *testing.T) {
					if err := action(context.Background(), d, scopeTestID); !errors.Is(err, ErrUnmanagedResource) {
						t.Fatalf("ownership check: %v", err)
					}
				})
			}
		})
	}
}

func TestDockerScopeRequiresExactID(t *testing.T) {
	// A nil client proves aliases and partial IDs are refused before SDK access.
	d := &Docker{scope: "owned"}
	for _, id := range []string{"gam-machine-name", scopeTestID[:12], scopeTestID[:63], scopeTestID + "a", strings.Repeat("A", 64), " " + scopeTestID, scopeTestID + "\n"} {
		for name, action := range scopeTestActions() {
			t.Run(name+"/"+id, func(t *testing.T) {
				if err := action(context.Background(), d, id); !errors.Is(err, ErrUnmanagedResource) {
					t.Fatalf("noncanonical ID %q: %v", id, err)
				}
			})
		}
	}
}

func TestDockerMissingResources(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		status     int
	}{
		{"missing machine", "/containers/" + scopeTestID + "/json", http.StatusNotFound},
		{"missing mounted volume", "/volumes/" + scopeTestWS, http.StatusNotFound},
		{"removed after inspection", "/containers/" + scopeTestID + "/start", http.StatusNotFound},
		{"engine failure", "/containers/" + scopeTestID + "/start", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := scopeTestDocker(t, "owned", func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case tc.path:
					w.WriteHeader(tc.status)
					writeDockerTestString(t, w, `{"message":"daemon error"}`)
				case "/containers/" + scopeTestID + "/json":
					writeDockerTestJSON(t, w, scopeTestMachine("owned"))
				case "/volumes/" + scopeTestWS:
					writeDockerTestJSON(t, w, scopeTestVolume("owned"))
				default:
					t.Fatalf("unexpected request: %s", r.URL)
				}
			})
			err := d.Start(t.Context(), scopeTestID)
			if err == nil || errors.Is(err, os.ErrNotExist) != (tc.status == http.StatusNotFound) {
				t.Fatalf("Docker HTTP %d returned %v", tc.status, err)
			}
		})
	}
}

func TestDockerScopeWorkspaceOwnership(t *testing.T) {
	for _, scope := range []string{"other", "", "Owned"} {
		t.Run(scope, func(t *testing.T) {
			d := scopeTestDocker(t, "owned", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/volumes/"+scopeTestWS {
					t.Fatalf("unauthorized dispatch: %s %s", r.Method, r.URL)
				}
				writeDockerTestJSON(t, w, scopeTestVolume(scope))
			})
			if err := d.RemoveWorkspace(context.Background(), scopeTestWS); !errors.Is(err, ErrUnmanagedResource) {
				t.Fatalf("remove foreign workspace: %v", err)
			}
			if info, err := d.Create(context.Background(), ContainerConfig{Image: "test", Workspace: scopeTestWS}); !errors.Is(err, ErrUnmanagedResource) || info.ID != "" {
				t.Fatalf("consume foreign workspace: %+v %v", info, err)
			}
		})
	}
}

func TestDockerScopeOwnedUseAndLegacyCompatibility(t *testing.T) {
	for _, scope := range []string{"owned", ""} {
		t.Run(scope, func(t *testing.T) {
			id := scopeTestID
			if scope == "" {
				id = "legacy-alias"
			}
			used := 0
			d := scopeTestDocker(t, scope, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /containers/" + id + "/json":
					c := scopeTestMachine("owned")
					c.Mounts = append(c.Mounts, container.MountPoint{Type: mount.TypeTmpfs, Destination: "/tmp"})
					writeDockerTestJSON(t, w, c)
				case "GET /volumes/" + scopeTestWS:
					if scope == "" {
						t.Fatal("legacy machine behavior changed: inspected its volume")
					}
					writeDockerTestJSON(t, w, scopeTestVolume("owned"))
				case "POST /containers/" + scopeTestID + "/start", "POST /containers/" + scopeTestID + "/stop", "DELETE /containers/" + scopeTestID:
					used++
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
			})
			if _, err := d.Inspect(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			for _, action := range []func(context.Context, string) error{d.Start, d.Stop, d.Remove} {
				if err := action(context.Background(), id); err != nil {
					t.Fatal(err)
				}
			}
			if used != 3 {
				t.Fatalf("dispatched %d lifecycle calls", used)
			}
		})
	}
}

func TestDockerScopeListings(t *testing.T) {
	ctx := context.Background()
	var unscoped Docker
	if _, err := unscoped.ListMachines(ctx); err == nil {
		t.Fatal("unscoped machine listing allowed")
	}
	if _, err := unscoped.ListWorkspaces(ctx); err == nil {
		t.Fatal("unscoped workspace listing allowed")
	}
	const changedID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const badVolumeID = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	inspected := make(map[string]bool)
	d := scopeTestDocker(t, "owned", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Fatalf("listing mutated resource: %s %s", r.Method, r.URL)
		}
		inspected[r.URL.Path] = true
		switch r.URL.Path {
		case "/containers/json", "/volumes":
			kind := dockerWorkspaceLabel
			if r.URL.Path == "/containers/json" {
				kind = dockerMachineLabel
				if r.URL.Query().Get("all") != "1" {
					t.Fatal("stopped machines omitted")
				}
			}
			var filters client.Filters
			if err := json.Unmarshal([]byte(r.URL.Query().Get("filters")), &filters); err != nil {
				t.Fatal(err)
			}
			want := make(client.Filters).Add("label", dockerOwnerLabel+"="+kind, dockerScopeLabel+"=owned")
			if !reflect.DeepEqual(filters, want) {
				t.Fatalf("list filters: %v, want %v", filters, want)
			}
			if kind == dockerMachineLabel {
				writeDockerTestJSON(t, w, []container.Summary{
					{ID: scopeTestID, Labels: (&Docker{scope: "owned"}).resourceLabels(kind)},
					{ID: changedID, Labels: (&Docker{scope: "owned"}).resourceLabels(kind)},
					{ID: badVolumeID, Labels: (&Docker{scope: "owned"}).resourceLabels(kind)},
					{ID: "alias", Labels: (&Docker{scope: "owned"}).resourceLabels(kind)},
					{ID: "foreign", Labels: (&Docker{scope: "other"}).resourceLabels(kind)},
					{ID: "legacy", Labels: (&Docker{}).resourceLabels(kind)},
					{ID: "external"},
				})
			} else {
				own, changed, driver, external := scopeTestVolume("owned"), scopeTestVolume("owned"), scopeTestVolume("owned"), scopeTestVolume("other")
				changed.Name, driver.Name, external.Name = "gam-workspace-changed", "gam-workspace-driver", "gam-workspace-external"
				legacy := scopeTestVolume("")
				legacy.Name = "gam-workspace-legacy"
				writeDockerTestJSON(t, w, volume.ListResponse{Volumes: []volume.Volume{own, changed, driver, external, legacy, {Name: "external"}}})
			}
		case "/containers/" + scopeTestID + "/json":
			writeDockerTestJSON(t, w, scopeTestMachine("owned"))
		case "/containers/" + changedID + "/json":
			c := scopeTestMachine("other")
			c.ID = changedID
			writeDockerTestJSON(t, w, c)
		case "/containers/" + badVolumeID + "/json":
			c := scopeTestMachine("owned")
			c.ID, c.Mounts[0].Name = badVolumeID, "gam-workspace-changed"
			writeDockerTestJSON(t, w, c)
		case "/volumes/" + scopeTestWS:
			writeDockerTestJSON(t, w, scopeTestVolume("owned"))
		case "/volumes/gam-workspace-changed", "/volumes/gam-workspace-driver":
			v := scopeTestVolume("other")
			v.Name = strings.TrimPrefix(r.URL.Path, "/volumes/")
			if v.Name == "gam-workspace-driver" {
				v.Labels[dockerScopeLabel], v.Driver = "owned", "external"
			}
			writeDockerTestJSON(t, w, v)
		default:
			t.Fatalf("inspected outside filtered candidates: %s", r.URL)
		}
	})
	machines, err := d.ListMachines(ctx)
	if err != nil || len(machines) != 1 || machines[0].ID != scopeTestID || machines[0].Workspace != scopeTestWS {
		t.Fatalf("machine list: %+v %v", machines, err)
	}
	workspaces, err := d.ListWorkspaces(ctx)
	if err != nil || !reflect.DeepEqual(workspaces, []string{scopeTestWS}) {
		t.Fatalf("workspace list: %v %v", workspaces, err)
	}
	for _, path := range []string{"/containers/" + changedID + "/json", "/containers/" + badVolumeID + "/json", "/volumes/gam-workspace-changed", "/volumes/gam-workspace-driver"} {
		if !inspected[path] {
			t.Errorf("candidate not verified: %s", path)
		}
	}
}

func TestDockerScopeListingErrors(t *testing.T) {
	for _, machines := range []bool{false, true} {
		for _, inspectError := range []bool{false, true} {
			t.Run(strings.Join([]string{map[bool]string{false: "volumes", true: "machines"}[machines], map[bool]string{false: "list", true: "inspect"}[inspectError]}, "/"), func(t *testing.T) {
				d := scopeTestDocker(t, "owned", func(w http.ResponseWriter, r *http.Request) {
					if inspectError && r.URL.Path == "/containers/json" {
						writeDockerTestJSON(t, w, []container.Summary{{ID: scopeTestID, Labels: (&Docker{scope: "owned"}).resourceLabels(dockerMachineLabel)}})
						return
					}
					if inspectError && r.URL.Path == "/volumes" {
						writeDockerTestJSON(t, w, volume.ListResponse{Volumes: []volume.Volume{scopeTestVolume("owned")}})
						return
					}
					http.Error(w, `{"message":"unavailable"}`, http.StatusInternalServerError)
				})
				if machines {
					if items, err := d.ListMachines(context.Background()); err == nil || items != nil {
						t.Fatalf("machine error swallowed: %+v %v", items, err)
					}
				} else if items, err := d.ListWorkspaces(context.Background()); err == nil || items != nil {
					t.Fatalf("volume error swallowed: %+v %v", items, err)
				}
			})
		}
	}
}
