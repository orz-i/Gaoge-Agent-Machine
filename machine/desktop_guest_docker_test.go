package machine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop/desktoptest"
)

func discoverGuest(t *testing.T, g workerGuest) (v1.DesktopDiscovery, string) {
	t.Helper()
	discovery, image, version, instance, err := g.d.DiscoverGuestDesktops(g.ctx, g.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := discovery.Validate(); err != nil || len(discovery.Capabilities) != 2 || image == "" || instance == "" || version != desktopGuestWorkerVersion {
		_, reason := g.d.inspectGuestDesktop(g.ctx, g.id)
		diff, diffErr := g.d.client.ContainerDiff(g.ctx, g.id, client.ContainerDiffOptions{})
		t.Fatalf("private desktop offers: %+v %v (inspection: %v, changes: %+v %v)", discovery, err, reason, diff, diffErr)
	}
	t.Logf("private desktop %s %s", image, version)
	return discovery, instance
}

func TestDockerDesktopStrictDiscovery(t *testing.T) {
	g := newWorkerGuest(t)
	offers, before := discoverGuest(t, g)
	g.reclaimed(t)
	if err := g.d.Stop(g.ctx, g.id); err != nil {
		t.Fatal(err)
	}
	if err := g.d.Start(g.ctx, g.id); err != nil {
		t.Fatal(err)
	}
	_, after := discoverGuest(t, g)
	if before == after {
		t.Fatal("container restart preserved desktop evidence")
	}
	opts := guestOptions(g.id, offers, guestTkEditor)
	if s, _, err := g.d.StartStrictGuestDesktop(g.ctx, opts, before); s != nil || !errors.Is(err, ErrDesktopEvidenceLost) {
		t.Fatalf("stale admission: %v", err)
	}
	g.reclaimed(t)
}

func guestOptions(id string, discovery v1.DesktopDiscovery, app string) StrictDesktopOptions {
	profile := v1.DesktopProfile{
		Target: "managed", InputPolicy: "isolated", AppID: app, Observations: []string{"screenshot"},
		Actions: []v1.DesktopActionSpec{
			{Kind: "click", CoordSpace: "frame", Button: "left"},
			{Kind: "type"},
			{Kind: "key", Key: "enter"},
			{Kind: "key", Key: "escape"},
		},
	}
	return StrictDesktopOptions{
		Info:    v1.ComputerSession{ID: "desktop-1", MachineID: id, Kind: "desktop", ExpiresAt: time.Now().Add(5 * time.Minute).Format(time.RFC3339)},
		Request: v1.DesktopStrictCreate{Width: 640, Height: 480, Require: profile}, Discovery: discovery,
		Reauthorize: func(ctx context.Context) error { return ctx.Err() },
	}
}

func TestDockerDesktopStrictContract(t *testing.T) {
	g := newWorkerGuest(t)
	discovery, instance := discoverGuest(t, g)
	sample := desktoptest.Sample{Action: guestType(strings.Repeat("中文ab", 100))}
	opts := guestOptions(g.id, discovery, guestIDLEEditor)
	s, state, err := g.d.StartStrictGuestDesktop(g.ctx, opts, instance)
	if err != nil {
		t.Fatal(err)
	}
	desktoptest.Run(t, s, state, sample)
	g.reclaimed(t)
	t.Run("interrupted", func(t *testing.T) {
		driver, err := g.d.startGuestDriver(g.ctx, opts, instance)
		if err != nil {
			t.Fatal(err)
		}
		desktoptest.RunInterrupted(t, opts, driver, sample)
	})
	g.reclaimed(t)
}

func guestClick(x, y int) v1.DesktopStrictAction {
	return v1.DesktopStrictAction{Kind: "click", Button: "left", CoordSpace: "frame", X: &x, Y: &y}
}

func guestType(text string) v1.DesktopStrictAction {
	return v1.DesktopStrictAction{Kind: "type", Text: &text}
}

type guestControl struct {
	s     *StrictDesktopSession
	state v1.DesktopSession
}

func (c guestControl) observe(t *testing.T, a v1.DesktopStrictAction) (v1.DesktopStrictAction, []byte) {
	t.Helper()
	frame, err := c.s.Screenshot(t.Context(), c.state.Control.Token, v1.DesktopScreenshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := frame.ValidateFor(c.state); err != nil {
		t.Fatal(err)
	}
	a.ControlToken, a.ExpectedEpoch, a.ObservationID = c.state.Control.Token, c.state.ControlEpoch, frame.ObservationID
	return a, frame.PNG
}

func (c guestControl) act(t *testing.T, a v1.DesktopStrictAction, delivery string) []byte {
	t.Helper()
	a, png := c.observe(t, a)
	c.apply(t, a, delivery)
	return png
}

func (c guestControl) apply(t *testing.T, a v1.DesktopStrictAction, delivery string) {
	t.Helper()
	r, err := c.s.Action(t.Context(), a)
	if err != nil || r.Delivery != delivery || a.ValidateResult(r, c.state) != nil {
		t.Fatalf("%s expected %s: %+v %v", a.Kind, delivery, r, err)
	}
}

func (c guestControl) reject(t *testing.T, a v1.DesktopStrictAction) []byte {
	t.Helper()
	a, png := c.observe(t, a)
	if _, err := c.s.Action(t.Context(), a); !errors.Is(err, ErrDesktopNotDelivered) || errors.Is(err, ErrDesktopOutcomeUnknown) {
		t.Fatalf("input reached editor behind dialog: %v", err)
	}
	return png
}

func assertGuestFile(t *testing.T, g workerGuest, want string) {
	t.Helper()
	got := g.run(t, `import sys; from pathlib import Path; sys.stdout.buffer.write(next(Path('/tmp').glob('gam-desktop-*/note.txt')).read_bytes())`)
	if got != want {
		t.Fatalf("saved draft = %q, want %q", got, want)
	}
}

// Open pidfds before Close, while the editor, its worker and Xvfb are alive.
// A second docker exec after Close would hide a display still shutting down.
func TestDockerDesktopStrictCloseFence(t *testing.T) {
	g := newWorkerGuest(t)
	discovery, instance := discoverGuest(t, g)
	opts := guestOptions(g.id, discovery, guestIDLEEditor)
	driver, err := g.d.startGuestDriver(g.ctx, opts, instance)
	if err != nil {
		t.Fatal(err)
	}
	s, _, err := NewStrictDesktopSession(g.ctx, opts, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDockerTest(t, s) })
	const observe = `
import os, select, sys, tty
from pathlib import Path
tty.setraw(0)
app, worker, server, name = sys.argv[1:]
proc = Path('/proc', app)
env = dict(v.split('=', 1) for v in (proc/'environ').read_text().split('\0') if v)
assert name == env['DISPLAY'] and int(Path('/tmp/.X'+name[1:]+'-lock').read_text()) == int(server)
owner = Path('/proc', server, 'stat').read_text().rsplit(') ', 1)[1].split()[1]
fds = {os.pidfd_open(int(p)): p for p in (app, worker, server, owner)}
paths = (Path(env['HOME']), Path(env['XAUTHORITY']).parent,
         Path('/tmp/.X'+name[1:]+'-lock'), Path('/tmp/.X11-unix/X'+name[1:]))
assert all(p.exists() for p in paths) and not select.select(list(fds), [], [], 0)[0]
print('pinned', flush=True)
assert os.read(0, 1) == b'!'
exited = select.select(list(fds), [], [], 0)[0]
live = [pid for fd, pid in fds.items() if fd not in exited]
files = [str(p) for p in paths if os.path.lexists(p)]
print('live', live, 'files', files, flush=True)`
	e := driver.initial
	cmd := Command{Args: []string{
		"/usr/bin/python3", "-I", "-B", "-c", observe,
		strconv.Itoa(e.PID), strconv.Itoa(e.WorkerPID), strconv.Itoa(e.ServerPID), e.Display,
	}}
	observer, err := g.d.StartTerminal(g.ctx, g.id, cmd, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDockerTest(t, observer) })
	scan := bufio.NewScanner(observer)
	if !scan.Scan() || scan.Text() != "pinned" {
		t.Fatalf("could not pin private desktop processes: %s %v", scan.Text(), scan.Err())
	}
	start := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	closed := time.Now()
	if _, err := observer.Write([]byte("!")); err != nil {
		t.Fatal(err)
	}
	if !scan.Scan() || scan.Text() != "live [] files []" {
		t.Fatalf("Close returned before reclamation: %s %v", scan.Text(), scan.Err())
	}
	t.Logf("Close %s, zero-timeout pidfd check returned in %s", closed.Sub(start), time.Since(closed))
	if r, err := observer.Wait(g.ctx); err != nil || r.ExitCode != 0 {
		t.Fatalf("observer exit: %+v %v", r, err)
	}
	g.reclaimed(t)
}

