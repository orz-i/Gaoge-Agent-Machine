package machine

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

//go:embed testdata/desktop_isolation/draft.py
var isolationDraftProgram string

func TestDockerDesktopIsolationParallel(t *testing.T) {
	switch os.Getenv("GAM_DESKTOP_PARALLEL") {
	case "":
		t.Skip("set GAM_DESKTOP_PARALLEL=1 for the dedicated dual-Xvfb acceptance test")
	case "1":
	default:
		t.Fatal("GAM_DESKTOP_PARALLEL must be 1 when set")
	}
	if strings.TrimSpace(os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")) == "" || strings.TrimSpace(os.Getenv("GAM_DOCKER_HOST")) == "" {
		t.Fatal("dedicated test requires GAM_DOCKER_HOST and a preloaded GAM_DOCKER_DESKTOP_IMAGE")
	}
	t.Run("baseline", func(t *testing.T) { isolationControl(t, false) })
	t.Run("focus_restore", func(t *testing.T) { isolationControl(t, true) })
	for _, app := range []string{guestTkEditor, guestIDLEEditor} {
		t.Run(app, func(t *testing.T) { isolationParallel(t, app) })
	}
}

func (a *isolationSeat) interference() error {
	for i, r := range a.rounds {
		if len(r.Changes) != 0 {
			return fmt.Errorf("A window or device events at marker %d: %+v", i+1, r.Changes)
		}
	}
	return nil
}

func isolationControl(t *testing.T, negative bool) {
	g := newWorkerGuest(t)
	a := startIsolationSeat(t, g)
	const fault = 5
	for i := range 48 {
		if err := a.round(negative && i == fault); err != nil {
			t.Fatal(err)
		}
	}
	a.finish(t, g)
	err := a.interference()
	if !negative {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	// The same event validator must reject the run even though every
	// end-of-round state and both text and selection readbacks matched.
	r := a.rounds[fault]
	var lost, restored, covered, uncovered bool
	for _, event := range r.Changes {
		switch event.Kind {
		case "FocusOut":
			lost = event.Window == a.State.Focus
		case "FocusIn":
			restored = lost && event.Window == a.State.Focus
		case "VisibilityNotify":
			uncovered = covered && event.Window == a.Frame && event.State == 0
			covered = event.Window == a.Frame && event.State == 1
		}
	}
	if err == nil || !restored || !uncovered || r.Flash <= 0 || time.Duration(r.Flash) >= 50*time.Millisecond {
		t.Fatalf("missed brief A focus/stack change: %v, events=%+v", time.Duration(r.Flash), r.Changes)
	}
	t.Logf("negative control: %s focus loss and occlusion, recovered state, rejected: %v", time.Duration(r.Flash), err)
}

func watchIsolationDraft(t *testing.T, g workerGuest, a *isolationSeat, state v1.DesktopSession) *isolationConsole {
	t.Helper()
	c := a.evidence.console(t, g, "draft.jsonl", []string{"/usr/bin/python3", "-I", "-B", "-c", isolationDraftProgram, state.DisplayID})
	var initial struct {
		Servers              map[string]int
		Kernel, Arch, Python string
	}
	if err := c.read(&initial); err != nil {
		t.Fatal(err)
	}
	b := initial.Servers[state.DisplayID]
	if len(initial.Servers) != 2 || initial.Servers[":99"] != a.PID || b <= 1 || b == a.PID {
		t.Fatalf("expected separate Xvfb servers, got %+v", initial)
	}
	t.Logf("Linux %s %s Python %s, B %s on %s pid=%d", initial.Kernel, initial.Arch, initial.Python, state.Bound.AppID, state.DisplayID, b)
	return c
}

func (c *isolationConsole) draft(t *testing.T, want string) {
	t.Helper()
	if err := json.NewEncoder(c.term).Encode("read"); err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Data   []byte
		Events []int
	}
	if err := c.read(&saved); err != nil {
		t.Fatal(err)
	}
	var writes int
	for _, event := range saved.Events {
		if event == 8 { // IN_CLOSE_WRITE on note.txt
			writes++
		}
	}
	if writes != 1 || string(saved.Data) != want {
		t.Fatalf("B draft events=%v data=%q, want one save of %q", saved.Events, saved.Data, want)
	}
}

