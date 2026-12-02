package machine

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/system"
	"github.com/moby/moby/client"
)

func TestContainerConfigDefaults(t *testing.T) {
	cfg, err := normalizeContainerConfig(ContainerConfig{Image: "test:latest", Workspace: "gam-workspace-test"})
	if err != nil {
		t.Fatal(err)
	}
	want := ContainerConfig{
		Image: "test:latest", Workspace: "gam-workspace-test", NanoCPUs: 1_000_000_000,
		Memory: 512 << 20, PidsLimit: 128, NetworkMode: "none", TmpfsSize: 64 << 20, ShmSize: 64 << 20,
	}
	if cfg != want {
		t.Fatalf("defaults: %+v, want %+v", cfg, want)
	}
	again, err := normalizeContainerConfig(cfg)
	if err != nil || again != cfg {
		t.Fatalf("normalization is not idempotent: %+v %v", again, err)
	}
	cfg, err = normalizeContainerConfig(ContainerConfig{Image: "test", Memory: 6 << 20})
	if err != nil || cfg.TmpfsSize != cfg.Memory/4 || cfg.ShmSize != cfg.Memory/4 {
		t.Fatalf("small-memory defaults: %+v %v", cfg, err)
	}
}

func TestDockerPolicyUnmanagedWorkspace(t *testing.T) {
	var d Docker
	_, err := d.Create(context.Background(), ContainerConfig{Image: "test", Workspace: "not-a-gam-volume"})
	if !errors.Is(err, ErrUnmanagedResource) {
		t.Fatalf("unmanaged workspace: %v", err)
	}
}

func TestContainerConfigValidation(t *testing.T) {
	tests := []struct {
		name  string
		set   func(*ContainerConfig)
		field string
	}{
		{"missing image", func(c *ContainerConfig) { c.Image = " \t" }, "image"},
		{"negative CPU", func(c *ContainerConfig) { c.NanoCPUs = -1 }, "NanoCPUs"},
		{"tiny CPU", func(c *ContainerConfig) { c.NanoCPUs = 9_999_999 }, "NanoCPUs"},
		{"overflow CPU", func(c *ContainerConfig) { c.NanoCPUs = math.MaxInt64 }, "NanoCPUs"},
		{"negative memory", func(c *ContainerConfig) { c.Memory = -1 }, "Memory"},
		{"tiny memory", func(c *ContainerConfig) { c.Memory = 6<<20 - 1 }, "Memory"},
		{"unlimited PIDs", func(c *ContainerConfig) { c.PidsLimit = -1 }, "PidsLimit"},
		{"negative tmpfs", func(c *ContainerConfig) { c.TmpfsSize = -1 }, "TmpfsSize"},
		{"tiny tmpfs", func(c *ContainerConfig) { c.TmpfsSize = 4095 }, "TmpfsSize"},
		{"negative shm", func(c *ContainerConfig) { c.ShmSize = -1 }, "ShmSize"},
		{"tiny shm", func(c *ContainerConfig) { c.ShmSize = 4095 }, "ShmSize"},
		{"oversized shm", func(c *ContainerConfig) { c.ShmSize = math.MaxInt64 }, "ShmSize"},
		{"oversized tmpfs", func(c *ContainerConfig) { c.TmpfsSize = math.MaxInt64 }, "TmpfsSize"},
		{"combined tmpfs", func(c *ContainerConfig) { c.Memory = 64 << 20; c.TmpfsSize = 48 << 20; c.ShmSize = 32 << 20 }, "TmpfsSize"},
	}
	for _, mode := range []string{"host", "default", "container:other", "custom", "NONE", " bridge"} {
		tests = append(tests, struct {
			name  string
			set   func(*ContainerConfig)
			field string
		}{"network " + mode, func(c *ContainerConfig) { c.NetworkMode = mode }, "NetworkMode"})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := ContainerConfig{Image: "test:latest"}
			tt.set(&cfg)
			// A nil client proves invalid input is rejected before any SDK call.
			var d Docker
			info, err := d.Create(context.Background(), cfg)
			if err == nil || !strings.Contains(err.Error(), tt.field) || info.ID != "" {
				t.Fatalf("invalid config: %+v %v", info, err)
			}
		})
	}
	for _, cfg := range []ContainerConfig{
		{Image: "test", NanoCPUs: 10_000_000, PidsLimit: 1, Memory: 6 << 20, TmpfsSize: 4096, ShmSize: 4096},
		{Image: "test", NetworkMode: "bridge", TmpfsSize: 256 << 20, ShmSize: 256 << 20},
	} {
		if _, err := normalizeContainerConfig(cfg); err != nil {
			t.Fatalf("valid config %+v: %v", cfg, err)
		}
	}
}

func policyEngineInfo() system.Info {
	return system.Info{OSType: "linux", NCPU: 4, MemoryLimit: true, SwapLimit: true, CPUCfsPeriod: true, CPUCfsQuota: true, PidsLimit: true}
}

