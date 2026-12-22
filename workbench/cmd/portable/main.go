// portable validates MyGo's local Windows output and creates an extract-and-run
// ZIP. The DLL itself is acquired only by MyGo's pinned distribution mechanism.
package main

import (
	"archive/zip"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/candidate"
)

const mygoVersion = "v1.0.0-beta.9"

type nativeFile struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

type bundle struct {
	Platform     string                      `json:"platform"`
	Revision     string                      `json:"revision"`
	GAMCandidate candidate.Asset             `json:"gam_candidate"`
	MyGo         string                      `json:"mygo"`
	Ghostty      nativeFile                  `json:"ghostty_vt"`
	Builds       map[string]*debug.BuildInfo `json:"builds"`
	Files        map[string]string           `json:"files_sha256"` // excluding this manifest itself
}

func main() {
	arch := flag.String("arch", "amd64", "Windows architecture: amd64 or arm64")
	stage := flag.Bool("stage", false, "verify all six locked candidates and stage the selected Windows CLI")
	flag.Parse()
	if err := run(*arch, *stage); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(arch string, stage bool) error {
	cohort := filepath.Join("..", "dist", "candidate")
	asset, err := candidate.Windows(cohort, arch)
	if err != nil {
		return err
	}
	if stage {
		return stageVerified(filepath.Join(cohort, asset.Name), filepath.Join("bin", "gam.exe"), asset.SHA256)
	}
	return pack(arch, asset)
}

func pack(arch string, asset candidate.Asset) error {
	platform := "windows-" + arch
	dir := filepath.Join("bin", "portable", platform)
	dll, err := pinnedDLL(platform)
	if err != nil {
		return err
	}
	revision, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("record checkout revision: %w", err)
	}
	b := bundle{
		Platform: platform, Revision: strings.TrimSpace(string(revision)), MyGo: mygoVersion, Ghostty: dll, GAMCandidate: asset,
		Builds: make(map[string]*debug.BuildInfo), Files: make(map[string]string),
	}
	for name, path := range map[string]string{
		"gam.exe":           "github.com/orz-i/Gaoge-Agent-Machine/cmd/gam",
		"gam-workbench.exe": "github.com/orz-i/Gaoge-Agent-Machine/workbench/cmd/gam-workbench",
	} {
		info, err := verifyBuild(dir, name, path, arch, b.Revision)
		if err != nil {
			return err
		}
		b.Builds[name] = info
	}
	b.Files, err = inspectBundleFiles(dir, dll)
	if err != nil {
		return err
	}
	if b.Files["gam.exe"] != asset.SHA256 {
		return errors.New("bundle GAM differs from the verified Windows candidate")
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "BUNDLE.json"), append(data, '\n'), 0o644); err != nil {
		return err
	}
	archive := filepath.Join("bin", "portable", "gam-workbench-"+platform+".zip")
	if err := writeZIP(dir, archive); err != nil {
		return err
	}
	if err := verifyZIP(archive, asset, append(data, '\n')); err != nil {
		return err
	}
	fmt.Printf("Verified portable bundle: %s\nArchive: %s\nDLL SHA-256: %s\n", dir, archive, dll.SHA256)
	return nil
}

func pinnedDLL(platform string) (nativeFile, error) {
	moduleJSON, err := exec.Command("go", "list", "-m", "-json", "github.com/egoist/mygo").Output()
	if err != nil {
		return nativeFile{}, fmt.Errorf("locate pinned MyGo module: %w", err)
	}
	var module struct{ Dir, Version string }
	if err := json.Unmarshal(moduleJSON, &module); err != nil {
		return nativeFile{}, err
	}
	if module.Version != mygoVersion {
		return nativeFile{}, fmt.Errorf("MyGo must be %s, found %s", mygoVersion, module.Version)
	}
	manifest, err := os.ReadFile(filepath.Join(module.Dir, "plugins", "terminal", "mygo-plugin.json"))
	if err != nil {
		return nativeFile{}, err
	}
	var natives struct {
		Libraries []struct {
			Name  string
			Files map[string]nativeFile
		}
	}
	if err := json.Unmarshal(manifest, &natives); err != nil {
		return nativeFile{}, err
	}
	var dll nativeFile
	for _, lib := range natives.Libraries {
		if lib.Name == "libghostty-vt" {
			dll = lib.Files[platform]
		}
	}
	if dll.Name != "ghostty-vt.dll" || len(dll.SHA256) != 64 || dll.URL == "" {
		return nativeFile{}, errors.New("pinned MyGo manifest has no Windows ghostty-vt.dll")
	}
	return dll, nil
}

func verifyBuild(dir, name, path, arch, revision string) (*debug.BuildInfo, error) {
	info, err := buildinfo.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return nil, fmt.Errorf("read %s build info: %w", name, err)
	}
	settings := make(map[string]string)
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if info.Path != path || settings["GOOS"] != "windows" || settings["GOARCH"] != arch {
		return nil, fmt.Errorf("%s is not a matching %s build: package=%q want=%q GOOS=%q GOARCH=%q", name, "windows-"+arch, info.Path, path, settings["GOOS"], settings["GOARCH"])
	}
	// The standalone CLI is built from the pinned SDK, not the Workbench checkout.
	if name == "gam-workbench.exe" && settings["vcs.revision"] != revision {
		return nil, fmt.Errorf("%s revision %q differs from checkout %s", name, settings["vcs.revision"], revision)
	}
	if name == "gam-workbench.exe" {
		pinned := false
		for _, dep := range info.Deps {
			if dep.Path == "github.com/egoist/mygo" && dep.Version == mygoVersion && dep.Replace == nil {
				pinned = true
			}
		}
		if !pinned {
			return nil, errors.New("workbench executable does not use unmodified MyGo beta.9")
		}
	}
	return info, nil
}

func inspectBundleFiles(dir string, dll nativeFile) (map[string]string, error) {
	files := make(map[string]string)
	for _, name := range []string{"licenses/Ghostty-MIT.txt", "licenses/MyGo-MIT.txt", "licenses/PROVENANCE.txt", "PORTABLE.txt"} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
			return nil, fmt.Errorf("missing resource %s: %w", name, err)
		}
	}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if name == ".mygo-files" {
			return nil // MyGo's update inventory is unused by this portable app.
		}
		if strings.Contains(strings.ToLower(name), "setup-") {
			return errors.New("portable output unexpectedly contains an installer")
		}
		if name == "BUNDLE.json" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		files[filepath.ToSlash(name)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		return nil, err
	}
	if files[dll.Name] != dll.SHA256 {
		return nil, fmt.Errorf("ghostty-vt.dll SHA-256 = %q, want pinned %s", files[dll.Name], dll.SHA256)
	}
	return files, nil
}

func writeZIP(dir, output string) (err error) {
	file, err := os.Create(output + ".tmp")
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			err = errors.Join(err, file.Close())
		}
		if removeErr := os.Remove(output + ".tmp"); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	z := zip.NewWriter(file)
	err = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if name == ".mygo-files" {
			return nil
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: filepath.ToSlash(name), Method: zip.Deflate})
		if err != nil {
			return err
		}
		r, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(w, r)
		return errors.Join(copyErr, r.Close())
	})
	zipErr := z.Close()
	fileErr := file.Close()
	closed = true
	if err = errors.Join(err, zipErr, fileErr); err != nil {
		return err
	}
	return os.Rename(output+".tmp", output)
}
