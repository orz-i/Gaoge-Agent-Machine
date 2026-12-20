package machine

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Exercise the actual embedded program independently of the strict Go driver.
// All GUI processes and fault injection are inside this test's Linux guest.
type workerGuest struct {
	ctx context.Context
	d   *Docker
	id  string
}

func newWorkerGuest(t *testing.T) workerGuest {
	return newWorkerGuestWithTimeout(t, 90*time.Second)
}

func newWorkerGuestWithTimeout(t *testing.T, timeout time.Duration) workerGuest {
	t.Helper()
	image := os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_DESKTOP_IMAGE to the private Xvfb worker image")
	}
	ctx, d, ws := dockerPolicyWorkspaceWithTimeout(t, timeout)
	m := dockerPolicyMachine(t, ctx, d, ContainerConfig{Workspace: ws, Image: image})
	if err := d.Start(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	return workerGuest{ctx, d, m.ID}
}

type workerEvidence struct {
	AppID, AppVersion, WorkerVersion, Nonce, Display string
	Input                                            string
	PID, WorkerPID, ServerPID, Root, Window, Active  int
	ManagerPID                                       int
	Start, WorkerStart, ManagerStart, ServerStart    int64
	Width, Height, X, Y, W, H, Focus, Widget         int
	Revision                                         int
}

type workerReply struct {
	Type, Op, View, Error, Delivery, Data, SHA256    string
	ID, Chunk, Bytes, Offset                         int
	OK, Stopped, Released, Verified, Lost, Reclaimed bool
	Evidence                                         workerEvidence
}

type workerPTY struct {
	workerGuest
	t     *testing.T
	term  *ContainerTerminal
	lines *bufio.Scanner
	nonce string
	view  string
	next  int
}

func (g workerGuest) launch(t *testing.T, app string, width, height int) *workerPTY {
	t.Helper()
	var seed [32]byte
	rand.Read(seed[:])
	nonce := hex.EncodeToString(seed[:])
	cmd := desktopWorkerCommand(desktopOptions{width: width, height: height}, app, nonce)
	return g.launchCommand(t, cmd, nonce)
}

func (g workerGuest) launchCommand(t *testing.T, cmd Command, nonce string) *workerPTY {
	t.Helper()
	term, err := g.d.StartTerminal(g.ctx, g.id, cmd, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDockerTest(t, term) })
	return &workerPTY{workerGuest: g, t: t, term: term, lines: bufio.NewScanner(term), nonce: nonce}
}

func (p *workerPTY) read() workerReply {
	p.t.Helper()
	return p.readID(p.next)
}

func (p *workerPTY) readID(id int) workerReply {
	p.t.Helper()
	if !p.lines.Scan() {
		p.t.Fatalf("worker closed before response %d: %v", id, p.lines.Err())
	}
	var r workerReply
	if err := json.Unmarshal(p.lines.Bytes(), &r); err != nil || r.ID != id {
		p.t.Fatalf("worker response %d: %.240s (%v)", id, p.lines.Text(), err)
	}
	return r
}

func (p *workerPTY) ready(app string, width, height int) workerEvidence {
	p.t.Helper()
	r := p.read()
	e := r.Evidence
	if r.Type != "ready" || e.AppID != app || e.AppVersion == "" || e.WorkerVersion != desktopGuestWorkerVersion ||
		e.Nonce != p.nonce || len(r.View) != 64 || len(e.Input) != 64 || !strings.HasPrefix(e.Display, ":") || e.Width != width || e.Height != height ||
		e.X != 0 || e.Y != 0 || e.W != width || e.H != height || e.PID <= 1 || e.WorkerPID <= 1 || e.ServerPID <= 1 ||
		e.Start <= 0 || e.WorkerStart <= 0 || e.ServerStart <= 0 || e.ManagerPID <= 1 || e.ManagerStart <= 0 ||
		e.Root == 0 || e.Active != e.Window || e.Window == 0 || e.Focus == 0 || e.Widget == 0 {
		p.t.Fatalf("invalid worker startup: %+v", r)
	}
	p.view = r.View
	p.t.Logf("%s %s on %s, %dx%d", e.AppID, e.AppVersion, e.Display, width, height)
	return e
}

