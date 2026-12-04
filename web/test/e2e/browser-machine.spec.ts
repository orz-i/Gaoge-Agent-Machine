import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { expect, test } from '@playwright/test';

function compileGoWasiTool(): Uint8Array {
  const dir = mkdtempSync(join(tmpdir(), 'gam-go-wasi-'));
  try {
    writeFileSync(
      join(dir, 'go.mod'),
      'module example.com/gamwasitool\n\ngo 1.24\n',
      'utf8',
    );
    writeFileSync(
      join(dir, 'main.go'),
      `package main

import (
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	stdinData, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stdin err: %v\\n", err)
		os.Exit(2)
	}
	inFile, err := os.ReadFile("/workspace/go-in.txt")
	if err != nil {
		fmt.Fprintf(os.Stderr, "read err: %v\\n", err)
		os.Exit(3)
	}
	out := fmt.Sprintf("args=%s|stdin=%s|file=%s", strings.Join(os.Args[1:], ","), strings.TrimSpace(string(stdinData)), strings.TrimSpace(string(inFile)))
	if err := os.WriteFile("/workspace/go-out.txt", []byte(out), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "write err: %v\\n", err)
		os.Exit(4)
	}
	fmt.Println(out)
}
`,
      'utf8',
    );
    const outPath = join(dir, 'tool.wasm');
    execFileSync('go', ['build', '-o', outPath, '.'], {
      cwd: dir,
      env: { ...process.env, GOOS: 'wasip1', GOARCH: 'wasm', CGO_ENABLED: '0' },
      stdio: 'pipe',
    });
    return new Uint8Array(readFileSync(outPath));
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

test.describe('GAM Browser Machine (Phase 0 + Tier 1 real-browser acceptance)', () => {
  test.beforeEach(async ({ page }) => {
    await page.goto('/index.html');
    await page.waitForFunction(() => Boolean(window.__GAM__));
    await page.evaluate(() => window.__GAM__.clearAllOpfs());
  });

  test('1. probes capabilities accurately on non-COI vs COI pages and degrades Tier 2/3 cleanly', async ({ page }) => {
    const nonCoi = await page.evaluate(async () => {
      const caps = await window.__GAM__.probeCapabilities();
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();
      let tier2Code = '';
      let tier3Code = '';
      try {
        await mgr.createMachine({ backend: 'browser-posix', workspace: ws.id });
      } catch (err) {
        tier2Code = window.__GAM__.isGamError(err) ? err.code : 'other';
      }
      try {
        await mgr.createMachine({ backend: 'browser-linux', workspace: ws.id });
      } catch (err) {
        tier3Code = window.__GAM__.isGamError(err) ? err.code : 'other';
      }
      return { caps, tier2Code, tier3Code };
    });

    expect(nonCoi.caps.crossOriginIsolated).toBe(false);
    expect(nonCoi.caps.opfs).toBe(true);
    expect(nonCoi.caps.opfsSyncAccessHandle).toBe(true);
    expect(nonCoi.caps.webLocks).toBe(true);
    expect(nonCoi.caps.tiers.tier1Wasi.available).toBe(true);
    expect(nonCoi.caps.tiers.tier2Posix.available).toBe(false);
    expect(nonCoi.caps.tiers.tier3Linux.available).toBe(false);
    expect(nonCoi.tier2Code).toBe('unsupported_capability');
    expect(nonCoi.tier3Code).toBe('unsupported_capability');

    await page.goto('/coi.html');
    await page.waitForFunction(() => Boolean(window.__GAM__));
    const coiCaps = await page.evaluate(() => window.__GAM__.probeCapabilities());
    expect(coiCaps.crossOriginIsolated).toBe(true);
    expect(coiCaps.sharedArrayBuffer).toBe(true);
    expect(coiCaps.wasm.sharedMemory).toBe(true);
  });

  test('2. enforces OPFS workspace path boundaries and cross-tier exclusive Web Locks', async ({ page }) => {
    const res = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();
      const m1 = await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });

      await m1.mkdirAll('docs');
      await m1.writeFile('docs/note.txt', 'hello-opfs');

      // Traversal rejected.
      let traversalCode = '';
      try {
        await m1.readFile('../outside.txt');
      } catch (err) {
        traversalCode = window.__GAM__.isGamError(err) ? err.code : 'other';
      }

      // Second writable Machine on same Workspace rejected via navigator.locks.
      let secondLockCode = '';
      try {
        await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });
      } catch (err) {
        secondLockCode = window.__GAM__.isGamError(err) ? err.code : 'other';
      }

      // Removing mounted Workspace rejected.
      let removeLockedCode = '';
      try {
        await mgr.workspaces.removeWorkspace(ws.id);
      } catch (err) {
        removeLockedCode = window.__GAM__.isGamError(err) ? err.code : 'other';
      }

      const info1 = m1.info();
      await m1.close();

      // Workspace survives Machine close and can be mounted by next Machine.
      const m2 = await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });
      const content = new TextDecoder().decode(await m2.readFile('docs/note.txt'));
      await m2.close();
      await mgr.workspaces.removeWorkspace(ws.id);

      return { info1, traversalCode, secondLockCode, removeLockedCode, content };
    });

    expect(res.info1.backend).toBe('browser-wasi');
    expect(res.info1.terminal).toBe(false);
    expect(res.info1.browser).toBe(false);
    expect(res.info1.desktop).toBe(false);
    expect(res.traversalCode).toBe('invalid_path');
    expect(res.secondLockCode).toBe('workspace_locked');
    expect(res.removeLockedCode).toBe('workspace_locked');
    expect(res.content).toBe('hello-opfs');
  });

  test('3. verifies BundleCache SHA-256 integrity and caches in OPFS', async ({ page }) => {
    const res = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const mod = window.__GAM__.fixtures.buildWasiEchoModule('cached-ok\n', 0);
      const hash = await window.__GAM__.sha256Hex(mod);

      const first = await mgr.bundles.resolve({ name: 'echo.wasm', bytes: mod, sha256: hash });
      const second = await mgr.bundles.resolve({ name: 'echo.wasm', bytes: mod, sha256: hash });

      let tamperedCode = '';
      try {
        await mgr.bundles.resolve({ name: 'bad.wasm', bytes: mod, sha256: '0'.repeat(64) });
      } catch (err) {
        tamperedCode = window.__GAM__.isGamError(err) ? err.code : 'other';
      }

      return { firstCache: first.fromCache, secondCache: second.fromCache, tamperedCode };
    });

    expect(res.firstCache).toBe(false);
    expect(res.secondCache).toBe(true);
    expect(res.tamperedCode).toBe('integrity_mismatch');
  });

  test('4. executes WASI P1, QuickJS-WASM, and real Go wasip1/wasm binary in Dedicated Worker against OPFS', async ({ page }) => {
    const goWasmBytes = Array.from(compileGoWasiTool());

    const res = await page.evaluate(async (rawGoWasm: number[]) => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();

      const echoWasm = window.__GAM__.fixtures.buildWasiEchoModule('non-zero-out\n', 7);
      const writeWasm = window.__GAM__.fixtures.buildWasiFileWriteModule('wasi-created.txt', 'from-wasi-opfs');
      const escapeWasm = window.__GAM__.fixtures.buildWasiFileWriteModule('../evil.txt', 'nope');
      const goWasm = new Uint8Array(rawGoWasm);

      const m = await mgr.createMachine({
        backend: 'browser-wasi',
        workspace: ws.id,
        modules: {
          echo7: { name: 'echo7.wasm', bytes: echoWasm, sha256: await window.__GAM__.sha256Hex(echoWasm) },
          writer: { name: 'writer.wasm', bytes: writeWasm, sha256: await window.__GAM__.sha256Hex(writeWasm) },
          escape: { name: 'escape.wasm', bytes: escapeWasm, sha256: await window.__GAM__.sha256Hex(escapeWasm) },
          gotool: { name: 'gotool.wasm', bytes: goWasm, sha256: await window.__GAM__.sha256Hex(goWasm) },
        },
      });

      const dec = new TextDecoder();

      // 4a. Non-zero exit code is observed failed receipt, not transport error.
      const rEcho = await m.run({ command: { args: ['echo7'] } });

      // 4b. WASI P1 writes file into OPFS workspace.
      const rWrite = await m.run({ command: { args: ['writer'] } });
      const wasiFile = dec.decode(await m.readFile('wasi-created.txt'));

      // 4c. WASI P1 sandbox blocks `../evil.txt` with ENOTCAPABLE (76).
      const rEscape = await m.run({ command: { args: ['escape'] } });

      // 4d. Built-in QuickJS-WASM runs JS against OPFS workspace.
      const rQjs = await m.run({
        command: {
          args: [
            'quickjs',
            '-e',
            `
            const prev = fs.readFileSync('wasi-created.txt');
            fs.writeFileSync('qjs-out.txt', prev + '+quickjs');
            console.log('qjs-ok:' + prev);
            `,
          ],
        },
      });
      const qjsFile = dec.decode(await m.readFile('qjs-out.txt'));

      // 4e. Real Go 1.27 wasip1/wasm CLI executes with stdin, argv, OPFS read & write.
      await m.writeFile('go-in.txt', 'hello-go-wasi');
      const rGo = await m.run({
        command: { args: ['gotool', 'alpha', 'beta'] },
        input: new TextEncoder().encode('from-stdin\n'),
      });
      const goFile = dec.decode(await m.readFile('go-out.txt'));

      await m.close();

      return {
        echoState: rEcho.receipt.state,
        echoExit: rEcho.result.exit_code,
        echoOut: dec.decode(rEcho.stdout),
        writeState: rWrite.receipt.state,
        wasiFile,
        escapeExit: rEscape.result.exit_code,
        qjsState: rQjs.receipt.state,
        qjsOut: dec.decode(rQjs.stdout).trim(),
        qjsFile,
        goState: rGo.receipt.state,
        goExit: rGo.result.exit_code,
        goOut: dec.decode(rGo.stdout).trim(),
        goFile,
      };
    }, goWasmBytes);

    expect(res.echoState).toBe('failed');
    expect(res.echoExit).toBe(7);
    expect(res.echoOut).toBe('non-zero-out\n');
    expect(res.writeState).toBe('succeeded');
    expect(res.wasiFile).toBe('from-wasi-opfs');
    expect(res.escapeExit).toBe(76);
    expect(res.qjsState).toBe('succeeded');
    expect(res.qjsOut).toBe('qjs-ok:from-wasi-opfs');
    expect(res.qjsFile).toBe('from-wasi-opfs+quickjs');
    expect(res.goState).toBe('succeeded');
    expect(res.goExit).toBe(0);
    expect(res.goOut).toBe('args=alpha,beta|stdin=from-stdin|file=hello-go-wasi');
    expect(res.goFile).toBe('args=alpha,beta|stdin=from-stdin|file=hello-go-wasi');
  });

  test('5. supports worker.terminate hard cancel, dedupe/conflict, and page reload unknown non-replay', async ({ page }) => {
    // 5a. Hard cancel infinite WASM loop + dedupe + conflict.
    const cancelRes = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();
      const spinWasm = window.__GAM__.fixtures.buildWasiInfiniteLoopModule('spin-live\n');
      const spinHash = await window.__GAM__.sha256Hex(spinWasm);

      const m = await mgr.createMachine({
        backend: 'browser-wasi',
        workspace: ws.id,
        modules: {
          spin: { name: 'spin.wasm', bytes: spinWasm, sha256: spinHash },
        },
      });

      await m.submitOperation('op-cancel', { command: { args: ['spin'] } });

      // Deduplicate identical request while running.
      const dupReceipt = await m.submitOperation('op-cancel', { command: { args: ['spin'] } });

      // Conflict with different args.
      let conflictCode = '';
      try {
        await m.submitOperation('op-cancel', { command: { args: ['spin', '--different'] } });
      } catch (err) {
        conflictCode = window.__GAM__.isGamError(err) ? err.code : 'other';
      }

      // Wait until banner arrives to confirm the infinite loop is actively running.
      let seen = '';
      const deadline = Date.now() + 5000;
      while (Date.now() < deadline && !seen.includes('spin-live')) {
        const chunk = await m.readOutput('op-cancel', 'stdout', 0, 1024);
        seen = new TextDecoder().decode(chunk.data);
        if (!seen.includes('spin-live')) {
          await new Promise((r) => setTimeout(r, 20));
        }
      }

      const t0 = performance.now();
      const cancelled = await m.cancelOperation('op-cancel');
      const cancelMs = performance.now() - t0;

      // Start a second spinning op that will be interrupted by page.reload().
      await m.submitOperation('op-reload', { command: { args: ['spin'] } });
      let reloadSeen = '';
      const dl2 = Date.now() + 5000;
      while (Date.now() < dl2 && !reloadSeen.includes('spin-live')) {
        const chunk = await m.readOutput('op-reload', 'stdout', 0, 1024);
        reloadSeen = new TextDecoder().decode(chunk.data);
        if (!reloadSeen.includes('spin-live')) {
          await new Promise((r) => setTimeout(r, 20));
        }
      }
      const beforeReload = await m.queryOperation('op-reload');

      return {
        dupState: dupReceipt.state,
        conflictCode,
        seen,
        cancelledState: cancelled.state,
        cancelledSignal: cancelled.signal,
        cancelMs,
        beforeReloadState: beforeReload.state,
      };
    });

    expect(['accepted', 'running']).toContain(cancelRes.dupState);
    expect(cancelRes.conflictCode).toBe('conflict');
    expect(cancelRes.seen).toBe('spin-live\n');
    expect(cancelRes.cancelledState).toBe('cancelled');
    expect(cancelRes.cancelledSignal).toBe('WORKER_TERMINATE');
    expect(cancelRes.cancelMs).toBeLessThan(5000);
    expect(['accepted', 'running']).toContain(cancelRes.beforeReloadState);

    // 5b. Reload page mid-operation: browser kills Worker & auto-releases Web Lock.
    await page.reload();
    await page.waitForFunction(() => Boolean(window.__GAM__));

    const afterReload = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      // Chromium tears down a spinning Wasm Worker asynchronously after navigation;
      // poll until the dead document's Web Lock is reclaimed by the browser.
      let receipt = await mgr.operations.query('op-reload');
      const deadline = Date.now() + 6000;
      while (receipt.state === 'running' && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 50));
        receipt = await mgr.operations.query('op-reload');
      }
      const out = await mgr.operations.readOutput('op-reload', 'stdout', 0, 1024);
      const queriedAgain = await mgr.operations.query('op-reload');
      return {
        state: receipt.state,
        queriedAgainState: queriedAgain.state,
        output: new TextDecoder().decode(out.data),
        complete: out.complete,
      };
    });

    expect(afterReload.state).toBe('unknown');
    expect(afterReload.queriedAgainState).toBe('unknown');
    expect(afterReload.output).toBe('spin-live\n');
    expect(afterReload.complete).toBe(true);
  });

  test('6. handles concurrent capability probes, FIFO workspace op serialization, and safe close() handoff', async ({ page }) => {
    const res = await page.evaluate(async () => {
      // H-3: Concurrent probeCapabilities() must all succeed and leave no `.gam-probe` residue.
      const probes = await Promise.all([
        window.__GAM__.probeCapabilities(),
        window.__GAM__.probeCapabilities(),
        window.__GAM__.probeCapabilities(),
        window.__GAM__.probeCapabilities(),
      ]);
      const opfsRoot = await navigator.storage.getDirectory();
      const rootEntries: string[] = [];
      for await (const [name] of (opfsRoot as unknown as { entries(): AsyncIterableIterator<[string, unknown]> }).entries()) {
        rootEntries.push(name);
      }

      // H-5: Concurrent submitOperation on the same BrowserWasiMachine serializes via workspace IO lock (no lost update).
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();
      const m = await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });
      await m.writeFile('counter.txt', '0');

      const incScript = `
        const cur = Number(fs.readFileSync('counter.txt').trim());
        fs.writeFileSync('counter.txt', String(cur + 1));
      `;
      await Promise.all([
        m.submitOperation('concurrent-inc-1', { command: { args: ['quickjs', '-e', incScript] } }),
        m.submitOperation('concurrent-inc-2', { command: { args: ['quickjs', '-e', incScript] } }),
      ]);

      const waitDone = async (id: string) => {
        for (;;) {
          const r = await m.queryOperation(id);
          if (r.state === 'succeeded' || r.state === 'failed' || r.state === 'cancelled') return r;
          await new Promise((res) => setTimeout(res, 25));
        }
      };
      const [r1, r2] = await Promise.all([waitDone('concurrent-inc-1'), waitDone('concurrent-inc-2')]);
      const finalCounter = new TextDecoder().decode(await m.readFile('counter.txt')).trim();

      // H-6: close() terminates spinning worker, records cancelled, waits for locks, and hands off cleanly.
      await m.submitOperation('spin-before-close', {
        command: { args: ['quickjs', '-e', 'while (true) {}'] },
      });
      await m.close();
      const spinReceipt = await mgr.operations.query('spin-before-close');

      const m2 = await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });
      const persistedAfterClose = new TextDecoder().decode(await m2.readFile('counter.txt')).trim();
      await m2.close();

      return {
        allSyncOk: probes.every((p) => p.opfsSyncAccessHandle && p.tiers.tier1Wasi.available),
        hasProbeResidue: rootEntries.includes('.gam-probe'),
        r1State: r1.state,
        r2State: r2.state,
        finalCounter,
        spinState: spinReceipt.state,
        persistedAfterClose,
      };
    });

    expect(res.allSyncOk).toBe(true);
    expect(res.hasProbeResidue).toBe(false);
    expect(res.r1State).toBe('succeeded');
    expect(res.r2State).toBe('succeeded');
    expect(res.finalCounter).toBe('2');
    expect(res.spinState).toBe('cancelled');
    expect(res.persistedAfterClose).toBe('2');
  });

  test('7. hard-bounds WASI memory.grow in Tier 1 and POSIX Workers before any guest execution', async ({ page }) => {
    await page.goto('/coi.html');
    await page.waitForFunction(() => Boolean(window.__GAM__));
    const results = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const build = window.__GAM__.fixtures.buildWasiMemoryGrowModule;
      const bytes = {
        unbounded: build(),
        declared: build({ maximumPages: 10 }),
        startup: build({ startSection: true }),
        initial: build({ initialPages: 4, growths: [] }),
      };
      const modules: Record<string, { name: string; bytes: Uint8Array; sha256: string }> = {};
      for (const [name, data] of Object.entries(bytes)) {
        modules[name] = { name: `${name}.wasm`, bytes: data, sha256: await window.__GAM__.sha256Hex(data) };
      }
      const results = [];
      for (const backend of ['browser-wasi', 'browser-posix'] as const) {
        const ws = await mgr.workspaces.createWorkspace();
        const machine = await mgr.createMachine({ backend, workspace: ws.id, modules, maxMemoryPages: 1 });
        const bounded = [];
        for (const name of ['unbounded', 'declared', 'startup']) {
          const result = await machine.run({ command: { args: [name] } });
          bounded.push({ state: result.receipt.state, exitCode: result.result.exit_code });
        }
        const excessive = await machine.run({ command: { args: ['initial'] } });
        const error = excessive.receipt.error ?? new TextDecoder().decode(excessive.stderr);
        await machine.close();
        const cached = await mgr.bundles.resolve(modules.unbounded!);
        results.push({
          backend, bounded, excessiveState: excessive.receipt.state, error,
          originalHashPreserved: await window.__GAM__.sha256Hex(cached.bytes) === modules.unbounded!.sha256,
        });
      }
      return results;
    });
    expect(results).toHaveLength(2);
    for (const result of results) {
      expect(result.bounded, result.backend).toEqual([
        { state: 'succeeded', exitCode: 0 },
        { state: 'succeeded', exitCode: 0 },
        { state: 'succeeded', exitCode: 0 },
      ]);
      expect(result.excessiveState, result.backend).toBe('failed');
      expect(result.error, result.backend).toContain('exceeds limit');
      expect(result.originalHashPreserved, result.backend).toBe(true);
    }
  });
});