func (c *isolationConsole) retired(t *testing.T, g workerGuest, a *isolationSeat) {
	t.Helper()
	if err := json.NewEncoder(c.term).Encode("finish"); err != nil {
		t.Fatal(err)
	}
	var final struct {
		Events  []int
		Removed bool
		Servers map[string]int
		Wait    time.Duration
	}
	if err := c.read(&final); err != nil {
		t.Fatal(err)
	}
	// Only the original pinned write descriptor should have closed.
	if !slices.Equal(final.Events, []int{8}) || !final.Removed || len(final.Servers) != 1 || final.Servers[":99"] != a.PID {
		t.Fatalf("unexpected B retirement while A remained active: %+v", final)
	}
	t.Logf("B Xvfb exit and lock check after Close took %s", final.Wait)
	c.wait(t, g)
}

type isolationSpan struct {
	Kind                  string
	Start, Applied, Frame time.Duration
}

type isolationEditor struct {
	guestControl
	origin      time.Time
	first       time.Duration
	observation string
	pixels      *image.RGBA
	frames      [][]byte
	spans       []isolationSpan
}

func (b *isolationEditor) capture(t *testing.T) time.Duration {
	t.Helper()
	a, data := b.observe(t, v1.DesktopStrictAction{})
	arrived := time.Since(b.origin)
	frame, err := png.Decode(bytes.NewReader(data))
	pixels, ok := frame.(*image.RGBA)
	if err != nil || !ok || pixels.Bounds() != image.Rect(0, 0, 640, 480) {
		t.Fatalf("invalid B frame %T: %v", frame, err)
	}
	// A renders a solid magenta border, including a sampled 16x16 patch.
	for i := 0; i < len(pixels.Pix); i += 4 {
		if pixels.Pix[i] == 255 && pixels.Pix[i+1] == 0 && pixels.Pix[i+2] == 255 {
			t.Fatal("A watermark color found in a B frame")
		}
	}
	b.observation, b.pixels = a.ObservationID, pixels
	b.frames = append(b.frames, data)
	return arrived
}

func changedPixels(before, after *image.RGBA, area image.Rectangle) int {
	var n int
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			if before.RGBAAt(x, y) != after.RGBAAt(x, y) {
				n++
			}
		}
	}
	return n
}

func (b *isolationEditor) step(t *testing.T, kind string, a v1.DesktopStrictAction, delivery string) {
	t.Helper()
	a.ControlToken, a.ExpectedEpoch, a.ObservationID = b.state.Control.Token, b.state.ControlEpoch, b.observation
	before := b.pixels
	span := isolationSpan{Kind: kind, Start: time.Since(b.origin)}
	b.apply(t, a, delivery)
	span.Applied = time.Since(b.origin)
	span.Frame = b.capture(t)
	b.spans = append(b.spans, span)
	// Require more than a caret blink. Ignore toolbar hover and the IDLE
	// status bar. Only measured actions with a visible effect enter p95.
	switch kind {
	case "type":
		if n := changedPixels(before, b.pixels, image.Rect(8, 48, 600, 432)); n < 120 {
			t.Fatalf("B text did not appear (%d changed pixels)", n)
		}
	case "popup", "dismiss":
		if n := changedPixels(before, b.pixels, isolationDialog); n < 2000 {
			t.Fatalf("B %s changed only %d pixels in the dialog", kind, n)
		}
	}
}

var isolationDialog = image.Rect(176, 176, 464, 304)

const isolationEdits = 8