func TestDockerDesktopStrictCloseFaults(t *testing.T) {
	g := newWorkerGuest(t)
	discovery, instance := discoverGuest(t, g)
	opts := guestOptions(g.id, discovery, guestTkEditor)
	for _, fault := range []string{"replaced_directory", "replaced_lock", "hung_display", "hung_manager", "hung_worker"} {
		t.Run(fault, func(t *testing.T) {
			driver, err := g.d.startGuestDriver(g.ctx, opts, instance)
			if err != nil {
				t.Fatal(err)
			}
			s, _, err := NewStrictDesktopSession(g.ctx, opts, driver)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if s.Close() == nil {
					t.Error("lost failed close on repeated cleanup")
				}
			})
			e := driver.initial
			switch fault {
			case "replaced_directory":
				// Keep Xauthority itself unchanged. Only the directory pinned by
				// the display manager is replaced, exercising actual cleanup.
				g.run(t, `from pathlib import Path
auth, = Path('/tmp').glob('xvfb-run.*/Xauthority')
old = auth.parent.rename('/tmp/original')
auth.parent.mkdir(mode=0o700)
(old/'Xauthority').rename(auth)
(auth.parent/'sentinel').write_text('keep')`)
			case "replaced_lock":
				g.run(t, `from pathlib import Path
lock, = Path('/tmp').glob('.X*-lock')
lock.unlink()
lock.write_text('keep')`)
			default:
				pid := map[string]int{"hung_display": e.ServerPID, "hung_manager": e.ManagerPID, "hung_worker": e.WorkerPID}[fault]
				g.run(t, `import os,signal,sys; os.kill(int(sys.argv[1]), signal.SIGSTOP)`, strconv.Itoa(pid))
			}
			start := time.Now()
			err = s.Close()
			if err == nil || time.Since(start) > 6*time.Second {
				t.Fatalf("failed shutdown not reported in time: %v", err)
			}
			t.Logf("%s rejected in %s: %v", fault, time.Since(start), err)
			if fault == "replaced_lock" {
				g.run(t, `from pathlib import Path
lock, = Path('/tmp').glob('.X*-lock')
assert lock.read_text() == 'keep'
lock.unlink()`)
			}
			if fault == "replaced_directory" {
				if !strings.Contains(err.Error(), "path replaced") {
					t.Errorf("lost scratch cleanup error: %v", err)
				}
				g.run(t, `from pathlib import Path
sentinel, = Path('/tmp').glob('xvfb-run.*/sentinel')
assert sentinel.read_text() == 'keep'
sentinel.unlink()
(sentinel.parent/'Xauthority').unlink()
sentinel.parent.rmdir()
Path('/tmp/original').rmdir()`)
			}
			g.reclaimed(t)
		})
	}
}

