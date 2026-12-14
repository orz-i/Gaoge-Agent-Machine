package machine

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

//go:embed testdata/desktop_isolation/ime_seat.py
var imeSeatProgram string

func TestDockerDesktopIsolationIME(t *testing.T) {
	switch os.Getenv("GAM_DESKTOP_IME") {
	case "":
		t.Skip("set GAM_DESKTOP_IME=1 for the dedicated GTK+IBus test")
	case "1":
	default:
		t.Fatal("GAM_DESKTOP_IME must be 1 when set")
	}
	if strings.TrimSpace(os.Getenv("GAM_DOCKER_HOST")) == "" || strings.TrimSpace(os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")) == "" {
		t.Fatal("set GAM_DOCKER_HOST and GAM_DOCKER_DESKTOP_IMAGE built using Dockerfile.ime")
	}
	for _, name := range []string{"baseline", "cancel_retype", guestTkEditor, guestIDLEEditor} {
		t.Run(name, func(t *testing.T) { runIME(t, name) })
	}
}

type imeSeat struct {
	isolationSeat
	Focus, Magenta   int
	Engine, Versions string
}

func startIME(t *testing.T, g workerGuest) *imeSeat {
	t.Helper()
	args := []string{
		"/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "HOME=/tmp/ime", "XDG_RUNTIME_DIR=/tmp/ime",
		"GDK_BACKEND=x11", "GTK_IM_MODULE=ibus", "IBUS_ENABLE_SYNC_MODE=1", "NO_AT_BRIDGE=1",
		"/usr/bin/xvfb-run", "--server-num=99", "--server-args", "-screen 0 800x600x24 -nolisten tcp",
		"/bin/sh", "-ec", `
mkdir -m 700 "$HOME"
dbus-run-session -- "$@" 2>"$HOME/session.log" || { cat "$HOME/session.log"; exit 1; }`,
		"sh", "/bin/sh", "-ec", `
ibus-daemon --daemonize --panel=disable --emoji-extension=disable >&2
exec /usr/bin/python3 -I -B -c "$1" 2>&1`, "sh", imeSeatProgram,
	}
	a := &imeSeat{}
	a.evidence = newIsolationEvidence(t)
	a.isolationConsole = a.evidence.console(t, g, "ime.jsonl", args)
	if err := a.read(a); err != nil {
		t.Fatal(err)
	}
	if a.PID <= 1 || a.Focus == 0 || a.Magenta != 256 || a.Engine != "libpinyin" || a.Versions == "" {
		t.Fatalf("missing IBus or display: %+v", a)
	}
	t.Logf("A Xvfb :99 pid=%d focus=%d engine=%s\n%s", a.PID, a.Focus, a.Engine, a.Versions)
	return a
}

