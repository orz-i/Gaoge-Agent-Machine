// Command quality provides the same checks on developer hosts and CI runners.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

type toolVersion struct {
	Module  string `json:"module"`
	Version string `json:"version"`
}

type configuration struct {
	Go           string                 `json:"go"`
	GoTools      map[string]toolVersion `json:"goTools"`
	JSCPDVersion string                 `json:"jscpdVersion"`
}

type runner struct {
	root        string
	reports     string
	config      configuration
	goBin       string
	nativeTests func(goos string, candidate bool) []string
}

func main() {
	if err := execute(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func execute(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: go run ./tools/quality {fmt|lint|test|api|acceptance|capabilities|desktop|build|dup|security|scripts|check|versions}")
	}
	r, err := newRunner()
	if err != nil {
		return err
	}
	if err = r.verifyGoDriver(); err != nil {
		return err
	}
	// The parent capabilities run owns the metadata. Reuse verify-v02's
	// freshly compiled CLI while its temporary desktop image is available.
	if args[0] == "desktop-fixture" {
		dir := os.Getenv("GAM_QUALITY_REPORT_DIR")
		if dir == "" {
			return errors.New("desktop-fixture requires the verify-v02 report directory")
		}
		r.reports, err = filepath.Abs(dir)
		if err != nil {
			return err
		}
		return r.desktopFixture(os.Getenv("GAM_SERVER_BINARY"))
	}
	if err = r.metadata(); err != nil {
		return err
	}
	return r.check(args[0])
}

func (r *runner) verifyGoDriver() error {
	version, err := r.commandAt(r.root, []string{"GO111MODULE=off", "GOTOOLCHAIN=local"}, "go", "version").Output()
	if err != nil {
		return fmt.Errorf("probe actual Go driver: %w", err)
	}
	if !strings.HasPrefix(string(version), "go version "+r.config.Go+" ") {
		return fmt.Errorf("actual Go driver must be %s; got %s", r.config.Go, bytes.TrimSpace(version))
	}
	return os.WriteFile(filepath.Join(r.reports, "go-driver-version.txt"), version, 0o644)
}

func newRunner() (*runner, error) {
	root, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(root, ".quality-tools.json"))
	if err != nil {
		return nil, fmt.Errorf("run quality from the repository root: %w", err)
	}
	r := &runner{root: root, reports: os.Getenv("QUALITY_REPORT_DIR"), nativeTests: requiredNativeTests}
	if err = json.Unmarshal(data, &r.config); err != nil {
		return nil, err
	}
	// x/tools probes Go with GO111MODULE=off, which can bypass an auto-selected
	// toolchain. Put the actual pinned compiler first on PATH for every driver.
	goEnv := exec.Command("go", "env", "GOROOT")
	goEnv.Env = append(os.Environ(), "GOTOOLCHAIN="+r.config.Go, "GOROOT=", "GOWORK=off")
	goRoot, err := goEnv.Output()
	if err != nil {
		return nil, fmt.Errorf("resolve pinned Go toolchain: %w", err)
	}
	r.goBin = filepath.Join(strings.TrimSpace(string(goRoot)), "bin")
	if r.reports == "" {
		r.reports = filepath.Join(root, ".cache", "quality", "reports")
	}
	r.reports, err = filepath.Abs(r.reports)
	if err != nil {
		return nil, err
	}
	return r, os.MkdirAll(r.reports, 0o755)
}

func (r *runner) check(name string) error {
	switch name {
	case "fmt":
		if err := r.normalizeLF(); err != nil {
			return err
		}
		return r.lintTool(r.root, "fmt", "./...")
	case "lint":
		return r.lint()
	case "test":
		return r.test()
	case "api":
		return r.testAPI()
	case "acceptance":
		return r.serviceAcceptance()
	case "capabilities":
		return r.capabilities()
	case "desktop":
		return r.desktop()
	case "build":
		return r.build()
	case "dup":
		return r.duplicates()
	case "security":
		return r.security()
	case "scripts":
		return r.run("pwsh", "-NoProfile", "-File", "scripts/check-scripts.ps1")
	case "versions":
		return r.versions()
	case "check":
		return r.checkAll()
	default:
		return fmt.Errorf("unknown quality command %q", name)
	}
}

func (r *runner) checkAll() error {
	for _, step := range []string{"lint", "scripts", "test", "build", "dup", "security"} {
		if err := r.check(step); err != nil {
			return fmt.Errorf("%s: %w", step, err)
		}
	}
	return nil
}

