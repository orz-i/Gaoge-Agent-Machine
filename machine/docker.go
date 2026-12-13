package machine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/containerd/errdefs"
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

// dockerError gives missing Docker resources the same identity as local ones.
func dockerError(err error) error {
	if errdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %w", os.ErrNotExist, err)
	}
	return err
}

// Docker is a backend connected to a trusted Linux Docker Engine. Containers
// share its kernel: this is neither a VM nor a public multi-tenant boundary.
// It does not own the daemon or the lifetime of the containers. Close releases
// the client only.
type Docker struct {
	client *client.Client
	scope  string
}

// OpenDocker uses the standard Docker environment and an optional explicit host.
// Docker daemon access is privileged; callers must control this configuration.
func OpenDocker(host string) (*Docker, error) {
	// Moby negotiates the API version by default; FromEnv retains explicit pins.
	opts := []client.Opt{client.FromEnv}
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

type ContainerInfo struct {
	Info
	Image       string `json:"image"`
	DockerState string `json:"docker_state"`
	Guest       bool   `json:"guest"`
	Desktop     bool   `json:"desktop"`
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
		Name: name, Driver: "local", Labels: d.resourceLabels(dockerWorkspaceLabel),
	})
	if err != nil {
		return name, fmt.Errorf("create workspace %s: %w", name, dockerError(err))
	}
	return name, nil
}

func (d *Docker) workspace(ctx context.Context, name string) error {
	if !strings.HasPrefix(name, "gam-workspace-") {
		return ErrUnmanagedResource
	}
	r, err := d.client.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
	if err != nil {
		return dockerError(err)
	}
	if r.Volume.Name != name || r.Volume.Driver != "local" || !d.ownsResource(r.Volume.Labels, dockerWorkspaceLabel) || len(r.Volume.Options) > 0 {
		return ErrUnmanagedResource
	}
	return nil
}

func (d *Docker) RemoveWorkspace(ctx context.Context, name string) error {
	if err := d.workspace(ctx, name); err != nil {
		return err
	}
	_, err := d.client.VolumeRemove(ctx, name, client.VolumeRemoveOptions{})
	return dockerError(err)
}

// Create creates a stopped Machine using a preloaded Linux image providing
// /bin/sh and sleep. The image's entrypoint is not used. No host paths or
// Docker socket are mounted, and the default network is disabled. Images
// declaring VOLUME are rejected, even at /workspace, to avoid implicit anonymous
// volumes. The private root filesystem stays writable for guest state (GAM-07).
func (d *Docker) Create(ctx context.Context, cfg ContainerConfig) (ContainerInfo, error) {
	cfg, err := normalizeContainerConfig(cfg)
	if err != nil {
		return ContainerInfo{}, err
	}
	if err := d.workspace(ctx, cfg.Workspace); err != nil {
		return ContainerInfo{}, fmt.Errorf("workspace: %w", err)
	}
	engine, err := d.client.Info(ctx, client.InfoOptions{})
	if err != nil {
		return ContainerInfo{}, fmt.Errorf("inspect Docker Engine: %w", dockerError(err))
	}
	if err := validateDockerResources(engine.Info, cfg); err != nil {
		return ContainerInfo{}, err
	}
	image, err := d.client.ImageInspect(ctx, cfg.Image)
	if err != nil {
		return ContainerInfo{}, fmt.Errorf("inspect image: %w", dockerError(err))
	}
	if image.ID == "" || image.Config == nil || image.Os != "linux" {
		return ContainerInfo{}, errors.New("image must have a Linux image ID and configuration")
	}
	if len(image.Config.Volumes) != 0 {
		return ContainerInfo{}, errors.New("image-declared volumes are unsupported; use only the GAM workspace")
	}
	name := resourceName("gam-machine-")
	r, err := d.client.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			// Pin the inspected content ID so a concurrent tag change cannot
			// introduce unvalidated image volumes between inspect and create.
			Image: image.ID, Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"exec sleep infinity"},
			WorkingDir: dockerWorkspacePath, User: "0:0", Labels: d.resourceLabels(dockerMachineLabel),
			Healthcheck: &container.HealthConfig{Test: []string{"NONE"}}, StopSignal: "SIGTERM",
		},
		HostConfig: containerHostConfig(cfg),
	})
	if err != nil {
		return ContainerInfo{}, fmt.Errorf("create machine %s: %w", name, dockerError(err))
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
	if d.scope != "" && !fullDockerContainerID.MatchString(id) {
		return container.InspectResponse{}, ErrUnmanagedResource
	}
	r, err := d.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return container.InspectResponse{}, dockerError(err)
	}
	c := r.Container
	if c.Config == nil || !d.ownsResource(c.Config.Labels, dockerMachineLabel) {
		return container.InspectResponse{}, ErrUnmanagedResource
	}
	if d.scope != "" {
		if c.ID != id {
			return container.InspectResponse{}, ErrUnmanagedResource
		}
		if err := d.scopedMachineVolumes(ctx, c); err != nil {
			return container.InspectResponse{}, err
		}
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
	return ContainerInfo{Info: Info{ID: c.ID, Backend: "container", Workspace: workspace, State: state}, Image: c.Config.Image, DockerState: string(c.State.Status), Guest: c.Config.Labels[guestCapabilityLabel] == "1", Desktop: c.Config.Labels[guestCapabilityLabel] == "1" && c.Config.Labels["org.gaoge.gam.desktop"] == "1"}, nil
}

func (d *Docker) Start(ctx context.Context, id string) error {
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = d.client.ContainerStart(ctx, c.ID, client.ContainerStartOptions{})
	return dockerError(err)
}

func (d *Docker) Stop(ctx context.Context, id string) error {
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	seconds := 2
	_, err = d.client.ContainerStop(ctx, c.ID, client.ContainerStopOptions{Timeout: &seconds})
	return dockerError(err)
}

// Remove removes a stopped container and retains its independently managed
// volume. The daemon refuses removal while running.
func (d *Docker) Remove(ctx context.Context, id string) error {
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = d.client.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{})
	return dockerError(err)
}
