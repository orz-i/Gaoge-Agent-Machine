package app

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func isolatedPreferencesPath(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(key, home)
	}
	base, err := os.UserConfigDir()
	if err != nil || !strings.HasPrefix(base, home) {
		t.Fatalf("config root not isolated: %q, %v", base, err)
	}
	return filepath.Join(base, "gam-workbench", "preferences.json")
}

func TestPreferencesFirstRunAndPrivateReplacement(t *testing.T) {
	path := isolatedPreferencesPath(t)
	defaults := Preferences{RefreshSeconds: 5, AutoDiscover: true}
	if got, err := LoadPreferences(); err != nil || got != defaults {
		t.Fatalf("first run: %+v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("load created directory: %v", err)
	}
	p := Preferences{StateDir: filepath.Join(t.TempDir(), "自定义 GAM")}
	if err := SavePreferences(p); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadPreferences(); err != nil || got != p {
		t.Fatalf("manual-only opt-out lost: %+v, %v", got, err)
	}
	if err := platform.CheckPrivateDir(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	data, err := platform.ReadPrivateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var disk map[string]any
	if err := json.Unmarshal(data, &disk); err != nil || len(disk) != 3 || disk["refresh_seconds"] != float64(0) || disk["auto_discover"] != false || disk["state_dir"] != p.StateDir {
		t.Fatalf("unexpected fields in preferences, decode error: %v", err)
	}
	// File.Stat captures the original file ID on Windows too. Path-based
	// Stat can defer the ID lookup until after replacement.
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := f.Stat()
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	if err := SavePreferences(defaults); err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(path); err != nil || os.SameFile(before, after) {
		t.Fatalf("file was not replaced: %v", err)
	}
	if got, err := LoadPreferences(); err != nil || got != defaults {
		t.Fatalf("defaults: %+v, %v", got, err)
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) != 1 {
		t.Fatalf("unexpected temporary files: %v, %v", files, err)
	}
}

func TestPreferencesInvalidInputPreservesLastSave(t *testing.T) {
	isolatedPreferencesPath(t)
	last := Preferences{RefreshSeconds: 30}
	if err := SavePreferences(last); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, p := range []Preferences{
		{RefreshSeconds: -1},
		{RefreshSeconds: 3},
		{RefreshSeconds: 120},
		{StateDir: "../state"},
		{StateDir: "https://example.com"},
		{StateDir: dir + "\x00"},
		{StateDir: dir + "\n"},
		{StateDir: dir + "\xff"},
		{StateDir: dir + strings.Repeat("a", MaxPathBytes)},
	} {
		if err := SavePreferences(p); err == nil {
			t.Fatal("accepted invalid preferences")
		}
	}
	if got, err := LoadPreferences(); err != nil || got != last {
		t.Fatalf("previous save changed: %+v, %v", got, err)
	}
}

func TestPreferencesInvalidFileFallsBackWithoutEchoOrRewrite(t *testing.T) {
	path := isolatedPreferencesPath(t)
	valid := `{"refresh_seconds":2,"auto_discover":false,"state_dir":""}`
	for name, bad := range map[string]string{
		"truncated": valid[:10], "trailing": valid + "{}", "empty": "{}", "null": "null",
		"oversized": valid + strings.Repeat(" ", maxPreferencesBytes),
		"missing":   `{"refresh_seconds":2,"state_dir":""}`,
		"nullFlag":  strings.Replace(valid, "false", "null", 1),
		"interval":  strings.Replace(valid, "2", "17", 1),
		"relative":  strings.Replace(valid, `""`, `"relative"`, 1),
		"unknown":   strings.Replace(valid, "{", `{"token":"private-example",`, 1),
		"duplicate": strings.Replace(valid, "{", `{"auto_discover":true,`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := platform.WritePrivateFile(path, []byte(bad)); err != nil {
				t.Fatal(err)
			}
			got, err := LoadPreferences()
			if got != DefaultPreferences() || err == nil || strings.Contains(err.Error(), "private-example") || strings.Contains(err.Error(), path) {
				t.Fatalf("unsafe fallback: %+v, %v", got, err)
			}
			if contents, err := os.ReadFile(path); err != nil || string(contents) != bad {
				t.Fatalf("invalid config was rewritten: %v", err)
			}
		})
	}
}

func TestPreferencesRejectSharedFilesAndDirectories(t *testing.T) {
	path := isolatedPreferencesPath(t)
	if err := SavePreferences(Preferences{RefreshSeconds: 2}); err != nil {
		t.Fatal(err)
	}
	makeNonPrivate(t, path)
	if got, err := LoadPreferences(); err == nil || got != DefaultPreferences() {
		t.Fatalf("unprotected file: %+v, %v", got, err)
	}
	makeNonPrivate(t, filepath.Dir(path))
	if err := SavePreferences(DefaultPreferences()); err == nil {
		t.Fatal("saved into an unprotected directory")
	}
}
