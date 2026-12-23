package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type testSummary struct {
	Passed      int      `json:"passed"`
	Failed      int      `json:"failed"`
	Skipped     []string `json:"skipped"`
	PassedTests []string `json:"passedTests"`
}

func (r *runner) test() error {
	// Only the candidate must satisfy today's standalone protocol contracts.
	// Keep the root profile and its baseline on the same instrumentation path.
	ref, err := r.coverageBaseline(os.Getenv("QUALITY_BASE_REF"), os.Getenv("GITHUB_ACTIONS") == "true")
	if err != nil {
		return err
	}
	if err := r.testAPI(); err != nil {
		return err
	}
	coverage, err := r.testAt(r.root, "", false)
	if err != nil {
		return err
	}
	if ref == "" {
		fmt.Println("No coverage baseline selected; this local run is not comparative evidence.")
		return nil
	}
	if err := os.WriteFile(filepath.Join(r.reports, "base-source-sha.txt"), []byte(ref+"\n"), 0o644); err != nil {
		return err
	}
	baseline, err := r.baselineCoverage(ref)
	if err != nil {
		return err
	}
	if coverage.lessThan(baseline) {
		return fmt.Errorf("coverage decreased: %d/%d statements (%.1f%%), baseline %d/%d (%.1f%%) at %s; compare coverage-counts.json and base-coverage-counts.json", coverage.Covered, coverage.Total, coverage.percent(), baseline.Covered, baseline.Total, baseline.percent(), ref)
	}
	return nil
}

// Resolve the comparison once before running either suite: never treat a
// cancelled comparison, a missing input, or a CI self-comparison as a pass.
func (r *runner) coverageBaseline(ref string, ci bool) (string, error) {
	if ref == "" {
		if ci {
			return "", errors.New("native coverage requires QUALITY_BASE_REF in CI")
		}
		return "", nil
	}
	resolved, err := r.output("git", "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("resolve coverage baseline %q: %w", ref, err)
	}
	base := strings.TrimSpace(string(resolved))
	if ci {
		head, err := r.output("git", "rev-parse", "HEAD")
		if err != nil {
			return "", err
		}
		if base == strings.TrimSpace(string(head)) {
			return "", errors.New("CI coverage baseline must differ from the candidate commit")
		}
		if err := r.run("git", "merge-base", "--is-ancestor", base, "HEAD"); err != nil {
			return "", fmt.Errorf("coverage baseline %s must be an ancestor of the candidate: %w", base, err)
		}
	}
	fmt.Printf("Coverage baseline: %s (%s)\n", base, ref)
	return base, nil
}

func (r *runner) testAt(dir, prefix string, serial bool) (coverageCounts, error) {
	env := quickTestEnvironment()
	packages, err := r.commandAt(dir, env, "go", "list", "./...").Output()
	if err != nil {
		return coverageCounts{}, err
	}
	coverpkg := productPackages(string(packages))
	if coverpkg == "" {
		return coverageCounts{}, errors.New("no product packages found for coverage")
	}
	profile := filepath.Join(r.reports, prefix+"coverage.out")
	args := []string{"test", "-race", "-count=1", "-timeout=180s"}
	if serial {
		args = append(args, "-parallel=1")
	}
	args = append(args, "-covermode=atomic", "-coverpkg="+coverpkg, "-coverprofile="+profile, "-json", "./...")
	cmd := r.commandAt(dir, env, "go", args...)
	if err = r.runTests(prefix+"tests", cmd, r.nativeTests(runtime.GOOS, prefix == "")); err != nil {
		return coverageCounts{}, err
	}
	counts, err := readCoverageProfile(profile)
	if err != nil {
		return coverageCounts{}, err
	}
	if err = writeJSON(filepath.Join(r.reports, prefix+"coverage-counts.json"), counts); err != nil {
		return coverageCounts{}, err
	}
	output, err := r.commandAt(dir, env, "go", "tool", "cover", "-func="+profile).Output()
	if err != nil {
		return coverageCounts{}, err
	}
	if err = os.WriteFile(filepath.Join(r.reports, prefix+"coverage.txt"), output, 0o644); err != nil {
		return coverageCounts{}, err
	}
	fmt.Printf("%sproduct coverage: %.1f%% (%d/%d statements); race required; report: %s\n", prefix, counts.percent(), counts.Covered, counts.Total, r.reports)
	return counts, nil
}

// Native coverage cannot count a skipped Windows control fixture as evidence.
// Compare the same real fixture against the base; new SDK contracts apply only to the candidate.
func requiredNativeTests(goos string, candidate bool) []string {
	var required []string
	if goos == "windows" {
		required = append(required, machine+"hostdesktop/TestWindowsUIARealControls")
	}
	if candidate {
		const client = "github.com/orz-i/Gaoge-Agent-Machine/client/"
		required = append(required, client+"TestProbeRequiresExactAuthenticatedDocument", client+"TestShutdownIsFencedByVerifiedInstance")
		required = append(required, withCases(client+"local/TestVerifiedDiscoveryAndOwnedShutdown", "current", "old_saved", "old_live", "both_old", "future_live", "future_saved", "missing_live", "replacement")...)
	}
	return required
}

