package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDesktopRequiresEveryTransportEditorAndControl(t *testing.T) {
	const service = "github.com/orz-i/Gaoge-Agent-Machine/integration/TestStrictDesktopService"
	const parallel = "github.com/orz-i/Gaoge-Agent-Machine/machine/TestDockerDesktopIsolationParallel"
	for _, path := range []string{"direct", "reverse", "mtls"} {
		for _, app := range []string{"", "/gam.fixture.editor", "/org.python.idle"} {
			requireExactEvidence(t, requiredDesktopServiceTests(), service+"/"+path+app)
		}
	}
	requireExactEvidence(t, requiredDesktopServiceTests(), service)
	for _, suffix := range []string{"", "/rotate_operator", "/gam.fixture.editor", "/org.python.idle"} {
		requireExactEvidence(t, requiredRemoteDesktopTests(), integration+"TestRemoteDesktopAcceptanceFixture"+suffix)
	}
	for _, suffix := range []string{"", "/baseline", "/focus_restore", "/gam.fixture.editor", "/org.python.idle"} {
		requireExactEvidence(t, requiredParallelTests(), parallel+suffix)
	}
	for _, name := range []string{"WorkerEditors", "WorkerIsolation", "WorkerReclamation/manager", "StrictCloseFence", "StrictInterruptedPTY/disconnect", "StrictHandoff", "StrictRevocation"} {
		requireExactEvidence(t, requiredDesktopMachineTests(), machine+"TestDockerDesktop"+name)
	}
}

func TestDesktopRejectsMissingEnvironmentBeforeBuild(t *testing.T) {
	r := fixtureRunner(t)
	t.Setenv("GAM_SERVER_BINARY", "stale")
	t.Setenv("GAM_DOCKER_HOST", " ")
	t.Setenv("GAM_DOCKER_DESKTOP_IMAGE", "")
	for _, key := range []string{"GAM_DOCKER_HOST", "GAM_DOCKER_DESKTOP_IMAGE"} {
		if err := r.check("desktop"); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("missing %s did not block desktop acceptance: %v", key, err)
		}
		t.Setenv(key, "unix:///fixture.sock")
	}
	if err := r.desktopFixture(""); err == nil {
		t.Fatal("accepted inherited server binary instead of a current build")
	}
}

func TestDesktopRunsIsolateOptIns(t *testing.T) {
	r := fixtureRunner(t)
	t.Setenv("GAM_DOCKER_HOST", "unix:///fixture.sock")
	t.Setenv("GAM_DOCKER_DESKTOP_IMAGE", "fixture:xvfb-1")
	for _, key := range []string{
		"GAM_SERVER_BINARY", "GAM_STRICT_DESKTOP", "GAM_DESKTOP_PARALLEL", "GAM_DESKTOP_PARALLEL_EVIDENCE_DIR",
		"GAM_BROWSER_EXECUTABLE", "GAM_REMOTE_DESKTOP", "GAM_REMOTE_DESKTOP_CONFIG", "GAM_REMOTE_ACCEPTANCE_CONFIG",
	} {
		t.Setenv(key, "stale")
	}
	env, err := desktopEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	runs := r.desktopRuns(env, "current")
	if len(runs) != 4 {
		t.Fatalf("expected four independent desktop phases, got %d", len(runs))
	}
	for _, run := range runs {
		args := run.cmd.Args
		flags := make(map[string]string)
		for _, arg := range args {
			key, value, _ := strings.Cut(arg, "=")
			flags[key] = value
		}
		budget, err := time.ParseDuration(flags["-timeout"])
		if err != nil || budget <= 150*time.Second || !slices.Contains(args, "-race") || flags["-count"] != "1" || !slices.Contains(args, "-json") {
			t.Fatalf("missing independent race run or time budget: %q", args)
		}
		values := make(map[string]string)
		for _, entry := range run.cmd.Environ() {
			key, value, _ := strings.Cut(entry, "=")
			if strings.HasPrefix(key, "GAM_") && value == "stale" {
				t.Fatalf("%s inherited %s", run.name, key)
			}
			values[key] = value
		}
		if values["GAM_DOCKER_HOST"] != "unix:///fixture.sock" || values["GAM_DOCKER_DESKTOP_IMAGE"] != "fixture:xvfb-1" {
			t.Fatalf("%s lost the selected Docker environment", run.name)
		}
		filter := regexp.MustCompile(flags["-run"])
		service := filter.MatchString("TestStrictDesktopService")
		remote := filter.MatchString("TestRemoteDesktopAcceptanceFixture")
		parallel := filter.MatchString("TestDockerDesktopIsolationParallel")
		if filter.MatchString("TestRemoteDesktopAcceptance") || filter.MatchString("TestRemoteAcceptance") || filter.MatchString("TestRemoteDockerNode") {
			t.Fatalf("%s selects a test outside its local desktop fixture", run.name)
		}
		if remote != (run.name == "desktop-remote") || remote && (!slices.Equal(run.required, requiredRemoteDesktopTests()) || service) {
			t.Fatalf("incorrect remote fixture selection or requirements for %s", run.name)
		}
		strict := service || remote
		if (values["GAM_STRICT_DESKTOP"] == "1") != strict || (values["GAM_DESKTOP_PARALLEL"] == "1") != parallel || strict && parallel {
			t.Fatalf("misplaced opt-in for %s", run.name)
		}
		if parallel && values["GAM_DESKTOP_PARALLEL_EVIDENCE_DIR"] != r.reports {
			t.Fatal("exported evidence outside this trial")
		}
		var wantCurrent string
		if strict {
			wantCurrent = "current"
		}
		if values["GAM_SERVER_BINARY"] != wantCurrent {
			t.Fatal("wrong current server")
		}
		for _, test := range run.required {
			pkg := "github.com/orz-i/Gaoge-Agent-Machine/" + strings.TrimPrefix(args[len(args)-1], "./") + "/"
			parent, _, _ := strings.Cut(strings.TrimPrefix(test, pkg), "/")
			if !filter.MatchString(parent) {
				t.Fatalf("%s does not run required test %s", run.name, test)
			}
		}
	}
}

func TestDesktopEvidenceRejectsSkippedChildAndFailedPackage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.jsonl")
	const passed = `{"Action":"pass","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestStrictDesktopService"}`
	for _, event := range []string{
		`{"Action":"skip","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration","Test":"TestStrictDesktopService/direct/new_case"}`,
		`{"Action":"fail","Package":"github.com/orz-i/Gaoge-Agent-Machine/integration"}`,
	} {
		if err := os.WriteFile(path, []byte(passed+"\n"+event), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkAcceptanceReport(path, []string{strictDesktop}); err == nil {
			t.Fatalf("accepted invalid desktop evidence: %s", event)
		}
	}
}

func TestStrictDesktopServiceStillRequiresAllTransportsAndRestart(t *testing.T) {
	got := requiredDesktopServiceTests()
	want := []string{
		strictDesktop,
		strictDesktop + "/fixture_isolation", strictDesktop + "/restart",
		strictDesktop + "/direct", strictDesktop + "/direct/gam.fixture.editor", strictDesktop + "/direct/org.python.idle",
		strictDesktop + "/reverse", strictDesktop + "/reverse/gam.fixture.editor", strictDesktop + "/reverse/org.python.idle",
		strictDesktop + "/mtls", strictDesktop + "/mtls/gam.fixture.editor", strictDesktop + "/mtls/org.python.idle",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("strict desktop fixture, transport or restart receipts missing: got %v", got)
	}
}
