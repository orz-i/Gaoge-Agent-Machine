package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestTestSummaryRetainsSkipsAndRejectsBrokenStreams(t *testing.T) {
	dir := t.TempDir()
	input, output := filepath.Join(dir, "tests.jsonl"), filepath.Join(dir, "summary.json")
	data := `{"Action":"pass","Package":"p","Test":"TestUnit"}
{"Action":"skip","Package":"p","Test":"TestDocker"}
{"Action":"pass","Package":"p"}
`
	if err := os.WriteFile(input, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := summarizeTests(input, output); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Passed  int
		Skipped []string
	}
	if err = json.Unmarshal(raw, &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Passed != 1 || strings.Join(summary.Skipped, ",") != "p/TestDocker" {
		t.Fatalf("unexpected summary: %s", raw)
	}
	for _, broken := range []string{"", "not json", `{"Action":"pass","Package":"p"}`} {
		if err = os.WriteFile(input, []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		if err = summarizeTests(input, output); err == nil {
			t.Fatalf("accepted empty or malformed stream: %q", broken)
		}
	}
}

func TestQuickTestEnvironmentDisablesExternalCapabilitiesAndRequiresRace(t *testing.T) {
	t.Setenv("GAM_SERVER_BINARY", "unexpected-server")
	env := strings.Join(quickTestEnvironment(), "\n")
	if !strings.Contains(env, "GAM_SERVER_BINARY=\n") || !strings.Contains(env, "CGO_ENABLED=1") {
		t.Fatalf("quick tests do not isolate capabilities or require race: %s", env)
	}
	got := productPackages("example/machine\nexample/tools/quality\nexample/client\n")
	if got != "example/machine,example/client" {
		t.Fatalf("product coverage includes tooling: %q", got)
	}
}

func TestCapturePreservesChildFailureAndReport(t *testing.T) {
	r := &runner{reports: t.TempDir()}
	cmd := exec.Command(os.Args[0], "-test.run=^TestCaptureChild$")
	cmd.Env = append(os.Environ(), "QUALITY_CAPTURE_HELPER=1")
	err := r.capture("failed.txt", cmd, false)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("child failure was lost: %v", err)
	}
	output, err := os.ReadFile(filepath.Join(r.reports, "failed.txt"))
	if err != nil || string(output) != "reachable finding\n" {
		t.Fatalf("failure report missing: %q, %v", output, err)
	}
}

func TestCaptureChild(t *testing.T) {
	if os.Getenv("QUALITY_CAPTURE_HELPER") != "1" {
		return
	}
	if _, err := fmt.Fprintln(os.Stdout, "reachable finding"); err != nil {
		t.Fatal(err)
	}
	os.Exit(7)
}

func TestAcceptanceRequiresExactTopLevelPass(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summary.json")
	base := "github.com/orz-i/Gaoge-Agent-Machine/integration/"
	for _, observed := range []testSummary{
		{Skipped: []string{base + "TestServerProcess"}},
		{PassedTests: []string{base + "TestServerProcess/child"}},
	} {
		if err := writeJSON(path, observed); err != nil {
			t.Fatal(err)
		}
		if err := requireTestPasses(path, []string{"TestServerProcess"}); err == nil {
			t.Fatalf("accepted skipped or missing parent test: %+v", observed)
		}
	}
	if err := writeJSON(path, testSummary{PassedTests: []string{base + "TestServerProcess"}}); err != nil {
		t.Fatal(err)
	}
	if err := requireTestPasses(path, []string{"TestServerProcess"}); err != nil {
		t.Fatal(err)
	}
}

func TestAcceptanceSupportsCompletePathsWithoutChangingShortNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summary.json")
	full := "github.com/orz-i/Gaoge-Agent-Machine/machine/TestDockerPolicy"
	short := "github.com/orz-i/Gaoge-Agent-Machine/integration/TestServerProcess"
	if err := writeJSON(path, testSummary{PassedTests: []string{full, short}}); err != nil {
		t.Fatal(err)
	}
	if err := requireTestPasses(path, []string{full, "TestServerProcess"}); err != nil {
		t.Fatal(err)
	}
	for _, observed := range []testSummary{
		{Skipped: []string{full}, PassedTests: []string{short}},
		{PassedTests: []string{full + "/child", short}},
		{PassedTests: []string{"github.com/orz-i/Gaoge-Agent-Machine/client/TestDockerPolicy", short}},
		{Failed: 1, PassedTests: []string{full, short}},
	} {
		if err := writeJSON(path, observed); err != nil {
			t.Fatal(err)
		}
		if err := requireTestPasses(path, []string{full}); err == nil {
			t.Fatalf("accepted missing exact package/test: %+v", observed)
		}
	}
}

