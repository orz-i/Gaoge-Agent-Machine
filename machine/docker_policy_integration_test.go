package machine

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// These opt-in tests inspect only a trusted Engine and ordinary, explicitly
// selected preloaded images. They read kernel limits rather than exhausting
// RAM, spawning to the PID limit, filling disks, or probing host services.
func dockerPolicyWorkspace(t *testing.T) (context.Context, *Docker, string) {
	return dockerPolicyWorkspaceWithTimeout(t, 90*time.Second)
}

func dockerPolicyWorkspaceWithTimeout(t *testing.T, timeout time.Duration) (context.Context, *Docker, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	t.Cleanup(cancel)
	d, err := OpenDocker(os.Getenv("GAM_DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	ws, err := d.CreateWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("own workspace: %s", ws)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := d.RemoveWorkspace(cleanup, ws); err != nil {
			t.Error(err)
		}
	})
	return ctx, d, ws
}

func dockerPolicyMachine(t *testing.T, ctx context.Context, d *Docker, cfg ContainerConfig) ContainerInfo {
	t.Helper()
	info, err := d.Create(ctx, cfg)
	if info.ID != "" {
		t.Logf("own container: %s", info.ID)
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			// Only the exact ID returned by this test's Create may be removed.
			// Force also cleans up if an assertion fails while it is running.
			_, err := d.client.ContainerRemove(cleanup, info.ID, client.ContainerRemoveOptions{Force: true})
			if err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func dockerPolicyRun(t *testing.T, ctx context.Context, d *Docker, id, script string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	r, err := d.Run(ctx, id, Command{Args: []string{"/bin/sh", "-c", script}}, Streams{Stdout: &stdout, Stderr: &stderr})
	if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("ordinary guest command: %+v err=%v stdout=%q stderr=%q", r, err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func TestDockerPolicyEngine(t *testing.T) {
	image := os.Getenv("GAM_DOCKER_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_IMAGE to verify policy on a real Linux Docker Engine")
	}
	for _, tt := range []struct {
		name string
		cfg  ContainerConfig
	}{
		{"defaults", ContainerConfig{}},
		{"bridge and explicit limits", ContainerConfig{NanoCPUs: 500_000_000, Memory: 256 << 20, PidsLimit: 32, NetworkMode: "bridge", TmpfsSize: 8 << 20, ShmSize: 16 << 20}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, d, ws := dockerPolicyWorkspace(t)
			cfg := tt.cfg
			cfg.Image, cfg.Workspace = image, ws
			want, err := normalizeContainerConfig(cfg)
			if err != nil {
				t.Fatal(err)
			}
			info := dockerPolicyMachine(t, ctx, d, cfg)
			if err := d.Start(ctx, info.ID); err != nil {
				t.Fatal(err)
			}
			inspected, err := d.client.ContainerInspect(ctx, info.ID, client.ContainerInspectOptions{})
			if err != nil {
				t.Fatal(err)
			}
			c := inspected.Container
			assertDockerHostPolicy(t, c.HostConfig, want)
			if c.Config == nil || len(c.Config.Volumes) != 0 || c.Config.User != "0:0" || c.Config.Image != c.Image {
				t.Fatalf("unexpected image configuration: %+v", c.Config)
			}
			volumes, tmpfs := 0, 0
			for _, m := range c.Mounts {
				switch {
				case m.Type == mount.TypeVolume && m.Destination == dockerWorkspacePath && m.Name == ws && m.RW:
					volumes++
				case m.Type == mount.TypeTmpfs && m.Destination == "/tmp":
					tmpfs++
				default:
					t.Fatalf("unexpected mount: %+v", m)
				}
			}
			// Some Engines omit HostConfig.Tmpfs entries from Mounts. The
			// configured /tmp and /dev/shm sizes are checked in the guest below.
			if volumes != 1 || tmpfs > 1 {
				t.Fatalf("unexpected mounts: %+v", c.Mounts)
			}
			if c.NetworkSettings == nil || len(c.NetworkSettings.Networks) != 1 || c.NetworkSettings.Networks[want.NetworkMode] == nil {
				t.Fatalf("unexpected network: %+v", c.NetworkSettings)
			}
			for port, bindings := range c.NetworkSettings.Ports {
				if len(bindings) != 0 {
					t.Fatalf("published port %v: %+v", port, bindings)
				}
			}
			engine, err := d.client.Info(ctx, client.InfoOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var limits string
			switch engine.Info.CgroupVersion {
			case "2":
				limits = dockerPolicyRun(t, ctx, d, info.ID, "cat /sys/fs/cgroup/cpu.max /sys/fs/cgroup/memory.max /sys/fs/cgroup/memory.swap.max /sys/fs/cgroup/pids.max")
			case "1":
				limits = dockerPolicyRun(t, ctx, d, info.ID, `set -e
printf '%s %s\n' "$(cat /sys/fs/cgroup/cpu/cpu.cfs_quota_us)" "$(cat /sys/fs/cgroup/cpu/cpu.cfs_period_us)"
cat /sys/fs/cgroup/memory/memory.limit_in_bytes /sys/fs/cgroup/memory/memory.memsw.limit_in_bytes /sys/fs/cgroup/pids/pids.max`)
			default:
				t.Fatalf("unverified cgroup version: %q", engine.Info.CgroupVersion)
			}
			lines := strings.Split(strings.TrimSpace(limits), "\n")
			if len(lines) != 4 {
				t.Fatalf("cgroup controls: %q", limits)
			}
			cpu := strings.Fields(lines[0])
			if len(cpu) != 2 {
				t.Fatalf("CPU quota: %q", lines[0])
			}
			quota, quotaErr := strconv.ParseInt(cpu[0], 10, 64)
			period, periodErr := strconv.ParseInt(cpu[1], 10, 64)
			if quotaErr != nil || periodErr != nil || period <= 0 || quota <= 0 || quota*defaultNanoCPUs/period != want.NanoCPUs {
				t.Fatalf("CPU quota: %q, want NanoCPUs=%d", lines[0], want.NanoCPUs)
			}
			swap := int64(0)
			if engine.Info.CgroupVersion == "1" {
				swap = want.Memory
			}
			if lines[1] != strconv.FormatInt(want.Memory, 10) || lines[2] != strconv.FormatInt(swap, 10) || lines[3] != strconv.FormatInt(want.PidsLimit, 10) {
				t.Fatalf("memory/swap/PIDs cgroup controls: %q", limits)
			}
			usage := dockerPolicyRun(t, ctx, d, info.ID, "df -Pk /tmp /dev/shm")
			rows := strings.Split(strings.TrimSpace(usage), "\n")
			if len(rows) != 3 {
				t.Fatalf("tmpfs sizes: %q", usage)
			}
			for i, size := range []int64{want.TmpfsSize, want.ShmSize} {
				fields := strings.Fields(rows[i+1])
				if len(fields) < 6 || fields[1] != strconv.FormatInt(size/1024, 10) {
					t.Fatalf("tmpfs size: %q, want %d bytes", rows[i+1], size)
				}
			}
			// Ordinary guest state writes verify GAM-07 compatibility, without
			// changing the image or touching anything outside our containers.
			statePath := "/var/lib/gam06-private-state"
			dockerPolicyRun(t, ctx, d, info.ID, "printf guest-state > "+statePath+"; printf workspace-state > persistent; printf temporary > /tmp/gam06; printf shared > /dev/shm/gam06")
			if err := d.Stop(ctx, info.ID); err != nil {
				t.Fatal(err)
			}
			if err := d.Start(ctx, info.ID); err != nil {
				t.Fatal(err)
			}
			if got := dockerPolicyRun(t, ctx, d, info.ID, "cat "+statePath+" persistent"); got != "guest-stateworkspace-state" {
				t.Fatalf("restart lost state: %q", got)
			}
			dockerPolicyRun(t, ctx, d, info.ID, "test ! -e /tmp/gam06 && test ! -e /dev/shm/gam06")
			second := dockerPolicyMachine(t, ctx, d, cfg)
			if err := d.Start(ctx, second.ID); err != nil {
				t.Fatal(err)
			}
			if got := dockerPolicyRun(t, ctx, d, second.ID, "test ! -e "+statePath+" && cat persistent"); got != "workspace-state" {
				t.Fatalf("private rootfs/shared workspace: %q", got)
			}
			t.Logf("verified Engine %s, cgroup v%s: NanoCPUs=%d memory=%d swap=0 PIDs=%d /tmp=%d /dev/shm=%d network=%s; writable private rootfs",
				engine.Info.ServerVersion, engine.Info.CgroupVersion, want.NanoCPUs, want.Memory, want.PidsLimit, want.TmpfsSize, want.ShmSize, want.NetworkMode)
		})
	}
}

func TestDockerPolicyRejectImageVolumes(t *testing.T) {
	image := os.Getenv("GAM_DOCKER_VOLUME_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_VOLUME_IMAGE to a preloaded image declaring VOLUME")
	}
	ctx, d, ws := dockerPolicyWorkspace(t)
	im, err := d.client.ImageInspect(ctx, image)
	if err != nil {
		t.Fatal(err)
	}
	if im.Config == nil || len(im.Config.Volumes) == 0 {
		t.Fatal("test image must declare a volume")
	}
	info, err := d.Create(ctx, ContainerConfig{Image: image, Workspace: ws})
	if info.ID != "" {
		// Even on a regression, remove only this test's returned resource.
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, err := d.client.ContainerRemove(cleanup, info.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
			if err != nil {
				t.Error(err)
			}
		})
	}
	if err == nil || !strings.Contains(err.Error(), "image-declared volumes") || info.ID != "" {
		t.Fatalf("image volumes accepted: %+v %v", info, err)
	}
	// Registered cleanup removes the still-unused workspace, failing if a
	// container unexpectedly references it. No global resource sweep is used.
}
