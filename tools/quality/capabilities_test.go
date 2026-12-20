package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCapabilityGateSeparatesDesktopAndBrowserEvidence(t *testing.T) {
	const machine = "github.com/orz-i/Gaoge-Agent-Machine/machine/"
	const browser = machine + "browser/"
	for _, goos := range []string{"linux", "darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			required := requiredHostTests(goos)
			for _, test := range []string{browser + "TestBrowserEndsWithTerminatedOwner", integration + "TestServeConsoleClose"} {
				if slices.Contains(required, test) != (goos == "windows") {
					t.Fatalf("incorrect platform requirement for %s", test)
				}
			}
			for _, test := range []string{
				browser + "TestBrowserAcceptance", browser + "TestBrowserLiveEngine", integration + "TestBrowserService", integration + "TestRemoteAcceptanceFixture",
			} {
				if !slices.Contains(required, test) {
					t.Fatalf("missing capability requirement %s", test)
				}
			}
			if slices.Contains(required, machine+"TestDockerDesktopStrictDiscovery") || slices.Contains(required, integration+"TestStrictDesktopService") {
				t.Fatal("desktop evidence must come from the separate desktop phase")
			}
			if !slices.Contains(requiredDesktopMachineTests(), machine+"TestDockerDesktopStrictDiscovery") || !slices.Contains(requiredDesktopServiceTests(), integration+"TestStrictDesktopService") {
				t.Fatal("strict desktop evidence is missing from the desktop phase")
			}
			path := filepath.Join(t.TempDir(), "summary.json")
			for i, test := range required {
				if strings.HasPrefix(test, machine+"TestBrowser") {
					t.Fatalf("retired browser package required: %s", test)
				}
				if !strings.HasPrefix(test, browser) {
					continue
				}
				passed := slices.Clone(required)
				passed[i] = machine + strings.TrimPrefix(test, browser)
				passed = append(passed, test+"/child")
				if err := writeJSON(path, testSummary{PassedTests: passed}); err != nil {
					t.Fatal(err)
				}
				if err := requireTestPasses(path, required); err == nil || !strings.Contains(err.Error(), test) {
					t.Fatalf("old package or subtest satisfied %s: %v", test, err)
				}
			}
		})
	}
}

func TestCapabilityRemoteNodeRequiresIsolationRefusalInItsOwnReport(t *testing.T) {
	const node = integration + "TestRemoteDockerNode"
	for _, test := range []string{node, node + "/local_rejects_isolated"} {
		requireExactEvidence(t, requiredRemoteNodeTests(), test)
	}
	for _, tests := range [][]string{requiredRemoteNodeTests(), requiredRemoteDesktopTests()} {
		for _, test := range tests {
			if slices.Contains(requiredHostTests("linux"), test) {
				t.Fatalf("%s must run outside the 150s host phase", test)
			}
		}
	}
}

func TestCapabilityEnvironmentLimitsFullSuiteToLocalFixtures(t *testing.T) {
	r := fixtureRunner(t)
	const host = "unix:///fixture.sock"
	fixture := map[string]string{
		"GAM_DOCKER_HOST": host, "GAM_DOCKER_IMAGE": "node:local", "GAM_DOCKER_VOLUME_IMAGE": "volume:local",
		"GAM_DOCKER_DESKTOP_IMAGE": "fixture:xvfb", "GAM_BROWSER_EXECUTABLE": "browser", "GAM_REMOTE_DOCKER_IMAGE": "node:local",
	}
	for key, value := range fixture {
		t.Setenv(key, value)
	}
	t.Setenv("DOCKER_HOST", "ssh://other")
	t.Setenv("GAM_QUALITY_REPORT_DIR", "stale")
	external := []string{
		"DOCKER_CONTEXT", "BUILDKIT_HOST", "BUILDX_BUILDER", "GAM_REMOTE_DESKTOP", "GAM_REMOTE_DESKTOP_CONFIG",
		"GAM_REMOTE_ACCEPTANCE_CONFIG", "GAM_REMOTE_ACCEPTANCE_PHASE", "GAM_REMOTE_RESTART_CONFIRMED", "GAM_REMOTE_LINUX_BINARY",
		"GAM_SERVER_BINARY", "GAM_STRICT_DESKTOP", "GAM_DESKTOP_PARALLEL", "GAM_DESKTOP_IME",
		"GAM_WSLC_GUEST_IMAGE", "GAM_DESKTOP_PARALLEL_EVIDENCE_DIR", "GAM_UNRELATED_OPT_IN",
	}
	for _, key := range external {
		t.Setenv(key, "stale")
	}
	env, err := r.capabilityEnvironment(r.reports)
	if err != nil {
		t.Fatal(err)
	}
	values := make(map[string]string)
	for _, entry := range r.commandAt(r.root, env, "go").Environ() {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	for _, key := range external {
		if values[key] != "" {
			t.Fatalf("inherited %s", key)
		}
	}
	fixture["DOCKER_HOST"] = host
	fixture["GAM_QUALITY_REPORT_DIR"] = r.reports
	fixture["CGO_ENABLED"] = "1"
	fixture["GOFLAGS"] = "-mod=readonly"
	for key, value := range fixture {
		if values[key] != value {
			t.Errorf("%s lost the selected fixture value", key)
		}
	}
	t.Setenv("GAM_DOCKER_HOST", "")
	for _, remote := range []string{"tcp://host:2375", "tcp://192.0.2.1:2375", "ssh://host", "npipe:////host/pipe/docker_engine"} {
		t.Setenv("DOCKER_HOST", remote)
		if _, err := r.capabilityEnvironment(r.reports); err == nil {
			t.Errorf("accepted inherited remote Docker host %q", remote)
		}
	}
	for _, local := range []string{"npipe:////./pipe/dockerDesktopLinuxEngine", "tcp://127.0.0.1:2375", "tcp://[::1]:2375"} {
		t.Setenv("DOCKER_HOST", local)
		if _, err := r.capabilityEnvironment(r.reports); err != nil {
			t.Fatalf("rejected local engine %s: %v", local, err)
		}
	}
}

func TestCapabilityEvidenceRequiresActualPasses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capabilities.jsonl")
	if err := checkAcceptanceReport(path, []string{"TestStrictDesktopService"}); err == nil {
		t.Fatal("missing capability report passed")
	}
	for _, stream := range []string{
		`{"Action":"pass","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestOther"}
{"Action":"skip","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestStrictDesktopService"}
`,
		`{"Action":"pass","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestStrictDesktopService"}
{"Action":"skip","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestStrictDesktopService"}
`,
		`{"Action":"pass","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestStrictDesktopService"}
broken report`,
	} {
		if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkAcceptanceReport(path, []string{"TestStrictDesktopService"}); err == nil {
			t.Fatal("missing or damaged capability evidence passed")
		}
	}
	stream := `{"Action":"pass","Package":"github.com/orz-i/Gaoge-Agent-Machine/machine","Test":"TestDockerLifecycle"}
`
	if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkAcceptanceReport(path, []string{"github.com/orz-i/Gaoge-Agent-Machine/machine/TestDockerLifecycle"}); err != nil {
		t.Fatalf("actual capability pass rejected: %v", err)
	}
}
