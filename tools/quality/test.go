package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	coverage, err := r.testAt(r.root, "")
	if err != nil {
		return err
	}
	ref := os.Getenv("QUALITY_BASE_REF")
	if ref == "" {
		return nil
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

func (r *runner) testAt(dir, prefix string) (coverageCounts, error) {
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
	cmd := r.commandAt(dir, env, "go", "test", "-race", "-count=1", "-timeout=180s", "-covermode=atomic",
		"-coverpkg="+coverpkg, "-coverprofile="+profile, "-json", "./...")
	testErr := r.capture(prefix+"tests.jsonl", cmd, false)
	summaryErr := summarizeTests(filepath.Join(r.reports, prefix+"tests.jsonl"), filepath.Join(r.reports, prefix+"tests-summary.json"))
	if err = errors.Join(testErr, summaryErr); err != nil {
		return coverageCounts{}, fmt.Errorf("tests failed; see %s: %w", filepath.Join(r.reports, prefix+"tests.jsonl"), err)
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
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	for scanner.Scan() {
		var event struct{ Action, Package, Test string }
		if err = json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return fmt.Errorf("invalid test JSON: %w", err)
		}
		if event.Test == "" {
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
	return writeJSON(output, summary)
}

func (r *runner) serviceAcceptance() error {
	binary := filepath.Join(r.reports, "gam-service")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if err := r.run("go", "build", "-cover", "-coverpkg=./api/...,./client/...,./cmd/...,./internal/...,./machine/...", "-o", binary, "./cmd/gam"); err != nil {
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
	runErr := r.capture("service-tests.jsonl", cmd, false)
	summary := filepath.Join(r.reports, "service-tests-summary.json")
	summaryErr := summarizeTests(filepath.Join(r.reports, "service-tests.jsonl"), summary)
	if err = errors.Join(runErr, summaryErr); err != nil {
		return err
	}
	if err = requireTestPasses(summary, required); err != nil {
		return err
	}
	return r.capture("service-coverage.txt", r.commandAt(r.root, nil, "go", "tool", "covdata", "percent", "-i="+counters), true)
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
		return fmt.Errorf("acceptance stream contains %d failed tests", summary.Failed)
	}
	passed := make(map[string]bool)
	for _, test := range summary.PassedTests {
		passed[test] = true
	}
	for _, test := range required {
		path := test
		if !strings.Contains(path, "/") {
			path = "github.com/orz-i/Gaoge-Agent-Machine/integration/" + path
		}
		if !passed[path] {
			return fmt.Errorf("required acceptance %s did not pass (missing or skipped)", test)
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
	return r.testAt(dir, "base-")
}
