package machine

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Match exactly the optional pair consumed by the admitting service.
type strictGuestBackend interface {
	DiscoverGuestDesktops(context.Context, string) (v1.DesktopDiscovery, string, string, string, error)
	StartStrictGuestDesktop(context.Context, StrictDesktopOptions, string) (*StrictDesktopSession, v1.DesktopSession, error)
}

var (
	_ strictGuestBackend = (*Docker)(nil)
	_ strictGuestBackend = (*WSLC)(nil)
)

func TestGuestDesktopWSLCNeedsRuntimeEvidence(t *testing.T) {
	var w WSLC // Any attempt to start a helper would use an absent runner.
	d, image, version, instance, err := w.DiscoverGuestDesktops(t.Context(), scopeTestID)
	if err != nil || d.Validate() != nil || len(d.Capabilities) != 0 || image != "" || version != "" || instance != "" {
		t.Fatalf("WSLC published unsupported evidence: %+v %v", d, err)
	}
	d.Capabilities = append(d.Capabilities, guestProfile(guestTkEditor))
	opts := guestOptions(scopeTestID, d, guestTkEditor)
	if s, _, err := w.StartStrictGuestDesktop(t.Context(), opts, "forged"); s != nil || !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("WSLC trusted a forged offer: %v", err)
	}
}

const guestImageID = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type guestEngine struct {
	container.InspectResponse
	volume   volume.Volume
	imageID  string
	worker   string
	changes  []container.FilesystemChange
	missing  string
	statHits int
}

func newGuestEngine(t *testing.T) (*Docker, *guestEngine) {
	t.Helper()
	const scope = "strict-test"
	c := scopeTestMachine(scope)
	c.Platform = "linux"
	c.State = &container.State{Running: true, Status: "running", StartedAt: "2026-12-14T03:52:54.651245Z", Pid: 23}
	c.Config.Labels[guestCapabilityLabel] = "1"
	c.Config.Labels[desktopCapabilityLabel] = "1"
	c.Config.Labels[guestWorkerLabel] = desktopGuestWorkerVersion
	c.Config.Image, c.Image, c.Config.User, c.Config.WorkingDir = guestImageID, guestImageID, "0:0", dockerWorkspacePath
	c.Config.Entrypoint, c.Config.Cmd = []string{"/bin/sh", "-c"}, []string{"exec sleep infinity"}
	c.Config.Healthcheck = &container.HealthConfig{Test: []string{"NONE"}}
	c.NetworkSettings = &container.NetworkSettings{SandboxID: "private", Networks: map[string]*network.EndpointSettings{"none": {}}}
	c.Mounts[0].Driver, c.Mounts[0].RW = "local", true
	c.Mounts = append(c.Mounts, container.MountPoint{Type: mount.TypeTmpfs, Destination: "/tmp"})
	c.HostConfig = containerHostConfig(ContainerConfig{Workspace: scopeTestWS, NetworkMode: "none", TmpfsSize: defaultTmpfsSize})
	c.HostConfig.Runtime = "runc"
	e := &guestEngine{InspectResponse: c, volume: scopeTestVolume(scope), imageID: guestImageID, worker: desktopGuestWorkerVersion}
	d := scopeTestDocker(t, scope, func(w http.ResponseWriter, r *http.Request) { e.serve(t, w, r) })
	return d, e
}

