package machine

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	desktopCapabilityLabel = "org.gaoge.gam.desktop"
	guestWorkerLabel       = desktopCapabilityLabel + ".worker"
	guestTkEditor          = "gam.fixture.editor"
	guestIDLEEditor        = "org.python.idle"
)

func emptyGuestDiscovery() v1.DesktopDiscovery {
	return v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: []v1.DesktopProfile{}}
}

// WSLC inspection does not establish the absence of host redirects or device
// mappings. In particular a desktop image is not evidence of a private seat.
func (*WSLC) DiscoverGuestDesktops(ctx context.Context, machineID string) (v1.DesktopDiscovery, string, string, string, error) {
	return emptyGuestDiscovery(), "", "", "", ctx.Err()
}

func (*WSLC) StartStrictGuestDesktop(ctx context.Context, opts StrictDesktopOptions, instance string) (*StrictDesktopSession, v1.DesktopSession, error) {
	return nil, v1.DesktopSession{}, fmt.Errorf("%w: WSLC cannot verify private desktop isolation", v1.ErrCapabilityUnavailable)
}

func guestProfile(app string) v1.DesktopProfile {
	profile := v1.DesktopProfile{
		Target: v1.DesktopTargetManaged, InputPolicy: v1.DesktopPolicyIsolated, AppID: app,
		Observations: []string{v1.DesktopObservationScreenshot},
		Actions:      []v1.DesktopActionSpec{{Kind: "click", CoordSpace: "frame", Button: "left"}, {Kind: "type"}},
	}
	keys := strings.Fields("enter return tab backspace escape esc left right up down home end delete space")
	keys = append(keys, strings.Split("abcdefghijklmnopqrstuvwxyz0123456789", "")...)
	for _, key := range keys {
		profile.Actions = append(profile.Actions, v1.DesktopActionSpec{Kind: "key", Key: key})
	}
	return profile
}

// DiscoverGuestDesktops only inspects the owned running container. The service
// intersects these offers with acceptance for this content ID and worker.
func (d *Docker) DiscoverGuestDesktops(ctx context.Context, machineID string) (v1.DesktopDiscovery, string, string, string, error) {
	offers := emptyGuestDiscovery()
	run, err := d.inspectGuestDesktop(ctx, machineID)
	if err == nil {
		err = d.checkGuestFiles(ctx, machineID)
	}
	if err != nil {
		if errors.Is(err, v1.ErrCapabilityUnavailable) {
			err = nil
		}
		return offers, "", "", "", err
	}
	offers.Capabilities = []v1.DesktopProfile{guestProfile(guestTkEditor), guestProfile(guestIDLEEditor)}
	return offers, run.image, desktopGuestWorkerVersion, run.instance, nil
}

// Check the actual bookworm installation, without executing even a helper in
// the guest during discovery. The negotiated worker requires both editors.
func (d *Docker) checkGuestFiles(ctx context.Context, id string) error {
	for _, file := range []string{
		guestCLI, "/usr/bin/env", "/usr/bin/Xvfb", "/usr/bin/xauth", "/usr/local/bin/node", "/usr/bin/python3.11",
		"/usr/lib/python3.11/tkinter/__init__.py", "/usr/lib/python3.11/idlelib/editor.py", "/usr/lib/python3.11/idlelib/iomenu.py",
		"/usr/lib/python3/dist-packages/Xlib/display.py", "/usr/lib/python3/dist-packages/Xlib/ext/res.py",
		"/usr/lib/python3/dist-packages/Xlib/ext/xinput.py", "/usr/lib/python3/dist-packages/Xlib/ext/xtest.py",
		"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
	} {
		info, err := d.client.ContainerStatPath(ctx, id, client.ContainerStatPathOptions{Path: file})
		if err != nil {
			err = dockerError(err)
			if errors.Is(err, os.ErrNotExist) {
				err = errors.Join(v1.ErrCapabilityUnavailable, err)
			}
			return fmt.Errorf("inspect desktop installation %s: %w", file, err)
		}
		if !info.Stat.Mode.IsRegular() || info.Stat.Size <= 0 || strings.Contains(file, "/bin/") && info.Stat.Mode.Perm()&0o111 == 0 {
			return fmt.Errorf("%w: invalid desktop installation at %s", v1.ErrCapabilityUnavailable, file)
		}
	}
	return nil
}

