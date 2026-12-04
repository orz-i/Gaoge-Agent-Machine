package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestContainerAndServeWSLCFlagValidation(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer

	// CLI container: --wslc-session requires --runtime wslc; --docker-host conflicts with --runtime wslc.
	if err := runContainer(context.Background(), []string{"workspace-create", "--wslc-session", "s1"}, nil, &bytes.Buffer{}, &stderr); err == nil || !strings.Contains(err.Error(), "--runtime wslc") {
		t.Fatalf("expected --runtime wslc error, got %v", err)
	}
	if err := runContainer(context.Background(), []string{"workspace-create", "--runtime", "wslc", "--docker-host", "tcp://127.0.0.1:2375"}, nil, &bytes.Buffer{}, &stderr); err == nil || !strings.Contains(err.Error(), "--docker-host") {
		t.Fatalf("expected --docker-host conflict error, got %v", err)
	}
	if err := runContainer(context.Background(), []string{"workspace-create", "--runtime", "bogus"}, nil, &bytes.Buffer{}, &stderr); err == nil || !strings.Contains(err.Error(), "unknown container runtime") {
		t.Fatalf("expected unknown runtime error, got %v", err)
	}
	if err := runContainer(context.Background(), []string{"workspace-create", "--wslc-allow-unbounded-pids"}, nil, &bytes.Buffer{}, &stderr); err == nil || !strings.Contains(err.Error(), "--runtime wslc") {
		t.Fatalf("expected WSLC-only consent flag rejection, got %v", err)
	}

	// Serve: --container-runtime wslc requires --docker-scope.
	if _, err := parseServeOptions([]string{"--container-runtime", "wslc"}, &stderr); err == nil || !strings.Contains(err.Error(), "--docker-scope") {
		t.Fatalf("expected --docker-scope requirement, got %v", err)
	}
	opts, err := parseServeOptions([]string{
		"--container-runtime", "wslc",
		"--docker-scope", "wslc-scope",
		"--wslc-session", "gam",
		"--wslc-workspace-vhd-bytes", "67108864",
		"--wslc-allow-unbounded-pids",
		"--image", "gam:guest",
	}, &stderr)
	if err != nil {
		t.Fatalf("parseServeOptions wslc: %v", err)
	}
	if opts.config.ContainerRuntime != "wslc" || opts.config.WSLCOptions.Session != "gam" || opts.config.WSLCOptions.WorkspaceVHDBytes != 67108864 || !opts.config.WSLCOptions.AllowUnboundedPids {
		t.Fatalf("unexpected parsed serve config: %+v", opts.config)
	}
}