func (p *workerPTY) send(op string, fields map[string]any) {
	p.t.Helper()
	p.next++
	req := map[string]any{"op": op, "id": p.next, "nonce": p.nonce}
	switch op {
	case "click", "key", "type", "screenshot":
		req["view"] = p.view
	}
	for k, v := range fields {
		req[k] = v
	}
	if err := json.NewEncoder(p.term).Encode(req); err != nil {
		p.t.Fatal(err)
	}
}

func (p *workerPTY) do(op string, fields map[string]any) workerReply {
	p.t.Helper()
	p.send(op, fields)
	r := p.read()
	if r.Type != "result" || !r.OK || !r.Stopped || !r.Released || r.Op != op || len(r.View) != 64 || r.Evidence.Nonce != p.nonce || r.Reclaimed != (op == "close") {
		p.t.Fatalf("%s failed: %+v", op, r)
	}
	p.view = r.View
	return r
}

func (p *workerPTY) click(x, y int) workerReply {
	p.t.Helper()
	p.do("check", map[string]any{"target": "click", "x": x, "y": y})
	return p.do("click", map[string]any{"x": x, "y": y})
}

func (p *workerPTY) reject(op string, fields map[string]any) {
	p.t.Helper()
	p.send(op, fields)
	r := p.read()
	if r.OK || r.Type != "result" || r.Op != op || r.Error == "" || r.Delivery != "not_delivered" || !r.Stopped || !r.Released || r.Lost {
		p.t.Fatalf("expected rejection before dispatch: %+v", r)
	}
}

func (p *workerPTY) dialog(main workerEvidence) {
	p.t.Helper()
	prior := p.view
	r := p.click(180, 24)
	dialog := r.Evidence
	if dialog.Active == main.Active || dialog.Focus == main.Focus || dialog.Widget == main.Widget || dialog.Window != main.Window ||
		dialog.Revision <= main.Revision || dialog.W >= main.W || dialog.H >= main.H || p.view == prior {
		p.t.Fatalf("dialog not bound to the editor: %+v", r)
	}
	p.frame(dialog)
	p.reject("check", map[string]any{"target": "click", "x": 60, "y": 24})
	p.reject("type", map[string]any{"text": "behind the popup"})
	p.reject("click", map[string]any{"x": 60, "y": 24})
	p.do("stop", nil)
	r = p.do("key", map[string]any{"key": "Escape"})
	if r.Evidence.Active != main.Active || r.Evidence.Focus != main.Focus || r.Evidence.Revision <= dialog.Revision || p.view == prior {
		p.t.Fatalf("dialog did not restore its own editor: %+v", r)
	}
	p.reject("type", map[string]any{"text": "stale", "view": prior})
}

func (p *workerPTY) frame(e workerEvidence) []byte {
	p.t.Helper()
	p.send("screenshot", nil)
	var data []byte
	for chunk := 0; ; chunk++ {
		r := p.read()
		if r.Type == "done" {
			if !r.OK || r.Bytes != len(data) || r.SHA256 != fmt.Sprintf("%x", sha256.Sum256(data)) || r.View != p.view || r.Evidence != e {
				p.t.Fatalf("bad frame receipt: %+v", r)
			}
			break
		}
		part, err := base64.StdEncoding.DecodeString(r.Data)
		if r.Type != "chunk" || r.Chunk != chunk || err != nil || len(data)+len(part) > desktopMaxPNGBytes {
			p.t.Fatalf("frame chunk %d: %s %s %v", chunk, r.Type, r.Error, err)
		}
		data = append(data, part...)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil || img.Bounds().Dx() != e.Width || img.Bounds().Dy() != e.Height {
		p.t.Fatalf("invalid private frame: %v", err)
	}
	return data
}

func (p *workerPTY) expectText(source, want string) {
	p.t.Helper()
	for offset := 0; ; {
		r := p.do("readback", map[string]any{"source": source, "offset": offset})
		data, err := base64.StdEncoding.DecodeString(r.Data)
		end := min(offset+(24<<10), len(want))
		if err != nil || r.Offset != offset || r.Bytes != len(want) || string(data) != want[offset:end] || r.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(want))) {
			p.t.Fatalf("incorrect %s readback at offset %d", source, offset)
		}
		if end == len(want) {
			break
		}
		offset = end
	}
}

