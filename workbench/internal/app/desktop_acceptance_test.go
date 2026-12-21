package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

// This opt-in uses only a new, scoped Linux container. No host desktop grant,
// legacy desktop endpoint, native window, or OS input is involved.
func TestDesktopManagedServiceAcceptance(t *testing.T) {
	switch os.Getenv("GAM_WORKBENCH_DESKTOP") {
	case "", "0":
		t.Skip("set GAM_WORKBENCH_DESKTOP=1 to run the dedicated Docker desktop acceptance")
	case "1":
	default:
		t.Fatal("GAM_WORKBENCH_DESKTOP must be 0 or 1")
	}
	binary, tag := os.Getenv("GAM_WORKBENCH_SERVER_BINARY"), os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if binary == "" || tag == "" {
		t.Fatal("set GAM_WORKBENCH_SERVER_BINARY and GAM_DOCKER_DESKTOP_IMAGE")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	policy := filepath.Join(t.TempDir(), "private", "desktop.json")
	if err := platform.MkdirAllPrivate(filepath.Dir(policy)); err != nil {
		t.Fatal(err)
	}
	if err := platform.WritePrivateFile(policy, []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	args := []string{"--disable-browser", "--desktop-policy-file", policy, "--docker-scope", "workbench-" + rand.Text(), "--image", tag}
	if host := os.Getenv("GAM_DOCKER_HOST"); host != "" {
		args = append(args, "--docker-host", host)
	}
	service := startAcceptanceService(t, binary, args...)
	profile, _ := service.discover(t, ctx)
	sdk, err := client.New(profile.Info().Endpoint, profile.token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sdk.Close)
	m := managedContainer(t, ctx, sdk, tag)
	c, updates := connectedController(t, ctx, profile)
	c.SelectMachine(m.ID)
	f := desktopAcceptance{Controller: c, ctx: ctx, updates: updates, mid: m.ID}
	if denied := f.command(t, "discover", ""); !denied.Loaded || len(denied.Capabilities) != 0 {
		t.Fatal("unexpected offer before the temporary grant")
	}
	key := managedGrant(t, policy, m)
	offer := f.command(t, "discover", "")
	if len(offer.Capabilities) != 1 || offer.Capabilities[0].AppID != "gam.fixture.editor" {
		t.Fatal("missing exact test editor offer")
	}
	opened := f.command(t, "open", "")
	if opened.Active.Owner != "agent" || opened.Active.Epoch != 1 || opened.CanPreview() {
		t.Fatal("unexpected initial desktop lease")
	}
	sig := func(owner string, epoch uint64) string {
		signature, err := client.SignDesktopControl(key, m.ID, opened.Active.ID, owner, epoch)
		if err != nil {
			t.Fatal(err)
		}
		return signature
	}
	wrong := f.command(t, "manual", sig("manual", 2))
	if !wrong.NeedsRefresh || wrong.Action.Details != "HTTP 403" || wrong.Active.Owner != "agent" {
		t.Fatal("target did not reject an approval for a different epoch")
	}
	f.command(t, "refresh", "")
	manual := f.command(t, "manual", sig("manual", 1))
	if !manual.CanPreview() || !manual.CanTransfer("agent") || manual.Active.Epoch != 2 || manual.CanApply() {
		t.Fatal("missing manual lease or input permitted before observation")
	}
	preview := f.command(t, "preview", "")
	if preview.Frame == nil || !preview.Previewing || preview.CanApply() {
		t.Fatal("expected a view-only preview")
	}
	f.HideDesktop()
	marker := "[001] 手动输入 " + rand.Text()
	f.act(t, DesktopInput{Kind: "click", Pixel: &image.Point{X: 80, Y: 80}}, v1.DesktopDeliveryUnverified)
	f.act(t, DesktopInput{Kind: "type", Text: marker}, v1.DesktopDeliveryVerified)
	f.act(t, DesktopInput{Kind: "key", Key: "enter"}, v1.DesktopDeliveryUnverified)
	f.act(t, DesktopInput{Kind: "click", Pixel: &image.Point{X: 60, Y: 24}}, v1.DesktopDeliveryVerified)
	checkManagedDraft(t, ctx, sdk, m.ID, marker+"\n")
	returned := f.command(t, "agent", sig("agent", 2))
	if returned.Active.Owner != "agent" || returned.Active.Epoch != 3 || returned.CanPreview() || returned.CanApply() {
		t.Fatal("manual rights survived handback")
	}
	f.command(t, "close", "")
	if listing := f.command(t, "discover", ""); len(listing.Sessions) != 0 {
		t.Fatal("desktop was not retired")
	}
	t.Logf("retired test session on %s, image %s, exact %d-byte draft confirmed", m.ID, m.Image, len(marker)+1)
}

func managedContainer(t *testing.T, ctx context.Context, sdk *client.Client, tag string) v1.Machine {
	t.Helper()
	ws, err := sdk.CreateWorkspace(ctx)
	if err != nil || ws.ID == "" || ws.ID == "local" {
		t.Fatalf("create dedicated workspace: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := sdk.RemoveWorkspace(cleanup, ws.ID); err != nil {
			t.Error(err)
		}
	})
	m, err := sdk.CreateMachine(ctx, v1.CreateMachine{Image: tag, Workspace: ws.ID})
	if err != nil || m.Backend != "container" || len(m.ID) != 64 || m.Workspace != ws.ID {
		t.Fatalf("create dedicated container: %v", err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := sdk.StopMachine(cleanup, m.ID); err != nil {
			t.Error(err)
		}
		if err := sdk.RemoveMachine(cleanup, m.ID); err != nil {
			t.Error(err)
		}
	})
	if !strings.HasPrefix(m.Image, "sha256:") || len(m.Image) != 71 {
		t.Fatal("missing immutable image identity")
	}
	if err := sdk.StartMachine(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	return m
}

func managedGrant(t *testing.T, path string, m v1.Machine) ed25519.PrivateKey {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := v1.DesktopProfile{
		Target: "managed", InputPolicy: "isolated", AppID: "gam.fixture.editor", Observations: []string{"screenshot"},
		Actions: []v1.DesktopActionSpec{{Kind: "click", Button: "left", CoordSpace: "frame"}, {Kind: "type"}, {Kind: "key", Key: "enter"}},
	}
	grant := map[string]any{
		"machineId": m.ID, "runtime": "docker", "imageId": m.Image, "workerVersion": "xvfb-1",
		"expiresAt": time.Now().Add(2 * time.Minute).UTC().Format(time.RFC3339), "accepted": p,
	}
	data, err := json.Marshal(map[string]any{"version": 1, "operatorPublicKey": pub, "managed": []any{grant}})
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WritePrivateFile(path, data); err != nil {
		t.Fatal(err)
	}
	return key
}

type desktopAcceptance struct {
	*Controller
	ctx     context.Context
	updates <-chan struct{}
	mid     string
}

func (f desktopAcceptance) command(t *testing.T, kind, signature string) DesktopState {
	t.Helper()
	s := acceptanceSnapshot(f.Controller)
	cmd := DesktopCommand{Target: s.Target(), Generation: s.Desktop.Generation, Kind: kind}
	if cmd.Target.MachineID != f.mid {
		t.Fatal("unexpected machine selection")
	}
	if err := f.ManageDesktop(cmd, signature); err != nil {
		t.Fatalf("%s: %v", kind, err)
	}
	result := f.wait(t, cmd, signature)
	if result.Action.Error != "" && (kind != "manual" || result.Action.Details != "HTTP 403") {
		t.Fatalf("%s: %+v", kind, result.Action)
	}
	return result
}

func (f desktopAcceptance) wait(t *testing.T, cmd DesktopCommand, secret string) DesktopState {
	t.Helper()
	s := acceptanceWaitSnapshot(t, f.ctx, f.Controller, f.updates, func(s Snapshot) bool {
		return s.Target() == cmd.Target && s.Desktop.Generation > cmd.Generation && !s.Desktop.Action.Busy
	})
	data, err := json.Marshal(s)
	if err != nil || secret != "" && bytes.Contains(data, []byte(secret)) {
		t.Fatal("invalid snapshot or sensitive action argument published")
	}
	return s.Desktop
}

func (f desktopAcceptance) act(t *testing.T, input DesktopInput, delivery string) {
	t.Helper()
	d := f.command(t, "screenshot", "")
	if !d.CanApply() || d.Frame.Bounds().Size() != image.Pt(800, 600) {
		t.Fatal("missing private frame")
	}
	cmd := DesktopCommand{Target: acceptanceSnapshot(f.Controller).Target(), Generation: d.Generation, FrameVersion: d.FrameVersion}
	if err := f.ApplyDesktop(cmd, input); err != nil {
		t.Fatal(err)
	}
	result := f.wait(t, cmd, input.Text)
	if result.Action.Details != delivery || result.Action.Error != "" || result.Frame != nil || !result.Active.NeedsObservation || result.CanApply() {
		t.Fatalf("%s: invalid result or surviving frame: %+v", input.Kind, result.Action)
	}
	if f.ApplyDesktop(cmd, input) == nil {
		t.Fatal("accepted consumed frame")
	}
}

// Compare the exact draft independently of the action receipts. Only its
// digest goes to retained operation output, never the input text.
func checkManagedDraft(t *testing.T, ctx context.Context, sdk *client.Client, mid, expected string) {
	t.Helper()
	const script = `from pathlib import Path
import hashlib, sys
draft, = Path('/tmp').glob('gam-desktop-*/note.txt')
sys.stdout.buffer.write(hashlib.sha256(draft.read_bytes()).digest())`
	cmd := v1.Command{Args: []string{"/usr/bin/python3", "-IB", "-c", script}}
	r, err := sdk.SubmitOperation(ctx, mid, "inspect-"+rand.Text(), v1.OperationRequest{Commands: []v1.Command{cmd}})
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for err == nil && !r.Terminal() {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
			r, err = sdk.QueryOperation(ctx, mid, r.ID)
		}
	}
	if err != nil || r.State != v1.OperationSucceeded {
		t.Fatalf("read guest draft digest: %s, %v", r.State, err)
	}
	out, err := sdk.ReadOutput(ctx, mid, r.ID, "stdout", 0, 128)
	want := sha256.Sum256([]byte(expected))
	if err != nil || !out.Complete || !bytes.Equal(out.Data, want[:]) {
		t.Fatal("guest draft differs from a single UTF-8 insertion and one Enter")
	}
}
