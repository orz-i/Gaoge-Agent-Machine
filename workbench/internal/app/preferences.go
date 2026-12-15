package app

import (
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

// Preferences contains only local workbench options. An empty StateDir selects
// GAM's default directory. Discovery checks its permissions and live status.
type Preferences struct {
	RefreshSeconds int
	AutoDiscover   bool
	StateDir       string
}

func DefaultPreferences() Preferences {
	return Preferences{RefreshSeconds: defaultRefreshSeconds, AutoDiscover: true}
}

// Validate performs no I/O, so it can also validate a draft before rediscovery.
func (p Preferences) Validate() error {
	if !ValidRefreshSeconds(p.RefreshSeconds) {
		return errors.New("请选择有效的自动刷新间隔")
	}
	if dir := p.StateDir; dir != "" && (!filepath.IsAbs(dir) || len(dir) > MaxPathBytes || !utf8.ValidString(dir) || strings.ContainsFunc(dir, unicode.IsControl)) {
		return errors.New("本机 GAM 状态目录须为有效的绝对路径，也可留空使用默认目录")
	}
	return nil
}

// The disk allowlist is independent of session data. Pointers distinguish
// absent or null fields from an explicit manual-only interval or opt-out.
type preferencesFile struct {
	RefreshSeconds *int    `json:"refresh_seconds"`
	AutoDiscover   *bool   `json:"auto_discover"`
	StateDir       *string `json:"state_dir"`
}

const maxPreferencesBytes = 16 << 10

var (
	errLoadPreferences = errors.New("本地偏好无效或无法读取，已使用默认设置。请检查配置目录权限或重新保存。")
	errSavePreferences = errors.New("无法保存本地偏好，请检查用户配置目录权限和可用空间")
)

func preferencesPath() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(base) {
		return "", errors.New("无法定位用户配置目录")
	}
	return filepath.Join(base, "gam-workbench", "preferences.json"), nil
}

func checkPreferencesDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return platform.ErrNotPrivate
	}
	return platform.CheckPrivateDir(dir)
}

// LoadPreferences returns defaults on first run and a safe warning with those
// defaults for invalid or unreadable files. Loading never creates any files.
func LoadPreferences() (Preferences, error) {
	defaults := DefaultPreferences()
	path, err := preferencesPath()
	if err != nil {
		return defaults, errLoadPreferences
	}
	data, err := readPreferences(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaults, nil
	}
	var file preferencesFile
	if err != nil || json.Unmarshal(data, &file, json.RejectUnknownMembers(true)) != nil ||
		file.RefreshSeconds == nil || file.AutoDiscover == nil || file.StateDir == nil {
		return defaults, errLoadPreferences
	}
	p := Preferences{RefreshSeconds: *file.RefreshSeconds, AutoDiscover: *file.AutoDiscover, StateDir: *file.StateDir}
	if p.Validate() != nil {
		return defaults, errLoadPreferences
	}
	return p, nil
}

func readPreferences(path string) (data []byte, err error) {
	if err := checkPreferencesDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxPreferencesBytes {
		return nil, errLoadPreferences
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := platform.CheckPrivateFile(f); err != nil {
		return nil, err
	}
	data, err = io.ReadAll(io.LimitReader(f, maxPreferencesBytes+1))
	if len(data) > maxPreferencesBytes {
		return nil, errLoadPreferences
	}
	return data, err
}

// SavePreferences atomically replaces the per-user file after validation.
func SavePreferences(p Preferences) error {
	if err := p.Validate(); err != nil {
		return err
	}
	path, err := preferencesPath()
	if err != nil {
		return errSavePreferences
	}
	dir := filepath.Dir(path)
	if platform.MkdirAllPrivate(dir) != nil || checkPreferencesDir(dir) != nil {
		return errSavePreferences
	}
	data, err := json.Marshal(preferencesFile{&p.RefreshSeconds, &p.AutoDiscover, &p.StateDir})
	if err != nil || platform.WritePrivateFile(path, append(data, '\n')) != nil {
		return errSavePreferences
	}
	return nil
}