func (p *workerPTY) exit(success bool) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.ctx, 6*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, p.term.cancel)
	defer stop()
	for p.lines.Scan() {
		if success {
			p.t.Errorf("unexpected output on close: %.512s", p.lines.Text())
		}
	}
	if err := p.lines.Err(); err != nil {
		p.t.Fatal(err)
	}
	r, err := p.term.Wait(ctx)
	if err != nil || ctx.Err() != nil || success != (r.ExitCode == 0) {
		p.t.Fatalf("private worker exit: %+v %v", r, err)
	}
	if err := p.term.Close(); err != nil {
		p.t.Fatal(err)
	}
}

func (g workerGuest) reclaimed(t *testing.T) {
	t.Helper()
	const verify = `
from pathlib import Path
import time
for i in range(40):
    dirs = [p for glob in ('gam-desktop-*', 'xvfb-run.*', '.X*-lock', '.X11-unix/X*') for p in Path('/tmp').glob(glob)]
    procs = []
    for p in Path('/proc').glob('[0-9]*/comm'):
        try:
            if p.read_text().strip() in ('Xvfb', 'node', 'python3', 'python3.11') and p.parent != Path('/proc/self').resolve():
                procs.append(p)
        except FileNotFoundError:
            continue
    if not dirs and not procs: break
    time.sleep(.025)
else: raise RuntimeError((dirs, procs))`
	g.run(t, verify)
}

func (g workerGuest) run(t *testing.T, program string, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := Command{Args: append([]string{"/usr/bin/python3", "-I", "-c", program}, args...)}
	r, err := g.d.Run(g.ctx, g.id, cmd, Streams{Stdout: &stdout, Stderr: &stderr})
	if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("private guest inspection: %+v %v %s", r, err, stderr.String())
	}
	return stdout.String()
}

func TestDockerDesktopWorkerEditors(t *testing.T) {
	g := newWorkerGuest(t)
	for _, app := range []string{"gam.fixture.editor", "org.python.idle"} {
		t.Run(app, func(t *testing.T) {
			p := g.launch(t, app, 640, 480)
			e := p.ready(app, 640, 480)
			before := p.frame(e)
			p.click(80, 80)
			var want string
			for _, text := range []string{"", "Hello, 你好！\n", "精确回读 <&> {x} $x [x]\t", "𠮷 e\u0301 👋", strings.Repeat("a", desktopGuestBatchBytes)} {
				p.do("check", map[string]any{"target": "type"})
				if p.do("type", map[string]any{"text": text}).Verified != (text != "") {
					t.Fatal("missing widget readback")
				}
				want += text
				p.expectText("editor", want)
			}
			p.do("key", map[string]any{"key": "Return"})
			want += "\n"
			p.do("type", map[string]any{"text": "结尾"})
			want += "结尾"
			p.do("stop", nil)
			p.do("stop", nil)
			p.expectText("editor", want)
			if !p.click(60, 24).Verified {
				t.Fatal("save was not verified")
			}
			p.expectText("saved", want)
			if got := g.run(t, `from pathlib import Path; print(next(Path('/tmp').glob('gam-desktop-*/note.txt')).read_text(), end='')`); got != want {
				t.Fatalf("disk content %q", got)
			}
			if bytes.Equal(before, p.frame(e)) {
				t.Fatal("unchanged editor frame")
			}
			p.dialog(e)
			p.expectText("editor", want)
			p.expectText("saved", want)
			p.do("close", nil)
			p.exit(true)
			g.reclaimed(t)
		})
	}
}

