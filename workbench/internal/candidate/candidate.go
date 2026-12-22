// Package candidate builds the unpublished six-target development cohort from
// the Workbench module pins. The CLI is an external consumer of both modules.
package candidate

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	sdk  = "github.com/orz-i/Gaoge-Agent-Machine"
	api  = sdk + "/api"
	kind = "local-unsigned-candidate"
)

var platforms = []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64"}

type Asset struct {
	Name   string `json:"asset"`
	SHA256 string `json:"sha256"`
}

type manifest struct {
	Format   int              `json:"format"`
	Kind     string           `json:"kind"`
	Revision int              `json:"revision"`
	SDK      string           `json:"sdkCommit"`
	API      string           `json:"apiCommit"`
	Targets  map[string]Asset `json:"targets"`
}

type source struct {
	Path, Version, Sum, Dir, Commit, Tree string
	Replace                               *debug.Module
}

func resolve(path string) (source, error) {
	var s source
	cmd := exec.Command("go", "list", "-mod=readonly", "-m", "-json", path)
	cmd.Env = append(os.Environ(), "GOWORK=off")
	cmd.Stderr = os.Stderr
	raw, err := cmd.Output()
	if err != nil {
		return s, err
	}
	if err = json.Unmarshal(raw, &s); err != nil {
		return s, err
	}
	rev := s.Version[strings.LastIndex(s.Version, "-")+1:]
	if s.Path != path || s.Replace != nil || s.Sum == "" || s.Dir == "" || len(rev) != 12 {
		return s, fmt.Errorf("expected pinned, downloaded module %s", path)
	}
	id, err := exec.Command("git", "show", "-s", "--format=%H %T", rev+"^{commit}").Output()
	if err != nil {
		return s, fmt.Errorf("resolve %s (fetch full history): %w", rev, err)
	}
	s.Commit, s.Tree, _ = strings.Cut(strings.TrimSpace(string(id)), " ")
	return s, nil
}

type sources struct{ SDK, API source }

func pins() (sources, error) {
	root, err := resolve(sdk)
	if err != nil {
		return sources{}, err
	}
	wire, err := resolve(api)
	return sources{root, wire}, err
}

func (p sources) verify(info *debug.BuildInfo, platform string) error {
	if info.GoVersion != runtime.Version() || info.Path != sdk+"/cmd/gam" || !p.SDK.matches(&info.Main) {
		return fmt.Errorf("wrong CLI, SDK or toolchain for %s", platform)
	}
	settings := make(map[string]string)
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if settings["GOOS"]+"/"+settings["GOARCH"] != platform || settings["CGO_ENABLED"] != "0" {
		return fmt.Errorf("wrong build target for %s", platform)
	}
	for _, dep := range info.Deps {
		if p.API.matches(dep) {
			return nil
		}
	}
	return fmt.Errorf("wrong API for %s", platform)
}

func (s source) matches(m *debug.Module) bool {
	return m.Path == s.Path && m.Version == s.Version && m.Sum == s.Sum && m.Replace == nil
}

func filename(platform string) string {
	name := "gam-" + strings.ReplaceAll(platform, "/", "-")
	if strings.HasPrefix(platform, "windows/") {
		name += ".exe"
	}
	return name
}

func (p sources) consumer(dir string) error {
	mod := fmt.Sprintf("module gaoge.local/candidate-consumer\n\ngo 1.26.0\n\ntoolchain %s\n\nrequire (\n%s %s\n%s %s\n)\n", runtime.Version(), sdk, p.SDK.Version, api, p.API.Version)
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(mod), 0o600); err != nil {
		return err
	}
	sums, err := os.ReadFile("go.sum")
	if err != nil {
		return err
	}
	deps, err := os.ReadFile(filepath.Join(p.SDK.Dir, "go.sum"))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "go.sum"), append(append(sums, '\n'), deps...), 0o600)
}

