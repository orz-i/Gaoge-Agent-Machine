package machine

import (
	_ "embed"
	"strconv"
)

// Strict launches append an app ID and a fresh 32-byte hex nonce to the
// existing width/height argv. Keep the two-argument path usable on old images.
const (
	desktopGuestWorkerVersion = "xvfb-1"
	desktopGuestBatchBytes    = 256
)

//go:embed desktop_guest_worker_x11.py
var desktopGuestX11 string

//go:embed desktop_guest_worker_editor.py
var desktopGuestEditor string

//go:embed desktop_guest_worker_display.py
var desktopGuestDisplay string

// Everything passed to -c is embedded in the service. Neither the application
// name nor editor text is interpolated into program source.
var desktopGuestWorker = "'use strict';\nconst source = " + strconv.Quote(desktopGuestX11+"\n"+desktopGuestEditor) +
	";\nconst displaySource = " + strconv.Quote(desktopGuestDisplay) + `;
const { spawn } = require('node:child_process');
const { createInterface } = require('node:readline');
const fs = require('node:fs');
const [w, h, appId, nonce] = process.argv.slice(1);
const profiles = [];
let display, app, watchdog, closing, failure, receipt = '', diagnostic = '';
process.exitCode = 1;
function fatal(message) {
  process.stdout.write(JSON.stringify({type:'fatal', error:message}) + '\n');
}
function abort(reason) {
  failure ||= reason;
  if (app && app.exitCode === null && !app.signalCode) app.kill('SIGKILL');
  else if (display && !closing) closeDisplay();
}
function closeDisplay() {
  closing = true;
  clearTimeout(watchdog);
  display.stdin.end();
  watchdog = setTimeout(() => {
    failure ||= 'private display cleanup stalled';
    display.kill('SIGKILL');
  }, 2800);
}
function finish(code, signal) {
  clearTimeout(watchdog);
  if (!closing || code !== 0) {
    failure = [failure, 'private display exited (' + (signal || code) + ')', diagnostic.trim()].filter(Boolean).join('; ');
    if (app && app.exitCode === null && !app.signalCode) app.kill('SIGKILL');
  }
  closing = true;
  // If the manager itself was killed it cannot remove its directories.
  // Only remove paths still referring to our open directory descriptors.
  for (const [path, fd] of profiles) {
    try {
      const current = fs.lstatSync(path, {throwIfNoEntry:false, bigint:true});
      if (!current) continue;
      failure ||= 'private display left scratch behind';
      const owned = fs.fstatSync(fd, {bigint:true});
      if (current.dev === owned.dev && current.ino === owned.ino) fs.rmSync(path, {recursive:true});
    } catch (err) { failure = [failure, err.message].filter(Boolean).join('; '); }
    finally { fs.closeSync(fd); }
  }
  if (failure) return fatal(failure);
  // The editor supplied this one receipt on a separate pipe after destroying
  // its windows. Release it to the PTY only after Xvfb and cleanup succeed.
  try {
    const reply = JSON.parse(receipt);
    if (reply.op !== 'close' || !reply.ok || app.exitCode !== 0) throw new Error('missing editor close');
    process.stdout.write(JSON.stringify({...reply, reclaimed:true}) + '\n');
    process.exitCode = 0;
  } catch (err) { fatal('private close: ' + err.message); }
}
function arm(ms) {
  clearTimeout(watchdog);
  watchdog = setTimeout(() => abort('private editor stalled'), ms);
}
function startEditor(line) {
  const {DISPLAY, XAUTHORITY, HOME:home} = JSON.parse(line);
  if (!/^:\d+$/.test(DISPLAY) || !/^\/tmp\/gam-desktop-[\w-]+$/.test(home) ||
      !/^\/tmp\/xvfb-run\.[\w-]+\/Xauthority$/.test(XAUTHORITY)) throw new Error('invalid private display');
  for (const path of [home, XAUTHORITY.slice(0, XAUTHORITY.lastIndexOf('/'))]) {
    profiles.push([path, fs.openSync(path, fs.constants.O_DIRECTORY | fs.constants.O_NOFOLLOW)]);
  }
  const env = {PATH:'/usr/bin:/bin', LANG:'C.UTF-8', DISPLAY, XAUTHORITY,
    HOME:home, TMPDIR:home, XDG_RUNTIME_DIR:home, XDG_CONFIG_HOME:home + '/config',
    XDG_CACHE_HOME:home + '/cache', XDG_DATA_HOME:home + '/data', XMODIFIERS:'@im=none'};
  app = spawn('/usr/bin/python3.11', ['-I', '-B', '-u', '-c', source, w, h, appId, nonce,
    '` + desktopGuestWorkerVersion + `', '` + strconv.Itoa(desktopGuestBatchBytes) + `', String(process.pid), String(display.pid)],
    {env, cwd:home, stdio:['inherit','inherit','ignore','pipe','pipe']});
  // The GUI event loop pulses fd 3 only between batches. A wedged display,
  // dead editor or blocked PTY cannot leave an unbounded input task behind.
  app.stdio[3].on('data', () => { if (!closing) arm(3000); });
  app.stdio[4].on('data', data => { if (receipt.length < 4096) receipt += data; });
  app.on('error', err => abort('private editor: ' + err.message));
  app.on('close', (code, signal) => {
    if (code !== 0) failure ||= 'private editor exited (' + (signal || code) + ')';
    if (!closing) closeDisplay();
  });
}
try {
  if (process.argv.length !== 5 || !['gam.fixture.editor', 'org.python.idle'].includes(appId) ||
      !/^[0-9a-f]{64}$/.test(nonce) || !/^\d+$/.test(w) || !/^\d+$/.test(h) ||
      +w < 320 || +w > 1920 || +h < 200 || +h > 1080) throw new Error('invalid private editor launch');
  if (!process.stdin.isTTY || !process.stdout.isTTY) throw new Error('expected a supervised PTY');
  process.stdin.setRawMode(true);
  process.umask(0o077);
  display = spawn('/usr/bin/python3.11', ['-I', '-B', '-u', '-c', displaySource, String(process.pid), w, h]);
  arm(12000);
  display.on('error', err => abort('private display: ' + err.message));
  display.on('close', finish);
  display.stderr.on('data', data => { if (diagnostic.length < 1024) diagnostic += data; });
  createInterface({input:display.stdout}).once('line', line => {
    try { if (!closing) startEditor(line); } catch (err) { abort(err.message); }
  });
  for (const sig of ['SIGHUP', 'SIGTERM', 'SIGINT']) process.on(sig, () => abort(sig));
} catch (err) {
  if (display) abort(err.message); else fatal(err.message);
}
`

