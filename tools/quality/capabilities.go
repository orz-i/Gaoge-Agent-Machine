package main

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// capabilities uses the established real-environment harness and separately
// requires successful test events. A green go test process with missing or
// skipped capability tests cannot satisfy this command.
func (r *runner) capabilities() error {
	dir, err := os.MkdirTemp(r.reports, "capabilities-")
	if err != nil {
		return err
	}
	fmt.Println("Capability reports", dir)
	env, err := r.capabilityEnvironment(dir)
	if err != nil {
		return err
	}
	cmd := r.commandAt(r.root, env, "sh", "./scripts/verify-v03.sh")
	if runtime.GOOS == "windows" {
		cmd = r.commandAt(r.root, env, "pwsh", "-NoProfile", "-File", "scripts/verify-v03.ps1")
	}
	runErr := r.capture("capabilities.log", cmd, true)
	hostErr := checkAcceptanceReport(filepath.Join(dir, "capabilities-tests.jsonl"), requiredHostTests(runtime.GOOS))
	remoteErr := checkAcceptanceReport(filepath.Join(dir, "remote-node-tests.jsonl"), requiredRemoteNodeTests())
	// The script must run every phase, including legacy when requested.
	// These summaries can only come from this run's new report directory.
	return errors.Join(runErr, hostErr, remoteErr,
		requireTestPasses(filepath.Join(dir, "desktop-machine-summary.json"), requiredDesktopMachineTests()),
		requireTestPasses(filepath.Join(dir, "desktop-service-summary.json"), requiredDesktopServiceTests(os.Getenv(legacyDesktopBinary) != "")),
		requireTestPasses(filepath.Join(dir, "desktop-remote-summary.json"), requiredRemoteDesktopTests()),
		requireTestPasses(filepath.Join(dir, "go-test-summary.json"), requiredParallelTests()))
}

// Resolve the scripts' usual Docker selection before any build or container
// operation. Pin both the CLI and the SDK to the same local engine.
func (r *runner) capabilityEnvironment(dir string) ([]string, error) {
	host := os.Getenv("GAM_DOCKER_HOST")
	if host == "" {
		host = os.Getenv("DOCKER_HOST")
	}
	if host == "" {
		out, err := r.output("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
		if err != nil {
			return nil, fmt.Errorf("resolve local Docker context: %w", err)
		}
		host = strings.TrimSpace(string(out))
	}
	env, err := localDockerEnvironment(host)
	if err != nil {
		return nil, err
	}
	// The full ./... run may see only fixture inputs. Never forward external
	// device configurations, opt-ins, stale binaries or evidence paths.
	for _, key := range []string{
		"GAM_BROWSER_EXECUTABLE", "GAM_DOCKER_IMAGE", "GAM_DOCKER_VOLUME_IMAGE", "GAM_DOCKER_DESKTOP_IMAGE",
		"GAM_DESKTOP_BASE", "GAM_REMOTE_DOCKER_IMAGE", legacyDesktopBinary,
	} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	return append(env, "GAM_QUALITY_REPORT_DIR="+dir), nil
}

func localDockerEnvironment(host string) ([]string, error) {
	if !localDockerHost(host) {
		return nil, errors.New("GAM_DOCKER_HOST must select a local Docker socket, named pipe or loopback address")
	}
	return append(quickTestEnvironment(), "GAM_DOCKER_HOST="+host, "DOCKER_HOST="+host,
		"DOCKER_CONTEXT=", "BUILDKIT_HOST=", "BUILDX_BUILDER="), nil
}

func localDockerHost(host string) bool {
	if endpoint, ok := strings.CutPrefix(host, "tcp://"); ok {
		address, err := netip.ParseAddrPort(endpoint)
		return err == nil && address.Port() != 0 && address.Addr().IsLoopback()
	}
	return strings.HasPrefix(host, "unix:///") || strings.HasPrefix(strings.ReplaceAll(host, `\`, "/"), "npipe:////./pipe/")
}

const (
	integration = "github.com/orz-i/Gaoge-Agent-Machine/integration/"
	machine     = "github.com/orz-i/Gaoge-Agent-Machine/machine/"
)

func requiredRemoteNodeTests() []string {
	return withCases(integration+"TestRemoteDockerNode", "local_rejects_isolated")
}

func requiredHostTests(goos string) []string {
	const browser = machine + "browser/"
	required := []string{
		machine + "TestDockerLifecycle",
		machine + "TestDockerGuestFiles",
		machine + "TestDockerOperations",
		machine + "TestDockerPolicyEngine",
		machine + "TestDockerPolicyRejectImageVolumes",
		machine + "TestDockerScopeEngine",
		machine + "TestDockerTerminalInputDoesNotBlockLease",
		machine + "TestDockerTerminalLease",
		machine + "TestDockerDesktopFixture",
		machine + "TestDockerDesktopLegacyTextTakeover",
		machine + "TestDockerDesktopLegacyManualDisconnect",
		browser + "TestBrowserAcceptance",
		browser + "TestBrowserLiveEngine",
		integration + "TestServerProcess",
		integration + "TestRemoteService",
		integration + "TestRemoteAcceptanceFixture",
		integration + "TestBrowserService",
		integration + "TestDesktopService",
	}
	if goos == "windows" {
		required = append(required, browser+"TestBrowserEndsWithTerminatedOwner", integration+"TestServeConsoleClose")
	}
	return append(required, withCases(machine+"TestDockerDesktopLegacyIdleEditorLoss", "exit", "stall", "worker", "held-key")...)
}

func checkAcceptanceReport(input string, required []string) error {
	summary := input + ".summary.json"
	if err := summarizeTests(input, summary); err != nil {
		return err
	}
	return requireTestPasses(summary, required)
}
