package android

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/mobile"
)

type stubRunner struct {
	mu    sync.Mutex
	calls [][]string
	run   func(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error)
	start func(ctx context.Context, args []string) (Process, error)
}

func (r *stubRunner) Run(ctx context.Context, args []string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
	r.mu.Lock()
	r.calls = append(r.calls, slices.Clone(args))
	fn := r.run
	r.mu.Unlock()
	if fn == nil {
		return 0, nil
	}
	return fn(ctx, args, stdout, stderr)
}

func (r *stubRunner) Start(ctx context.Context, args []string) (Process, error) {
	r.mu.Lock()
	r.calls = append(r.calls, slices.Clone(args))
	fn := r.start
	r.mu.Unlock()
	if fn == nil {
		return nil, errors.New("unexpected Start")
	}
	return fn(ctx, args)
}

func writeTempJAR(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gam-android-agent.jar")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write jar: %v", err)
	}
	return path
}

func writeString(w io.Writer, s string) {
	if _, err := io.WriteString(w, s); err != nil {
		panic(err)
	}
}

func TestParseDevicesAndTransportClassification(t *testing.T) {
	t.Parallel()
	out := strings.Join([]string{
		"* daemon not running; starting now at tcp:5037",
		"* daemon started successfully",
		"List of devices attached",
		"1A2B3C4D               device usb:1-1 product:panther model:Pixel_7 transport_id:1",
		"adb-1A2B3C4D-xyz._adb-tls-connect._tcp device model:Pixel_7 transport_id:2",
		"emulator-5554          device product:sdk_gphone64_x86_64 model:sdk_gphone64 transport_id:3",
		"192.168.1.50:5555      device model:LabPhone transport_id:4",
		"[::1]:5555             offline transport_id:5",
		"",
	}, "\n")
	records, err := parseDevicesOutput(out)
	if err != nil {
		t.Fatalf("parseDevicesOutput: %v", err)
	}
	want := []string{"usb", "tls_mdns", "emulator", "tcp", "tcp"}
	if len(records) != len(want) {
		t.Fatalf("got %d records, want %d", len(records), len(want))
	}
	for i, transport := range want {
		if records[i].Transport != transport {
			t.Errorf("record[%d] serial=%q transport=%q want %q", i, records[i].Serial, records[i].Transport, transport)
		}
	}
	if records[0].Model != "Pixel_7" || records[0].TransportID != "1" {
		t.Fatalf("unexpected record[0]: %+v", records[0])
	}
	if _, err := parseDevicesOutput("List of devices attached\n-evil device\n"); err == nil {
		t.Fatal("expected leading '-' serial to be rejected")
	}
	if err := validateSerial("bad serial"); err == nil {
		t.Fatal("expected whitespace serial to be rejected")
	}
}