func compile(dir, dest, platform string) error {
	goos, arch, _ := strings.Cut(platform, "/")
	cmd := exec.Command("go", "build", "-mod=mod", "-trimpath", "-buildvcs=false", "-o", dest, sdk+"/cmd/gam")
	cmd.Dir, cmd.Stderr = dir, os.Stderr
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "GOTOOLCHAIN="+runtime.Version(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+arch)
	return cmd.Run()
}

// Build refuses to merge a new build into any existing directory.
func Build(out string) (err error) {
	// A frozen candidate includes the macOS ad hoc integrity seal for the Intel
	// helper. Only the producer needs Apple codesign; consumers are portable.
	if runtime.GOOS != "darwin" {
		return errors.New("build the canonical candidate on macOS, or consume the existing gam-candidates artifact")
	}
	p, err := pins()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "gam-consumer-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	if err = p.consumer(dir); err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	if err = os.Mkdir(out, 0o755); err != nil {
		return err
	}
	for _, platform := range platforms {
		if err = compile(dir, filepath.Join(out, filename(platform)), platform); err != nil {
			return err
		}
	}
	if err = sealIntelHelper(filepath.Join(out, filename("darwin/amd64"))); err != nil {
		return err
	}
	return p.process(out, true)
}

func (p sources) process(out string, create bool) error {
	if !create {
		if err := checkFiles(out); err != nil {
			return err
		}
	}
	m := manifest{1, kind, v1.OperationWireRevision, p.SDK.Commit, p.API.Commit, make(map[string]Asset)}
	var sums, provenance bytes.Buffer
	for _, s := range []source{p.SDK, p.API} {
		fmt.Fprintf(&provenance, "%s %s %s commit=%s tree=%s\n", s.Path, s.Version, s.Sum, s.Commit, s.Tree)
	}
	for _, platform := range platforms {
		name := filename(platform)
		path := filepath.Join(out, name)
		info, err := buildinfo.ReadFile(path)
		if err != nil {
			return err
		}
		if err = p.verify(info, platform); err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		hash := sha256.Sum256(data)
		m.Targets[platform] = Asset{name, hex.EncodeToString(hash[:])}
		fmt.Fprintf(&sums, "%x  %s\n", hash, name)
		fmt.Fprintf(&provenance, "%s bytes=%d\n%s\n", name, len(data), info)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	for name, data := range map[string][]byte{"SHA256SUMS": sums.Bytes(), "BUILDINFO.txt": provenance.Bytes(), "gam-assets.json": append(raw, '\n')} {
		path := filepath.Join(out, name)
		if create {
			if err := os.WriteFile(path, data, 0o644); err != nil {
				return err
			}
		} else if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
			return fmt.Errorf("candidate file does not match the locked modules and six targets: %s", name)
		}
	}
	return nil
}

// checkFiles rejects stale assets and aliases even when all required targets exist.
func checkFiles(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	want := map[string]bool{"SHA256SUMS": true, "BUILDINFO.txt": true, "gam-assets.json": true}
	for _, platform := range platforms {
		want[filename(platform)] = true
	}
	if len(entries) != len(want) {
		return fmt.Errorf("expected %d candidate files, found %d", len(want), len(entries))
	}
	for _, e := range entries {
		if !want[e.Name()] || !e.Type().IsRegular() {
			return fmt.Errorf("unexpected candidate entry %q", e.Name())
		}
	}
	return nil
}

// Windows verifies all targets before selecting the single Workbench resource.
func Windows(dir, arch string) (Asset, error) {
	if arch != "amd64" && arch != "arm64" {
		return Asset{}, errors.New("invalid Windows architecture")
	}
	p, err := pins()
	if err != nil {
		return Asset{}, err
	}
	if err = p.process(dir, false); err != nil {
		return Asset{}, err
	}
	var m manifest
	raw, err := os.ReadFile(filepath.Join(dir, "gam-assets.json"))
	if err != nil {
		return Asset{}, err
	}
	if err = json.Unmarshal(raw, &m); err != nil {
		return Asset{}, err
	}
	return m.Targets["windows/"+arch], nil
}