func TestDockerResourceSupport(t *testing.T) {
	cfg, err := normalizeContainerConfig(ContainerConfig{Image: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		set  func(*system.Info)
	}{
		{"OS", func(i *system.Info) { i.OSType = "windows" }},
		{"memory", func(i *system.Info) { i.MemoryLimit = false }},
		{"swap", func(i *system.Info) { i.SwapLimit = false }},
		{"CPU period", func(i *system.Info) { i.CPUCfsPeriod = false }},
		{"CPU quota", func(i *system.Info) { i.CPUCfsQuota = false }},
		{"PIDs", func(i *system.Info) { i.PidsLimit = false }},
		{"CPU capacity", func(i *system.Info) { i.NCPU = 0 }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			info := policyEngineInfo()
			tt.set(&info)
			if err := validateDockerResources(info, cfg); err == nil {
				t.Fatal("unsupported Engine accepted")
			}
		})
	}
	for _, cpu := range []int64{4_000_000_001, 5_000_000_000} {
		cfg.NanoCPUs = cpu
		if err := validateDockerResources(policyEngineInfo(), cfg); err == nil {
			t.Fatalf("CPU above Engine capacity accepted: %d", cpu)
		}
	}
	cfg.NanoCPUs = 4_000_000_000
	if err := validateDockerResources(policyEngineInfo(), cfg); err != nil {
		t.Fatal(err)
	}
}

func assertDockerHostPolicy(t *testing.T, h *container.HostConfig, cfg ContainerConfig) {
	t.Helper()
	if h == nil {
		t.Fatal("missing host config")
	}
	if h.NanoCPUs != cfg.NanoCPUs || h.Memory != cfg.Memory || h.MemorySwap != cfg.Memory || h.PidsLimit == nil || *h.PidsLimit != cfg.PidsLimit {
		t.Fatalf("resource limits: %+v", h.Resources)
	}
	if h.Privileged || !reflect.DeepEqual(h.CapDrop, []string{"ALL"}) || len(h.CapAdd) != 0 ||
		!reflect.DeepEqual(h.SecurityOpt, []string{"no-new-privileges:true"}) || h.Init == nil || !*h.Init {
		t.Fatalf("security options: %+v", h)
	}
	if h.ReadonlyRootfs || h.NetworkMode != container.NetworkMode(cfg.NetworkMode) ||
		h.IpcMode != container.IPCModePrivate || h.CgroupnsMode != container.CgroupnsModePrivate ||
		!h.PidMode.IsPrivate() || !h.UTSMode.IsPrivate() || h.UsernsMode.IsHost() {
		t.Fatalf("namespace/rootfs policy: %+v", h)
	}
	if len(h.Binds) != 0 || len(h.VolumesFrom) != 0 || len(h.PortBindings) != 0 || h.PublishAllPorts ||
		len(h.Devices) != 0 || len(h.DeviceRequests) != 0 || len(h.DeviceCgroupRules) != 0 || len(h.StorageOpt) != 0 {
		t.Fatalf("unexpected host exposure or storage quota: %+v", h)
	}
	want := []mount.Mount{{Type: mount.TypeVolume, Source: cfg.Workspace, Target: dockerWorkspacePath, VolumeOptions: &mount.VolumeOptions{NoCopy: true}}}
	if !reflect.DeepEqual(h.Mounts, want) {
		t.Fatalf("mounts: %+v, want %+v", h.Mounts, want)
	}
	wantTmpfs := map[string]string{"/tmp": "rw,nosuid,nodev,noexec,size=" + strconv.FormatInt(cfg.TmpfsSize, 10) + ",mode=1777"}
	if h.ShmSize != cfg.ShmSize || !reflect.DeepEqual(h.Tmpfs, wantTmpfs) {
		t.Fatalf("scratch limits: shm=%d tmpfs=%v", h.ShmSize, h.Tmpfs)
	}
}

