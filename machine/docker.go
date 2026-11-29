package machine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

const (
	dockerOwnerLabel     = "org.gaoge.gam.resource"
	dockerMachineLabel   = "machine-v1"
	dockerWorkspaceLabel = "workspace-v1"
	dockerWorkspacePath  = "/workspace"
)

var ErrUnmanagedResource = errors.New("resource is not managed by GAM")

// Docker is a backend connected to a trusted Docker Engine. It does not own
// the daemon or the lifetime of the containers. Close releases the client only.
type Docker struct {
	client *client.Client
}

// OpenDocker uses the standard Docker environment and an optional explicit host.
// Docker daemon access is privileged; callers must control this configuration.
func OpenDocker(host string) (*Docker, error) {
	opts := []client.Opt{client.FromEnv, client.WithAPIVersionNegotiation()}
	if host != "" {
		opts = append(opts, client.WithHost(host))
	}
	c, err := client.New(opts...)
	if err != nil {
		return nil, err
	}
	return &Docker{client: c}, nil
}

func (d *Docker) Close() error { return d.client.Close() }

type ContainerConfig struct {
	Image     string
	Workspace string // name of a GAM-owned Docker volume
}

type ContainerInfo struct {
	Info
	Image       string `json:"image"`
	DockerState string `json:"docker_state"`
}

func resourceName(prefix string) string {
	var token [16]byte
	rand.Read(token[:])
	return prefix + hex.EncodeToString(token[:])
}

// CreateWorkspace allocates an independent Docker volume. Removing a Machine
// does not remove this workspace. The caller explicitly manages its lifetime.
func (d *Docker) CreateWorkspace(ctx context.Context) (string, error) {
	name := resourceName("gam-workspace-")
	_, err := d.client.VolumeCreate(ctx, client.VolumeCreateOptions{
		Name: name, Driver: "local", Labels: map[string]string{dockerOwnerLabel: dockerWorkspaceLabel},
	})
	if err != nil {
		return name, fmt.Errorf("create workspace %s: %w", name, err)
	}
	return name, nil
}

func (d *Docker) workspace(ctx context.Context, name string) error {
	if !strings.HasPrefix(name, "gam-workspace-") {
		return ErrUnmanagedResource
	}
	r, err := d.client.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
	if err != nil {
		return err
	}
	if r.Volume.Name != name || r.Volume.Driver != "local" || r.Volume.Labels[dockerOwnerLabel] != dockerWorkspaceLabel || len(r.Volume.Options) > 0 {
		return ErrUnmanagedResource
	}
	return nil
}

func (d *Docker) RemoveWorkspace(ctx context.Context, name string) error {
	if err := d.workspace(ctx, name); err != nil {
		return err
	}
	_, err := d.client.VolumeRemove(ctx, name, client.VolumeRemoveOptions{})
	return err
}

// Create creates a stopped Machine using a preloaded Linux image providing
// /bin/sh and sleep. The image's entrypoint is not used. No host paths or
// Docker socket are mounted, and the default network is disabled.
func (d *Docker) Create(ctx context.Context, cfg ContainerConfig) (ContainerInfo, error) {
	if strings.TrimSpace(cfg.Image) == "" {
		return ContainerInfo{}, errors.New("image is required")
	}
	if err := d.workspace(ctx, cfg.Workspace); err != nil {
		return ContainerInfo{}, fmt.Errorf("workspace: %w", err)
	}
	name := resourceName("gam-machine-")
	initProcess := true
	r, err := d.client.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image: cfg.Image, Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"exec sleep infinity"},
			WorkingDir: dockerWorkspacePath, User: "0:0", Labels: map[string]string{dockerOwnerLabel: dockerMachineLabel},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: "none", CapDrop: []string{"ALL"}, SecurityOpt: []string{"no-new-privileges:true"}, Init: &initProcess,
			Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: cfg.Workspace, Target: dockerWorkspacePath, VolumeOptions: &mount.VolumeOptions{NoCopy: true}}},
		},
	})
	if err != nil {
		return ContainerInfo{}, fmt.Errorf("create machine %s: %w", name, err)
	}
	// Return the known physical ID even if the subsequent inspection fails.
	info, err := d.Inspect(ctx, r.ID)
	if err != nil {
		return ContainerInfo{Info: Info{ID: r.ID, Backend: "container", Workspace: cfg.Workspace}}, err
	}
	return info, nil
}

func (d *Docker) inspectOwned(ctx context.Context, id string) (container.InspectResponse, error) {
	if strings.TrimSpace(id) == "" {
		return container.InspectResponse{}, errors.New("machine ID required")
	}
	r, err := d.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return container.InspectResponse{}, err
	}
	c := r.Container
	if c.Config == nil || c.Config.Labels[dockerOwnerLabel] != dockerMachineLabel {
		return container.InspectResponse{}, ErrUnmanagedResource
	}
	return c, nil
}

func (d *Docker) Inspect(ctx context.Context, id string) (ContainerInfo, error) {
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return ContainerInfo{}, err
	}
	if c.State == nil {
		return ContainerInfo{}, errors.New("missing Docker state")
	}
	workspace := ""
	for _, m := range c.Mounts {
		if m.Destination == dockerWorkspacePath && m.Type == mount.TypeVolume {
			workspace = m.Name
			break
		}
	}
	if workspace == "" {
		return ContainerInfo{}, errors.New("missing machine workspace")
	}
	state := State(c.State.Status)
	if c.State.Status == "exited" {
		state = Stopped
	}
	return ContainerInfo{Info: Info{ID: c.ID, Backend: "container", Workspace: workspace, State: state}, Image: c.Config.Image, DockerState: string(c.State.Status)}, nil
}

func (d *Docker) Start(ctx context.Context, id string) error {
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = d.client.ContainerStart(ctx, c.ID, client.ContainerStartOptions{})
	return err
}

func (d *Docker) Stop(ctx context.Context, id string) error {
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	seconds := 2
	_, err = d.client.ContainerStop(ctx, c.ID, client.ContainerStopOptions{Timeout: &seconds})
	return err
}

// Remove removes a stopped container and retains its independently managed
// volume. The daemon refuses removal while running.
func (d *Docker) Remove(ctx context.Context, id string) error {
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = d.client.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{})
	return err
}
