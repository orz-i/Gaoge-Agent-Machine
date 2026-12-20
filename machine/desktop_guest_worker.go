package machine

import (
	_ "embed"
	"strconv"
)

// The strict worker receives the bounded display size, app ID and fresh nonce.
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
