package machine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeWSLCRunner struct {
	onRun         func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	onInteractive func(ctx context.Context, args []string) (containerTerminalTransport, error)
	calls         [][]string
}

func (f *fakeWSLCRunner) Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	f.calls = append(f.calls, slices.Clone(args))
	return f.onRun(ctx, args, stdin, stdout, stderr)
}

func (f *fakeWSLCRunner) StartInteractive(ctx context.Context, args []string) (containerTerminalTransport, error) {
	f.calls = append(f.calls, slices.Clone(args))
	if f.onInteractive == nil {
		return nil, errors.New("unexpected StartInteractive")
	}
	return f.onInteractive(ctx, args)
}

func TestWSLCVersionAndOptionsValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		ok   bool
		meet bool
	}{
		{"wslc 3.0.5.0\n", true, true},
		{"wslc 2.9.3\n", true, true},
		{"wslc 2.9.2\n", true, false},
		{"wslc 1.9.9\n", true, false},
		{"invalid", false, false},
	}
	for _, tc := range cases {
		maj, minV, pat, err := parseWSLCVersion(tc.raw)
		if (err == nil) != tc.ok {
			t.Fatalf("parseWSLCVersion(%q) err=%v, want ok=%v", tc.raw, err, tc.ok)
		}
		if tc.ok && wslcVersionAtLeast(maj, minV, pat) != tc.meet {
			t.Fatalf("wslcVersionAtLeast(%d,%d,%d) != %v", maj, minV, pat, tc.meet)
		}
	}

	if _, err := newWSLC(&fakeWSLCRunner{}, WSLCOptions{WorkspaceVHDBytes: -1}, ""); err == nil {
		t.Fatal("expected error for negative WorkspaceVHDBytes")
	}
	if _, err := newWSLC(&fakeWSLCRunner{}, WSLCOptions{WorkspaceVHDBytes: 1024}, ""); err == nil {
		t.Fatal("expected error for small WorkspaceVHDBytes")
	}
	if _, err := newWSLC(&fakeWSLCRunner{}, WSLCOptions{}, "../bad"); err == nil {
		t.Fatal("expected error for invalid scope")
	}
	if got := formatCPUsFlag(1_500_000_000); got != "1.5" {
		t.Fatalf("formatCPUsFlag(1.5) = %q", got)
	}
	if got := formatCPUsFlag(1_000_000_000); got != "1" {
		t.Fatalf("formatCPUsFlag(1) = %q", got)
	}
}