func (r *runner) commandAt(dir string, env []string, name string, args ...string) *exec.Cmd {
	if name == "go" {
		name = filepath.Join(r.goBin, "go")
	}
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	// A version manager may export the bootstrap compiler's GOROOT. The
	// selected driver, standard library and any analyzer subprocesses must agree.
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN="+r.config.Go, "GOROOT="+filepath.Dir(r.goBin),
		"PATH="+r.goBin+string(os.PathListSeparator)+os.Getenv("PATH"), "GOWORK=off")
	cmd.Env = append(cmd.Env, env...)
	cmd.Stderr = os.Stderr
	return cmd
}

func (r *runner) run(name string, args ...string) error {
	return r.runAt(r.root, nil, name, args...)
}

func (r *runner) runAt(dir string, env []string, name string, args ...string) error {
	cmd := r.commandAt(dir, env, name, args...)
	cmd.Stdout = os.Stdout
	return cmd.Run()
}

func (r *runner) output(name string, args ...string) ([]byte, error) {
	return r.commandAt(r.root, nil, name, args...).Output()
}

func (r *runner) tool(name, version string, versionArgs ...string) (string, error) {
	path := filepath.Join(r.root, ".cache", "quality", "bin", name)
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		path = name
	} else if err != nil {
		return "", err
	}
	output, err := r.output(path, versionArgs...)
	if err != nil {
		return "", fmt.Errorf("%s unavailable; run pwsh -File scripts/install-quality-tools.ps1: %w", name, err)
	}
	pattern := `(^|[^0-9.])` + regexp.QuoteMeta(strings.TrimPrefix(version, "v")) + `([^0-9.]|$)`
	if !regexp.MustCompile(pattern).Match(output) {
		return "", fmt.Errorf("%s must be %s; got %s", name, version, bytes.TrimSpace(output))
	}
	return path, nil
}

func (r *runner) lintTool(dir string, args ...string) error {
	path, err := r.tool("golangci-lint", r.config.GoTools["golangci-lint"].Version, "version")
	if err != nil {
		return err
	}
	return r.runAt(dir, nil, path, args...)
}

func (r *runner) lint() error {
	if err := r.lineEndings(); err != nil {
		return err
	}
	if err := r.lintTool(r.root, "config", "verify"); err != nil {
		return err
	}
	// fmt walks files, but run loads packages only in the current module.
	if err := r.lintTool(r.root, "fmt", "--diff", "./..."); err != nil {
		return err
	}
	if err := r.lintTool(r.root, "run", "--output.json.path="+filepath.Join(r.reports, "lint.json"), "./..."); err != nil {
		return err
	}
	if err := r.lintTool(filepath.Join(r.root, "api"), "run", "--config", filepath.Join(r.root, ".golangci.yml"),
		"--output.json.path="+filepath.Join(r.reports, "api-lint.json"), "./..."); err != nil {
		return err
	}
	path, err := r.tool("actionlint", r.config.GoTools["actionlint"].Version, "-version")
	if err != nil {
		return err
	}
	return r.run(path)
}

func (r *runner) lineEndings() error {
	files, err := r.output("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	for _, path := range strings.Split(string(files), "\x00") {
		if !requiresLF(path) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(r.root, path))
		if errors.Is(err, os.ErrNotExist) { // A staged deletion is no longer part of the working source tree.
			continue
		}
		if err != nil {
			return err
		}
		if bytes.ContainsRune(data, '\r') {
			return fmt.Errorf("%s must use LF; run go run ./tools/quality fmt after normalizing line endings", path)
		}
	}
	return nil
}