func TestDockerDesktopWorkerIsolation(t *testing.T) {
	g := newWorkerGuest(t)
	const fixture = "gam.fixture.editor"
	first := g.launch(t, fixture, 320, 200)
	a := first.ready(fixture, 320, 200)
	second := g.launch(t, "org.python.idle", 1920, 1080)
	b := second.ready("org.python.idle", 1920, 1080)
	if a.Display == b.Display || a.ServerPID == b.ServerPID || a.PID == b.PID || a.WorkerPID == b.WorkerPID || a.Nonce == b.Nonce || a.Input == b.Input {
		t.Fatal("reused a private session")
	}
	const check = `
import os,sys,stat
from pathlib import Path
profiles = set()
for i in (1,5):
    app, worker, server, display = sys.argv[i:i+4]
    proc = Path('/proc') / app
    assert os.readlink(proc / 'exe').startswith('/usr/bin/python3')
    assert (proc / 'stat').read_text().rsplit(') ', 1)[1].split()[1] == worker
    assert os.readlink('/proc/'+server+'/exe') == '/usr/bin/Xvfb'
    env = dict(item.split('=',1) for item in (proc / 'environ').read_text().split('\0') if item)
    assert env['DISPLAY'] == display and env['XMODIFIERS'] == '@im=none'
    assert all(k not in env for k in ('WAYLAND_DISPLAY','DBUS_SESSION_BUS_ADDRESS','PULSE_SERVER','SSH_AUTH_SOCK','GTK_IM_MODULE','QT_IM_MODULE'))
    assert env['HOME'] == env['XDG_RUNTIME_DIR'] == os.readlink(proc/'cwd')
    for path in (Path(env['HOME']), Path(env['XAUTHORITY']).parent):
        assert stat.S_IMODE(path.stat().st_mode) == 0o700 and path not in profiles
        profiles.add(path)`
	var args []string
	for _, e := range []workerEvidence{a, b} {
		args = append(args, strconv.Itoa(e.PID), strconv.Itoa(e.WorkerPID), strconv.Itoa(e.ServerPID), e.Display)
	}
	g.run(t, check, args...)
	first.frame(a)
	second.frame(b)
	first.click(0, 0)
	first.click(80, 80)
	first.do("type", map[string]any{"text": "独立桌面 A"})
	second.click(80, 80)
	second.do("type", map[string]any{"text": "Private B"})
	first.click(60, 24)
	first.expectText("saved", "独立桌面 A")
	first.do("close", nil)
	first.exit(true)
	second.click(60, 24)
	second.expectText("saved", "Private B")
	second.do("close", nil)
	second.exit(true)
	g.reclaimed(t)
}

func TestDockerDesktopWorkerProtocol(t *testing.T) {
	g := newWorkerGuest(t)
	bad := g.launch(t, "gam.fixture.editor.extra", 640, 480)
	if r := bad.read(); r.Type != "fatal" || r.Error == "" {
		t.Fatalf("accepted invalid app ID: %+v", r)
	}
	bad.exit(false)
	g.reclaimed(t)
	p := g.launch(t, "gam.fixture.editor", 640, 480)
	p.ready("gam.fixture.editor", 640, 480)
	p.reject("type", map[string]any{"text": strings.Repeat("中", 86)})
	p.reject("type", map[string]any{"text": "NUL\x00"})
	p.reject("click", map[string]any{"x": 0})
	p.reject("click", map[string]any{"x": -1, "y": 2})
	p.reject("click", map[string]any{"x": 1, "y": 2, "button": "right"})
	p.reject("key", map[string]any{"key": "ctrl+s"})
	p.reject("key", map[string]any{"key": "F5"})
	p.reject("screenshot", map[string]any{"view": "wrong"})
	p.reject("readback", map[string]any{"source": "saved"})
	p.expectText("editor", "")
	p.do("type", map[string]any{"text": "one"})
	p.do("stop", nil)
	p.expectText("editor", "one")
	p.send("type", map[string]any{"nonce": strings.Repeat("0", 64), "text": "invalid"})
	if !p.lines.Scan() || !strings.Contains(p.lines.Text(), `"type":"fatal"`) {
		t.Fatalf("accepted wrong launch identity: %.300s", p.lines.Text())
	}
	p.exit(false)
	g.reclaimed(t)
}

