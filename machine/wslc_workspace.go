package machine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// --- Workspace Management ---

// CreateWorkspace allocates an independent WSLC named volume (`guest` by
// default, or a hard-quota `vhd` volume when WorkspaceVHDBytes > 0).
func (w *WSLC) CreateWorkspace(ctx context.Context) (string, error) {
	name := resourceName("gam-workspace-")
	args := []string{"volume", "create"}
	if w.workspaceVHDBytes > 0 {
		args = append(args, "-d", "vhd", "-o", "SizeBytes="+strconv.FormatInt(w.workspaceVHDBytes, 10))
	} else {
		args = append(args, "-d", "guest")
	}
	args = append(args, labelArgs(containerResourceLabels(w.scope, dockerWorkspaceLabel))...)
	args = append(args, name)
	if _, err := w.runCLI(ctx, args...); err != nil {
		return name, fmt.Errorf("create workspace %s: %w", name, err)
	}
	return name, nil
}

func (w *WSLC) workspace(ctx context.Context, name string) error {
	if !strings.HasPrefix(name, "gam-workspace-") {
		return ErrUnmanagedResource
	}
	out, err := w.runCLI(ctx, "volume", "inspect", "-f", "json", name)
	if err != nil {
		return err
	}
	v, err := decodeSingleJSON[wslcVolumeInspect](out.stdout, "volume")
	if err != nil {
		return err
	}
	if v.Name != name || !ownsContainerResource(v.Labels, w.scope, dockerWorkspaceLabel) {
		return ErrUnmanagedResource
	}
	switch v.Driver {
	case "guest", "local":
		if len(v.Options) > 0 {
			return ErrUnmanagedResource
		}
	case "vhd":
		for k := range v.Options {
			if k != "SizeBytes" {
				return ErrUnmanagedResource
			}
		}
	default:
		return ErrUnmanagedResource
	}
	return nil
}

func (w *WSLC) RemoveWorkspace(ctx context.Context, name string) error {
	if err := w.workspace(ctx, name); err != nil {
		return err
	}
	_, err := w.runCLI(ctx, "volume", "remove", name)
	return err
}

func (w *WSLC) ListWorkspaces(ctx context.Context) ([]string, error) {
	if w.scope == "" {
		return nil, errors.New("WSLC resource listing requires a scope")
	}
	out, err := w.runCLI(ctx, "volume", "list", "-q")
	if err != nil {
		// Fallback to table output if -q is unsupported in a future CLI change.
		out, err = w.runCLI(ctx, "volume", "list")
		if err != nil {
			return nil, err
		}
	}
	items := make([]string, 0)
	for _, line := range strings.Split(string(out.stdout), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		name := fields[len(fields)-1]
		if !strings.HasPrefix(name, "gam-workspace-") {
			continue
		}
		if err := w.workspace(ctx, name); err != nil {
			if errors.Is(err, ErrUnmanagedResource) || errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		items = append(items, name)
	}
	return items, nil
}
