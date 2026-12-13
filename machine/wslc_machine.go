package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// --- Machine Lifecycle ---

func (w *WSLC) inspectImage(ctx context.Context, ref string) (wslcImageInspect, error) {
	if err := validateWSLCArg("image", ref); err != nil {
		return wslcImageInspect{}, fmt.Errorf("inspect image: %w", err)
	}
	out, err := w.runCLI(ctx, "image", "inspect", "-f", "json", ref)
	if err != nil {
		return wslcImageInspect{}, fmt.Errorf("inspect image: %w", err)
	}
	return decodeSingleJSON[wslcImageInspect](out.stdout, "image")
}

// Create creates a stopped WSLC Linux container machine using a preloaded
// image providing /bin/sh and sleep. Host bind mounts and image-declared
// volumes are rejected; default network is disabled (--network none).
func (w *WSLC) Create(ctx context.Context, cfg ContainerConfig) (ContainerInfo, error) {
	if err := w.requireExecutionConsent(); err != nil {
		return ContainerInfo{}, err
	}
	if cfg.PidsLimit != 0 {
		return ContainerInfo{}, fmt.Errorf("%w: explicit PidsLimit=%d is unsupported even in compatibility mode", ErrWSLCPidsUnsupported, cfg.PidsLimit)
	}
	cfg, err := normalizeContainerConfig(cfg)
	if err != nil {
		return ContainerInfo{}, err
	}
	if err := w.workspace(ctx, cfg.Workspace); err != nil {
		return ContainerInfo{}, fmt.Errorf("workspace: %w", err)
	}
	image, err := w.inspectImage(ctx, cfg.Image)
	if err != nil {
		return ContainerInfo{}, err
	}
	if image.ID == "" || image.Config == nil || image.Os != "linux" {
		return ContainerInfo{}, errors.New("image must have a Linux image ID and configuration")
	}
	if len(image.Config.Volumes) != 0 {
		return ContainerInfo{}, errors.New("image-declared volumes are unsupported; use only the GAM workspace")
	}

	name := resourceName("gam-machine-")
	args := []string{
		"create",
		"--name", name,
		"--network", cfg.NetworkMode,
		"--cpus", formatCPUsFlag(cfg.NanoCPUs),
		"-m", formatBytesFlag(cfg.Memory),
		"--shm-size", formatBytesFlag(cfg.ShmSize),
		"--tmpfs", fmt.Sprintf("/tmp:rw,nosuid,nodev,noexec,size=%d,mode=1777", cfg.TmpfsSize),
		"--cap-drop", "ALL",
		"-v", cfg.Workspace + ":" + dockerWorkspacePath,
		"-w", dockerWorkspacePath,
		"-u", "0:0",
		"-e", GuestNoNewPrivsEnv + "=1",
		"--stop-signal", "SIGTERM",
		"--no-healthcheck",
		"--entrypoint", "/bin/sh",
	}
	args = append(args, labelArgs(containerResourceLabels(w.scope, dockerMachineLabel))...)
	// Pin inspected content ID so a concurrent tag change cannot introduce unvalidated volumes.
	args = append(args, image.ID, "-c", "exec sleep infinity")

	out, err := w.runCLI(ctx, args...)
	if err != nil {
		return ContainerInfo{}, fmt.Errorf("create machine %s: %w", name, err)
	}
	id := strings.TrimSpace(string(out.stdout))
	if id == "" {
		id = name
	}
	info, err := w.Inspect(ctx, id)
	if err != nil {
		return ContainerInfo{Info: Info{ID: id, Backend: wslcBackendName, Workspace: cfg.Workspace}}, err
	}
	return info, nil
}

func (w *WSLC) inspectOwned(ctx context.Context, id string) (wslcContainerInspect, error) {
	if strings.TrimSpace(id) == "" {
		return wslcContainerInspect{}, errors.New("machine ID required")
	}
	if err := validateWSLCArg("machine ID", id); err != nil {
		return wslcContainerInspect{}, err
	}
	if w.scope != "" && !fullDockerContainerID.MatchString(id) {
		return wslcContainerInspect{}, ErrUnmanagedResource
	}
	out, err := w.runCLI(ctx, "inspect", "-t", "container", "-f", "json", id)
	if err != nil {
		return wslcContainerInspect{}, err
	}
	c, err := decodeSingleJSON[wslcContainerInspect](out.stdout, "container")
	if err != nil {
		return wslcContainerInspect{}, err
	}
	if !ownsContainerResource(c.allLabels(), w.scope, dockerMachineLabel) {
		return wslcContainerInspect{}, ErrUnmanagedResource
	}
	if w.scope != "" && c.ID != id {
		return wslcContainerInspect{}, ErrUnmanagedResource
	}
	if err := w.verifyContainerMounts(ctx, c); err != nil {
		return wslcContainerInspect{}, err
	}
	return c, nil
}

