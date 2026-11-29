package machine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/client"
)

// Opt in with an explicitly selected, preloaded Linux /bin/sh + sleep image.
// Never pull/build images, publish ports or enable networking. Cleanup uses only
// the exact IDs/names allocated here, never a list, prefix sweep or prune.
func TestDockerScopeEngine(t *testing.T) {
	image := os.Getenv("GAM_DOCKER_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_IMAGE to a preloaded image to verify Docker scopes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	host := os.Getenv("GAM_DOCKER_HOST")
	type owned struct {
		d     *Docker
		ws    string
		info  ContainerInfo
		alias string
	}
	trackMachine := func(d *Docker, id string) {
		t.Helper()
		if id == "" {
			return
		}
		t.Logf("own test container: %s", id)
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			// Raw removal also handles deliberately mismatched test labels/volumes
			// and failed assertions. This exact ID was returned by our create.
			if _, err := d.client.ContainerRemove(cleanup, id, client.ContainerRemoveOptions{Force: true}); err != nil {
				t.Error(err)
			}
		})
	}
	var resources [2]owned
	for i := range resources {
		r := &resources[i]
		var err error
		r.d, err = OpenScopedDocker(host, resourceName("gam-scope-test-"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := r.d.Close(); err != nil {
				t.Error(err)
			}
		})
		r.ws, err = r.d.CreateWorkspace(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("own test scope %s, workspace %s", r.d.scope, r.ws)
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if err := r.d.RemoveWorkspace(cleanup, r.ws); err != nil {
				t.Error(err)
			}
		})
		r.info, err = r.d.Create(ctx, ContainerConfig{Image: image, Workspace: r.ws})
		trackMachine(r.d, r.info.ID)
		if err != nil {
			t.Fatal(err)
		}
		c, err := r.d.client.ContainerInspect(ctx, r.info.ID, client.ContainerInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		r.alias = strings.TrimPrefix(c.Container.Name, "/")
		v, err := r.d.client.VolumeInspect(ctx, r.ws, client.VolumeInspectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if c.Container.Config.Labels["org.gaoge.gam.scope"] != r.d.scope || v.Volume.Labels["org.gaoge.gam.scope"] != r.d.scope {
			t.Fatal("scope labels were not persisted on both container and volume")
		}
		if err := r.d.Start(ctx, r.info.ID); err != nil {
			t.Fatal(err)
		}
	}

	for i, r := range resources {
		other := resources[1-i]
		if info, err := r.d.Create(ctx, ContainerConfig{Image: image, Workspace: other.ws}); !errors.Is(err, ErrUnmanagedResource) || info.ID != "" {
			trackMachine(r.d, info.ID)
			t.Fatalf("scope consumed foreign workspace: %+v %v", info, err)
		}
		if err := r.d.RemoveWorkspace(ctx, other.ws); !errors.Is(err, ErrUnmanagedResource) {
			t.Fatalf("scope removed foreign workspace: %v", err)
		}
		for _, id := range []string{other.info.ID, r.info.ID[:12], r.alias} {
			for name, action := range scopeTestActions() {
				if err := action(ctx, r.d, id); !errors.Is(err, ErrUnmanagedResource) {
					t.Fatalf("scope %s accepted %s for %q: %v", r.d.scope, name, id, err)
				}
			}
		}
		var out bytes.Buffer
		result, err := r.d.Run(ctx, r.info.ID, Command{Args: []string{"/bin/sh", "-c", "printf own-scope > marker; cat marker"}}, Streams{Stdout: &out})
		if err != nil || result.ExitCode == nil || *result.ExitCode != 0 || out.String() != "own-scope" {
			t.Fatalf("own resource unusable: %+v %q %v", result, out.String(), err)
		}
	}

	// A trusted daemon user can mislabel a container. Its label alone must never
	// authorize consuming another scope's volume, even at an extra mount point.
	a, b := resources[0], resources[1]
	for _, extraVolume := range []bool{false, true} {
		workspace := b.ws
		if extraVolume {
			workspace = a.ws
		}
		cfg, err := normalizeContainerConfig(ContainerConfig{Image: image, Workspace: workspace})
		if err != nil {
			t.Fatal(err)
		}
		hostConfig := containerHostConfig(cfg)
		if extraVolume {
			hostConfig.Mounts = append(hostConfig.Mounts, mount.Mount{Type: mount.TypeVolume, Source: b.ws, Target: "/data", VolumeOptions: &mount.VolumeOptions{NoCopy: true}})
		}
		created, err := a.d.client.ContainerCreate(ctx, client.ContainerCreateOptions{
			Name: resourceName("gam-machine-scope-test-"),
			Config: &container.Config{
				Image: a.info.Image, Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"exec sleep infinity"},
				Labels: a.d.resourceLabels(dockerMachineLabel),
			},
			HostConfig: hostConfig,
		})
		if err != nil {
			t.Fatal(err)
		}
		trackMachine(a.d, created.ID)
		for name, action := range scopeTestActions() {
			if err := action(ctx, a.d, created.ID); !errors.Is(err, ErrUnmanagedResource) {
				t.Fatalf("%s trusted container label over actual volume (extra=%t): %v", name, extraVolume, err)
			}
		}
	}

	// Reopen clients: labels, not process-local state, define ownership. The
	// mismatched test container must be absent from both verified scope lists.
	for _, r := range resources {
		reopened, err := OpenScopedDocker(host, r.d.scope)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := reopened.Close(); err != nil {
				t.Error(err)
			}
		})
		machines, err := reopened.ListMachines(ctx)
		if err != nil || len(machines) != 1 || machines[0].ID != r.info.ID {
			t.Fatalf("scope machine list: %+v %v", machines, err)
		}
		workspaces, err := reopened.ListWorkspaces(ctx)
		if err != nil || !reflect.DeepEqual(workspaces, []string{r.ws}) {
			t.Fatalf("scope workspace list: %v %v", workspaces, err)
		}
	}
}
