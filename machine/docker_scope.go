package machine

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

const dockerScopeLabel = "org.gaoge.gam.scope"

var (
	dockerScopePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	fullDockerContainerID = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// OpenScopedDocker limits resource access to GAM containers and local workspace
// volumes carrying the exact scope label. A scope is 1-63 ASCII letters, digits,
// dots, underscores or hyphens, starting with a letter or digit; it is never
// normalized. Scoped machine operations require the full 64-character Docker ID.
// Labels persist ownership across clients without a separate registry.
// This is for a trusted single-operator service, not a security boundary against
// other daemon users, who can create resources bearing the same labels.
func OpenScopedDocker(host, scope string) (*Docker, error) {
	if !dockerScopePattern.MatchString(scope) {
		return nil, errors.New("invalid Docker scope: require 1-63 ASCII letters, digits, dots, underscores or hyphens, starting with a letter or digit")
	}
	d, err := OpenDocker(host)
	if err != nil {
		return nil, err
	}
	d.scope = scope
	return d, nil
}

func (d *Docker) resourceLabels(kind string) map[string]string {
	labels := map[string]string{dockerOwnerLabel: kind}
	if d.scope != "" {
		labels[dockerScopeLabel] = d.scope
	}
	return labels
}

func (d *Docker) ownsResource(labels map[string]string, kind string) bool {
	return labels[dockerOwnerLabel] == kind && (d.scope == "" || labels[dockerScopeLabel] == d.scope)
}

// Recheck the actual volumes, not just the container's label or mount name.
// All machine consumers pass through inspectOwned, including exec, files and
// operations. Bind mounts and other external mount types have no GAM ownership.
func (d *Docker) scopedMachineVolumes(ctx context.Context, c container.InspectResponse) error {
	workspace := false
	for _, m := range c.Mounts {
		if m.Destination == dockerWorkspacePath {
			if workspace || m.Type != mount.TypeVolume {
				return ErrUnmanagedResource
			}
			workspace = true
		}
		switch m.Type {
		case mount.TypeVolume:
			if err := d.workspace(ctx, m.Name); err != nil {
				return fmt.Errorf("machine volume: %w", err)
			}
		case mount.TypeTmpfs:
			// Private scratch storage is not an external resource.
		default:
			return ErrUnmanagedResource
		}
	}
	if !workspace {
		return ErrUnmanagedResource
	}
	return nil
}

func (d *Docker) scopedResourceFilters(kind string) (client.Filters, error) {
	if d.scope == "" {
		return nil, errors.New("Docker resource listing requires a scope")
	}
	return make(client.Filters).Add("label", dockerOwnerLabel+"="+kind, dockerScopeLabel+"="+d.scope), nil
}

// ListMachines lists only this scope's verified GAM machines, including stopped
// machines. Filters narrow discovery; inspection verifies ownership and volumes.
func (d *Docker) ListMachines(ctx context.Context) ([]ContainerInfo, error) {
	filters, err := d.scopedResourceFilters(dockerMachineLabel)
	if err != nil {
		return nil, err
	}
	r, err := d.client.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: filters})
	if err != nil {
		return nil, err
	}
	items := make([]ContainerInfo, 0, len(r.Items))
	for _, c := range r.Items {
		if !d.ownsResource(c.Labels, dockerMachineLabel) {
			continue
		}
		info, err := d.Inspect(ctx, c.ID)
		if errors.Is(err, ErrUnmanagedResource) {
			continue
		}
		if err != nil {
			return nil, err
		}
		items = append(items, info)
	}
	return items, nil
}

// ListWorkspaces lists only this scope's verified GAM local workspace volumes.
func (d *Docker) ListWorkspaces(ctx context.Context) ([]string, error) {
	filters, err := d.scopedResourceFilters(dockerWorkspaceLabel)
	if err != nil {
		return nil, err
	}
	r, err := d.client.VolumeList(ctx, client.VolumeListOptions{Filters: filters})
	if err != nil {
		return nil, err
	}
	items := make([]string, 0, len(r.Items))
	for _, v := range r.Items {
		if !d.ownsResource(v.Labels, dockerWorkspaceLabel) {
			continue
		}
		if err := d.workspace(ctx, v.Name); err != nil {
			if errors.Is(err, ErrUnmanagedResource) {
				continue
			}
			return nil, err
		}
		items = append(items, v.Name)
	}
	return items, nil
}