// Exercise the official SDK request encoding as well as local policy helpers.
// Only the server is fake; no replacement Engine client or policy framework.
func TestDockerCreatePolicy(t *testing.T) {
	const imageID = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tt := range []struct {
		name       string
		config     ContainerConfig
		image      string
		badEngine  bool
		badVolume  bool
		inspectErr bool
		wantError  string
	}{
		{name: "defaults"},
		{name: "explicit bridge", config: ContainerConfig{NanoCPUs: 500_000_000, Memory: 256 << 20, PidsLimit: 32, NetworkMode: "bridge", TmpfsSize: 8 << 20, ShmSize: 16 << 20}},
		{name: "extra image volume", image: `{"Id":"` + imageID + `","Os":"linux","Config":{"Volumes":{"/data":{}}}}`, wantError: "image-declared volumes"},
		{name: "workspace image volume", image: `{"Id":"` + imageID + `","Os":"linux","Config":{"Volumes":{"/workspace":{}}}}`, wantError: "image-declared volumes"},
		{name: "missing image config", image: `{"Id":"` + imageID + `","Os":"linux"}`, wantError: "Linux image ID"},
		{name: "missing image ID", image: `{"Os":"linux","Config":{}}`, wantError: "Linux image ID"},
		{name: "non Linux image", image: `{"Id":"` + imageID + `","Os":"windows","Config":{}}`, wantError: "Linux image ID"},
		{name: "unsupported Engine", badEngine: true, wantError: "must support"},
		{name: "unmanaged volume", badVolume: true, wantError: "not managed"},
		{name: "missing image", image: "missing", wantError: "inspect image"},
		{name: "post-create inspect failure", inspectErr: true, wantError: "inspect failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.config
			cfg.Image, cfg.Workspace = "test:latest", "gam-workspace-test"
			want, err := normalizeContainerConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			type createRequest struct {
				container.Config
				HostConfig *container.HostConfig
				Name       string `json:"-"`
			}
			requests := make(chan createRequest, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				path := strings.TrimPrefix(r.URL.Path, "/v1.53")
				switch {
				case r.Method == "GET" && path == "/volumes/"+cfg.Workspace:
					label := dockerWorkspaceLabel
					if tt.badVolume {
						label = "other"
					}
					writeDockerTestJSON(t, w, map[string]any{"Name": cfg.Workspace, "Driver": "local", "Labels": map[string]string{dockerOwnerLabel: label}})
				case r.Method == "GET" && path == "/info":
					i := policyEngineInfo()
					if tt.badEngine {
						i.PidsLimit = false
					}
					writeDockerTestJSON(t, w, i)
				case r.Method == "GET" && path == "/images/test:latest/json":
					image := tt.image
					if image == "missing" {
						http.Error(w, `{"message":"image missing"}`, http.StatusNotFound)
						return
					}
					if image == "" {
						image = `{"Id":"` + imageID + `","Os":"linux","Config":{}}`
					}
					writeDockerTestString(t, w, image)
				case r.Method == "POST" && path == "/containers/create":
					var body createRequest
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						http.Error(w, "invalid request", http.StatusBadRequest)
						return
					}
					body.Name = r.URL.Query().Get("name")
					requests <- body
					w.WriteHeader(http.StatusCreated)
					writeDockerTestString(t, w, `{"Id":"policy-machine"}`)
				case r.Method == "GET" && path == "/containers/policy-machine/json":
					if tt.inspectErr {
						http.Error(w, `{"message":"inspect failed"}`, http.StatusInternalServerError)
						return
					}
					writeDockerTestJSON(t, w, map[string]any{
						"Id": "policy-machine", "Config": map[string]any{"Image": imageID, "Labels": map[string]string{dockerOwnerLabel: dockerMachineLabel}},
						"State": map[string]string{"Status": "created"}, "Mounts": []map[string]string{{"Type": "volume", "Name": cfg.Workspace, "Destination": dockerWorkspacePath}},
					})
				default:
					t.Errorf("unexpected SDK request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			c, err := client.New(client.WithHost(server.URL), client.WithAPIVersion("1.53"))
			if err != nil {
				t.Fatal(err)
			}
			defer closeDockerTest(t, c)
			d := &Docker{client: c}
			info, err := d.Create(context.Background(), cfg)
			created := len(requests)
			if created != 0 {
				body := <-requests
				if body.Image != imageID || body.User != "0:0" || body.WorkingDir != dockerWorkspacePath ||
					!reflect.DeepEqual(body.Entrypoint, []string{"/bin/sh", "-c"}) || !reflect.DeepEqual(body.Cmd, []string{"exec sleep infinity"}) ||
					body.Healthcheck == nil || !reflect.DeepEqual(body.Healthcheck.Test, []string{"NONE"}) ||
					body.StopSignal != "SIGTERM" || len(body.Volumes) != 0 || body.Labels[dockerOwnerLabel] != dockerMachineLabel {
					t.Errorf("container config: %+v", body.Config)
				}
				assertDockerHostPolicy(t, body.HostConfig, want)
				if !strings.HasPrefix(body.Name, "gam-machine-") {
					t.Error("missing unique GAM name")
				}
			}
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("want error %q: %v", tt.wantError, err)
				}
				if tt.inspectErr {
					if created != 1 || info.ID != "policy-machine" || info.Workspace != cfg.Workspace {
						t.Fatalf("lost physical identity: %+v, creates=%d", info, created)
					}
				} else if created != 0 || info.ID != "" {
					t.Fatalf("rejected policy created a resource: %+v, creates=%d", info, created)
				}
			} else if err != nil || created != 1 || info.ID != "policy-machine" || info.Image != imageID || info.Workspace != cfg.Workspace {
				t.Fatalf("create: %+v, creates=%d, err=%v", info, created, err)
			}
		})
	}
}
