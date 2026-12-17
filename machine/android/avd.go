package android

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type AVDManager struct {
	EmulatorRunner ADBRunner
	ADBRunner      ADBRunner
}

type AVDStartOptions struct {
	Headless       bool
	NoSnapshotSave bool
	ExtraArgs      []string
}

var avdNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func NewAVDManager(adbExecutable, emulatorExecutable string) (*AVDManager, error) {
	adb, err := exec.LookPath(executableOrADB(adbExecutable))
	if err != nil {
		return nil, fmt.Errorf("find adb: %w", err)
	}
	emulator, err := findEmulator(emulatorExecutable)
	if err != nil {
		return nil, err
	}
	return &AVDManager{
		EmulatorRunner: OSADBRunner{Executable: emulator},
		ADBRunner:      OSADBRunner{Executable: adb},
	}, nil
}

func findEmulator(executable string) (string, error) {
	if executable != "" {
		path, err := exec.LookPath(executable)
		if err != nil {
			return "", fmt.Errorf("find emulator: %w", err)
		}
		return path, nil
	}
	if path, err := exec.LookPath("emulator"); err == nil {
		return path, nil
	}
	sdkRoot := os.Getenv("ANDROID_HOME")
	if sdkRoot == "" {
		sdkRoot = os.Getenv("ANDROID_SDK_ROOT")
	}
	if sdkRoot != "" {
		name := "emulator"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path := filepath.Join(sdkRoot, "emulator", name)
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}
	return "", errors.New("find emulator: executable not found")
}

func (m *AVDManager) List(ctx context.Context) ([]string, error) {
	var stdout, stderr bytes.Buffer
	code, err := m.EmulatorRunner.Run(ctx, []string{"-list-avds"}, nil, &stdout, &stderr)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("emulator -list-avds exited %d", code)
	}
	var names []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "INFO") || strings.HasPrefix(line, "WARNING") || strings.HasPrefix(line, "ERROR") {
			continue
		}
		names = append(names, line)
	}
	return names, nil
}

func (m *AVDManager) Start(ctx context.Context, name string, opts AVDStartOptions) (Process, error) {
	if err := validateAVDName(name); err != nil {
		return nil, err
	}
	args := []string{"-avd", name}
	if opts.Headless {
		args = append(args, "-no-window", "-no-audio")
	}
	if opts.NoSnapshotSave {
		args = append(args, "-no-snapshot-save")
	}
	args = append(args, opts.ExtraArgs...)
	return m.EmulatorRunner.Start(ctx, args)
}

func (m *AVDManager) Stop(ctx context.Context, serial string) error {
	if !strings.HasPrefix(serial, "emulator-") {
		return errors.New("invalid emulator serial")
	}
	if err := validateSerial(serial); err != nil {
		return err
	}
	var stderr bytes.Buffer
	code, err := m.ADBRunner.Run(ctx, []string{"-s", serial, "emu", "kill"}, nil, io.Discard, &stderr)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("stop emulator %s exited %d", serial, code)
	}
	return nil
}

func validateAVDName(name string) error {
	if strings.HasPrefix(name, "-") || !avdNamePattern.MatchString(name) {
		return errors.New("invalid AVD name")
	}
	return nil
}