func TestDockerDesktopStrictEditors(t *testing.T) {
	for _, app := range []string{"gam.fixture.editor", "org.python.idle"} {
		t.Run(app, func(t *testing.T) {
			// Each editor needs its own container and full lifecycle deadline.
			g := newWorkerGuest(t)
			discovery, instance := discoverGuest(t, g)
			opts := guestOptions(g.id, discovery, app)
			start := time.Now()
			s, state, err := g.d.StartStrictGuestDesktop(g.ctx, opts, instance)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeDockerTest(t, s) })
			if err := opts.Request.ValidateSession(state, g.id, time.Now()); err != nil {
				t.Fatal(err)
			}
			c := guestControl{s, state}
			first, before := c.observe(t, guestClick(0, 0))
			t.Logf("private display %s, launch to first validated frame %s", state.DisplayID, time.Since(start))
			c.apply(t, first, "unverified")
			c.act(t, guestClick(80, 80), "unverified")
			c.act(t, guestType(""), "unverified")
			want := strings.Repeat("a", 255) + "\r\n\r\t\x01\b\f\x1b\x7f\u0085\u2028\u2029" + strings.Repeat("中文𠮷 e\u0301 👋 <&>{}首尾", 100)
			c.act(t, guestType(want), "verified")
			c.act(t, v1.DesktopStrictAction{Kind: "key", Key: "enter"}, "unverified")
			c.act(t, guestType("结束"), "verified")
			edited := c.act(t, guestClick(180, 24), "unverified")
			dialog := c.reject(t, guestClick(60, 24))
			if bytes.Equal(before, edited) || bytes.Equal(edited, dialog) {
				t.Fatal("unchanged editor or dialog frame")
			}
			c.reject(t, guestType("wrong window"))
			c.act(t, v1.DesktopStrictAction{Kind: "key", Key: "escape"}, "unverified")
			c.act(t, guestClick(60, 24), "verified")
			assertGuestFile(t, g, want+"\n结束")
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			g.reclaimed(t)
		})
	}
}