func requireExactEvidence(t *testing.T, required []string, test string) {
	t.Helper()
	i := slices.Index(required, test)
	if i < 0 {
		t.Fatalf("missing requirement %s", test)
	}
	wrong := slices.Clone(required)
	wrong[i] = "unrelated/" + test
	path := filepath.Join(t.TempDir(), "summary.json")
	for _, summary := range []testSummary{
		{PassedTests: wrong},
		{PassedTests: required, Skipped: []string{test}},
		{PassedTests: append(slices.Clone(required), test)},
	} {
		if err := writeJSON(path, summary); err != nil {
			t.Fatal(err)
		}
		if err := requireTestPasses(path, required); err == nil {
			t.Fatalf("accepted invalid evidence for %s", test)
		}
	}
}

func TestNativeCoverageRequiresComparableAncestorInCI(t *testing.T) {
	r := baselineFixtureRunner(t, nil, `if Value() != 1 { t.Fatal("bad value") }`)
	first := strings.TrimSpace(fixtureGit(t, r, "rev-parse", "HEAD"))
	fixtureGit(t, r, "-c", "user.name=Quality Test", "-c", "user.email=quality@example.invalid",
		"-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "candidate fixture")
	next := strings.TrimSpace(fixtureGit(t, r, "rev-parse", "HEAD"))
	for _, tc := range []struct {
		name, input string
		ci          bool
		want        string
		valid       bool
	}{
		{"local without comparison", "", false, "", true},
		{"CI without baseline", "", true, "", false},
		{"unavailable commit", strings.Repeat("0", 40), true, "", false},
		{"noncommit", "HEAD^{tree}", true, "", false},
		{"explicit SHA", first, true, first, true},
		{"scheduled parent", "HEAD^1", true, first, true},
		{"self comparison", next, true, "", false},
		{"local worktree versus HEAD", "HEAD", false, next, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := r.coverageBaseline(tc.input, tc.ci)
			if (err == nil) != tc.valid || got != tc.want {
				t.Fatalf("baseline = %q, %v; want %q, valid=%v", got, err, tc.want, tc.valid)
			}
		})
	}
	fixtureGit(t, r, "checkout", "-q", "--detach", first)
	if _, err := r.coverageBaseline(next, true); err == nil {
		t.Fatal("accepted a baseline outside the candidate ancestry")
	}
}

