package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func closeDockerTest(t *testing.T, closer io.Closer) {
	t.Helper()
	if err := closer.Close(); err != nil {
		t.Error(err)
	}
}

func writeDockerTestJSON(t *testing.T, w io.Writer, value any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}

func writeDockerTestString(t *testing.T, w io.Writer, value string) {
	t.Helper()
	if _, err := io.WriteString(w, value); err != nil {
		t.Error(err)
	}
}

// The integration test uses only an explicitly selected, preloaded image.
// It allocates unique GAM resources and cleans up only those resources.
func TestDockerLifecycle(t *testing.T) {
	image := os.Getenv("GAM_DOCKER_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_IMAGE to run against a Docker Engine")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	d, err := OpenDocker(os.Getenv("GAM_DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeDockerTest(t, d)
	workspace, err := d.CreateWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// A new client is needed because the test's client has been closed.
		c, err := OpenDocker(os.Getenv("GAM_DOCKER_HOST"))
		if err != nil {
			t.Error(err)
			return
		}
		defer closeDockerTest(t, c)
		if err = c.RemoveWorkspace(cleanup, workspace); err != nil {
			t.Error(err)
		}
	})
	create := func() ContainerInfo {
		t.Helper()
		info, err := d.Create(ctx, ContainerConfig{Image: image, Workspace: workspace})
		if info.ID != "" {
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				c, e := OpenDocker(os.Getenv("GAM_DOCKER_HOST"))
				if e != nil {
					t.Error(e)
					return
				}
				defer closeDockerTest(t, c)
				// The first machine may have been explicitly removed already.
				if _, e = c.Inspect(cleanup, info.ID); e == nil {
					if e = c.Stop(cleanup, info.ID); e != nil {
						t.Error(e)
					}
					if e = c.Remove(cleanup, info.ID); e != nil {
						t.Error(e)
					}
				}
			})
		}
		if err != nil {
			t.Fatal(err)
		}
		if info.ID == "" || info.Workspace != workspace || info.DockerState != "created" {
			t.Fatalf("unexpected machine: %+v", info)
		}
		if err = d.Start(ctx, info.ID); err != nil {
			t.Fatal(err)
		}
		running, err := d.Inspect(ctx, info.ID)
		if err != nil || running.State != Running {
			t.Fatalf("running: %+v %v", running, err)
		}
		return running
	}
	run := func(id string, req Command, input string, code int) (string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		streams := Streams{Stdout: &stdout, Stderr: &stderr}
		if input != "" {
			streams.Stdin = strings.NewReader(input)
		}
		result, err := d.Run(ctx, id, req, streams)
		if err != nil || result.ID == "" || result.ExitCode == nil || *result.ExitCode != code {
			t.Fatalf("run %+v: %+v stdout=%q stderr=%q err=%v", req, result, stdout.String(), stderr.String(), err)
		}
		return stdout.String(), stderr.String()
	}
	first := create()
	stdout, stderr := run(first.ID, Command{Args: []string{"/bin/sh", "-c", "cat > result; cat result; printf warning >&2; exit 7"}}, "persistent", 7)
	if stdout != "persistent" || stderr != "warning" {
		t.Fatalf("streams %q %q", stdout, stderr)
	}
	if _, err = d.Run(ctx, first.ID, Command{Args: []string{"/bin/true"}, Dir: "../"}, Streams{}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("directory: %v", err)
	}
	if err = d.Remove(ctx, first.ID); err == nil {
		t.Fatal("running machine was removed")
	}
	if err = d.Stop(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	stopped, err := d.Inspect(ctx, first.ID)
	if err != nil || stopped.State != Stopped {
		t.Fatalf("stopped: %+v %v", stopped, err)
	}
	if err = d.Start(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if stdout, _ = run(first.ID, Command{Args: []string{"cat", "result"}}, "", 0); stdout != "persistent" {
		t.Fatalf("restart lost data: %q", stdout)
	}
	// A transport timeout must not claim a physical process exit.
	short, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	result, err := d.Run(short, first.ID, Command{Args: []string{"/bin/sh", "-c", "sleep 2"}}, Streams{})
	stop()
	if result.ID == "" || result.ExitCode != nil || !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("timeout: %+v %v", result, err)
	}
	if err = d.Stop(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if err = d.Remove(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	second := create()
	if second.ID == first.ID {
		t.Fatal("machine identity reused")
	}
	if stdout, _ = run(second.ID, Command{Args: []string{"cat", "result"}}, "", 0); stdout != "persistent" {
		t.Fatalf("recreate lost data: %q", stdout)
	}
	if err = d.RemoveWorkspace(ctx, workspace); err == nil {
		t.Fatal("in-use workspace was removed")
	}
	if err = d.RemoveWorkspace(ctx, "not-gam-managed"); !errors.Is(err, ErrUnmanagedResource) {
		t.Fatalf("unmanaged workspace: %v", err)
	}
}