type desktopRun struct {
	image, instance string
}

func (d *Docker) inspectGuestDesktop(ctx context.Context, id string) (desktopRun, error) {
	if !fullDockerContainerID.MatchString(id) {
		return desktopRun{}, ErrUnmanagedResource
	}
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return desktopRun{}, err
	}
	if c.ID != id || !guestRunning(c.State) || c.Platform != "linux" {
		return desktopRun{}, fmt.Errorf("%w: expected a running Linux machine", v1.ErrCapabilityUnavailable)
	}
	if !guestIsolated(c.HostConfig, c.NetworkSettings) || !guestMounts(c.HostConfig, c.Mounts) {
		return desktopRun{}, fmt.Errorf("%w: missing private desktop isolation", v1.ErrCapabilityUnavailable)
	}
	// Scoped inspectOwned has already verified the volume driver, ownership
	// and absence of driver options (including bind-backed local volumes).
	if d.scope == "" {
		if err := d.scopedMachineVolumes(ctx, c); err != nil {
			return desktopRun{}, err
		}
	}
	if err := d.checkGuestImage(ctx, c); err != nil {
		return desktopRun{}, err
	}
	key := fmt.Sprintf("docker\x00%s\x00%s\x00%s\x00%d\x00%s\x00%s\x00%s", id, c.Image, c.State.StartedAt,
		c.State.Pid, c.NetworkSettings.SandboxID, c.HostConfig.Mounts[0].Source, desktopGuestWorkerVersion)
	return desktopRun{image: c.Image, instance: fmt.Sprintf("%x", sha256.Sum256([]byte(key)))}, nil
}

func guestRunning(s *container.State) bool {
	if s == nil || !s.Running || s.Status != "running" || s.Paused || s.Restarting || s.Dead || s.Pid <= 0 {
		return false
	}
	started, err := time.Parse(time.RFC3339Nano, s.StartedAt)
	return err == nil && !started.IsZero()
}

func guestIsolated(h *container.HostConfig, n *container.NetworkSettings) bool {
	if h == nil || h.Runtime != "runc" || h.Init == nil || !*h.Init || h.Privileged || len(h.CapAdd) != 0 ||
		!slices.Equal(h.CapDrop, []string{"ALL"}) || !slices.Equal(h.SecurityOpt, []string{"no-new-privileges:true"}) {
		return false
	}
	return guestNamespaces(h, n) && len(h.Devices) == 0 && len(h.DeviceCgroupRules) == 0 && len(h.DeviceRequests) == 0
}

func guestNamespaces(h *container.HostConfig, n *container.NetworkSettings) bool {
	return h.PidMode == "" && h.UTSMode == "" && h.UsernsMode == "" && h.IpcMode.IsPrivate() && h.CgroupnsMode.IsPrivate() &&
		h.NetworkMode == "none" && !h.PublishAllPorts && len(h.PortBindings) == 0 && n != nil && n.SandboxID != "" &&
		len(n.Ports) == 0 && len(n.Networks) == 1 && n.Networks["none"] != nil
}

var guestScratch = regexp.MustCompile(`^rw,nosuid,nodev,noexec,size=[1-9][0-9]*,mode=1777$`)

func guestMounts(h *container.HostConfig, mounts []container.MountPoint) bool {
	if len(h.Binds) != 0 || len(h.VolumesFrom) != 0 || len(h.Mounts) != 1 || len(h.Tmpfs) != 1 || !guestScratch.MatchString(h.Tmpfs["/tmp"]) {
		return false
	}
	workspace := h.Mounts[0].Source
	want := containerHostConfig(ContainerConfig{Workspace: workspace}).Mounts
	return reflect.DeepEqual(h.Mounts, want) && guestMountedVolume(mounts, workspace)
}

