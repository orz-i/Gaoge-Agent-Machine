package machine

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

//go:embed testdata/desktop_isolation/seat.py
var isolationSeatProgram string

type seatState struct {
	Focus, Owner, Mask, Magenta int
	TextFocus                   bool
	Stack, Screen               []int
	Layout                      [][]int
	Bitmap, Mapping, Clipboard  string
}

type seatChange struct {
	At     int64
	Kind   string
	Window int
	State  int
}

type seatRound struct {
	Start, End, Flash int64
	Selection         string
	Events            [][5]int // X11 type, keycode/button, modifier state, root X and Y
	State             seatState
	Changes           []seatChange
	sent, received    time.Time
}

type isolationSeat struct {
	*isolationConsole
	PID, Frame, Cover int
	Tk                string
	Codes             map[string]int
	State             seatState
	evidence          isolationEvidence
	rounds            []seatRound
}

type isolationConsole struct {
	term  *ContainerTerminal
	lines *bufio.Scanner
}

func (e isolationEvidence) console(t *testing.T, g workerGuest, name string, args []string) *isolationConsole {
	t.Helper()
	term, err := g.d.StartTerminal(g.ctx, g.id, Command{Args: args}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDockerTest(t, term) })
	c := &isolationConsole{term: term, lines: bufio.NewScanner(e.record(t, name, term))}
	c.lines.Buffer(nil, 1<<20)
	return c
}

func startIsolationSeat(t *testing.T, g workerGuest) *isolationSeat {
	t.Helper()
	args := []string{
		"/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "HOME=/tmp",
		"/usr/bin/xvfb-run", "--server-num=99", "--server-args", "-screen 0 800x600x24 -nolisten tcp",
		"/usr/bin/python3", "-I", "-B", "-c", isolationSeatProgram,
	}
	e := newIsolationEvidence(t)
	a := &isolationSeat{evidence: e, isolationConsole: e.console(t, g, "seat.jsonl", args)}
	if err := a.read(a); err != nil {
		t.Fatal(err)
	}
	s := a.State
	if a.PID <= 1 || a.Tk == "" || a.Frame == 0 || a.Cover == 0 || s.Focus == 0 || !s.TextFocus ||
		!slices.Equal(s.Stack, []int{a.Cover, a.Frame}) || !slices.Equal(s.Screen, []int{1, 800, 600, 24}) ||
		len(s.Layout) != 1 || s.Magenta != 256 || s.Mask != 0 || s.Bitmap != strings.Repeat("0", 64) ||
		len(s.Mapping) != 64 || s.Clipboard != "seat-a-剪贴板" || s.Owner == 0 {
		t.Fatalf("incomplete A baseline: %+v", s)
	}
	t.Logf("A Xvfb :99 pid=%d Tk=%s focus=%d stack=%v layout=%v mapping=%s", a.PID, a.Tk, s.Focus, s.Stack, s.Layout, s.Mapping)
	return a
}

func (c *isolationConsole) read(dst any) error {
	if !c.lines.Scan() {
		return errors.Join(io.ErrUnexpectedEOF, c.lines.Err())
	}
	if err := json.Unmarshal(c.lines.Bytes(), dst); err != nil {
		log := c.lines.Text()
		for strings.HasPrefix(log, "Traceback") && len(log) < 4096 && c.lines.Scan() {
			log += "\n" + c.lines.Text()
		}
		return fmt.Errorf("test guest event stream: %s: %w", log, errors.Join(err, c.lines.Err()))
	}
	return nil
}

func (c *isolationConsole) wait(t *testing.T, g workerGuest) {
	t.Helper()
	if c.lines.Scan() || c.lines.Err() != nil {
		t.Fatalf("unexpected test guest output: %q %v", c.lines.Text(), c.lines.Err())
	}
	result, err := c.term.Wait(g.ctx)
	if err != nil || result.ExitCode != 0 || result.Cancelled {
		t.Fatalf("test guest exit: %+v %v", result, err)
	}
}

func seatMarker(n int) string { return fmt.Sprintf("a%05d中文z", n) }