func (w *WSLC) verifyContainerMounts(ctx context.Context, c wslcContainerInspect) error {
	workspaceFound := false
	for _, m := range c.Mounts {
		if m.Destination == dockerWorkspacePath {
			if workspaceFound || m.Type != "volume" {
				return ErrUnmanagedResource
			}
			workspaceFound = true
		}
		switch m.Type {
		case "volume":
			volName := m.Name
			if volName == "" {
				volName = m.Source
			}
			// Always re-verify workspace ownership, labels, and driver allowlist
			// (whether scoped or unscoped) rather than trusting name prefix alone.
			if err := w.workspace(ctx, volName); err != nil {
				return fmt.Errorf("machine volume: %w", err)
			}
		case "tmpfs":
			// Private scratch storage is not an external host resource.
		default:
			return ErrUnmanagedResource
		}
	}
	if !workspaceFound {
		return ErrUnmanagedResource
	}
	return nil
}

func (w *WSLC) Inspect(ctx context.Context, id string) (ContainerInfo, error) {
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return ContainerInfo{}, err
	}
	return w.containerInfo(ctx, c), nil
}

func (w *WSLC) resolveCapabilities(ctx context.Context, c wslcContainerInspect) (guest, desktop bool) {
	labels := c.allLabels()
	_, hasGuestLabel := labels[guestCapabilityLabel]
	guest = labels[guestCapabilityLabel] == "1"
	desktop = labels[desktopCapabilityLabel] == "1" && guest
	// Only fall back to inspecting the image when container labels do not carry
	// the guest capability label (avoids redundant wslc image inspect calls).
	if !hasGuestLabel && c.Image != "" {
		if img, err := w.inspectImage(ctx, c.Image); err == nil && img.Config != nil {
			if img.Config.Labels[guestCapabilityLabel] == "1" {
				guest = true
			}
			desktop = img.Config.Labels[desktopCapabilityLabel] == "1" && guest
		}
	}
	return guest, desktop
}

func (w *WSLC) containerInfo(ctx context.Context, c wslcContainerInspect) ContainerInfo {
	var workspace string
	for _, m := range c.Mounts {
		if m.Destination == dockerWorkspacePath {
			if m.Name != "" {
				workspace = m.Name
			} else {
				workspace = m.Source
			}
		}
	}
	state := Stopped
	var rawState string
	if c.State != nil {
		rawState = c.State.Status
		if c.State.Running || c.State.Status == "running" {
			state = Running
		}
	}
	guest, desktop := w.resolveCapabilities(ctx, c)
	imageRef := c.Image
	if c.Config != nil && c.Config.Image != "" {
		imageRef = c.Config.Image
	}
	return ContainerInfo{
		Info: Info{
			ID:        c.ID,
			Backend:   wslcBackendName,
			State:     state,
			Workspace: workspace,
		},
		Image:       imageRef,
		DockerState: rawState,
		Guest:       guest,
		Desktop:     desktop,
	}
}

func (w *WSLC) ListMachines(ctx context.Context) ([]ContainerInfo, error) {
	if w.scope == "" {
		return nil, errors.New("WSLC resource listing requires a scope")
	}
	out, err := w.runCLI(ctx, "list", "--all", "--no-trunc", "--format", "json")
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(out.stdout)
	if len(trimmed) == 0 {
		return []ContainerInfo{}, nil
	}
	var listed []wslcContainerListItem
	if err := json.Unmarshal(trimmed, &listed); err != nil {
		// Fall back to NDJSON lines if a version emits one JSON object per line.
		for _, line := range bytes.Split(trimmed, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var item wslcContainerListItem
			if lineErr := json.Unmarshal(line, &item); lineErr != nil {
				return nil, fmt.Errorf("decode wslc container list: %w", err)
			}
			listed = append(listed, item)
		}
	}
	items := make([]ContainerInfo, 0, len(listed))
	for _, entry := range listed {
		if entry.ID == "" {
			continue
		}
		info, err := w.Inspect(ctx, entry.ID)
		if errors.Is(err, ErrUnmanagedResource) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		items = append(items, info)
	}
	return items, nil
}

func (w *WSLC) Start(ctx context.Context, id string) error {
	if err := w.requireExecutionConsent(); err != nil {
		return err
	}
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = w.runCLI(ctx, "start", c.ID)
	return err
}

func (w *WSLC) Stop(ctx context.Context, id string) error {
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = w.runCLI(ctx, "stop", "-t", "5", c.ID)
	return err
}

func (w *WSLC) Remove(ctx context.Context, id string) error {
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = w.runCLI(ctx, "remove", c.ID)
	return err
}