func (e *guestEngine) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	switch r.Method + " " + r.URL.Path {
	case "GET /containers/" + scopeTestID + "/json":
		writeDockerTestJSON(t, w, e.InspectResponse)
	case "GET /volumes/" + scopeTestWS:
		writeDockerTestJSON(t, w, e.volume)
	case "GET /images/" + guestImageID + "/json":
		cfg := &container.Config{Labels: map[string]string{guestCapabilityLabel: "1", desktopCapabilityLabel: "1", guestWorkerLabel: e.worker}}
		writeDockerTestJSON(t, w, map[string]any{"Id": e.imageID, "Os": "linux", "Config": cfg})
	case "GET /containers/" + scopeTestID + "/changes":
		writeDockerTestJSON(t, w, e.changes)
	case "HEAD /containers/" + scopeTestID + "/archive":
		e.statHits++
		if r.URL.Query().Get("path") == e.missing {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString([]byte(`{"size":4096,"mode":365}`)))
	default:
		t.Errorf("discovery or rejected admission executed an unexpected operation: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func TestGuestDesktopDiscoveryProof(t *testing.T) {
	d, e := newGuestEngine(t)
	offers, image, version, instance, err := d.DiscoverGuestDesktops(t.Context(), scopeTestID)
	if err != nil || offers.Validate() != nil || len(offers.Capabilities) != 2 || image != e.Image || version != desktopGuestWorkerVersion || instance == "" || e.statHits == 0 {
		t.Fatalf("missing evidence %q %q %q %v", image, version, instance, err)
	}
	for _, app := range []string{"gam.fixture.editor", "org.python.idle"} {
		opts := guestOptions(scopeTestID, offers, app)
		if err := offers.Match(opts.Request); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"insert", "pageup", "pagedown", "f5"} {
			opts.Request.Require.Actions = []v1.DesktopActionSpec{{Kind: "key", Key: key}}
			if !errors.Is(offers.Match(opts.Request), v1.ErrCapabilityUnavailable) {
				t.Fatalf("unsupported key %q advertised", key)
			}
		}
	}
	for _, app := range []string{"gam.fixture.editor.plus", "org.Python.idle"} {
		forged := emptyGuestDiscovery()
		forged.Capabilities = append(forged.Capabilities, guestProfile(app))
		opts := guestOptions(scopeTestID, forged, app)
		if s, _, err := d.StartStrictGuestDesktop(t.Context(), opts, instance); s != nil || !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Fatalf("trusted forged %q: %v", app, err)
		}
	}
	e.State.StartedAt = "2026-12-14T03:52:54.651246Z"
	if s, _, err := d.StartStrictGuestDesktop(t.Context(), guestOptions(scopeTestID, offers, guestTkEditor), instance); s != nil || !errors.Is(err, ErrDesktopEvidenceLost) {
		t.Fatalf("missed a restart with a reused PID: %v", err)
	}
}

func TestGuestDesktopAdmissionRejectsInvalidOrChangedEvidence(t *testing.T) {
	for name, change := range map[string]func(*StrictDesktopOptions){
		"missing reauthorization": func(opts *StrictDesktopOptions) { opts.Reauthorize = nil },
		"missing instance":        func(*StrictDesktopOptions) {},
		"missing session ID":      func(opts *StrictDesktopOptions) { opts.Info.ID = "" },
		"wrong session kind":      func(opts *StrictDesktopOptions) { opts.Info.Kind = "browser" },
		"expired session": func(opts *StrictDesktopOptions) {
			opts.Info.ExpiresAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
		},
		"reauthorization denied": func(opts *StrictDesktopOptions) {
			opts.Reauthorize = func(context.Context) error { return errors.New("policy revoked") }
		},
		"invalid machine ID": func(opts *StrictDesktopOptions) { opts.Info.MachineID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := newGuestEngine(t)
			offers, _, _, instance, err := d.DiscoverGuestDesktops(t.Context(), scopeTestID)
			if err != nil {
				t.Fatal(err)
			}
			opts := guestOptions(scopeTestID, offers, guestTkEditor)
			change(&opts)
			if name == "missing instance" {
				instance = ""
			}
			if driver, _, err := d.StartStrictGuestDesktop(t.Context(), opts, instance); driver != nil || err == nil {
				t.Fatalf("invalid admission started a guest: %v", err)
			}
		})
	}

	t.Run("replaced instance", func(t *testing.T) {
		d, _ := newGuestEngine(t)
		offers, _, _, _, err := d.DiscoverGuestDesktops(t.Context(), scopeTestID)
		if err != nil {
			t.Fatal(err)
		}
		opts := guestOptions(scopeTestID, offers, guestTkEditor)
		if driver, _, err := d.StartStrictGuestDesktop(t.Context(), opts, "replaced-instance"); driver != nil || !errors.Is(err, ErrDesktopEvidenceLost) {
			t.Fatalf("replaced instance was accepted: %v", err)
		}
	})

	t.Run("worker changed after discovery", func(t *testing.T) {
		d, engine := newGuestEngine(t)
		offers, _, _, instance, err := d.DiscoverGuestDesktops(t.Context(), scopeTestID)
		if err != nil {
			t.Fatal(err)
		}
		opts := guestOptions(scopeTestID, offers, guestTkEditor)
		engine.worker = "xvfb-next"
		if driver, _, err := d.StartStrictGuestDesktop(t.Context(), opts, instance); driver != nil || !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Fatalf("changed worker was admitted: %v", err)
		}
	})
}