// Pause only the caller, after the first real PTY write and outside Dispatch.
// The session must be able to revoke while the driver is awaiting that edit.
type firstGuestSend struct {
	*guestDesktop
	sent    chan struct{}
	stopped chan time.Time
	count   int
}

func (g *firstGuestSend) Execute(ctx context.Context, a v1.DesktopStrictAction, dispatch StrictDesktopDispatch) (StrictDesktopReceipt, error) {
	return g.guestDesktop.Execute(ctx, a, func(send func() error) error {
		if err := dispatch(send); err != nil {
			return err
		}
		g.count++
		if g.count == 1 {
			close(g.sent)
			select {
			case <-ctx.Done():
			case <-time.After(4 * time.Second):
				return errors.New("transfer did not preempt private input")
			}
		}
		return nil
	})
}

func (g *firstGuestSend) Stop(ctx context.Context) error {
	err := g.guestDesktop.Stop(ctx)
	if err == nil {
		select {
		case g.stopped <- time.Now():
		default:
		}
	}
	return err
}

func startGuestInput(t *testing.T, g workerGuest, text string) (guestControl, *firstGuestSend, v1.DesktopStrictAction, <-chan error) {
	t.Helper()
	discovery, instance := discoverGuest(t, g)
	opts := guestOptions(g.id, discovery, guestIDLEEditor)
	driver, err := g.d.startGuestDriver(g.ctx, opts, instance)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &firstGuestSend{guestDesktop: driver, sent: make(chan struct{}), stopped: make(chan time.Time, 1)}
	s, state, err := NewStrictDesktopSession(g.ctx, opts, wrapped)
	if err != nil {
		t.Fatal(err)
	}
	// Each caller asserts its own expected exit. Also drain the session on
	// early failure, before the enclosing fixture removes the container.
	t.Cleanup(func() {
		if t.Failed() {
			closeDockerTest(t, s)
		}
	})
	c := guestControl{s, state}
	a, _ := c.observe(t, guestType(text))
	finished := make(chan error, 1)
	go func() {
		_, err := s.Action(g.ctx, a)
		finished <- err
	}()
	select {
	case <-wrapped.sent:
	case err := <-finished:
		t.Fatalf("failed before first dispatch: %v", err)
	case <-g.ctx.Done():
		t.Fatal(g.ctx.Err())
	}
	return c, wrapped, a, finished
}

