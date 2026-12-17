package android

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestAVDManagerListStartAndStop(t *testing.T) {
	t.Parallel()
	runner := &stubRunner{
		run: func(_ context.Context, args []string, stdout, _ io.Writer) (int, error) {
			switch {
			case slices.Equal(args, []string{"-list-avds"}):
				writeString(stdout, "INFO | emulator: ready\nPixel_API_35\n\nWARNING | ignored\nTest-AVD\n")
				return 0, nil
			case slices.Equal(args, []string{"-s", "emulator-5554", "emu", "kill"}):
				return 0, nil
			default:
				return 1, errors.New("unexpected runner args")
			}
		},
		start: func(_ context.Context, args []string) (Process, error) {
			if !slices.Equal(args, []string{"-avd", "Pixel_API_35", "-no-window", "-no-audio", "-no-snapshot-save", "-gpu", "swiftshader"}) {
				return nil, errors.New("unexpected emulator start args")
			}
			return nil, nil
		},
	}
	manager := &AVDManager{EmulatorRunner: runner, ADBRunner: runner}
	avds, err := manager.List(t.Context())
	if err != nil || !slices.Equal(avds, []string{"Pixel_API_35", "Test-AVD"}) {
		t.Fatalf("List = %v, %v", avds, err)
	}
	if _, err := manager.Start(t.Context(), "Pixel_API_35", AVDStartOptions{
		Headless: true, NoSnapshotSave: true, ExtraArgs: []string{"-gpu", "swiftshader"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.Stop(t.Context(), "emulator-5554"); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 3 {
		t.Fatalf("runner calls = %v", runner.calls)
	}
}

func TestAVDManagerRejectsBadNamesAndSerialsBeforeDispatch(t *testing.T) {
	t.Parallel()
	runner := &stubRunner{
		run: func(context.Context, []string, io.Writer, io.Writer) (int, error) {
			return 0, nil
		},
		start: func(context.Context, []string) (Process, error) {
			return nil, nil
		},
	}
	manager := &AVDManager{EmulatorRunner: runner, ADBRunner: runner}
	for _, name := range []string{"", "-bad", "has spaces", strings.Repeat("a", 129)} {
		if _, err := manager.Start(t.Context(), name, AVDStartOptions{}); err == nil {
			t.Errorf("Start accepted bad AVD name %q", name)
		}
	}
	for _, serial := range []string{"SER001", "emulator-5554 bad", "emulator- bad"} {
		if err := manager.Stop(t.Context(), serial); err == nil {
			t.Errorf("Stop accepted bad serial %q", serial)
		}
	}
	if len(runner.calls) != 0 {
		t.Fatalf("invalid input reached runner: %v", runner.calls)
	}
}