func TestWSLCControlPlanePolicyAndWorkspaces(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fullID := strings.Repeat("a", 64)
	imgID := "sha256:" + strings.Repeat("b", 64)

	volumes := map[string]wslcVolumeInspect{}
	containers := map[string]wslcContainerInspect{}
	imageHasVolume := false

	writeStr := func(w io.Writer, s string) error {
		_, err := w.Write([]byte(s))
		return err
	}

	runner := &fakeWSLCRunner{
		onRun: func(_ context.Context, args []string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
			if len(args) >= 2 && args[0] == "--session" {
				args = args[2:]
			}
			switch args[0] {
			case "--version":
				return 0, writeStr(stdout, "wslc 3.0.5.0\n")
			case "volume":
				switch args[1] {
				case "create":
					name := args[len(args)-1]
					driver := "guest"
					opts := map[string]string{}
					labels := map[string]string{}
					for i := 2; i < len(args)-1; i++ {
						switch args[i] {
						case "-d":
							driver = args[i+1]
							i++
						case "-o":
							k, v, _ := strings.Cut(args[i+1], "=")
							opts[k] = v
							i++
						case "-l":
							k, v, _ := strings.Cut(args[i+1], "=")
							labels[k] = v
							i++
						}
					}
					if len(opts) == 0 {
						opts = nil
					}
					volumes[name] = wslcVolumeInspect{Name: name, Driver: driver, Labels: labels, Options: opts}
					return 0, writeStr(stdout, name+"\n")
				case "inspect":
					name := args[len(args)-1]
					v, ok := volumes[name]
					if !ok {
						return 1, writeStr(stderr, "找不到卷: '"+name+"'\n")
					}
					raw, err := json.Marshal([]wslcVolumeInspect{v})
					if err != nil {
						return 1, err
					}
					return 0, writeStr(stdout, string(raw))
				case "remove":
					delete(volumes, args[len(args)-1])
					return 0, nil
				case "list":
					var names []string
					for k := range volumes {
						names = append(names, k)
					}
					return 0, writeStr(stdout, strings.Join(names, "\n")+"\n")
				}
			case "image":
				if args[1] == "inspect" {
					vols := map[string]struct{}(nil)
					if imageHasVolume {
						vols = map[string]struct{}{"/data": {}}
					}
					img := wslcImageInspect{
						ID: imgID,
						Os: "linux",
						Config: &struct {
							Labels  map[string]string   `json:"Labels"`
							Volumes map[string]struct{} `json:"Volumes"`
						}{
							Labels:  map[string]string{guestCapabilityLabel: "1"},
							Volumes: vols,
						},
					}
					raw, err := json.Marshal([]wslcImageInspect{img})
					if err != nil {
						return 1, err
					}
					return 0, writeStr(stdout, string(raw))
				}
			case "create":
				// Simulate real wslc 3.0.5 stderr swap warning alongside clean stdout container ID.
				if err := writeStr(stderr, "wsl: Your kernel does not support swap limit capabilities.\n"); err != nil {
					return 1, err
				}
				labels := map[string]string{}
				var wsName string
				for i := 1; i < len(args); i++ {
					switch args[i] {
					case "-l":
						k, v, _ := strings.Cut(args[i+1], "=")
						labels[k] = v
						i++
					case "-v":
						wsName, _, _ = strings.Cut(args[i+1], ":")
						i++
					}
				}
				containers[fullID] = wslcContainerInspect{
					ID:     fullID,
					Image:  imgID,
					Labels: labels,
					Config: &struct {
						Image  string            `json:"Image"`
						Labels map[string]string `json:"Labels"`
					}{Image: imgID, Labels: labels},
					Mounts: []wslcMount{
						{Type: "volume", Name: wsName, Source: wsName, Destination: dockerWorkspacePath, ReadWrite: true},
						{Type: "tmpfs", Destination: "/tmp", ReadWrite: true},
					},
					State: &struct {
						Status     string `json:"Status"`
						Running    bool   `json:"Running"`
						ExitCode   int    `json:"ExitCode"`
						StartedAt  string `json:"StartedAt"`
						FinishedAt string `json:"FinishedAt"`
					}{Status: "created", Running: false},
				}
				return 0, writeStr(stdout, fullID+"\n")
			case "inspect":
				id := args[len(args)-1]
				c, ok := containers[id]
				if !ok {
					return 1, writeStr(stderr, "No such object: "+id+"\n")
				}
				raw, err := json.Marshal([]wslcContainerInspect{c})
				if err != nil {
					return 1, err
				}
				return 0, writeStr(stdout, string(raw))
			case "start":
				c := containers[args[1]]
				c.State.Running = true
				c.State.Status = "running"
				containers[args[1]] = c
				return 0, nil
			case "stop":
				c := containers[args[len(args)-1]]
				c.State.Running = false
				c.State.Status = "exited"
				containers[args[len(args)-1]] = c
				return 0, nil
			case "remove":
				delete(containers, args[len(args)-1])
				return 0, nil
			case "list":
				// Emit exact real wslc 3.0.5 NDJSON format where ID is uppercase and Labels is a comma-separated string.
				var sb strings.Builder
				for _, c := range containers {
					line, err := json.Marshal(map[string]any{
						"ID":     c.ID,
						"Labels": `com.microsoft.wsl.container.metadata={"V1":{"Flags":0}},org.gaoge.gam.resource=machine-v1,org.gaoge.gam.scope=scope1`,
					})
					if err != nil {
						return 1, err
					}
					sb.Write(line)
					sb.WriteByte('\n')
				}
				return 0, writeStr(stdout, sb.String())
			case "exec":
				if slices.Contains(args, "true") {
					return 0, writeStr(stdout, "ok")
				}
				return 7, writeStr(stderr, "boom")
			}
			return 1, errors.New("unexpected wslc call: " + strings.Join(args, " "))
		},
	}

	w, err := newWSLC(runner, WSLCOptions{Session: "gam-test", WorkspaceVHDBytes: 64 << 20, AllowUnboundedPids: true}, "scope1")
	if err != nil {
		t.Fatalf("newWSLC: %v", err)
	}
	if err := w.checkVersion(ctx); err != nil {
		t.Fatalf("checkVersion: %v", err)
	}

	// Create VHD-backed workspace and confirm -d vhd -o SizeBytes=67108864 was emitted.
	ws, err := w.CreateWorkspace(ctx)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if volumes[ws].Driver != "vhd" || volumes[ws].Options["SizeBytes"] != "67108864" {
		t.Fatalf("unexpected volume record: %+v", volumes[ws])
	}

	// Reject image declaring VOLUME.
	imageHasVolume = true
	if _, err := w.Create(ctx, ContainerConfig{Image: "bad:vol", Workspace: ws}); err == nil {
		t.Fatal("expected image-declared volume rejection")
	}
	imageHasVolume = false

	// Create container and verify policy flags + clean ID extraction despite stderr swap warning.
	info, err := w.Create(ctx, ContainerConfig{Image: "gam:guest", Workspace: ws})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if info.ID != fullID || info.Backend != wslcBackendName || info.Workspace != ws || !info.Guest {
		t.Fatalf("unexpected ContainerInfo: %+v", info)
	}

	var createCall []string
	for _, call := range runner.calls {
		if slices.Contains(call, "create") && slices.Contains(call, "--cap-drop") {
			createCall = call
			break
		}
	}
	for _, want := range []string{"--session", "gam-test", "--network", "none", "--cap-drop", "ALL", GuestNoNewPrivsEnv + "=1", imgID} {
		if !slices.Contains(createCall, want) {
			t.Fatalf("create args %v missing %q", createCall, want)
		}
	}
	if slices.Contains(createCall, "--ulimit") || slices.Contains(createCall, "--pids-limit") {
		t.Fatalf("must not advertise an unenforced PID limit: %v", createCall)
	}

	// Missing volume maps localized error to os.ErrNotExist.
	if err := w.RemoveWorkspace(ctx, "gam-workspace-"+strings.Repeat("0", 32)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected os.ErrNotExist for missing workspace, got %v", err)
	}

	// Container with host bind mount must be rejected as unmanaged.
	badID := strings.Repeat("c", 64)
	badC := containers[fullID]
	badC.ID = badID
	badC.Mounts = append(slices.Clone(badC.Mounts), wslcMount{Type: "bind", Source: "C:\\Windows", Destination: "/host"})
	containers[badID] = badC
	if _, err := w.Inspect(ctx, badID); !errors.Is(err, ErrUnmanagedResource) {
		t.Fatalf("expected ErrUnmanagedResource for bind-mounted container, got %v", err)
	}
	delete(containers, badID)

	// Start, Run (exit 0 and exit 7), ListMachines, ListWorkspaces, Stop, Remove.
	if err := w.Start(ctx, fullID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var outBuf, errBuf bytes.Buffer
	res, err := w.Run(ctx, fullID, Command{Args: []string{"true"}}, Streams{Stdout: &outBuf, Stderr: &errBuf})
	if err != nil || res.ExitCode == nil || *res.ExitCode != 0 || outBuf.String() != "ok" {
		t.Fatalf("Run ok = %+v %q %v", res, outBuf.String(), err)
	}
	errBuf.Reset()
	res, err = w.Run(ctx, fullID, Command{Args: []string{"false"}}, Streams{Stderr: &errBuf})
	if err != nil || res.ExitCode == nil || *res.ExitCode != 7 || errBuf.String() != "boom" {
		t.Fatalf("Run fail = %+v %q %v", res, errBuf.String(), err)
	}

	machines, err := w.ListMachines(ctx)
	if err != nil || len(machines) != 1 || machines[0].ID != fullID {
		t.Fatalf("ListMachines = %+v, %v", machines, err)
	}
	wsList, err := w.ListWorkspaces(ctx)
	if err != nil || len(wsList) != 1 || wsList[0] != ws {
		t.Fatalf("ListWorkspaces = %v, %v", wsList, err)
	}

	// StartTerminal delegates cleanly over StartInteractive.
	termErr := make(chan error, 1)
	runner.onInteractive = func(_ context.Context, args []string) (containerTerminalTransport, error) {
		if !slices.Contains(args, "terminal-worker") {
			return nil, errors.New("missing terminal-worker arg")
		}
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		go func() {
			var gErr error
			defer func() {
				termErr <- errors.Join(gErr, outW.Close(), inR.Close())
			}()
			scan := bufio.NewScanner(inR)
			enc := json.NewEncoder(outW)
			for scan.Scan() {
				var f guestTerminalFrame
				if gErr = json.Unmarshal(scan.Bytes(), &f); gErr != nil {
					return
				}
				if f.Type == "close" {
					gErr = enc.Encode(guestTerminalFrame{Type: "exit", Result: &ProcessResult{ExitCode: 0}})
					return
				}
			}
			gErr = scan.Err()
		}()
		return &pipeTerminalTransport{inW: inW, outR: outR}, nil
	}
	term, err := w.StartTerminal(ctx, fullID, Command{Args: []string{"/bin/sh"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("StartTerminal: %v", err)
	}
	if err := term.Close(); err != nil {
		t.Fatalf("term.Close: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if tr, err := term.Wait(waitCtx); err != nil || tr.ExitCode != 0 {
		t.Fatalf("term.Wait = %+v, %v", tr, err)
	}
	if err := <-termErr; err != nil {
		t.Fatalf("interactive worker error: %v", err)
	}

	if err := w.Stop(ctx, fullID); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := w.Remove(ctx, fullID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := w.RemoveWorkspace(ctx, ws); err != nil {
		t.Fatalf("RemoveWorkspace: %v", err)
	}
}

func TestWSLCRequiresExplicitConsentForUnboundedPids(t *testing.T) {
	t.Parallel()
	runner := &fakeWSLCRunner{}
	w, err := newWSLC(runner, WSLCOptions{}, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, createErr := w.Create(ctx, ContainerConfig{Image: "gam:guest", Workspace: "gam-workspace-test"})
	startErr := w.Start(ctx, strings.Repeat("a", 64))
	_, runErr := w.Run(ctx, strings.Repeat("a", 64), Command{Args: []string{"true"}}, Streams{})
	_, terminalErr := w.StartTerminal(ctx, strings.Repeat("a", 64), Command{Args: []string{"sh"}}, TerminalSize{Rows: 24, Cols: 80})
	_, desktopErr := w.StartDesktop(ctx, strings.Repeat("a", 64), DesktopOptions{})
	_, operationErr := w.SubmitOperation(ctx, strings.Repeat("a", 64), "op-consent", OperationRequest{Command: Command{Args: []string{"true"}}})
	_, searchErr := w.SearchFiles(ctx, strings.Repeat("a", 64), SearchFilesRequest{Query: "text"})
	_, patchErr := w.PatchFile(ctx, strings.Repeat("a", 64), PatchFileRequest{Path: "file", OldText: "text"})
	for action, err := range map[string]error{
		"create": createErr, "start": startErr, "run": runErr,
		"terminal": terminalErr, "desktop": desktopErr, "operation": operationErr,
		"search": searchErr, "patch": patchErr,
	} {
		if !errors.Is(err, ErrWSLCPidsUnsupported) {
			t.Errorf("%s: expected explicit PID risk consent requirement, got %v", action, err)
		}
	}
	if len(runner.calls) != 0 {
		t.Fatalf("unsafe execution must fail before CLI dispatch: %v", runner.calls)
	}
	compat, err := newWSLC(runner, WSLCOptions{AllowUnboundedPids: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compat.Create(ctx, ContainerConfig{Image: "gam:guest", Workspace: "gam-workspace-test", PidsLimit: 16}); !errors.Is(err, ErrWSLCPidsUnsupported) {
		t.Fatalf("explicit PidsLimit must never be silently ignored, got %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("unsupported explicit PID limit reached CLI: %v", runner.calls)
	}
}

func TestWSLCRejectsOptionInjectionAndUnlabeledUnscopedVolumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// H-2: reject leading '-' in session, image, machine ID, and command argv[0].
	if _, err := newWSLC(&fakeWSLCRunner{}, WSLCOptions{Session: "--help"}, ""); err == nil {
		t.Fatal("expected rejection for session starting with '-'")
	}
	unlabeledVol := "gam-workspace-" + strings.Repeat("9", 32)
	cid := strings.Repeat("d", 64)

	runner := &fakeWSLCRunner{
		onRun: func(_ context.Context, args []string, _ io.Reader, stdout, _ io.Writer) (int, error) {
			switch args[0] {
			case "inspect":
				c := wslcContainerInspect{
					ID: cid,
					Labels: map[string]string{
						dockerOwnerLabel: dockerMachineLabel,
					},
					Mounts: []wslcMount{
						{Type: "volume", Name: unlabeledVol, Source: unlabeledVol, Destination: dockerWorkspacePath, ReadWrite: true},
					},
					State: &struct {
						Status     string `json:"Status"`
						Running    bool   `json:"Running"`
						ExitCode   int    `json:"ExitCode"`
						StartedAt  string `json:"StartedAt"`
						FinishedAt string `json:"FinishedAt"`
					}{Status: "running", Running: true},
				}
				raw, err := json.Marshal([]wslcContainerInspect{c})
				if err != nil {
					return 1, err
				}
				_, err = stdout.Write(raw)
				return 0, err
			case "volume":
				// Unlabeled volume carrying gam-workspace- prefix must fail ownership verification even when unscoped.
				v := wslcVolumeInspect{Name: unlabeledVol, Driver: "guest", Labels: nil}
				raw, err := json.Marshal([]wslcVolumeInspect{v})
				if err != nil {
					return 1, err
				}
				_, err = stdout.Write(raw)
				return 0, err
			}
			return 1, errors.New("unexpected runner call: " + strings.Join(args, " "))
		},
	}

	w, err := newWSLC(runner, WSLCOptions{}, "")
	if err != nil {
		t.Fatalf("newWSLC: %v", err)
	}
	if _, err := w.Inspect(ctx, "--help"); err == nil {
		t.Fatal("expected rejection for machine ID starting with '-'")
	}
	if _, err := w.inspectImage(ctx, "--format=json"); err == nil {
		t.Fatal("expected rejection for image starting with '-'")
	}
	if _, err := w.Run(ctx, cid, Command{Args: []string{"-u", "0"}}, Streams{}); err == nil {
		t.Fatal("expected rejection for argv[0] starting with '-'")
	}
	// M-1: unscoped Inspect must still reject container mounting an unlabeled gam-workspace-* volume.
	if _, err := w.Inspect(ctx, cid); !errors.Is(err, ErrUnmanagedResource) {
		t.Fatalf("expected ErrUnmanagedResource for unlabeled volume in unscoped mode, got %v", err)
	}
}