func TestGuestDesktopDiscoveryRejectsUnsafeContainer(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*guestEngine)
	}{
		{"different container", func(e *guestEngine) { e.ID = strings.Repeat("c", 64) }},
		{"foreign workspace", func(e *guestEngine) { e.volume.Labels[dockerScopeLabel] = "unowned" }},
		{"local bind volume", func(e *guestEngine) { e.volume.Options = map[string]string{"o": "bind"} }},
		{"runtime absent", func(e *guestEngine) { e.HostConfig = nil }},
		{"missing sandbox", func(e *guestEngine) { e.NetworkSettings = nil }},
		{"active bridge", func(e *guestEngine) { e.NetworkSettings.Networks["bridge"] = &network.EndpointSettings{} }},
		{"network", func(e *guestEngine) { e.HostConfig.NetworkMode = "host" }},
		{"PID sharing", func(e *guestEngine) { e.HostConfig.PidMode = "host" }},
		{"IPC sharing", func(e *guestEngine) { e.HostConfig.IpcMode = "host" }},
		{"cgroups", func(e *guestEngine) { e.HostConfig.CgroupnsMode = "host" }},
		{"paused", func(e *guestEngine) { e.State.Paused = true }},
		{"restart", func(e *guestEngine) { e.State.Restarting = true }},
		{"missing run", func(e *guestEngine) { e.State.StartedAt = "" }},
		{"privileged", func(e *guestEngine) { e.HostConfig.Privileged = true }},
		{"capability override", func(e *guestEngine) { e.HostConfig.CapAdd = []string{"SYS_ADMIN"} }},
		{"security missing", func(e *guestEngine) { e.HostConfig.SecurityOpt = nil }},
		{"input", func(e *guestEngine) { e.HostConfig.Devices = []container.DeviceMapping{{PathOnHost: "/dev/input"}} }},
		{"GPU", func(e *guestEngine) { e.HostConfig.DeviceRequests = []container.DeviceRequest{{Driver: "gpu"}} }},
		{"bind", func(e *guestEngine) { e.HostConfig.Binds = []string{"/tmp/.X11-unix:/tmp/.X11-unix"} }},
		{"shared tmp", func(e *guestEngine) { e.HostConfig.Tmpfs = nil }},
		{"mount mismatch", func(e *guestEngine) { e.HostConfig.Mounts[0].Source = "gam-workspace-other" }},
		{"extra mount", func(e *guestEngine) {
			e.Mounts = append(e.Mounts, container.MountPoint{Type: mount.TypeTmpfs, Destination: "/run"})
		}},
		{"volume declaration", func(e *guestEngine) { e.Config.Volumes = map[string]struct{}{"/mnt/wslg": {}} }},
		{"display", func(e *guestEngine) { e.Config.Env = []string{"DISPLAY=:0"} }},
		{"clipboard", func(e *guestEngine) { e.Config.Env = []string{"WAYLAND_DISPLAY=wayland-0"} }},
		{"audio", func(e *guestEngine) { e.Config.Env = []string{"PULSE_SERVER=unix:/audio"} }},
		{"notifications", func(e *guestEngine) { e.Config.Env = []string{"DBUS_SESSION_BUS_ADDRESS=unix:/bus"} }},
		{"image tag", func(e *guestEngine) { e.Config.Image = "desktop:latest" }},
		{"image substitution", func(e *guestEngine) { e.imageID = "sha256:" + strings.Repeat("a", 64) }},
		{"labels only", func(e *guestEngine) { e.missing = "/usr/lib/python3.11/idlelib/editor.py" }},
		{"missing save path", func(e *guestEngine) { e.missing = "/usr/lib/python3.11/idlelib/iomenu.py" }},
		{"no window ownership", func(e *guestEngine) { e.missing = "/usr/lib/python3/dist-packages/Xlib/ext/res.py" }},
		{"worker mismatch", func(e *guestEngine) { e.worker = "xvfb-next" }},
		{"replaced executable", func(e *guestEngine) { e.changes = []container.FilesystemChange{{Path: guestCLI}} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, e := newGuestEngine(t)
			tt.change(e)
			offers, image, version, instance, err := d.DiscoverGuestDesktops(t.Context(), scopeTestID)
			if err != nil && !errors.Is(err, ErrUnmanagedResource) {
				t.Fatal(err)
			}
			if offers.Validate() != nil || len(offers.Capabilities) != 0 || image != "" || version != "" || instance != "" {
				t.Fatal("published a desktop without isolation evidence")
			}
		})
	}
}
