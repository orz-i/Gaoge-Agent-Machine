package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type duplicateInputConfig struct {
	Path     []string `json:"path"`
	MaxSize  string   `json:"maxSize"`
	MaxLines uint64   `json:"maxLines"`
}

// checkProductionDuplicateInputs must run before jscpd. failOnEmpty only
// catches a wholly empty scan; it does not catch individual files left out
// by jscpd's size or line limits. Tests remain an observation-only scope.
func (r *runner) checkProductionDuplicateInputs() error {
	data, err := os.ReadFile(filepath.Join(r.root, ".jscpd.json"))
	if err != nil {
		return err
	}
	var config duplicateInputConfig
	if err = json.Unmarshal(data, &config); err != nil {
		return err
	}
	maxBytes, err := duplicateSizeBytes(config.MaxSize)
	if err != nil {
		return err
	}
	if len(config.Path) == 0 || config.MaxLines == 0 {
		return errors.New("production jscpd config requires scan paths and a positive maxLines")
	}
	for _, path := range config.Path {
		if err = filepath.WalkDir(filepath.Join(r.root, path), func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() && excludedDuplicateDirectory(entry.Name()) {
				return filepath.SkipDir
			}
			if entry.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			return checkDuplicateFileLimits(path, maxBytes, config.MaxLines)
		}); err != nil {
			return err
		}
	}
	return nil
}

// Match only the directory exclusions shared by the two jscpd configs.
func excludedDuplicateDirectory(name string) bool {
	switch name {
	case ".git", ".cache", ".claude", "dist":
		return true
	default:
		return false
	}
}

func duplicateSizeBytes(size string) (uint64, error) {
	number := strings.ToLower(strings.TrimSpace(size))
	multiplier := uint64(1)
	for _, unit := range []struct {
		suffix     string
		multiplier uint64
	}{
		{"gb", 1 << 30},
		{"mb", 1 << 20},
		{"kb", 1 << 10},
		{"g", 1 << 30},
		{"m", 1 << 20},
		{"k", 1 << 10},
		{"b", 1},
	} {
		if strings.HasSuffix(number, unit.suffix) {
			number = strings.TrimSpace(strings.TrimSuffix(number, unit.suffix))
			multiplier = unit.multiplier
			break
		}
	}
	value, err := strconv.ParseUint(number, 10, 64)
	if err != nil || value == 0 || value > math.MaxUint64/multiplier {
		return 0, fmt.Errorf("production jscpd maxSize must be a positive byte size, got %q", size)
	}
	return value * multiplier, nil
}

func checkDuplicateFileLimits(path string, maxBytes, maxLines uint64) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("production jscpd input %s is not a regular file", path)
	}
	if uint64(info.Size()) > maxBytes {
		return fmt.Errorf("production jscpd input %s exceeds maxSize (%d > %d bytes); refusing a partial scan", path, info.Size(), maxBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := uint64(bytes.Count(data, []byte{'\n'}))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines++
	}
	if lines > maxLines {
		return fmt.Errorf("production jscpd input %s exceeds maxLines (%d > %d); refusing a partial scan", path, lines, maxLines)
	}
	return nil
}
