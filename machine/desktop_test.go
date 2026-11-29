//go:build darwin || linux

package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	_ "image/png"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

func TestDesktopValidation(t *testing.T) {
	if got, err := normalizeDesktopOptions(DesktopOptions{}); err != nil || got != (DesktopOptions{Width: desktopDefaultWidth, Height: desktopDefaultHeight}) {
		t.Fatalf("default options: %+v %v", got, err)
	}
	for _, options := range []DesktopOptions{{Width: 200, Height: 480}, {Width: 640, Height: 0}, {Width: 2000, Height: 1080}} {
		if _, err := normalizeDesktopOptions(options); err == nil {
			t.Fatalf("accepted invalid options: %+v", options)
		}
	}
	for _, key := range []string{"enter", "Return", "left", "f12", "a", "9"} {
		if _, err := normalizeDesktopKey(key); err != nil {
			t.Errorf("rejected allowed key %q: %v", key, err)
		}
	}
	for _, key := range []string{"ctrl+a", "", "--help", "a+b", "spacebar"} {
		if _, err := normalizeDesktopKey(key); err == nil {
			t.Errorf("accepted invalid key %q", key)
		}
	}
	if err := validateDesktopText("hello 世界"); err != nil {
		t.Fatal(err)
	}
	if err := validateDesktopText(string(bytes.Repeat([]byte("x"), desktopMaxTextBytes+1))); err == nil {
		t.Fatal("accepted oversized text")
	}
	if err := validateDesktopText("bad\x00text"); err == nil {
		t.Fatal("accepted NUL text")
	}
	// The largest valid text must fit even after JSON expands every byte.
	text := strings.Repeat("<", desktopMaxTextBytes)
	data, err := json.Marshal(desktopRequest{ID: 1, Op: "type", Text: text})
	if err != nil || len(data) > desktopRequestLimit {
		t.Fatalf("valid escaped input exceeds frame limit: %d %v", len(data), err)
	}
}

// Opt in with an image built by scripts/build-desktop.sh. The test owns only
// the workspace and container it creates and exercises a private graphical editor.
func TestDockerDesktopFixture(t *testing.T) {
	imageName := os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if imageName == "" {
		t.Skip("set GAM_DOCKER_DESKTOP_IMAGE to run the private desktop fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	d, err := OpenDocker(os.Getenv("GAM_DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	workspace, err := d.CreateWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if err := d.RemoveWorkspace(cleanup, workspace); err != nil {
			t.Error(err)
		}
	})
	machine, err := d.Create(ctx, ContainerConfig{Image: imageName, Workspace: workspace})
	if machine.ID != "" {
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			_, err := d.client.ContainerRemove(cleanup, machine.ID, client.ContainerRemoveOptions{Force: true})
			if err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	if supported, err := d.DesktopSupported(ctx, machine.ID); err != nil || !supported {
		t.Fatalf("desktop capability: supported=%t err=%v", supported, err)
	}
	if err := d.Start(ctx, machine.ID); err != nil {
		t.Fatal(err)
	}
	desktop, err := d.StartDesktop(ctx, machine.ID, DesktopOptions{Width: 640, Height: 480})
	if err != nil {
		t.Fatal(err)
	}
	defer desktop.Close()
	before, err := desktop.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := desktop.Click(ctx, 80, 80); err != nil {
		t.Fatal(err)
	}
	if err := desktop.Type(ctx, "GAM desktop fixture"); err != nil {
		t.Fatal(err)
	}
	if err := desktop.Key(ctx, "enter"); err != nil {
		t.Fatal(err)
	}
	if err := desktop.Click(ctx, 60, 24); err != nil {
		t.Fatal(err)
	}
	// The editor saves only its own private temporary draft. Verify actual
	// delivery inside the test-owned container, not just xdotool success.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var got bytes.Buffer
		r, e := d.Run(ctx, machine.ID, Command{Args: []string{"/bin/sh", "-c", "for f in /tmp/gam-desktop-*/note.txt; do if test -f \"$f\"; then cat \"$f\"; exit; fi; done; exit 1"}}, Streams{Stdout: &got})
		if e == nil && r.ExitCode != nil && *r.ExitCode == 0 && got.String() == "GAM desktop fixture\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("private editor did not receive input: %q %+v %v", got.String(), r, e)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := desktop.Click(ctx, 0, 0); err != nil {
		t.Fatalf("valid zero coordinates: %v", err)
	}
	if err := desktop.Click(ctx, 80, 80); err != nil {
		t.Fatal(err)
	}
	if err := desktop.Type(ctx, ""); err != nil {
		t.Fatalf("empty text: %v", err)
	}
	// Escaping expands this input beyond the old 8192-byte control limit.
	if err := desktop.Type(ctx, strings.Repeat("<", 1400)); err != nil {
		t.Fatalf("valid escaped text: %v", err)
	}
	if err := desktop.Click(ctx, 640, 0); err == nil {
		t.Fatal("accepted out-of-bounds click")
	}
	if err := desktop.Key(ctx, "ctrl+c"); err == nil {
		t.Fatal("accepted non-allowlisted key")
	}
	png, err := desktop.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(before, png) {
		t.Fatal("screenshot unchanged after input")
	}
	decoded, format, err := image.Decode(bytes.NewReader(png))
	if err != nil || format != "png" {
		t.Fatalf("decode screenshot: format=%q err=%v", format, err)
	}
	if bounds := decoded.Bounds(); bounds.Dx() != 640 || bounds.Dy() != 480 {
		t.Fatalf("screenshot dimensions: %v", bounds)
	}
	first := decoded.At(0, 0)
	var varied bool
	for y := 0; y < decoded.Bounds().Dy() && !varied; y += 7 {
		for x := 0; x < decoded.Bounds().Dx(); x += 7 {
			if decoded.At(x, y) != first {
				varied = true
				break
			}
		}
	}
	if !varied {
		t.Fatal("desktop fixture screenshot is uniformly blank")
	}
	if err := desktop.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := desktop.Screenshot(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("screenshot after close: %v", err)
	}
	// Verify the private display and editor are no longer running and its
	// own scratch directory has been reclaimed.
	r, err := d.Run(ctx, machine.ID, Command{Args: []string{"/bin/sh", "-c", "for f in /proc/[0-9]*/comm; do read n < \"$f\" 2>/dev/null || continue; case \"$n\" in Xvfb|wish|wish8.6) exit 1;; esac; done; for d in /tmp/gam-desktop-*; do test ! -d \"$d\" || exit 2; done"}}, Streams{})
	if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("desktop resources not reclaimed: %+v %v", r, err)
	}
}