func TestDockerDesktopStrictInterruptedPTY(t *testing.T) {
	g := newWorkerGuest(t)
	for _, mode := range []string{"cancel", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			c, driver, a, finished := startGuestInput(t, g, strings.Repeat("中文ab", 512))
			// Tear down the actual guest PTY after the first successful write
			// and before the driver consumes the possibly buffered reply.
			term := driver.pty.term
			closePTY := term.Close
			if mode == "disconnect" {
				closePTY = term.transport.Close // no terminal close command or exit receipt
			}
			if err := closePTY(); err != nil {
				t.Fatal(err)
			}
			awaitGuestLoss(t, c.s)
			if err := <-finished; !errors.Is(err, ErrDesktopOutcomeUnknown) || errors.Is(err, ErrDesktopNotDelivered) || driver.count != 1 {
				t.Fatalf("interrupted PTY: %d batches, %v", driver.count, err)
			}
			if err := c.s.Close(); err == nil || c.s.Current(a.ObservationID) {
				t.Fatalf("lost abnormal exit or retained the last frame: %v", err)
			}
			g.reclaimed(t)
		})
	}
}

func TestDockerDesktopStrictHandoff(t *testing.T) {
	g := newWorkerGuest(t)
	text := strings.Repeat("中文ab", 512)
	c, wrapped, a, finished := startGuestInput(t, g, text)
	s := c.s
	start := time.Now()
	grant, err := s.Control(g.ctx, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, true)
	if err != nil || grant.Token == "" || grant.ControlEpoch != 2 {
		t.Fatalf("manual claim failed: %v", err)
	}
	select {
	case stopped := <-wrapped.stopped:
		t.Logf("in-flight handoff: stop/release ACK at %s, grant at %s", stopped.Sub(start), time.Since(start))
	default:
		t.Fatal("issued manual token before stop confirmation")
	}
	if err := <-finished; !errors.Is(err, ErrDesktopOutcomeUnknown) || errors.Is(err, ErrDesktopNotDelivered) || wrapped.count != 1 {
		t.Fatalf("interrupted input: %d batches, %v", wrapped.count, err)
	}
	if _, err := s.Action(g.ctx, a); !errors.Is(err, ErrDesktopControlDenied) {
		t.Fatalf("old owner could still write: %v", err)
	}
	c.state = s.Info()
	c.state.Control.Token = grant.Token
	c.act(t, guestType("手动"), "verified")
	c.act(t, guestClick(60, 24), "verified")
	assertGuestFile(t, g, text[:desktopGuestBatchBytes]+"手动")
	if err := s.DisconnectManual(g.ctx, grant.ControlEpoch, grant.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Screenshot(g.ctx, grant.Token, v1.DesktopScreenshotOptions{}); !errors.Is(err, ErrDesktopControlDenied) || s.Info().ControlOwner != "manual" {
		t.Fatalf("disconnected manual token remained usable: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	g.reclaimed(t)
}

func awaitGuestLoss(t *testing.T, s *StrictDesktopSession) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(6 * time.Second):
		t.Fatal("desktop did not retire after loss")
	}
}

func TestDockerDesktopStrictRevocation(t *testing.T) {
	g := newWorkerGuest(t)
	discovery, instance := discoverGuest(t, g)
	var revoked atomic.Bool
	denied := errors.New("desktop grant revoked")
	opts := guestOptions(g.id, discovery, guestTkEditor)
	opts.Reauthorize = func(ctx context.Context) error {
		if revoked.Load() {
			return denied
		}
		return ctx.Err()
	}
	s, state, err := g.d.StartStrictGuestDesktop(g.ctx, opts, instance)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDockerTest(t, s) })
	a, _ := (guestControl{s, state}).observe(t, guestType("after revocation"))
	revoked.Store(true)
	awaitGuestLoss(t, s)
	if !errors.Is(s.Cause(), denied) || s.Current(a.ObservationID) {
		t.Fatalf("revocation not observed: %v", s.Cause())
	}
	if _, err := s.Action(g.ctx, a); !errors.Is(err, ErrDesktopNotDelivered) {
		t.Fatalf("revoked action: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if next, _, err := g.d.StartStrictGuestDesktop(g.ctx, opts, instance); next != nil || !errors.Is(err, denied) {
		t.Fatalf("revoked launch: %v", err)
	}
	g.reclaimed(t)
}

