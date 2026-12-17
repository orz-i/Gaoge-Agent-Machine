package android

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestProbeRootRecognizesSupportedModes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		rootOutput int
		want       RootAccess
		wantCalls  int
	}{
		{name: "adbd", rootOutput: 0, want: RootAccess{ViaADBD: true}, wantCalls: 1},
		{name: "su zero", rootOutput: 1, want: RootAccess{SUArgs: []string{"su", "0"}}, wantCalls: 2},
		{name: "su command", rootOutput: 2, want: RootAccess{SUArgs: []string{"su", "-c"}}, wantCalls: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &stubRunner{run: func(_ context.Context, args []string, stdout, _ io.Writer) (int, error) {
				switch tc.name {
				case "adbd":
					if slices.Equal(args, []string{"-s", "SER001", "shell", "id", "-u"}) {
						writeString(stdout, "0\n")
						return 0, nil
					}
				case "su zero":
					if slices.Equal(args, []string{"-s", "SER001", "shell", "su", "0", "id", "-u"}) {
						writeString(stdout, "0\n")
						return 0, nil
					}
				case "su command":
					if slices.Equal(args, []string{"-s", "SER001", "shell", "su -c 'id -u'"}) {
						writeString(stdout, "0\n")
						return 0, nil
					}
				}
				return 1, errors.New("root probe rejected")
			}}
			backend, err := Open(Options{AgentJAR: writeTempJAR(t, []byte("jar")), AllowRoot: true, Runner: runner})
			if err != nil {
				t.Fatal(err)
			}
			got, err := backend.ProbeRoot(t.Context(), "SER001")
			if err != nil || !slices.Equal(got.SUArgs, tc.want.SUArgs) || got.ViaADBD != tc.want.ViaADBD {
				t.Fatalf("ProbeRoot = %+v, %v; want %+v", got, err, tc.want)
			}
			if len(runner.calls) != tc.wantCalls {
				t.Fatalf("root probe made %d calls, want %d: %v", len(runner.calls), tc.wantCalls, runner.calls)
			}
		})
	}
}

func TestProbeRootUnavailableAndDisabled(t *testing.T) {
	t.Run("unavailable hides details", func(t *testing.T) {
		runner := &stubRunner{run: func(context.Context, []string, io.Writer, io.Writer) (int, error) {
			return 1, errors.New("sensitive su output")
		}}
		backend, err := Open(Options{AgentJAR: writeTempJAR(t, []byte("jar")), AllowRoot: true, Runner: runner})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := backend.ProbeRoot(t.Context(), "SER001"); err == nil ||
			strings.Contains(err.Error(), "sensitive") || len(runner.calls) != 3 {
			t.Fatalf("unexpected root probe result: err=%v calls=%v", err, runner.calls)
		}
	})

	t.Run("disabled does not probe", func(t *testing.T) {
		runner := &stubRunner{}
		backend, err := Open(Options{AgentJAR: writeTempJAR(t, []byte("jar")), Runner: runner})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := backend.ProbeRoot(t.Context(), "SER001"); err == nil || len(runner.calls) != 0 {
			t.Fatalf("disabled root probe ran: err=%v calls=%v", err, runner.calls)
		}
	})
}

func discoveryRunner(rootWorks bool, calls *[][]string) *stubRunner {
	return &stubRunner{run: func(_ context.Context, args []string, stdout, _ io.Writer) (int, error) {
		if calls != nil {
			*calls = append(*calls, slices.Clone(args))
		}
		switch {
		case slices.Equal(args, []string{"devices", "-l"}):
			writeString(stdout, "List of devices attached\nSER001 device transport_id:1\n")
			return 0, nil
		case len(args) == 4 && args[2] == "shell" && args[3] == propertyScript:
			writeString(stdout, "S1\n\nPixel\narm64-v8a\n15\n35\nfp/1\n2026-01-01\nboot-1\n")
			return 0, nil
		case len(args) == 4 && args[2] == "shell" && args[3] == displayScript:
			writeString(stdout, "Physical size: 1080x2400\nPhysical density: 420\n")
			return 0, nil
		case len(args) >= 4 && args[2] == "shell" &&
			(slices.Contains(args, "id") || slices.Contains(args, "su")):
			if rootWorks && args[len(args)-1] == "-u" || rootWorks && args[len(args)-1] == "id -u" {
				writeString(stdout, "0\n")
				return 0, nil
			}
			return 1, errors.New("root unavailable")
		default:
			return 1, nil
		}
	}}
}