var desktopLegacyWorker = `
'use strict';
const { spawn } = require('node:child_process');
const { createInterface } = require('node:readline');
const fs = require('node:fs');
const path = require('node:path');
const width = Number(process.argv[1]);
const height = Number(process.argv[2]);
const maxText = ` + strconv.Itoa(desktopGuestBatchBytes) + `;
const maxRequest = 32 * 1024;
const maxPNG = 8 * 1024 * 1024;
let input = '';
let closed = false;
let serial = 0;
let fixture;
let receipts;
let tempDir;
function emit(value) { process.stdout.write(JSON.stringify(value) + '\n'); }
function delay(ms) { return new Promise(resolve => setTimeout(resolve, ms)); }
function shutdown(error) {
  if (closed) return;
  closed = true;
  function finish() {
    try {
      if (tempDir) {
        for (const f of ['editor.tcl', 'note.txt', 'screen-' + serial + '.png']) fs.rmSync(path.join(tempDir, f), {force:true});
        try { fs.rmdirSync(tempDir); } catch (err) { if (err.code !== 'ENOENT') throw err; }
      }
    } catch (err) { emit({type:'fatal', error:err.message}); process.exit(1); }
    if (error) emit({type:'fatal', error:error.message});
    process.exit(error ? 1 : 0);
  }
  if (!fixture || !fixture.pid || fixture.exitCode !== null || fixture.signalCode) return finish();
  fixture.once('close', finish);
  fixture.kill(error ? 'SIGKILL' : 'SIGTERM');
  setTimeout(() => fixture.kill('SIGKILL'), 1000);
}
function run(file, args, timeout = 7000) {
  return new Promise((resolve, reject) => {
    let stdout = '';
    let stderr = '';
    let settled = false;
    const child = spawn(file, args, { stdio: ['ignore', 'pipe', 'pipe'] });
    let expired = false;
    const timer = setTimeout(() => { expired = true; child.kill('SIGKILL'); }, timeout);
    function finish(error, result) {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (error) reject(error); else resolve(result);
    }
    child.stdout.on('data', chunk => { if (stdout.length < 65536) stdout += chunk.toString(); });
    child.stderr.on('data', chunk => { if (stderr.length < 8192) stderr += chunk.toString(); });
    child.on('error', error => finish(error));
    child.on('close', (code, signal) => {
      if (expired) finish(new Error(file + ' timed out'));
      else if (code !== 0) finish(new Error(file + ' failed (' + (signal || code) + '): ' + stderr.trim()));
      else finish(null, stdout.trim());
    });
  });
}
function validateKey(key) {
  if (typeof key !== 'string' || key.length === 0 || key.length > 16) return false;
  return /^[A-Za-z0-9]$/.test(key) || /^(Return|Tab|BackSpace|Escape|Left|Right|Up|Down|Home|End|Delete|Insert|Page_Up|Page_Down|space|F([1-9]|1[0-2]))$/.test(key);
}
async function start() {
  if (!process.stdin.isTTY || typeof process.stdin.setRawMode !== 'function') throw new Error('desktop worker requires its supervised PTY');
  process.stdin.setRawMode(true);
  process.stdin.setEncoding('utf8');
  tempDir = fs.mkdtempSync('/tmp/gam-desktop-');
  const script = path.join(tempDir, 'editor.tcl');
  const notePath = path.join(tempDir, 'note.txt');
  fs.writeFileSync(script, [
    'wm title . {GAM Desktop}',
    'wm geometry . ' + width + 'x' + height + '+0+0',
    'wm resizable . 0 0',
    'text .note -wrap word -font {TkFixedFont 12}',
    'place .note -x 8 -y 48 -width ' + (width - 16) + ' -height ' + (height - 56),
    'button .save -text {Save draft} -command {set fd [open [lindex $argv 0] w]; puts -nonewline $fd [.note get 1.0 end-1c]; close $fd}',
    'place .save -x 8 -y 8 -width 120 -height 32',
    // Track physical pairs before the widget's own bindings can consume them.
    // After xdotool exits, ask Tk to drain prior X events before handoff.
    'set held [dict create]',
    'foreach w {. .note .save} {bindtags $w [linsert [bindtags $w] 0 GAMInput]}',
    'bind GAMInput <KeyPress> {dict set ::held k%k 1}',
    'bind GAMInput <KeyRelease> {dict unset ::held k%k}',
    'bind GAMInput <ButtonPress> {dict set ::held b%b 1}',
    'bind GAMInput <ButtonRelease> {dict unset ::held b%b}',
    // The worker may die without a chance to run its own cleanup. Anchor
    // the fallback to the original directory, not a replacement at its path.
    'cd [file dirname [info script]]',
    'proc lostWorker {} {file delete -- editor.tcl note.txt {*}[glob -nocomplain screen-*.png]; set dir [pwd]; cd /; file delete -- $dir; exit 1}',
    'fconfigure stdin -blocking 0',
    'fileevent stdin readable {if {[gets stdin] eq "stop"} {winfo pointerxy .; after idle {puts [dict size $::held]; flush stdout}} elseif {[eof stdin]} {lostWorker}}',
    'focus -force .note'
  ].join('\n'));
  fixture = spawn('/usr/bin/wish', [script, notePath]);
  receipts = createInterface({input:fixture.stdout});
  fixture.stdin.on('error', shutdown);
  fixture.on('close', () => shutdown(new Error('desktop editor exited')));
  let fixtureError = '';
  fixture.stderr.on('data', chunk => { if (fixtureError.length < 8192) fixtureError += chunk.toString(); });
  fixture.on('error', shutdown);
  for (let attempt = 0; attempt < 100; attempt++) {
    if (fixture.exitCode !== null) throw new Error('desktop editor exited during startup: ' + fixtureError.trim());
    const found = await run('xdotool', ['search', '--onlyvisible', '--name', '^GAM Desktop$'], 1000).catch(() => '');
    const window = found.split(/\s+/).find(value => /^[0-9]+$/.test(value));
    if (window) {
      await run('xdotool', ['windowfocus', window]);
      emit({ type: 'ready' });
      return;
    }
    await delay(50);
  }
  throw new Error('desktop editor did not become visible');
}
async function perform(request) {
  if (!request || !Number.isSafeInteger(request.id) || request.id < 1 || typeof request.op !== 'string') throw new Error('invalid desktop request');
  switch (request.op) {
    case 'click': {
      if (!Number.isInteger(request.x) || !Number.isInteger(request.y) || request.x < 0 || request.y < 0 || request.x >= width || request.y >= height) throw new Error('click is outside the desktop screen');
      await run('xdotool', ['mousemove', String(request.x), String(request.y), 'click', '1'], 2500);
      emit({ type: 'result', id: request.id, ok: true });
      return;
    }
    case 'type': {
      if (typeof request.text !== 'string' || Buffer.byteLength(request.text, 'utf8') > maxText || request.text.includes('\0')) throw new Error('text exceeds desktop input bounds');
      if (request.text.length > 0) await run('xdotool', ['type', '--clearmodifiers', '--delay', '1', '--', request.text], 2500);
      emit({ type: 'result', id: request.id, ok: true });
      return;
    }
    case 'key': {
      if (!validateKey(request.key)) throw new Error('key is not allowlisted');
      await run('xdotool', ['key', request.key], 2500);
      emit({ type: 'result', id: request.id, ok: true });
      return;
    }
    case 'stop': {
      const released = await new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error('desktop editor stalled')), 1500);
        receipts.once('line', line => { clearTimeout(timer); resolve(line === '0'); });
        fixture.stdin.write('stop\n');
      });
      if (!released) throw new Error('desktop input release unconfirmed');
      emit({ type:'result', id:request.id, ok:true, stopped:true, released:true });
      return;
    }
    case 'screenshot': {
      const file = path.join(tempDir, 'screen-' + (++serial) + '.png');
      await run('scrot', ['--overwrite', file]);
      const png = fs.readFileSync(file);
      fs.unlinkSync(file);
      if (png.length < 8 || png.length > maxPNG || !png.subarray(0, 8).equals(Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]))) throw new Error('screenshot tool returned an invalid or oversized PNG');
      const part = 24 * 1024;
      for (let offset = 0, index = 0; offset < png.length; offset += part, index++) {
        emit({ type: 'chunk', id: request.id, chunk: index, data: png.subarray(offset, Math.min(offset + part, png.length)).toString('base64') });
      }
      emit({ type: 'done', id: request.id });
      return;
    }
    case 'close': {
      emit({ type: 'result', id: request.id, ok: true });
      shutdown();
      return;
    }
    default:
      throw new Error('unknown desktop operation');
  }
}
process.stdin.on('data', data => {
  input += data;
  for (;;) {
    const newline = input.indexOf('\n');
    if (newline < 0) break;
    const line = input.slice(0, newline);
    input = input.slice(newline + 1);
    if (Buffer.byteLength(line, 'utf8') > maxRequest) {
      return shutdown(new Error('desktop control frame too large'));
    }
    if (!line || closed) continue;
    let request;
    try { request = JSON.parse(line); }
    catch (_) { return shutdown(new Error('invalid desktop control frame')); }
    perform(request).catch(shutdown);
  }
  if (Buffer.byteLength(input, 'utf8') > maxRequest) {
    shutdown(new Error('desktop control frame too large'));
  }
});
for (const sig of ['SIGTERM', 'SIGHUP', 'SIGINT']) process.on(sig, () => shutdown(new Error(sig)));
start().catch(shutdown);
`