func TestDockerDesktopStrictFaults(t *testing.T) {
	g := newWorkerGuest(t)
	discovery, instance := discoverGuest(t, g)
	for _, fault := range []string{"editor_exit", "focus_restored", "stop_failure", "save_failure", "changed_installation"} {
		t.Run(fault, func(t *testing.T) {
			opts := guestOptions(g.id, discovery, guestTkEditor)
			driver, err := g.d.startGuestDriver(g.ctx, opts, instance)
			if err != nil {
				t.Fatal(err)
			}
			s, state, err := NewStrictDesktopSession(g.ctx, opts, driver)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); (err != nil) != (fault != "changed_installation") {
					t.Errorf("unexpected close result: %v", err)
				}
				g.reclaimed(t)
			})
			e := driver.initial
			t.Logf("%s %s running in %s", e.AppID, e.AppVersion, e.Display)
			a, _ := (guestControl{s, state}).observe(t, guestClick(60, 24))
			pid := strconv.Itoa(e.PID)
			switch fault {
			case "editor_exit":
				g.run(t, `import os,signal,sys; os.kill(int(sys.argv[1]), signal.SIGKILL)`, pid)
			case "focus_restored":
				g.run(t, privateXFault, pid, e.Display, strconv.Itoa(e.Window), strconv.Itoa(e.Focus), "restore")
				if _, err := s.Action(g.ctx, a); !errors.Is(err, ErrDesktopNotDelivered) || !errors.Is(err, ErrDesktopEvidenceLost) {
					t.Fatalf("focus loss accepted: %v", err)
				}
			case "stop_failure":
				g.run(t, privateXFault, pid, e.Display, strconv.Itoa(e.Window), strconv.Itoa(e.Focus), "held")
				grant, err := s.Control(g.ctx, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, true)
				if grant.Token != "" || !errors.Is(err, ErrDesktopFrozen) || !errors.Is(err, ErrDesktopOutcomeUnknown) {
					t.Fatalf("unreleased X11 input did not freeze handoff: %v", err)
				}
			case "save_failure":
				g.run(t, `from pathlib import Path; import sys; (Path('/proc',sys.argv[1],'cwd')/'note.txt').mkdir()`, pid)
				if _, err := s.Action(g.ctx, a); !errors.Is(err, ErrDesktopOutcomeUnknown) || errors.Is(err, ErrDesktopNotDelivered) {
					t.Fatalf("failed physical save not classified unknown: %v", err)
				}
			case "changed_installation":
				g.run(t, `from pathlib import Path; Path('/usr/lib/python3.11/idlelib/editor.py').touch()`)
				if _, err := s.Action(g.ctx, a); !errors.Is(err, ErrDesktopNotDelivered) || !errors.Is(err, ErrDesktopEvidenceLost) {
					t.Fatalf("accepted a modified installation: %v", err)
				}
				offers, _, _, _, err := g.d.DiscoverGuestDesktops(g.ctx, g.id)
				if err != nil || len(offers.Capabilities) != 0 {
					t.Fatalf("modified desktop image remained available: %v", err)
				}
			}
			awaitGuestLoss(t, s)
			if s.Current(a.ObservationID) {
				t.Fatal("last frame still eligible")
			}
		})
	}
}