func isolationParallel(t *testing.T, app string) {
	g := newWorkerGuestWithTimeout(t, 3*time.Minute)
	a := startIsolationSeat(t, g)
	if err := a.round(false); err != nil {
		t.Fatal(err)
	}
	stop := a.continuous(t)
	b := exerciseIsolationEditor(t, g, a, app)
	stop()
	if t.Failed() {
		return
	}
	if err := a.round(false); err != nil {
		t.Fatal(err)
	}
	a.finish(t, g)
	if err := a.interference(); err != nil {
		t.Fatal(err)
	}
	a.measure(t, g, b)
}

// A may be a different X11 client. Only its Xvfb PID and evidence sink
// are needed while the private editor runs.
func exerciseIsolationEditor(t *testing.T, g workerGuest, a *isolationSeat, app string) *isolationEditor {
	t.Helper()
	discovery, instance := discoverGuest(t, g)
	opts := guestOptions(g.id, discovery, app)
	opts.Info.ID = resourceName("desktop-isolation-")
	opts.Info.ExpiresAt = time.Now().UTC().Add(5 * time.Minute).Format(time.RFC3339)
	start := time.Now()
	s, state, err := g.d.StartStrictGuestDesktop(g.ctx, opts, instance)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDockerTest(t, s) })
	if err := opts.Request.ValidateSession(state, g.id, time.Now()); err != nil {
		t.Fatal(err)
	}
	b := isolationEditor{guestControl: guestControl{s, state}, origin: start}
	b.first = b.capture(t)
	draft := watchIsolationDraft(t, g, a, state)
	b.step(t, "click", guestClick(80, 80), "unverified")
	var want string
	for i := range isolationEdits {
		marker := fmt.Sprintf("b%05d私有\n", i+1)
		b.step(t, "type", guestType(marker), "verified")
		b.step(t, "save", guestClick(60, 24), "verified")
		want += marker
		draft.draft(t, want)
		editor := b.pixels
		b.step(t, "popup", guestClick(180, 24), "unverified")
		b.step(t, "dismiss", v1.DesktopStrictAction{Kind: "key", Key: "escape"}, "unverified")
		if n := changedPixels(editor, b.pixels, isolationDialog); n > 100 {
			t.Fatalf("B did not restore editor after popup (%d pixels)", n)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	draft.retired(t, g, a)
	t.Logf("B first frame=%s, %d numbered markers, %d draft bytes, %d single saves and popup cycles", b.first, isolationEdits, len(want), isolationEdits)
	return &b
}

func (a *isolationSeat) measure(t *testing.T, g workerGuest, b *isolationEditor) {
	t.Helper()
	var samples []time.Duration
	inside, throughFrame := map[string]int{}, map[string]int{}
	for _, span := range b.spans {
		for _, r := range a.rounds {
			if r.sent.Sub(b.origin) > span.Start && r.received.Sub(b.origin) < span.Frame {
				throughFrame[span.Kind]++
				if r.received.Sub(b.origin) < span.Applied {
					inside[span.Kind]++
				}
			}
		}
		switch span.Kind {
		case "type", "popup", "dismiss":
			samples = append(samples, span.Frame-span.Start)
		}
	}
	t.Logf("A complete rounds inside B Action=%v, inside Action + validated frame=%v", inside, throughFrame)
	for _, kind := range []string{"type", "save", "popup", "dismiss"} {
		if inside[kind] == 0 {
			t.Fatalf("no complete A round inside B %s before the action returned", kind)
		}
	}
	slices.Sort(samples)
	if len(samples) != isolationEdits*3 {
		t.Fatalf("incomplete visible effects: %d", len(samples))
	}
	p95 := samples[(len(samples)*95+99)/100-1]
	peak := g.run(t, `from pathlib import Path; print(Path('/sys/fs/cgroup/memory.peak').read_text().strip())`)
	value, err := strconv.ParseInt(strings.TrimSpace(peak), 10, 64)
	if err != nil || value <= 0 {
		t.Fatalf("invalid container memory.peak %q: %v", peak, err)
	}
	t.Logf("B visible action to next changed frame p95=%s (n=%d), container memory.peak=%d bytes", p95, len(samples), value)
	a.export(t, b, value)
}