// Operate only on the test-owned X server identified by this launch. Close
// the connection before the worker checks again, exercising event history as
// well as point-in-time state. A brief focus loss must invalidate the view.
const privateXFault = `
import os,sys
from pathlib import Path
from Xlib import X, display
from Xlib.ext import xtest
pid, name, window, focus, fault = sys.argv[1:]
env = dict(item.split('=',1) for item in Path('/proc',pid,'environ').read_text().split('\0') if item)
assert env['DISPLAY'] == name and name.startswith(':')
os.environ['XAUTHORITY'] = env['XAUTHORITY']
d = display.Display(name)
root = d.screen().root
main = d.create_resource_object('window',int(window))
if fault in ('focus','restore'):
    root.set_input_focus(X.RevertToNone, X.CurrentTime)
    if fault == 'restore':
        d.create_resource_object('window',int(focus)).set_input_focus(X.RevertToNone, X.CurrentTime)
elif fault == 'resize':
    main.configure(width=513, height=376)
elif fault == 'overlay':
    overlay = root.create_window(20,20,100,100,0,X.CopyFromParent,X.InputOutput,X.CopyFromParent)
    overlay.set_wm_name('GAM Desktop')
    overlay.map()
    d.set_close_down_mode(X.RetainTemporary)
elif fault == 'held':
    xtest.fake_input(d, X.ButtonPress, 1)
elif fault == 'mapping':
    mapping = list(d.get_pointer_mapping())
    mapping[0], mapping[2] = mapping[2], mapping[0]
    assert d.set_pointer_mapping(mapping) == X.MappingSuccess
else:
    raise RuntimeError(fault)
d.sync()
d.close()`

func TestDockerDesktopWorkerTargetLoss(t *testing.T) {
	g := newWorkerGuest(t)
	for _, fault := range []string{"focus", "restore", "dialog_restore", "resize", "overlay", "held", "mapping"} {
		t.Run(fault, func(t *testing.T) {
			p := g.launch(t, "gam.fixture.editor", 640, 480)
			e := p.ready("gam.fixture.editor", 640, 480)
			if fault == "dialog_restore" {
				e = p.click(180, 24).Evidence
			}
			g.run(t, privateXFault, strconv.Itoa(e.PID), e.Display, strconv.Itoa(e.Window), strconv.Itoa(e.Focus), strings.TrimPrefix(fault, "dialog_"))
			switch fault {
			case "dialog_restore":
				p.send("key", map[string]any{"key": "Escape"})
			case "resize":
				p.send("screenshot", nil)
			case "overlay", "mapping":
				p.send("click", map[string]any{"x": 80, "y": 80})
			case "held":
				p.send("stop", nil)
			default:
				p.send("type", map[string]any{"text": "must not dispatch"})
			}
			r := p.read()
			if r.Type != "result" || r.OK || !r.Lost || r.Error == "" || r.Delivery != "not_delivered" || r.Released || r.Stopped {
				t.Fatalf("unsafe dispatch or output after %s: %+v", fault, r)
			}
			t.Log(r.Error)
			p.exit(false)
			g.reclaimed(t)
		})
	}
}

func TestDockerDesktopWorkerSaveFailure(t *testing.T) {
	g := newWorkerGuest(t)
	p := g.launch(t, "gam.fixture.editor", 640, 480)
	e := p.ready("gam.fixture.editor", 640, 480)
	p.do("type", map[string]any{"text": "save must fail"})
	// The editor receives a real button press, then its file write fails.
	// Its error must not be mistaken for proof that nothing was dispatched.
	g.run(t, `from pathlib import Path; import sys; (Path('/proc',sys.argv[1],'cwd')/'note.txt').mkdir()`, strconv.Itoa(e.PID))
	p.send("click", map[string]any{"x": 60, "y": 24})
	r := p.read()
	if r.Type != "result" || r.OK || r.Verified || !r.Lost || r.Error == "" || r.Delivery != "unknown" {
		t.Fatalf("invalid post-dispatch error: %+v", r)
	}
	p.exit(false)
	g.reclaimed(t)
}

func TestDockerDesktopWorkerBoundedInput(t *testing.T) {
	g := newWorkerGuest(t)
	p := g.launch(t, "org.python.idle", 800, 600)
	p.ready("org.python.idle", 800, 600)
	text := strings.Repeat("图文a", 36)
	var want string
	var maxBatch time.Duration
	for range 16 {
		start := time.Now()
		p.do("check", map[string]any{"target": "type"})
		p.do("type", map[string]any{"text": text})
		maxBatch = max(maxBatch, time.Since(start))
		want += text
	}
	// Queue a stop directly behind the final bounded send. Its independent
	// receipt must follow the final edit and all releases, in command order.
	last := strings.Repeat("末", 21) + "!"
	p.send("type", map[string]any{"text": last})
	start := time.Now()
	p.send("stop", nil)
	batch := p.readID(p.next - 1)
	stop := p.read()
	if !batch.OK || !batch.Verified || !batch.Stopped || !batch.Released || batch.Op != "type" ||
		!stop.OK || !stop.Stopped || !stop.Released || stop.Op != "stop" || stop.View != p.view {
		t.Fatalf("in-flight stop receipts: %+v %+v", batch, stop)
	}
	want += last
	t.Logf("%d UTF-8 bytes, slowest check + batch %s, in-flight stop receipt %s", len(want), maxBatch, time.Since(start))
	p.expectText("editor", want)
	p.click(60, 24)
	p.expectText("saved", want)
	p.do("close", nil)
	p.exit(true)
	g.reclaimed(t)
}