func TestBaselineCoverageCleansOnlyItsOwnWorktree(t *testing.T) {
	for _, failTest := range []bool{false, true} {
		t.Run(fmt.Sprintf("testFailure=%v", failTest), func(t *testing.T) {
			testBody := `if err := os.WriteFile("test-output.txt", []byte("fixture"), 0600); err != nil { t.Fatal(err) }; if Value() != 1 { t.Fatal("bad value") }`
			if failTest {
				testBody += `; t.Fatal("intentional baseline test failure")`
			}
			r := baselineFixtureRunner(t, []string{"os"}, testBody)
			other := filepath.Join(t.TempDir(), "other-worktree")
			fixtureGit(t, r, "worktree", "add", "--detach", other, "HEAD")
			t.Cleanup(func() { fixtureGit(t, r, "worktree", "remove", "--force", other) })
			sentinel := filepath.Join(other, "keep-untracked.txt")
			if err := os.WriteFile(sentinel, []byte("another user's tree"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := fixtureGit(t, r, "worktree", "list", "--porcelain")
			counts, err := r.baselineCoverage("HEAD")
			if (err != nil) != failTest {
				t.Fatalf("baseline test failure=%v: counts=%+v, error=%v", failTest, counts, err)
			}
			if !failTest && counts != (coverageCounts{Covered: 1, Total: 1}) {
				t.Fatalf("unexpected baseline counts: %+v", counts)
			}
			if after := fixtureGit(t, r, "worktree", "list", "--porcelain"); before != after {
				t.Fatalf("baseline changed worktree registrations:\nbefore:%s\nafter:%s", before, after)
			}
			if _, err := os.Stat(sentinel); err != nil {
				t.Fatalf("another tree was modified: %v", err)
			}
		})
	}
}

func TestBaselineCoverageRetainsTreeWhenGitRefusesCleanup(t *testing.T) {
	testBody := `if err := os.WriteFile("test-output.txt", []byte("fixture"), 0600); err != nil { t.Fatal(err) }; if out, err := exec.Command("git", "worktree", "lock", ".").CombinedOutput(); err != nil { t.Fatalf("lock worktree: %s, %v", out, err) }; if Value() != 1 { t.Fatal("bad value") }`
	r := baselineFixtureRunner(t, []string{"os", "os/exec"}, testBody)
	counts, err := r.baselineCoverage("HEAD")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || counts.Total != 1 {
		t.Fatalf("cleanup failure was lost: counts=%+v, error=%v", counts, err)
	}
	listing := fixtureGit(t, r, "worktree", "list", "--porcelain")
	var baseline string
	for _, line := range strings.Split(listing, "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok && strings.Contains(filepath.Base(path), "gam-quality-base-") {
			baseline = path
		}
	}
	if baseline == "" {
		t.Fatalf("registered baseline tree missing: %s", listing)
	}
	t.Cleanup(func() {
		fixtureGit(t, r, "worktree", "unlock", baseline)
		fixtureGit(t, r, "worktree", "remove", "--force", baseline)
	})
	if strings.Contains(listing, "prunable") {
		t.Fatalf("cleanup destroyed registered tree: %s", listing)
	}
	if _, err := os.Stat(filepath.Join(baseline, "test-output.txt")); err != nil {
		t.Fatalf("refused cleanup removed the tree: %v", err)
	}
}

func TestBaselineCoverageRejectsInvalidRefWithoutAddingTree(t *testing.T) {
	r := baselineFixtureRunner(t, nil, `if Value() != 1 { t.Fatal("bad value") }`)
	before := fixtureGit(t, r, "worktree", "list", "--porcelain")
	if _, err := r.baselineCoverage("refs/heads/quality-nonexistent"); err == nil {
		t.Fatal("accepted missing baseline ref")
	}
	if after := fixtureGit(t, r, "worktree", "list", "--porcelain"); before != after {
		t.Fatalf("invalid ref left a registration: %s", after)
	}
}

func fixtureRunner(t *testing.T) *runner {
	t.Helper()
	goEnv := exec.Command("go", "env", "GOROOT")
	goEnv.Env = append(os.Environ(), "GOTOOLCHAIN="+runtime.Version())
	goRoot, err := goEnv.Output()
	if err != nil {
		t.Fatal(err)
	}
	// The fixture repository defines TestValue, not the production SDK or UIA packages.
	return &runner{root: t.TempDir(), reports: t.TempDir(), config: configuration{Go: runtime.Version()}, goBin: filepath.Join(strings.TrimSpace(string(goRoot)), "bin"), nativeTests: func(string, bool) []string { return []string{"example.com/root/TestValue"} }}
}

func baselineFixtureRunner(t *testing.T, imports []string, testBody string) *runner {
	t.Helper()
	r := fixtureRunner(t)
	r.nativeTests = func(string, bool) []string { return []string{"example.com/baselinefixture/TestValue"} }
	quotedImports := []string{`"testing"`}
	for _, name := range imports {
		quotedImports = append(quotedImports, fmt.Sprintf("%q", name))
	}
	files := map[string]string{
		"go.mod":          "module example.com/baselinefixture\n\ngo 1.26.0\n",
		"fixture.go":      "package baselinefixture\nfunc Value() int { return 1 }\n",
		"fixture_test.go": "package baselinefixture\nimport (" + strings.Join(quotedImports, ";") + ")\nfunc TestValue(t *testing.T) { " + testBody + " }\n",
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(r.root, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixtureGit(t, r, "init", "-q")
	fixtureGit(t, r, "add", ".")
	fixtureGit(t, r, "-c", "user.name=Quality Test", "-c", "user.email=quality@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "baseline fixture")
	return r
}

func fixtureGit(t *testing.T, r *runner, args ...string) string {
	t.Helper()
	cmd := r.commandAt(r.root, nil, "git", args...)
	cmd.Stderr = nil
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s, %v", args, output, err)
	}
	return string(output)
}

func TestPinnedGoDriverSurvivesLegacyVersionProbe(t *testing.T) {
	r := fixtureRunner(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GOROOT", t.TempDir())
	cmd := r.commandAt(t.TempDir(), []string{"QUALITY_GO_DRIVER_HELPER=1"}, os.Args[0], "-test.run=^TestGoDriverChild$")
	output, err := cmd.Output()
	if err != nil || !strings.Contains(string(output), "go version "+runtime.Version()+" ") || !strings.Contains(string(output), filepath.Dir(r.goBin)) {
		t.Fatalf("legacy probe could not find the pinned Go driver: %s, %v", output, err)
	}
}

func TestGoDriverChild(t *testing.T) {
	if os.Getenv("QUALITY_GO_DRIVER_HELPER") != "1" {
		return
	}
	cmd := exec.Command("go", "version")
	cmd.Env = append(os.Environ(), "GO111MODULE=off")
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(os.Stdout, "%s%s\n", output, os.Getenv("GOROOT")); err != nil {
		t.Fatal(err)
	}
}

func TestNativeEvidenceKeepsWindowsControlsInBothRuns(t *testing.T) {
	control := machine + "hostdesktop/TestWindowsUIARealControls"
	reject := "github.com/orz-i/Gaoge-Agent-Machine/client/local/TestVerifiedDiscoveryAndOwnedShutdown/both_old"
	for _, candidate := range []bool{true, false} {
		required := requiredNativeTests("windows", candidate)
		requireExactEvidence(t, required, control)
		if slices.Contains(required, reject) != candidate {
			t.Fatalf("wrong candidate-only evidence selection: %v", required)
		}
		if slices.Contains(requiredNativeTests("darwin", candidate), control) {
			t.Fatal("Windows-only controls required on macOS")
		}
	}
}