func TestDiscoverRootAndManagedProfileGates(t *testing.T) {
	t.Parallel()
	jar := writeTempJAR(t, []byte("jar"))
	var calls [][]string
	runner := discoveryRunner(true, &calls)
	backend, err := Open(Options{
		AgentJAR: jar, AllowRoot: true, AllowVirtualDisplay: true, Runner: runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	devices, err := backend.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	id := devices[0].ID
	packages := []string{"com.example.app"}

	offers, _, _, err := backend.Discover(t.Context(), id, DiscoverOptions{
		AllowedPackages: packages, AllowRoot: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := offers.Validate(); err != nil {
		t.Fatalf("offers without managed gates: %v", err)
	}
	for _, profile := range offers.Capabilities {
		if profile.Target == v1.MobileTargetManaged {
			t.Fatalf("managed profile was not gated: %+v", profile)
		}
	}
	rootShared, ok := findMobileProfile(offers.Capabilities, v1.MobileTargetInteractive, v1.MobilePolicyShared, v1.MobilePrivilegeRoot)
	if !ok {
		t.Fatalf("root interactive shared profile missing: %+v", offers.Capabilities)
	}
	for _, want := range []v1.MobileActionSpec{
		{Kind: "stop_app"},
		{Kind: "pm_clear"},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSystem},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSecure},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceGlobal},
	} {
		if !slices.Contains(rootShared.Actions, want) {
			t.Errorf("root profile missing action %+v", want)
		}
	}
	for _, action := range rootShared.Actions {
		if strings.HasPrefix(action.Kind, "uinput_") {
			t.Fatalf("root profile advertises prohibited input action %+v", action)
		}
	}

	offers, _, _, err = backend.Discover(t.Context(), id, DiscoverOptions{
		AllowedPackages: packages, AllowRoot: true, AllowVirtualDisplay: true, AllowExclusive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := offers.Validate(); err != nil {
		t.Fatalf("offers with managed gates: %v", err)
	}
	for _, tier := range []string{v1.MobilePrivilegeADBShell, v1.MobilePrivilegeRoot} {
		if _, ok := findMobileProfile(offers.Capabilities, v1.MobileTargetManaged, v1.MobilePolicyShared, tier); !ok {
			t.Errorf("%s managed shared profile missing", tier)
		}
		if _, ok := findMobileProfile(offers.Capabilities, v1.MobileTargetManaged, v1.MobilePolicyIsolated, tier); !ok {
			t.Errorf("%s managed isolated profile missing", tier)
		}
	}
}

func TestDiscoverDoesNotProbeRootUnlessBothOptionsAllowIt(t *testing.T) {
	t.Parallel()
	var calls [][]string
	backend, err := Open(Options{
		AgentJAR: writeTempJAR(t, []byte("jar")), AllowRoot: false,
		Runner: discoveryRunner(true, &calls),
	})
	if err != nil {
		t.Fatal(err)
	}
	devices, err := backend.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := backend.Discover(t.Context(), devices[0].ID, DiscoverOptions{
		AllowedPackages: []string{"com.example.app"}, AllowRoot: true,
	}); err != nil {
		t.Fatal(err)
	}
	for _, args := range calls {
		if slices.Contains(args, "su") || slices.Contains(args, "id") {
			t.Fatalf("root-only command was invoked with AllowRoot disabled: %v", args)
		}
	}
}

func TestDiscoverOmitsRootProfilesWhenProbeFails(t *testing.T) {
	t.Parallel()
	backend, err := Open(Options{
		AgentJAR: writeTempJAR(t, []byte("jar")), AllowRoot: true,
		Runner: discoveryRunner(false, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	devices, err := backend.ListDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	offers, _, _, err := backend.Discover(t.Context(), devices[0].ID, DiscoverOptions{
		AllowedPackages: []string{"com.example.app"}, AllowRoot: true,
	})
	if err != nil {
		t.Fatalf("non-root discovery failed: %v", err)
	}
	for _, profile := range offers.Capabilities {
		if profile.PrivilegeTier == v1.MobilePrivilegeRoot {
			t.Fatalf("root capability advertised after failed probe: %+v", profile)
		}
	}
	if _, ok := findMobileProfile(offers.Capabilities, v1.MobileTargetInteractive, v1.MobilePolicyReadOnly, v1.MobilePrivilegeADBShell); !ok {
		t.Fatal("adb_shell read-only profile missing after root probe failure")
	}
}

func findMobileProfile(profiles []v1.MobileProfile, target, policy, tier string) (v1.MobileProfile, bool) {
	for _, profile := range profiles {
		if profile.Target == target && profile.InputPolicy == policy && profile.PrivilegeTier == tier {
			return profile, true
		}
	}
	return v1.MobileProfile{}, false
}