func TestDockerDesktopWorkerSingleKeys(t *testing.T) {
	g := newWorkerGuest(t)
	for _, app := range []string{"gam.fixture.editor", "org.python.idle"} {
		t.Run(app, func(t *testing.T) {
			p := g.launch(t, app, 640, 480)
			p.ready(app, 640, 480)
			const printable = "abcdefghijklmnopqrstuvwxyz0123456789"
			for _, char := range printable {
				p.do("key", map[string]any{"key": string(char)})
			}
			p.expectText("editor", printable)
			for _, key := range []string{"Left", "Right", "BackSpace", "Home", "Delete", "End", "space"} {
				p.do("check", map[string]any{"target": "key", "key": key})
				p.do("key", map[string]any{"key": key})
			}
			want := printable[1:len(printable)-1] + " "
			p.expectText("editor", want)
			for _, key := range []string{"Return", "Up", "Down"} {
				p.do("key", map[string]any{"key": key})
			}
			if app == "org.python.idle" {
				// IDLE's newline_and_indent_event trims trailing spaces.
				want = strings.TrimSuffix(want, " ")
			}
			p.expectText("editor", want+"\n")
			p.do("key", map[string]any{"key": "Tab"})
			p.do("key", map[string]any{"key": "Escape"})
			p.do("stop", nil)
			p.do("close", nil)
			p.exit(true)
			g.reclaimed(t)
		})
	}
}

func TestDockerDesktopWorkerReclamation(t *testing.T) {
	g := newWorkerGuest(t)
	t.Run("startup_disconnect", func(t *testing.T) {
		// Pause the launcher at the display-ready boundary, before the Tk
		// process exists. There is no editor to clean up anything on EOF.
		nonce := strings.Repeat("d", 64)
		cmd := desktopWorkerCommand(desktopOptions{width: 640, height: 480}, guestTkEditor, nonce)
		const start = "function startEditor(line) {"
		cmd.Args[6] = strings.Replace(cmd.Args[6], start, start+` process.stdout.write('display ready\n'); return;`, 1)
		p := g.launchCommand(t, cmd, nonce)
		if !p.lines.Scan() || p.lines.Text() != "display ready" {
			t.Fatalf("did not interrupt startup at the Xvfb boundary: %.160s %v", p.lines.Text(), p.lines.Err())
		}
		if err := p.term.Close(); err != nil {
			t.Fatal(err)
		}
		g.reclaimed(t)
	})
	for _, fault := range []string{"editor", "wedged", "xvfb", "launcher", "transport", "manager", "stopped_manager"} {
		t.Run(fault, func(t *testing.T) {
			p := g.launch(t, "org.python.idle", 640, 480)
			e := p.ready("org.python.idle", 640, 480)
			p.do("type", map[string]any{"text": "private draft"})
			p.click(60, 24)
			if fault == "transport" || fault == "stopped_manager" {
				if fault == "stopped_manager" {
					g.run(t, `import os,signal,sys; os.kill(int(sys.argv[1]), signal.SIGSTOP)`, strconv.Itoa(e.ManagerPID))
				}
				if err := p.term.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				pid := e.PID
				switch fault {
				case "xvfb":
					pid = e.ServerPID
				case "launcher":
					pid = e.WorkerPID
				case "manager":
					pid = e.ManagerPID
				}
				g.run(t, `import os,signal,sys; os.kill(int(sys.argv[1]), signal.SIGSTOP if sys.argv[2]=='wedged' else signal.SIGKILL)`, strconv.Itoa(pid), fault)
				p.exit(false)
			}
			g.reclaimed(t)
		})
	}
}
