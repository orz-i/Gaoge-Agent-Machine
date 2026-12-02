package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// capabilities uses the established real-environment harness and separately
// requires successful test events. A green go test process with missing or
// skipped capability tests cannot satisfy this command.
func (r *runner) capabilities() error {
	dir, err := os.MkdirTemp(r.reports, "capabilities-")
	if err != nil {
		return err
	}
	env := []string{"GAM_QUALITY_REPORT_DIR=" + dir, "CGO_ENABLED=1"}
	cmd := r.commandAt(r.root, env, "sh", "./scripts/verify-v03.sh")
	if runtime.GOOS == "windows" {
		cmd = r.commandAt(r.root, env, "pwsh", "-NoProfile", "-File", "scripts/verify-v03.ps1")
	}
	runErr := r.capture("capabilities.log", cmd, true)
	machine := "github.com/orz-i/Gaoge-Agent-Machine/machine/"
	integration := "github.com/orz-i/Gaoge-Agent-Machine/integration/"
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
		machine + "TestBrowserAcceptance",
		integration + "TestServerProcess",
		integration + "TestRemoteService",
		integration + "TestBrowserService",
		integration + "TestDesktopService",
	}
	if runtime.GOOS == "windows" {
		required = append(required, machine+"TestBrowserEndsWithTerminatedOwner", integration+"TestServeConsoleClose")
	}
	hostErr := checkAcceptanceReport(filepath.Join(dir, "capabilities-tests.jsonl"), required)
	remoteErr := checkAcceptanceReport(filepath.Join(dir, "remote-node-tests.jsonl"), []string{integration + "TestRemoteDockerNode"})
	return errors.Join(runErr, hostErr, remoteErr)
}

func checkAcceptanceReport(input string, required []string) error {
	summary := input + ".summary.json"
	if err := summarizeTests(input, summary); err != nil {
		return err
	}
	return requireTestPasses(summary, required)
}
