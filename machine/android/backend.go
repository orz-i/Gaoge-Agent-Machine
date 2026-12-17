package android

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/mobile"
)

const WorkerVersion = "android-agent-1"

type Options struct {
	ADBExecutable    string
	AgentJAR         string
	AllowInsecureTCP bool
	Runner           ADBRunner
	Dial             func(context.Context, string, string) (net.Conn, error)
}

type DeviceInfo struct {
	ID               string
	Serial           string
	Transport        string
	TransportID      string
	Arch             string
	Model            string
	OSVersion        string
	SDKInt           int
	BuildFingerprint string
	SecurityPatch    string
	BootID           string
	SerialSuffix     string
	State            v1.State
}

type DeviceTarget struct {
	MachineID        string
	BuildFingerprint string
	WorkerVersion    string
	WorkerSHA256     string
	Transport        string
}

type Backend struct {
	opts         Options
	runner       ADBRunner
	executable   string
	agentJAR     string
	workerSHA256 string
	dial         func(context.Context, string, string) (net.Conn, error)
	closeOnce    sync.Once
	closeErr     error
}

const propertyScript = "getprop ro.serialno; getprop ro.boot.serialno; getprop ro.product.model; getprop ro.product.cpu.abi; getprop ro.build.version.release; getprop ro.build.version.sdk; getprop ro.build.fingerprint; getprop ro.build.version.security_patch; cat /proc/sys/kernel/random/boot_id"

const displayScript = "wm size; wm density; dumpsys window displays; dumpsys window policy"

var machineIDPattern = regexp.MustCompile(`^android-[0-9a-f]{64}$`)
var (
	sizePattern     = regexp.MustCompile(`(?im)^(Physical|Override) size:\s*(\d+)x(\d+)`)
	densityPattern  = regexp.MustCompile(`(?im)^(Physical|Override) density:\s*(\d+)`)
	rotationPattern = regexp.MustCompile(`(?i)\b(?:mRotation|surfaceOrientation|mCurrentOrientation|rotation)\s*[=:]\s*(?:ROTATION_(0|90|180|270)|([0-3]))\b`)
)

func Open(opts Options) (*Backend, error) {
	executable := opts.ADBExecutable
	if opts.Runner == nil {
		var err error
		executable, err = exec.LookPath(executableOrADB(executable))
		if err != nil {
			return nil, fmt.Errorf("find adb: %w", err)
		}
		opts.ADBExecutable = executable
	}
	jar := opts.AgentJAR
	if jar == "" {
		jar = os.Getenv("GAM_ANDROID_AGENT_JAR")
	}
	if jar == "" {
		if executablePath, err := os.Executable(); err == nil {
			jar = filepath.Join(filepath.Dir(executablePath), "gam-android-agent.jar")
		}
	}
	if jar == "" {
		return nil, errors.New("android agent JAR is required")
	}
	hash, err := hashAgentJAR(jar)
	if err != nil {
		return nil, err
	}
	runner := opts.Runner
	if runner == nil {
		runner = OSADBRunner{Executable: executable}
	}
	dial := opts.Dial
	if dial == nil {
		dialer := net.Dialer{}
		dial = dialer.DialContext
	}
	return &Backend{
		opts: opts, runner: runner, executable: executable,
		agentJAR: jar, workerSHA256: hash, dial: dial,
	}, nil
}

func executableOrADB(value string) string {
	if value == "" {
		return "adb"
	}
	return value
}

func hashAgentJAR(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("stat Android agent JAR: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("android agent JAR must be a regular file")
	}
	const maxJARBytes = 16 << 20
	if info.Size() <= 0 || info.Size() > maxJARBytes {
		return "", errors.New("android agent JAR must be non-empty and at most 16 MiB")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open Android agent JAR: %w", err)
	}
	defer closeResource(file)
	digest := sha256.New()
	count, err := io.Copy(digest, io.LimitReader(file, maxJARBytes+1))
	if err != nil {
		return "", fmt.Errorf("hash Android agent JAR: %w", err)
	}
	if count > maxJARBytes {
		return "", errors.New("android agent JAR must be non-empty and at most 16 MiB")
	}
	return "sha256:" + hex.EncodeToString(digest.Sum(nil)), nil
}

func (b *Backend) Close() error {
	b.closeOnce.Do(func() {})
	return b.closeErr
}