func (a *isolationSeat) round(flash bool) error {
	marker := seatMarker(len(a.rounds) + 1)
	r := seatRound{sent: time.Now()}
	if err := json.NewEncoder(a.term).Encode(map[string]any{"marker": marker, "flash": flash}); err != nil {
		return err
	}
	if err := a.read(&r); err != nil {
		return err
	}
	r.received = time.Now()
	if r.Start <= 0 || r.End <= r.Start || len(a.rounds) > 0 && r.Start < a.rounds[len(a.rounds)-1].End ||
		!reflect.DeepEqual(r.State, a.State) || r.Selection != strings.TrimSuffix(marker, "z") {
		return fmt.Errorf("A state or selection changed at %s: %+v", marker, r)
	}
	if !a.inputMatches(marker, r.Events) {
		return fmt.Errorf("unexpected A input at %s: %v", marker, r.Events)
	}
	if n := len(a.rounds); n > 0 && r.received.Sub(a.rounds[n-1].received) > time.Second {
		return fmt.Errorf("A paused for over a second before %s", marker)
	}
	a.rounds = append(a.rounds, r)
	return nil
}

func (a *isolationSeat) inputMatches(marker string, events [][5]int) bool {
	// Compare both edges of each key and button delivered to the widget,
	// including the held-button motion and the final click to drop selection.
	keys := []rune(marker + "\n")
	if len(events) != 2*len(keys)+8 {
		return false
	}
	for i, key := range keys {
		j := 2 * i
		if key == '\n' {
			j += 8
		}
		code := a.Codes[string(key)]
		if code == 0 || [3]int(events[j][:3]) != [3]int{2, code, 0} || [3]int(events[j+1][:3]) != [3]int{3, code, 0} {
			return false
		}
	}
	p := events[len(events)-10:]
	left, right, end, y := p[0][3], p[3][3], p[5][3], p[0][4]
	if left <= 32 || right <= left || end <= right || end >= 768 || y <= 32 || y >= 568 {
		return false
	}
	return slices.Equal(p[:8], [][5]int{
		{6, 0, 0, left, y},
		{4, 1, 0, left, y},
		{6, 0, 256, (left + right) / 2, y},
		{6, 0, 256, right, y},
		{5, 1, 256, right, y},
		{6, 0, 0, end, y},
		{4, 1, 0, end, y},
		{5, 1, 256, end, y},
	})
}

// Drive A independently of B. Each marker is bracketed by a fresh PTY
// request and its full reply. Both timestamps use the Go monotonic clock.
func (a *isolationSeat) continuous(t *testing.T) func() {
	t.Helper()
	return continuousIsolationRounds(t, func() error { return a.round(false) })
}

func continuousIsolationRounds(t *testing.T, round func() error) func() {
	t.Helper()
	halt := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		for {
			select {
			case <-halt:
				done <- nil
				return
			default:
				if err := round(); err != nil {
					done <- err
					return
				}
			}
		}
	}()
	stop := sync.OnceFunc(func() {
		close(halt)
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return stop
}

func (a *isolationSeat) finish(t *testing.T, g workerGuest) {
	t.Helper()
	if err := json.NewEncoder(a.term).Encode("finish"); err != nil {
		t.Fatal(err)
	}
	var final struct {
		Editor  string
		State   seatState
		Changes []seatChange
		Events  [][5]int
	}
	if err := a.read(&final); err != nil {
		t.Fatal(err)
	}
	a.wait(t, g)
	var want strings.Builder
	var slowest time.Duration
	for i, r := range a.rounds {
		want.WriteString(seatMarker(i+1) + "\n")
		slowest = max(slowest, r.received.Sub(r.sent))
	}
	if len(a.rounds) == 0 || final.Editor != want.String() || !reflect.DeepEqual(final.State, a.State) || len(final.Changes) != 0 || len(final.Events) != 0 {
		t.Fatalf("A final readback: %.512q state=%+v changes=%v input=%v", final.Editor, final.State, final.Changes, final.Events)
	}
	t.Logf("A %d complete markers and drags, %d bytes read back, slowest round %s", len(a.rounds), len(final.Editor), slowest)
	g.reclaimed(t)
}