func TestListDevicesFiltersTCPAndKeepsStableID(t *testing.T) {
	t.Parallel()
	jar := writeTempJAR(t, []byte("jar-v1"))
	props := func(serialNo, bootID string) string {
		return strings.Join([]string{
			serialNo, "", "Pixel 7", "arm64-v8a", "15", "35",
			"google/panther/panther:15/AP3A/123:user/release-keys", "2026-01-05", bootID,
		}, "\n") + "\n"
	}
	runner := &stubRunner{
		run: func(_ context.Context, args []string, stdout, _ io.Writer) (int, error) {
			if slices.Equal(args, []string{"devices", "-l"}) {
				writeString(stdout, strings.Join([]string{
					"List of devices attached",
					"USB001 device transport_id:1",
					"adb-USB001-abc._adb-tls-connect._tcp:41234 device transport_id:2",
					"10.0.0.2:5555 device transport_id:3",
				}, "\n"))
				return 0, nil
			}
			if len(args) == 4 && args[2] == "shell" && args[3] == propertyScript {
				switch args[1] {
				case "USB001":
					writeString(stdout, props("SER-123", "boot-1"))
				case "adb-USB001-abc._adb-tls-connect._tcp:41234":
					writeString(stdout, props("SER-123", "boot-2"))
				case "10.0.0.2:5555":
					writeString(stdout, props("SER-TCP", "boot-3"))
				}
				return 0, nil
			}
			return 1, nil
		},
	}

	b, err := Open(Options{AgentJAR: jar, Runner: runner})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	devices, err := b.ListDevices(t.Context())
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	if len(devices) != 2 {
		t.Fatalf("expected tcp hidden, got %d devices", len(devices))
	}
	if devices[0].ID != devices[1].ID {
		t.Fatalf("expected stable MachineID across usb/tls_mdns/reboot: %q vs %q", devices[0].ID, devices[1].ID)
	}
	if devices[0].Arch != "arm64" || devices[0].SDKInt != 35 || devices[0].State != v1.Running {
		t.Fatalf("unexpected device[0]: %+v", devices[0])
	}

	// InstanceFingerprint changes on boot_id, uid, and workerSHA256.
	fp1 := b.InstanceFingerprint(devices[0], 2000)
	fpBoot := b.InstanceFingerprint(devices[1], 2000)
	fpUID := b.InstanceFingerprint(devices[0], 0)
	jar2 := writeTempJAR(t, []byte("jar-v2"))
	b2, err := Open(Options{AgentJAR: jar2, Runner: runner, AllowInsecureTCP: true})
	if err != nil {
		t.Fatalf("Open b2: %v", err)
	}
	fpJAR := b2.InstanceFingerprint(devices[0], 2000)
	if fp1 == fpBoot || fp1 == fpUID || fp1 == fpJAR {
		t.Fatalf("fingerprint failed to change: base=%s boot=%s uid=%s jar=%s", fp1, fpBoot, fpUID, fpJAR)
	}

	all, err := b2.ListDevices(t.Context())
	if err != nil {
		t.Fatalf("ListDevices with AllowInsecureTCP: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 devices with AllowInsecureTCP, got %d", len(all))
	}

	// Fallback tls_mdns prefix strips trailing port/dot when serialno is unknown.
	dA := makeDeviceInfo(DeviceRecord{Serial: "adb-XYZ._adb-tls-connect._tcp:1111", State: "device", Transport: "tls_mdns"}, map[string]string{"ro.serialno": "unknown"})
	dB := makeDeviceInfo(DeviceRecord{Serial: "adb-XYZ._adb-tls-connect._tcp.", State: "device", Transport: "tls_mdns"}, map[string]string{})
	if dA.ID != dB.ID {
		t.Fatalf("tls_mdns fallback IDs diverged: %q vs %q", dA.ID, dB.ID)
	}
}