func (r *runner) normalizeLF() error {
	files, err := r.output("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return err
	}
	for _, path := range strings.Split(string(files), "\x00") {
		if !requiresLF(path) {
			continue
		}
		path = filepath.Join(r.root, path)
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		normalized := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
		if !bytes.Equal(data, normalized) {
			if err = os.WriteFile(path, normalized, 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

func requiresLF(path string) bool {
	switch filepath.Ext(path) {
	case ".go", ".sh", ".ps1", ".psd1", ".json", ".yaml", ".yml", ".md":
		return true
	}
	base := filepath.Base(path)
	return base == "go.mod" || base == "go.sum" || path == ".editorconfig" || path == ".gitattributes" || path == ".gitignore" || strings.HasPrefix(base, "Dockerfile")
}

func (r *runner) duplicates() error {
	if err := r.checkProductionDuplicateInputs(); err != nil {
		return err
	}
	path, err := r.tool("jscpd", r.config.JSCPDVersion, "--version")
	if err != nil {
		return err
	}
	if err = r.run(path, "--config", ".jscpd.json", "--output", filepath.Join(r.reports, "dup-production")); err != nil {
		return err
	}
	// Keep tests and the two script languages observable without weakening the production gate.
	for _, scope := range []struct{ name, format, pattern string }{
		{"dup-tests", "go", "**/*_test.go"},
		{"dup-shell", "bash", "**/*.sh"},
		{"dup-powershell", "powershell", "**/*.ps1"},
	} {
		if err = r.run(path, ".",
			"--config", ".quality/jscpd-observe.json", "--format", scope.format, "--pattern", scope.pattern,
			"--output", filepath.Join(r.reports, scope.name)); err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) security() error {
	if err := r.runAt(r.root, apiEnvironment(), "go", "-C", "api", "mod", "verify"); err != nil {
		return err
	}
	if err := r.runAt(r.root, apiEnvironment(), "go", "-C", "api", "mod", "tidy", "-diff"); err != nil {
		return err
	}
	if err := r.run("go", "mod", "verify"); err != nil {
		return err
	}
	if err := r.run("go", "mod", "tidy", "-diff"); err != nil {
		return err
	}
	path, err := r.tool("govulncheck", r.config.GoTools["govulncheck"].Version, "-version")
	if err != nil {
		return err
	}
	// Text mode propagates reachable findings as a failing process exit code.
	if err = r.capture("govulncheck.txt", r.commandAt(r.root, nil, path, "./..."), true); err != nil {
		return err
	}
	binary := filepath.Join(r.reports, "gam-security")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if err = r.run("go", "build", "-trimpath", "-o", binary, "./cmd/gam"); err != nil {
		return err
	}
	if err = r.buildInfo(binary); err != nil {
		return err
	}
	return r.capture("govulncheck-binary.txt", r.commandAt(r.root, nil, path, "-mode=binary", binary), true)
}

func (r *runner) versions() error {
	if err := r.run("go", "version"); err != nil {
		return err
	}
	for _, name := range []string{"golangci-lint", "shfmt", "govulncheck", "actionlint"} {
		if _, err := r.tool(name, r.config.GoTools[name].Version, "--version"); err != nil {
			return err
		}
	}
	_, err := r.tool("jscpd", r.config.JSCPDVersion, "--version")
	return err
}

func (r *runner) capture(name string, cmd *exec.Cmd, display bool) error {
	f, err := os.Create(filepath.Join(r.reports, name))
	if err != nil {
		return err
	}
	cmd.Stdout = f
	if display {
		cmd.Stdout = io.MultiWriter(os.Stdout, f)
	}
	return errors.Join(cmd.Run(), f.Close())
}

func (r *runner) metadata() error {
	sha, err := r.output("git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	status, err := r.output("git", "status", "--porcelain")
	if err != nil {
		return err
	}
	config, err := os.ReadFile(filepath.Join(r.root, ".golangci.yml"))
	if err != nil {
		return err
	}
	digest := sha256.Sum256(config)
	source, err := r.sourceDigest()
	if err != nil {
		return err
	}
	tools, err := os.ReadFile(filepath.Join(r.root, ".quality-tools.json"))
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(r.reports, "tools.json"), tools, 0o644); err != nil {
		return err
	}
	return writeJSON(filepath.Join(r.reports, "metadata.json"), map[string]any{
		"sourceSHA": strings.TrimSpace(string(sha)), "worktreeStatus": string(status),
		"sourceTreeSHA256": source,
		"platform":         runtime.GOOS + "/" + runtime.GOARCH, "tools": r.config,
		"lintConfigSHA256": hex.EncodeToString(digest[:]),
	})
}

func (r *runner) sourceDigest() (string, error) {
	output, err := r.output("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	if err != nil {
		return "", err
	}
	paths := strings.Split(string(output), "\x00")
	sort.Strings(paths)
	hash := sha256.New()
	for _, path := range paths {
		if path == "" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(r.root, path))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		digest := sha256.Sum256(data)
		// Length-delimited paths and fixed-length digests make the tree hash unambiguous.
		if _, err = fmt.Fprintf(hash, "%d:%s:%x\n", len(path), path, digest); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