func runIME(t *testing.T, name string) {
	g := newWorkerGuest(t)
	a := startIME(t, g)
	var b *isolationEditor
	if name == "baseline" || name == "cancel_retype" {
		for i := range 16 {
			if err := a.line(name == "cancel_retype" && i == 5); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		round := func() error { return a.line(false) }
		if err := round(); err != nil {
			t.Fatal(err)
		}
		stop := continuousIsolationRounds(t, round)
		b = exerciseIsolationEditor(t, g, &a.isolationSeat, name)
		stop()
		if t.Failed() {
			return
		}
		if err := round(); err != nil {
			t.Fatal(err)
		}
	}
	a.finishIME(t, g)
	if name == "cancel_retype" {
		t.Log("negative control: preedit cancelled and retyped on line 6, ordinary check rejected it despite identical GTK text")
	}
	if b != nil {
		a.measure(t, g, b)
	}
}

type imeEvent struct {
	At         int64
	Kind, Text string
	Code       int
	Candidates []string
	Cursor     *int
}

func (a *imeSeat) line(cancel bool) error {
	r := seatRound{sent: time.Now()}
	request := "type"
	if cancel {
		request = "cancel"
	}
	if err := json.NewEncoder(a.term).Encode(request); err != nil {
		return err
	}
	var log struct {
		Start, End int64
		Events     []imeEvent
		Magenta    int
	}
	if err := a.read(&log); err != nil {
		return err
	}
	r.Start, r.End = log.Start, log.End
	r.received = time.Now()
	n := len(a.rounds)
	if log.Magenta != a.Magenta {
		return fmt.Errorf("A watermark changed on line %d", n+1)
	}
	if r.Start <= 0 || r.Start >= r.End || r.received.Sub(r.sent) > time.Second || n > 0 &&
		(r.Start <= a.rounds[n-1].End || r.received.Sub(a.rounds[n-1].received) > time.Second) {
		return fmt.Errorf("A paused or lost its timeline on line %d", n+1)
	}
	previous := r.Start
	for _, event := range log.Events {
		if event.At < previous || event.At >= r.End {
			return fmt.Errorf("A line %d has an out-of-order event: %+v", n+1, event)
		}
		previous = event.At
	}
	err := a.checkIME(n+1, log.Events, false)
	if cancel {
		if err == nil {
			return fmt.Errorf("ordinary check missed an interrupted composition on line %d", n+1)
		}
		err = a.checkIME(n+1, log.Events, true)
	}
	if err != nil {
		return err
	}
	a.rounds = append(a.rounds, r)
	return nil
}

// Bracket each key with its actual XI2 edges and only accept effects before
// the next key. A direct insert, a fallback context or a second commit fails.
func (a *imeSeat) checkIME(n int, events []imeEvent, cancel bool) error {
	const spelling = "zhongwen"
	// Detect a cancelled composition from the IME itself, even without the
	// XI2 record of the Escape key and even if the line was repaired.
	cleared := slices.IndexFunc(events, func(e imeEvent) bool { return e.Kind == "preedit" && e.Text == "" })
	committed := slices.IndexFunc(events, func(e imeEvent) bool { return e.Kind == "commit" && e.Text == "中文" })
	if cleared < 0 || committed < 0 || (cleared < committed) != cancel {
		return fmt.Errorf("A line %d preedit cleared at event %d, committed at %d", n, cleared, committed)
	}
	keys := strings.Split(fmt.Sprintf("%05d%s", n, spelling), "")
	if cancel {
		keys = append(keys, "Escape")
		keys = append(keys, strings.Split(spelling, "")...)
	}
	keys = append(keys, "space", "Return")
	var candidate, letters string
	for _, key := range keys {
		code := a.Codes[key]
		if len(events) < 3 || code <= 0 || events[0].Kind != "press" || events[0].Text != key || events[0].Code != code ||
			events[1].Kind != "release" || events[1].Text != key || events[1].Code != code {
			return fmt.Errorf("A line %d expected XI2 press/release %s, got %v", n, key, events[:min(2, len(events))])
		}
		end := 2
		for end < len(events) && events[end].Kind != "press" {
			end++
		}
		effect := events[2:end]
		events = events[end:]
		matches := func(i int, kind, text string) bool {
			return i < len(effect) && effect[i].Kind == kind && effect[i].Text == text
		}
		var ok bool
		switch {
		case key == "Escape":
			ok = candidate == "中文" && len(effect) == 1 && matches(0, "preedit", "")
			candidate, letters = "", ""
		case key == "space":
			ok = candidate == "中文" && len(effect) == 3 && matches(0, "commit", candidate) && matches(1, "insert", candidate) && matches(2, "preedit", "")
		case key == "Return":
			ok = len(effect) == 1 && matches(0, "insert", "\n")
		case strings.Contains("0123456789", key):
			ok = len(effect) == 2 && matches(0, "commit", key) && matches(1, "insert", key)
		default:
			letters += key
			candidate, ok = imePreedit(effect, letters)
		}
		if !ok {
			return fmt.Errorf("A line %d unexpected IME effects after %s: %+v", n, key, effect)
		}
	}
	if len(events) > 0 {
		return fmt.Errorf("A line %d extra events: %+v", n, events)
	}
	return nil
}

func imePreedit(events []imeEvent, letters string) (string, bool) {
	// Panel messages and the GTK preedit travel on separate connections.
	// Check all three for the current key without assuming callback order.
	var pinyin, preedit, candidate string
	for _, e := range events {
		switch e.Kind {
		case "lookup":
			if len(e.Candidates) < 2 || e.Cursor == nil || *e.Cursor != 0 || e.Candidates[0] == e.Candidates[1] || slices.Contains(e.Candidates, "") {
				return "", false
			}
			candidate = e.Candidates[0]
		case "preedit":
			preedit = e.Text
		case "pinyin":
			pinyin = strings.Join(strings.Fields(strings.TrimSuffix(e.Text, "|")), "")
		}
	}
	// libpinyin can complete "zhon" to "zhong" before the fifth letter.
	return candidate, len(events) == 3 && preedit != "" && candidate == preedit &&
		(pinyin == letters || letters == "zhon" && pinyin == "zhong")
}

func (a *imeSeat) finishIME(t *testing.T, g workerGuest) {
	t.Helper()
	if err := json.NewEncoder(a.term).Encode("finish"); err != nil {
		t.Fatal(err)
	}
	var last struct {
		Editor  string
		Events  []imeEvent
		Magenta int
	}
	if err := a.read(&last); err != nil {
		t.Fatal(err)
	}
	a.wait(t, g)
	var want strings.Builder
	for n := range a.rounds {
		fmt.Fprintf(&want, "%05d中文\n", n+1)
	}
	if len(a.rounds) == 0 || want.String() != last.Editor || last.Events == nil || len(last.Events) != 0 || last.Magenta != a.Magenta {
		t.Fatalf("A final GTK text: %.512q, events=%+v", last.Editor, last.Events)
	}
	t.Logf("A %d numbered lines, %d UTF-8 bytes", len(a.rounds), len(last.Editor))
	g.reclaimed(t)
}