func (b *Backend) WorkerSHA256() string { return b.workerSHA256 }

func (b *Backend) run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	code, err := b.runner.Run(ctx, args, nil, stdout, stderr)
	if err == nil && code == 0 {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("adb exited with status %d", code)
	}
	if detail := formatADBStderr(stderr); detail != "" {
		return fmt.Errorf("%w: %s", err, detail)
	}
	return err
}

func formatADBStderr(stderr io.Writer) string {
	const maxStderrRunes = 512
	stringer, ok := stderr.(fmt.Stringer)
	if !ok {
		return ""
	}
	text := strings.Join(strings.FieldsFunc(stringer.String(), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	runes := []rune(text)
	if len(runes) > maxStderrRunes {
		return string(runes[:maxStderrRunes]) + "..."
	}
	return text
}

func (b *Backend) ListDevices(ctx context.Context) ([]DeviceInfo, error) {
	var stdout, stderr bytes.Buffer
	if err := b.run(ctx, []string{"devices", "-l"}, &stdout, &stderr); err != nil {
		return nil, fmt.Errorf("list Android devices: %w", err)
	}
	records, err := parseDevicesOutput(stdout.String())
	if err != nil {
		return nil, err
	}
	devices := make([]DeviceInfo, 0, len(records))
	for _, record := range records {
		if record.Transport == "tcp" && !b.opts.AllowInsecureTCP {
			continue
		}
		properties := map[string]string{}
		if record.State == "device" {
			properties, err = b.readProperties(ctx, record.Serial)
			if err != nil {
				return nil, fmt.Errorf("inspect Android device %q: %w", record.Serial, err)
			}
		}
		devices = append(devices, makeDeviceInfo(record, properties))
	}
	return devices, nil
}

func (b *Backend) readProperties(ctx context.Context, serial string) (map[string]string, error) {
	if err := validateSerial(serial); err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	args := []string{"-s", serial, "shell", propertyScript}
	if err := b.run(ctx, args, &stdout, &stderr); err != nil {
		return nil, err
	}
	values := strings.Split(strings.ReplaceAll(stdout.String(), "\r\n", "\n"), "\n")
	for len(values) > 0 && strings.TrimSpace(values[len(values)-1]) == "" {
		values = values[:len(values)-1]
	}
	keys := []string{"ro.serialno", "ro.boot.serialno", "ro.product.model", "ro.product.cpu.abi", "ro.build.version.release", "ro.build.version.sdk", "ro.build.fingerprint", "ro.build.version.security_patch", "boot_id"}
	properties := make(map[string]string, len(keys))
	for i, key := range keys {
		if i >= len(values) {
			break
		}
		value := strings.TrimSpace(values[i])
		if label, valueAfter, ok := strings.Cut(value, "="); ok && strings.Contains(label, ".") {
			value = strings.TrimSpace(valueAfter)
		}
		properties[key] = strings.TrimSpace(value)
	}
	return properties, nil
}

func (b *Backend) readDisplay(ctx context.Context, serial string) (v1.MobileDisplay, error) {
	if err := validateSerial(serial); err != nil {
		return v1.MobileDisplay{}, err
	}
	var stdout, stderr bytes.Buffer
	if err := b.run(ctx, []string{"-s", serial, "shell", displayScript}, &stdout, &stderr); err != nil {
		return v1.MobileDisplay{}, fmt.Errorf("read Android display: %w", err)
	}
	display, err := parseDisplayOutput(stdout.String())
	if err != nil {
		return v1.MobileDisplay{}, err
	}
	return display, nil
}

func parseDisplayOutput(output string) (v1.MobileDisplay, error) {
	width, height := parseDisplaySize(output)
	dpi := parseDisplayDensity(output)
	rotation := parseDisplayRotation(output)
	if rotation == 90 || rotation == 270 {
		width, height = height, width
	}
	if width <= 0 || height <= 0 {
		return v1.MobileDisplay{}, errors.New("android primary display geometry unavailable")
	}
	return v1.MobileDisplay{
		ID: "0", Name: "Built-in Screen", Primary: true,
		Width: width, Height: height, Rotation: rotation,
		DPI: dpi, ScaleFactor: float64(dpi) / 160,
	}, nil
}

func parseDisplaySize(output string) (int, int) {
	var physW, physH, overW, overH int
	for _, match := range sizePattern.FindAllStringSubmatch(output, -1) {
		w, wErr := strconv.Atoi(match[2])
		h, hErr := strconv.Atoi(match[3])
		if wErr != nil || hErr != nil || w <= 0 || h <= 0 {
			continue
		}
		if strings.EqualFold(match[1], "override") {
			overW, overH = w, h
		} else {
			physW, physH = w, h
		}
	}
	if overW > 0 && overH > 0 {
		return overW, overH
	}
	return physW, physH
}

func parseDisplayDensity(output string) int {
	var physical, override int
	for _, match := range densityPattern.FindAllStringSubmatch(output, -1) {
		parsed, err := strconv.Atoi(match[2])
		if err != nil || parsed <= 0 {
			continue
		}
		if strings.EqualFold(match[1], "override") {
			override = parsed
		} else {
			physical = parsed
		}
	}
	if override > 0 {
		return override
	}
	return physical
}

func parseDisplayRotation(output string) int {
	match := rotationPattern.FindStringSubmatch(output)
	if len(match) != 3 {
		return 0
	}
	if match[1] != "" {
		if degrees, err := strconv.Atoi(match[1]); err == nil {
			return degrees
		}
		return 0
	}
	if quadrant, err := strconv.Atoi(match[2]); err == nil {
		return quadrant * 90
	}
	return 0
}

func makeDeviceInfo(record DeviceRecord, properties map[string]string) DeviceInfo {
	serialNo := properties["ro.serialno"]
	stable := serialNo
	if stable == "" || strings.EqualFold(stable, "unknown") {
		stable = properties["ro.boot.serialno"]
	}
	if stable == "" || strings.EqualFold(stable, "unknown") {
		stable = record.Serial
		if record.Transport == "tls_mdns" {
			if prefix, _, ok := strings.Cut(stable, "._adb-tls-connect._tcp"); ok {
				stable = prefix
			}
		}
	}
	key := "gam.android.v1\n" + stable
	digest := sha256.Sum256([]byte(key))
	sdk, err := strconv.Atoi(properties["ro.build.version.sdk"])
	if err != nil {
		sdk = 0
	}
	state := v1.Stopped
	if record.State == "device" {
		state = v1.Running
	}
	model := properties["ro.product.model"]
	if model == "" {
		model = record.Model
	}
	return DeviceInfo{
		ID:               "android-" + hex.EncodeToString(digest[:]),
		Serial:           record.Serial,
		Transport:        record.Transport,
		TransportID:      record.TransportID,
		Arch:             androidArch(properties["ro.product.cpu.abi"]),
		Model:            model,
		OSVersion:        properties["ro.build.version.release"],
		SDKInt:           sdk,
		BuildFingerprint: properties["ro.build.fingerprint"],
		SecurityPatch:    properties["ro.build.version.security_patch"],
		BootID:           properties["boot_id"],
		SerialSuffix:     serialSuffix(record.Serial),
		State:            state,
	}
}

func androidArch(abi string) string {
	switch {
	case strings.HasPrefix(abi, "arm64"):
		return "arm64"
	case strings.HasPrefix(abi, "x86_64"):
		return "amd64"
	case strings.HasPrefix(abi, "armeabi"):
		return "arm"
	case strings.HasPrefix(abi, "x86"):
		return "386"
	default:
		return ""
	}
}

func serialSuffix(serial string) string {
	if len(serial) <= 4 {
		return serial
	}
	return "..." + serial[len(serial)-4:]
}

func (b *Backend) InspectDevice(ctx context.Context, machineID string) (DeviceInfo, error) {
	if !machineIDPattern.MatchString(machineID) {
		return DeviceInfo{}, os.ErrNotExist
	}
	devices, err := b.ListDevices(ctx)
	if err != nil {
		return DeviceInfo{}, err
	}
	for _, device := range devices {
		if device.ID == machineID {
			return device, nil
		}
	}
	return DeviceInfo{}, os.ErrNotExist
}

func InstanceFingerprint(dev DeviceInfo, uid int) string {
	return instanceFingerprint(dev, "", uid)
}

func (b *Backend) InstanceFingerprint(dev DeviceInfo, uid int) string {
	return instanceFingerprint(dev, b.workerSHA256, uid)
}

func instanceFingerprint(dev DeviceInfo, workerSHA256 string, uid int) string {
	value := strings.Join([]string{dev.BootID, dev.BuildFingerprint, dev.SecurityPatch, dev.TransportID, workerSHA256, strconv.Itoa(uid)}, "\n")
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (b *Backend) Discover(ctx context.Context, machineID string, allowedPackages []string) (v1.MobileDiscovery, DeviceTarget, string, error) {
	device, err := b.InspectDevice(ctx, machineID)
	if err != nil {
		return v1.MobileDiscovery{}, DeviceTarget{}, "", err
	}
	if device.State != v1.Running {
		return v1.MobileDiscovery{}, DeviceTarget{}, "", fmt.Errorf("android device %q is not ready (%s)", device.ID, device.State)
	}
	display, err := b.readDisplay(ctx, device.Serial)
	if err != nil {
		return v1.MobileDiscovery{}, DeviceTarget{}, "", err
	}
	target := DeviceTarget{MachineID: device.ID, BuildFingerprint: device.BuildFingerprint, WorkerVersion: WorkerVersion, WorkerSHA256: b.workerSHA256, Transport: device.Transport}
	profiles := []v1.MobileProfile{readOnlyProfile()}
	if len(allowedPackages) > 0 {
		profiles = append(profiles, targetedProfile(allowedPackages), sharedProfile(allowedPackages))
	}
	offers := v1.MobileDiscovery{
		Mobiles:      []v1.MobileSession{},
		Capabilities: profiles,
		Displays:     []v1.MobileDisplay{display},
		Device: &v1.MobileDeviceInfo{
			Platform: "android", Model: device.Model, OSVersion: device.OSVersion,
			SDKInt: device.SDKInt, Transport: device.Transport, SerialSuffix: device.SerialSuffix,
		},
	}
	return offers, target, b.InstanceFingerprint(device, 2000), nil
}

func readOnlyProfile() v1.MobileProfile {
	return v1.MobileProfile{
		Target: v1.MobileTargetInteractive, InputPolicy: v1.MobilePolicyReadOnly,
		PrivilegeTier: v1.MobilePrivilegeADBShell,
		Observations:  []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions:       []v1.MobileActionSpec{},
	}
}

func targetedProfile(packages []string) v1.MobileProfile {
	return v1.MobileProfile{
		Target: v1.MobileTargetInteractive, InputPolicy: v1.MobilePolicyTargeted,
		PrivilegeTier: v1.MobilePrivilegeADBShell, AllowedPackages: slices.Clone(packages),
		Observations: []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions:      []v1.MobileActionSpec{{Kind: "invoke", Mode: "accessibility"}, {Kind: "set_value", Mode: "accessibility"}},
	}
}

func sharedProfile(packages []string) v1.MobileProfile {
	actions := []v1.MobileActionSpec{
		{Kind: "tap", CoordSpace: "frame"},
		{Kind: "long_press", CoordSpace: "frame"},
		{Kind: "swipe", CoordSpace: "frame"},
		{Kind: "type", TextChannel: v1.MobileTextChannelAccessibility},
		{Kind: "type", TextChannel: v1.MobileTextChannelKeyEventsASCII},
	}
	for _, key := range []string{"back", "home", "recents", "enter", "delete", "tab", "escape", "space", "up", "down", "left", "right", "volume_up", "volume_down", "wake"} {
		actions = append(actions, v1.MobileActionSpec{Kind: "key", Key: key})
	}
	actions = append(actions, v1.MobileActionSpec{Kind: "launch_app"})
	return v1.MobileProfile{
		Target: v1.MobileTargetInteractive, InputPolicy: v1.MobilePolicyShared,
		PrivilegeTier: v1.MobilePrivilegeADBShell, AllowedPackages: slices.Clone(packages),
		Observations: []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions:      actions,
	}
}

func (b *Backend) StartStrictSession(ctx context.Context, opts mobile.Options, device DeviceInfo, target DeviceTarget) (*mobile.Session, v1.MobileSession, error) {
	if opts.Request.Require.PrivilegeTier != v1.MobilePrivilegeADBShell {
		return nil, v1.MobileSession{}, v1.ErrCapabilityUnavailable
	}
	driver, err := newDriver(ctx, b, device, target, opts.Request.Require)
	if err != nil {
		return nil, v1.MobileSession{}, err
	}
	return mobile.New(ctx, opts, driver)
}