func (r *runner) runTests(name string, cmd *exec.Cmd, required []string) error {
	input := filepath.Join(r.reports, name+".jsonl")
	summary := filepath.Join(r.reports, name+"-summary.json")
	runErr := r.capture(name+".jsonl", cmd, false)
	if err := errors.Join(runErr, summarizeTests(input, summary)); err != nil {
		return fmt.Errorf("tests failed; see %s: %w", input, err)
	}
	if len(required) > 0 {
		return requireTestPasses(summary, required)
	}
	return nil
}

func productPackages(output string) string {
	var packages []string
	for _, pkg := range strings.Fields(output) {
		if !strings.Contains(pkg, "/tools/") {
			packages = append(packages, pkg)
		}
	}
	return strings.Join(packages, ",")
}

func quickTestEnvironment() []string {
	// The quick suite always has the same capability set. Explicit acceptance
	// scripts own Docker, browsers, container desktop and external service fixtures.
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(strings.ToUpper(key), "GAM_") {
			env = append(env, key+"=")
		}
	}
	return append(env, "CGO_ENABLED=1", "GOFLAGS=-mod=readonly")
}

func summarizeTests(input, output string) (err error) {
	f, err := os.Open(input)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	summary := testSummary{Skipped: []string{}, PassedTests: []string{}}
	var packageErr error
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		var event struct{ Action, Package, Test string }
		if err = json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return fmt.Errorf("invalid test JSON: %w", err)
		}
		if event.Test == "" {
			if event.Action == "fail" {
				packageErr = errors.Join(packageErr, fmt.Errorf("test package %s failed", event.Package))
			}
			continue
		}
		switch event.Action {
		case "pass":
			summary.Passed++
			summary.PassedTests = append(summary.PassedTests, event.Package+"/"+event.Test)
		case "fail":
			summary.Failed++
		case "skip":
			summary.Skipped = append(summary.Skipped, event.Package+"/"+event.Test)
		}
	}
	if err = scanner.Err(); err != nil {
		return err
	}
	if summary.Passed == 0 {
		return errors.New("test stream contains no passing test; refusing an empty test run")
	}
	return errors.Join(packageErr, writeJSON(output, summary))
}

func (r *runner) buildService(flags ...string) (string, error) {
	binary := filepath.Join(r.reports, "gam-service")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	args := append([]string{"build"}, flags...)
	return binary, r.runAt(r.root, quickTestEnvironment(), "go", append(args, "-o", binary, "./cmd/gam")...)
}

func (r *runner) serviceAcceptance() error {
	binary, err := r.buildService("-cover", "-coverpkg="+apiModule+"/...,./client/...,./cmd/...,./internal/...,./machine/...")
	if err != nil {
		return err
	}
	counters, err := os.MkdirTemp(r.reports, "service-cover-")
	if err != nil {
		return err
	}
	env := append(quickTestEnvironment(), "GAM_SERVER_BINARY="+binary, "GOCOVERDIR="+counters)
	required := []string{"TestServerProcess", "TestRemoteService", "TestRemoteAcceptanceFixture"}
	cmd := r.commandAt(r.root, env, "go", "test", "-race", "-count=1", "-timeout=180s", "-json",
		"-run=^("+strings.Join(required, "|")+")$", "./integration")
	if err = r.runTests("service-tests", cmd, required); err != nil {
		return err
	}
	return r.capture("service-coverage.txt", r.commandAt(r.root, nil, "go", "tool", "covdata", "percent", "-i="+counters), true)
}

func withCases(parent string, cases ...string) []string {
	required := []string{parent}
	for _, name := range cases {
		required = append(required, parent+"/"+name)
	}
	return required
}

func requireTestPasses(path string, required []string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var summary testSummary
	if err = json.Unmarshal(data, &summary); err != nil {
		return err
	}
	if summary.Failed > 0 {
		return fmt.Errorf("test stream contains %d failed tests", summary.Failed)
	}
	passed := make(map[string]int)
	for _, test := range summary.PassedTests {
		passed[test]++
	}
	for _, test := range summary.Skipped {
		// A skipped case can still leave a green parent in go test -json.
		for {
			delete(passed, test)
			i := strings.LastIndexByte(test, '/')
			if i < 0 {
				break
			}
			test = test[:i]
		}
	}
	for _, test := range required {
		path := test
		if !strings.Contains(path, "/") {
			path = integration + path
		}
		if passed[path] != 1 {
			return fmt.Errorf("required test %s must pass once (missing, skipped or repeated)", path)
		}
	}
	return nil
}

func (r *runner) baselineCoverage(ref string) (coverage coverageCounts, err error) {
	dir, err := os.MkdirTemp("", "gam-quality-base-")
	if err != nil {
		return coverage, err
	}
	// Reserve a unique path, then let Git create and own the worktree directory.
	if err = os.Remove(dir); err != nil {
		return coverage, err
	}
	if err = r.run("git", "worktree", "add", "--detach", dir, ref); err != nil {
		return coverage, err
	}
	// Only a successful add authorizes removal of this runner's temporary tree.
	// Keep the directory and registration intact if Git refuses the cleanup.
	defer func() { err = errors.Join(err, r.run("git", "worktree", "remove", "--force", dir)) }()
	// Older baseline tests can run covered test binaries in parallel, which
	// races Go's covmeta writer on macOS. Serialize only the baseline suite.
	return r.testAt(dir, "base-", true)
}
