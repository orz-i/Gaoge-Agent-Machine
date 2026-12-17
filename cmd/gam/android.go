package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/android"
)

const androidUsage = "usage: gam android {devices,pair,avd} [flags]"

type androidDeviceOutput struct {
	MachineID        string `json:"machineId"`
	SerialSuffix     string `json:"serialSuffix"`
	Transport        string `json:"transport"`
	State            string `json:"state"`
	Model            string `json:"model"`
	OSVersion        string `json:"osVersion"`
	SDKInt           int    `json:"sdkInt"`
	Arch             string `json:"arch"`
	BuildFingerprint string `json:"buildFingerprint"`
	WorkerSHA256     string `json:"workerSha256"`
	GuestSHA256      string `json:"guestSha256"`
}

func runAndroid(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		_, err := fmt.Fprintln(stdout, androidUsage)
		return err
	}
	switch args[0] {
	case "devices":
		return runAndroidDevices(ctx, args[1:], stdout, stderr)
	case "pair":
		return runAndroidPair(ctx, args[1:], stdin, stdout, stderr)
	case "avd":
		return runAndroidAVD(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("unknown Android command %q", args[0])
	}
}

func runAndroidDevices(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet("android devices", flag.ContinueOnError)
	flags.SetOutput(stderr)
	adbExecutable := flags.String("adb-executable", "", "optional explicit adb executable path")
	agentJAR := flags.String("android-agent-jar", "", "optional explicit Android agent JAR path")
	guestDir := flags.String("android-guest-dir", "", "optional explicit Android guest binary directory")
	allowInsecureTCP := flags.Bool("allow-insecure-tcp", false, "allow unauthenticated ADB TCP devices")
	jsonOutput := flags.Bool("json", false, "output a JSON array")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	backend, err := android.Open(android.Options{
		ADBExecutable: *adbExecutable, AgentJAR: *agentJAR, OptionalAgentJAR: true,
		GuestDir: *guestDir, AllowInsecureTCP: *allowInsecureTCP,
	})
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := backend.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close Android backend: %w", closeErr))
		}
	}()
	devices, err := backend.ListDevices(ctx)
	if err != nil {
		return err
	}
	items := make([]androidDeviceOutput, 0, len(devices))
	for _, dev := range devices {
		guestSHA, err := backend.GuestSHA256(dev.Arch)
		if err != nil {
			guestSHA = ""
		}
		items = append(items, androidDeviceOutput{
			MachineID: dev.ID, SerialSuffix: dev.SerialSuffix, Transport: dev.Transport,
			State: string(dev.State), Model: dev.Model, OSVersion: dev.OSVersion,
			SDKInt: dev.SDKInt, Arch: dev.Arch, BuildFingerprint: dev.BuildFingerprint,
			WorkerSHA256: backend.WorkerSHA256(), GuestSHA256: guestSHA,
		})
	}
	if *jsonOutput {
		return json.NewEncoder(stdout).Encode(items)
	}
	if len(items) == 0 {
		_, err := fmt.Fprintln(stdout, "no Android devices found")
		return err
	}
	for _, item := range items {
		if _, err := fmt.Fprintf(stdout, "%s %s %s %s %s\n", item.MachineID, item.SerialSuffix, item.Transport, item.State, item.Model); err != nil {
			return err
		}
	}
	return nil
}

func runAndroidPair(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("android pair", flag.ContinueOnError)
	flags.SetOutput(stderr)
	addr := flags.String("addr", "", "Android wireless pairing address host:port")
	adbExecutable := flags.String("adb-executable", "", "optional explicit adb executable path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *addr == "" {
		return errors.New("--addr is required")
	}
	data, err := bufio.NewReader(io.LimitReader(stdin, 128)).ReadBytes('\n')
	defer zeroBytes(data)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	code := strings.TrimSpace(string(data))
	if code == "" {
		return errors.New("pairing code is required on stdin")
	}
	if err := android.PairWithExecutable(ctx, *adbExecutable, *addr, code); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "paired with %s\n", *addr)
	return err
}

func zeroBytes(data []byte) {
	for i := range data {
		data[i] = 0
	}
}

func runAndroidAVD(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		_, err := fmt.Fprintln(stdout, "usage: gam android avd {list,start,stop} [flags]")
		return err
	}
	switch args[0] {
	case "list":
		return runAndroidAVDList(ctx, args[1:], stdout, stderr)
	case "start":
		return runAndroidAVDStart(ctx, args[1:], stdout, stderr)
	case "stop":
		return runAndroidAVDStop(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("unknown Android AVD command %q", args[0])
	}
}

type androidAVDFlags struct {
	adbExecutable      string
	emulatorExecutable string
}

func (f *androidAVDFlags) bind(flags *flag.FlagSet) {
	flags.StringVar(&f.adbExecutable, "adb-executable", "", "optional explicit adb executable path")
	flags.StringVar(&f.emulatorExecutable, "emulator-executable", "", "optional explicit emulator executable path")
}

func (f androidAVDFlags) manager() (*android.AVDManager, error) {
	return android.NewAVDManager(f.adbExecutable, f.emulatorExecutable)
}

func runAndroidAVDList(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("android avd list", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var options androidAVDFlags
	options.bind(flags)
	jsonOutput := flags.Bool("json", false, "output a JSON array")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	manager, err := options.manager()
	if err != nil {
		return err
	}
	avds, err := manager.List(ctx)
	if err != nil {
		return err
	}
	if *jsonOutput {
		if avds == nil {
			avds = []string{}
		}
		return json.NewEncoder(stdout).Encode(avds)
	}
	for _, avd := range avds {
		if _, err := fmt.Fprintln(stdout, avd); err != nil {
			return err
		}
	}
	return nil
}

func runAndroidAVDStart(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("android avd start", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var options androidAVDFlags
	options.bind(flags)
	name := flags.String("name", "", "Android virtual device name")
	headless := flags.Bool("headless", false, "start without a window or audio")
	noSnapshotSave := flags.Bool("no-snapshot-save", false, "do not save the emulator snapshot")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *name == "" || flags.NArg() != 0 {
		return errors.New("--name is required and positional arguments are not allowed")
	}
	manager, err := options.manager()
	if err != nil {
		return err
	}
	process, err := manager.Start(ctx, *name, android.AVDStartOptions{Headless: *headless, NoSnapshotSave: *noSnapshotSave})
	if err != nil {
		return err
	}
	return closeAVDStartProcess(process, stdout, *name)
}

func runAndroidAVDStop(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("android avd stop", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var options androidAVDFlags
	options.bind(flags)
	serial := flags.String("serial", "", "emulator serial")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *serial == "" || flags.NArg() != 0 {
		return errors.New("--serial is required and positional arguments are not allowed")
	}
	manager, err := options.manager()
	if err != nil {
		return err
	}
	if err := manager.Stop(ctx, *serial); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "stopped %s\n", *serial)
	return err
}

func closeAVDStartProcess(process android.Process, stdout io.Writer, name string) error {
	if process == nil {
		_, err := fmt.Fprintf(stdout, "started AVD %s\n", name)
		return err
	}
	var closeErr error
	for _, pipe := range []io.Closer{process.Stdin(), process.Stdout(), process.Stderr()} {
		if pipe == nil {
			continue
		}
		closeErr = errors.Join(closeErr, pipe.Close())
	}
	if closeErr != nil {
		return fmt.Errorf("close unused emulator pipes: %w", closeErr)
	}
	if _, err := fmt.Fprintf(stdout, "started AVD %s\n", name); err != nil {
		return err
	}
	return nil
}