func TestDiscoverPortraitLandscapeAndProfiles(t *testing.T) {
	t.Parallel()
	if strings.Contains(displayScript, "dumpsys display") || strings.Contains(displayScript, "dumpsys input") {
		t.Fatalf("displayScript should avoid huge dumpsys display/input: %q", displayScript)
	}
	jar := writeTempJAR(t, []byte("jar-bytes"))
	rotationOut := "mUserRotation=ROTATION_0\nmRotation=ROTATION_0\n"
	runner := &stubRunner{
		run: func(_ context.Context, args []string, stdout, _ io.Writer) (int, error) {
			switch {
			case slices.Equal(args, []string{"devices", "-l"}):
				writeString(stdout, "List of devices attached\nDEV1 device transport_id:1\n")
			case len(args) == 4 && args[2] == "shell" && args[3] == propertyScript:
				writeString(stdout, "S1\n\nPixel\narm64-v8a\n15\n35\nfp/1\n2026-01-01\nboot-1\n")
			case len(args) == 4 && args[2] == "shell" && args[3] == displayScript:
				writeString(stdout, "Physical size: 1080x2400\nPhysical density: 420\n"+rotationOut)
			default:
				return 1, nil
			}
			return 0, nil
		},
	}
	b, err := Open(Options{AgentJAR: jar, Runner: runner})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	devs, err := b.ListDevices(t.Context())
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	id := devs[0].ID

	// No allowedPackages -> read_only only.
	offers, target, instance, err := b.Discover(t.Context(), id, DiscoverOptions{})
	if err != nil {
		t.Fatalf("Discover read-only: %v", err)
	}
	if err := offers.Validate(); err != nil {
		t.Fatalf("offers.Validate: %v", err)
	}
	if len(offers.Capabilities) != 1 || offers.Capabilities[0].InputPolicy != v1.MobilePolicyReadOnly {
		t.Fatalf("expected only read_only profile, got %+v", offers.Capabilities)
	}
	if target.WorkerVersion != WorkerVersion || target.WorkerSHA256 != b.WorkerSHA256() || instance == "" {
		t.Fatalf("unexpected target/instance: %+v %q", target, instance)
	}
	if offers.Displays[0].Width != 1080 || offers.Displays[0].Height != 2400 || offers.Displays[0].Rotation != 0 {
		t.Fatalf("unexpected portrait display: %+v", offers.Displays[0])
	}

	// Rotated landscape + allowedPackages -> all 3 profiles, all valid under v1.
	rotationOut = "mUserRotation=ROTATION_0\nmRotation=ROTATION_90\n"
	offers, _, _, err = b.Discover(t.Context(), id, DiscoverOptions{AllowedPackages: []string{"com.example.app"}})
	if err != nil {
		t.Fatalf("Discover landscape: %v", err)
	}
	if err := offers.Validate(); err != nil {
		t.Fatalf("landscape offers.Validate: %v", err)
	}
	if len(offers.Capabilities) != 3 {
		t.Fatalf("expected 3 profiles, got %d", len(offers.Capabilities))
	}
	if offers.Displays[0].Width != 2400 || offers.Displays[0].Height != 1080 || offers.Displays[0].Rotation != 90 {
		t.Fatalf("unexpected landscape display: %+v", offers.Displays[0])
	}

	// Override size/density win regardless of order, numeric quadrant rotation works.
	disp, err := parseDisplayOutput("Override size: 720x1600\nPhysical size: 1080x2400\nPhysical density: 420\nOverride density: 320\nsurfaceOrientation: 3\n")
	if err != nil {
		t.Fatalf("parseDisplayOutput override: %v", err)
	}
	if disp.Width != 1600 || disp.Height != 720 || disp.DPI != 320 || disp.Rotation != 270 {
		t.Fatalf("unexpected override display: %+v", disp)
	}

	if _, err := b.InspectDevice(t.Context(), "not-a-valid-id"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid ID should return ErrNotExist, got %v", err)
	}
}

func TestStartStrictSessionRejectsRootAndInvalidOpen(t *testing.T) {
	t.Parallel()
	jar := writeTempJAR(t, []byte("jar-bytes"))
	b, err := Open(Options{AgentJAR: jar, Runner: &stubRunner{}})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	opts := mobile.Options{
		Request: v1.MobileStrictCreate{
			Require: v1.MobileProfile{PrivilegeTier: v1.MobilePrivilegeRoot},
		},
	}
	if _, _, err := b.StartStrictSession(t.Context(), opts, DeviceInfo{}, DeviceTarget{}); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("expected ErrCapabilityUnavailable for root, got %v", err)
	}

	empty := writeTempJAR(t, nil)
	if _, err := Open(Options{AgentJAR: empty, Runner: &stubRunner{}}); err == nil {
		t.Fatal("expected empty JAR to be rejected")
	}
	if _, err := Open(Options{AgentJAR: t.TempDir(), Runner: &stubRunner{}}); err == nil {
		t.Fatal("expected directory JAR path to be rejected")
	}

	sentinel := errors.New("exit status 1")
	errRunner := &stubRunner{
		run: func(_ context.Context, _ []string, _, stderr io.Writer) (int, error) {
			writeString(stderr, "error:\tclosed\r\n"+strings.Repeat("x", 600))
			return 1, sentinel
		},
	}
	bErr, err := Open(Options{AgentJAR: jar, Runner: errRunner})
	if err != nil {
		t.Fatalf("Open bErr: %v", err)
	}
	_, listErr := bErr.ListDevices(t.Context())
	if !errors.Is(listErr, sentinel) || !strings.Contains(listErr.Error(), "error: closed") || !strings.HasSuffix(listErr.Error(), "...") {
		t.Fatalf("unexpected ListDevices error formatting: %v", listErr)
	}
}
