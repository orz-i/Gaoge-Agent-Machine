package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (r *runner) build() error {
	out := filepath.Join(r.reports, "build")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	manifest := make(map[string]string)
	for _, target := range []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64", "windows/arm64"} {
		osName, arch, _ := strings.Cut(target, "/")
		name := "gam-" + osName + "-" + arch
		if osName == "windows" {
			name += ".exe"
		}
		path := filepath.Join(out, name)
		cmd := r.commandAt(r.root, []string{"CGO_ENABLED=0", "GOOS=" + osName, "GOARCH=" + arch},
			"go", "build", "-trimpath", "-o", path, "./cmd/gam")
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("build %s: %w", target, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		manifest[name] = hex.EncodeToString(digest[:])
		if err = r.buildInfo(path); err != nil {
			return err
		}
	}
	return writeJSON(filepath.Join(out, "SHA256SUMS.json"), manifest)
}

func (r *runner) buildInfo(path string) error {
	info, err := r.output("go", "version", "-m", path)
	if err != nil {
		return err
	}
	if !strings.Contains(string(info), r.config.Go) {
		return errors.New("artifact was not built with the pinned Go toolchain")
	}
	return os.WriteFile(path+".buildinfo.txt", info, 0o644)
}
