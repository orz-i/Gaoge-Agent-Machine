package server

import (
	"errors"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestWSLCRequiresStartupConsentForUnboundedPids(t *testing.T) {
	t.Parallel()
	cfg := Config{ContainerRuntime: "wslc", DockerScope: "test-scope"}
	if err := validateContainerRuntimeConfig(cfg); !errors.Is(err, machine.ErrWSLCPidsUnsupported) {
		t.Fatalf("expected fail-closed startup, got %v", err)
	}
	cfg.WSLCOptions.AllowUnboundedPids = true
	if err := validateContainerRuntimeConfig(cfg); err != nil {
		t.Fatalf("explicit compatibility consent: %v", err)
	}
	cfg.ContainerRuntime = "docker"
	if err := validateContainerRuntimeConfig(cfg); err == nil {
		t.Fatal("WSLC-only consent must be rejected for Docker")
	}
}
