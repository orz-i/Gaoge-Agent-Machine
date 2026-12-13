package machine

const desktopGuestWorker = `
'use strict';
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const width = Number(process.argv[1]);
const height = Number(process.argv[2]);
const maxText = 4096;
const maxRequest = 32 * 1024;
const maxPNG = 8 * 1024 * 1024;
let input = '';
let closed = false;
let serial = 0;
let fixture;
let tempDir;
function emit(value) { process.stdout.write(JSON.stringify(value) + '\n'); }
function delay(ms) { return new Promise(resolve => setTimeout(resolve, ms)); }
function run(file, args, timeout = 7000) {
  return new Promise((resolve, reject) => {
    let stdout = '';
    let stderr = '';
    let settled = false;
    const child = spawn(file, args, { stdio: ['ignore', 'pipe', 'pipe'] });
    const timer = setTimeout(() => { child.kill('SIGKILL'); finish(new Error(file + ' timed out')); }, timeout);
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
      if (code !== 0) finish(new Error(file + ' failed (' + (signal || code) + '): ' + stderr.trim()));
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
    'focus -force .note'
  ].join('\n'));
  fixture = spawn('/usr/bin/wish', [script, notePath], { stdio: ['ignore', 'ignore', 'pipe'] });
  let fixtureError = '';
  fixture.stderr.on('data', chunk => { if (fixtureError.length < 8192) fixtureError += chunk.toString(); });
  fixture.on('error', error => emit({ type: 'fatal', error: error.message }));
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
      await run('xdotool', ['mousemove', String(request.x), String(request.y), 'click', '1']);
      emit({ type: 'result', id: request.id, ok: true });
      return;
    }
    case 'type': {
      if (typeof request.text !== 'string' || Buffer.byteLength(request.text, 'utf8') > maxText || request.text.includes('\0')) throw new Error('text exceeds desktop input bounds');
      if (request.text.length > 0) await run('xdotool', ['type', '--clearmodifiers', '--delay', '1', '--', request.text], 10000);
      emit({ type: 'result', id: request.id, ok: true });
      return;
    }
    case 'key': {
      if (!validateKey(request.key)) throw new Error('key is not allowlisted');
      await run('xdotool', ['key', request.key]);
      emit({ type: 'result', id: request.id, ok: true });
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
      closed = true;
      if (fixture && fixture.exitCode === null) fixture.kill('SIGTERM');
      setTimeout(() => {
        try { if (tempDir) { for (const f of ['editor.tcl', 'note.txt']) fs.rmSync(path.join(tempDir, f), { force: true }); fs.rmdirSync(tempDir); } } catch (_) {}
        process.exit(0);
      }, 100);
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
      emit({ type: 'fatal', error: 'desktop control frame too large' });
      process.exit(1); return;
    }
    if (!line || closed) continue;
    let request;
    try { request = JSON.parse(line); }
    catch (_) { emit({ type: 'fatal', error: 'invalid desktop control frame' }); process.exit(1); return; }
    perform(request).catch(error => emit({ type: 'result', id: request && request.id || 0, ok: false, error: error.message }));
  }
  if (Buffer.byteLength(input, 'utf8') > maxRequest) {
    emit({ type: 'fatal', error: 'desktop control frame too large' });
    process.exit(1);
  }
});
start().catch(error => { emit({ type: 'fatal', error: error.message }); process.exit(1); });
`
