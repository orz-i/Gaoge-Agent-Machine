package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	legacyDesktopBinary = "GAM_STRICT_DESKTOP_LEGACY_BINARY"
	strictDesktop       = integration + "TestStrictDesktopService"
	remoteDesktop       = integration + "TestRemoteDesktopAcceptanceFixture"
	parallelDesktop     = machine + "TestDockerDesktopIsolationParallel"
)

func editorCases(parent string) []string {
	return withCases(parent, "gam.fixture.editor", "org.python.idle")
}

func requiredDesktopServiceTests(legacy bool) []string {
	required := []string{strictDesktop}
	for _, transport := range []string{"direct", "reverse", "mtls"} {
		required = append(required, editorCases(strictDesktop+"/"+transport)...)
	}
	if legacy {
		required = append(required, withCases(integration+"TestStrictDesktopLegacyServer", "direct", "reverse")...)
	}
	return required
}

func requiredParallelTests() []string {
	return append(editorCases(parallelDesktop), parallelDesktop+"/baseline", parallelDesktop+"/focus_restore")
}

func requiredRemoteDesktopTests() []string {
	return append(editorCases(remoteDesktop), remoteDesktop+"/rotate_operator")
}

func requiredDesktopMachineTests() []string {
	const worker = machine + "TestDockerDesktopWorker"
	const strict = machine + "TestDockerDesktopStrict"
	required := []string{
		worker + "Isolation", worker + "Protocol", worker + "SaveFailure", worker + "BoundedInput",
		strict + "Discovery", strict + "CloseFence", strict + "Handoff", strict + "Revocation",
	}
	for _, group := range [][]string{
		editorCases(worker + "Editors"), editorCases(worker + "SingleKeys"), editorCases(strict + "Editors"),
		withCases(worker+"TargetLoss", "focus", "restore", "dialog_restore", "resize", "overlay", "held", "mapping"),
		withCases(worker+"Reclamation", "startup_disconnect", "editor", "wedged", "xvfb", "launcher", "transport", "manager", "stopped_manager"),
		withCases(strict+"Contract", "interrupted"),
		withCases(strict+"CloseFaults", "replaced_directory", "replaced_lock", "hung_display", "hung_manager", "hung_worker"),
		withCases(strict+"InterruptedPTY", "cancel", "disconnect"),
		withCases(strict+"Faults", "editor_exit", "focus_restored", "stop_failure", "save_failure", "changed_installation"),
	} {
		required = append(required, group...)
	}
	return required
}

func desktopEnvironment() ([]string, error) {
	env, err := localDockerEnvironment(os.Getenv("GAM_DOCKER_HOST"))
	if err != nil {
		return nil, err
	}
	image := os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if strings.TrimSpace(image) == "" {
		return nil, errors.New("dedicated desktop acceptance requires GAM_DOCKER_DESKTOP_IMAGE")
	}
	return append(env, "GAM_DOCKER_DESKTOP_IMAGE="+image), nil
}

type desktopRun struct {
	name     string
	cmd      *exec.Cmd
	required []string
}

// The standalone command owns its build and reports. Never inherit a previously
// installed GAM_SERVER_BINARY or an evidence directory from another trial.
func (r runner) desktop() (err error) {
	env, err := desktopEnvironment()
	if err != nil {
		return err
	}
	r.reports, err = os.MkdirTemp(r.reports, "desktop-")
	if err != nil {
		return err
	}
	fmt.Println("Desktop reports", r.reports)
	binary, err := r.buildService("-race")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Remove(binary)) }()
	return r.runDesktopTests(env, binary)
}

func (r *runner) desktopFixture(binary string) error {
	if binary == "" {
		return errors.New("desktop fixture requires a freshly built GAM_SERVER_BINARY")
	}
	env, err := desktopEnvironment()
	if err != nil {
		return err
	}
	return r.runDesktopTests(env, binary)
}

func (r *runner) desktopRuns(env []string, binary, legacy string) []desktopRun {
	driver := r.commandAt(r.root, env, "go", "test", "-race", "-count=1", "-timeout=300s", "-json",
		"-run=^TestDockerDesktop(Worker.*|Strict.*)$", "./machine")
	serviceEnv := append(env, "GAM_STRICT_DESKTOP=1", "GAM_SERVER_BINARY="+binary)
	// This fixture owns its loopback mTLS server and a disposable machine.
	// TestRemoteDesktopAcceptance targets a separate operator-owned device.
	remote := r.commandAt(r.root, serviceEnv, "go", "test", "-race", "-count=1", "-timeout=180s", "-json",
		"-run=^TestRemoteDesktopAcceptanceFixture$", "./integration")
	pattern := "^TestStrictDesktopService$"
	if legacy != "" {
		serviceEnv = append(serviceEnv, legacyDesktopBinary+"="+legacy)
		pattern = "^TestStrictDesktop(Service|LegacyServer)$"
	}
	service := r.commandAt(r.root, serviceEnv, "go", "test", "-race", "-count=1", "-timeout=360s", "-json", "-run="+pattern, "./integration")
	// verify.py consumes this exact layout, including the Go package events.
	parallelEnv := append(env, "GAM_DESKTOP_PARALLEL=1", "GAM_DESKTOP_PARALLEL_EVIDENCE_DIR="+r.reports)
	parallel := r.commandAt(r.root, parallelEnv, "go", "test", "-race", "-count=1", "-timeout=240s", "-json",
		"-run=^TestDockerDesktopIsolationParallel$", "./machine")
	return []desktopRun{
		{"desktop-machine", driver, requiredDesktopMachineTests()},
		{"desktop-service", service, requiredDesktopServiceTests(legacy != "")},
		{"desktop-remote", remote, requiredRemoteDesktopTests()},
		{"go-test", parallel, requiredParallelTests()},
	}
}

func (r *runner) runDesktopTests(env []string, binary string) error {
	legacy := os.Getenv(legacyDesktopBinary)
	if legacy == "" {
		fmt.Println("Legacy desktop server not tested (no GAM_STRICT_DESKTOP_LEGACY_BINARY)")
	} else {
		var err error
		legacy, err = filepath.Abs(legacy)
		if err != nil {
			return err
		}
	}
	for _, run := range r.desktopRuns(env, binary, legacy) {
		fmt.Println("Desktop acceptance", run.name, run.cmd.Args[1:])
		if err := r.runTests(run.name, run.cmd, run.required); err != nil {
			return err
		}
	}
	return nil
}