func guestMountedVolume(mounts []container.MountPoint, workspace string) bool {
	var volume, scratch bool
	for _, m := range mounts {
		switch {
		case m.Type == mount.TypeVolume && !volume && m.Driver == "local" && m.Name == workspace && m.Destination == dockerWorkspacePath && m.RW && m.Propagation == "":
			volume = true
		case m.Type == mount.TypeTmpfs && !scratch && m.Destination == "/tmp" && m.Source == "":
			scratch = true
		default:
			return false
		}
	}
	return volume
}

func guestImageLabels(labels map[string]string) bool {
	return labels[guestCapabilityLabel] == "1" && labels[desktopCapabilityLabel] == "1" && labels[guestWorkerLabel] == desktopGuestWorkerVersion
}

func guestImageConfig(cfg *container.Config) bool {
	if cfg == nil || len(cfg.Volumes) != 0 || !guestImageLabels(cfg.Labels) {
		return false
	}
	if cfg.User != "0:0" || cfg.WorkingDir != dockerWorkspacePath || !slices.Equal(cfg.Entrypoint, []string{"/bin/sh", "-c"}) ||
		!slices.Equal(cfg.Cmd, []string{"exec sleep infinity"}) || cfg.Healthcheck == nil || !slices.Equal(cfg.Healthcheck.Test, []string{"NONE"}) {
		return false
	}
	for _, pair := range cfg.Env {
		name, _, _ := strings.Cut(pair, "=")
		switch name {
		case "PATH", "LANG", "NODE_VERSION", "YARN_VERSION":
		default:
			return false
		}
	}
	return true
}

func (d *Docker) checkGuestImage(ctx context.Context, c container.InspectResponse) error {
	if !strings.HasPrefix(c.Image, "sha256:") || !fullDockerContainerID.MatchString(strings.TrimPrefix(c.Image, "sha256:")) ||
		!guestImageConfig(c.Config) || c.Config.Image != c.Image {
		return fmt.Errorf("%w: unexpected container image configuration", v1.ErrCapabilityUnavailable)
	}
	img, err := d.client.ImageInspect(ctx, c.Image)
	if err != nil {
		return fmt.Errorf("inspect private desktop image: %w", dockerError(err))
	}
	if img.ID != c.Image || img.Os != "linux" || img.Config == nil || len(img.Config.Volumes) != 0 ||
		!guestImageLabels(img.Config.Labels) || !slices.Equal(c.Config.Env, img.Config.Env) {
		return fmt.Errorf("%w: unexpected desktop image or environment", v1.ErrCapabilityUnavailable)
	}
	// A GAM rootfs is writable. Pin the installation as well as the image ID.
	diff, err := d.client.ContainerDiff(ctx, c.ID, client.ContainerDiffOptions{})
	if err != nil {
		return fmt.Errorf("inspect private desktop filesystem: %w", dockerError(err))
	}
	return checkGuestChanges(diff.Changes)
}

func checkGuestChanges(changes []container.FilesystemChange) error {
	for _, change := range changes {
		// Engine creates the init mount point and reports the parent directories.
		if change.Kind == container.ChangeModify && (change.Path == "/usr" || change.Path == "/usr/sbin") ||
			change.Kind == container.ChangeAdd && change.Path == "/usr/sbin/docker-init" {
			continue
		}
		dir, _, _ := strings.Cut(strings.TrimPrefix(change.Path, "/"), "/")
		switch dir {
		case "bin", "sbin", "lib", "lib32", "lib64", "usr", "etc", "opt":
			return fmt.Errorf("%w: desktop installation modified", v1.ErrCapabilityUnavailable)
		}
	}
	return nil
}
