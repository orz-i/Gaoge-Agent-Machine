import { expect, test } from '@playwright/test';

test.describe('GAM Browser Machine Tier 3 (browser-linux real-browser acceptance)', () => {
  test.beforeEach(async ({ page }) => {
    await page.goto('/coi.html');
    await page.waitForFunction(() => Boolean(window.__GAM__));
    await page.evaluate(() => window.__GAM__.clearAllOpfs());
  });

  test('1. gates Tier 3 behind crossOriginIsolated and enables it on COI page', async ({ page }) => {
    await page.goto('/index.html');
    await page.waitForFunction(() => Boolean(window.__GAM__));

    const nonCoi = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();
      let code = '';
      let msg = '';
      try {
        await mgr.createMachine({ backend: 'browser-linux', workspace: ws.id });
      } catch (err) {
        if (window.__GAM__.isGamError(err)) {
          code = err.code;
          msg = err.message;
        }
      }
      return { code, msg };
    });
    expect(nonCoi.code).toBe('unsupported_capability');
    expect(nonCoi.msg).toContain('crossOriginIsolated');

    await page.goto('/coi.html');
    await page.waitForFunction(() => Boolean(window.__GAM__));
    const coiCaps = await page.evaluate(() => window.__GAM__.probeCapabilities());
    expect(coiCaps.crossOriginIsolated).toBe(true);
    expect(coiCaps.tiers.tier3Linux.available).toBe(true);
    expect(coiCaps.tiers.tier3Linux.reasons).toEqual([]);
  });

  test('2. caches real v86.wasm in OPFS with SHA-256 and boots V86LinuxEngine with real 9pfs sync', async ({ page }) => {
    const res = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();

      // Seed initial workspace file in OPFS before starting v86.
      const seedHandle = await mgr.workspaces.openWorkspace(ws.id, { exclusive: true });
      await seedHandle.mkdirAll('project');
      await seedHandle.writeFile('project/input.txt', 'seeded-from-opfs');
      await seedHandle.close();

      // Fetch real v86.wasm served by Vite and compute its SHA-256.
      const resp = await fetch('/v86-assets/v86.wasm');
      const rawBytes = new Uint8Array(await resp.arrayBuffer());
      const hash = await window.__GAM__.sha256Hex(rawBytes);

      // Verify LinuxImageCache caches in OPFS and rejects tampered digests.
      const firstResolve = await mgr.images.resolveAsset({
        name: 'v86.wasm',
        url: '/v86-assets/v86.wasm',
        sha256: hash,
      });
      const secondResolve = await mgr.images.resolveAsset({
        name: 'v86.wasm',
        url: '/v86-assets/v86.wasm',
        sha256: hash,
      });

      let tamperCode = '';
      try {
        await mgr.images.resolveAsset({
          name: 'v86.wasm',
          url: '/v86-assets/v86.wasm',
          sha256: '0'.repeat(64),
        });
      } catch (err) {
        tamperCode = window.__GAM__.isGamError(err) ? err.code : 'other';
      }

      // Boot a REAL v86 x86 emulator instance using OPFS-cached v86.wasm via wasm_fn + 9pfs.
      const machine = await mgr.createMachine({
        backend: 'browser-linux',
        workspace: ws.id,
        image: {
          id: 'v86-real-wasm-9pfs',
          wasm: { name: 'v86.wasm', url: '/v86-assets/v86.wasm', sha256: hash },
          memorySizeBytes: 32 * 1024 * 1024,
          vgaMemorySizeBytes: 2 * 1024 * 1024,
        },
        v86: {
          skipBootPrompt: true,
        },
      });

      const info = machine.info();
      const metrics = machine.metrics();

      // Flush real v86 9pfs `/workspace` back to OPFS and verify round-trip integrity.
      await machine.flushWorkspaceFromGuest();
      const roundTrip = new TextDecoder().decode(await machine.readFile('project/input.txt'));
      await machine.close();

      // Confirm workspace lock is released after destroy.
      const verifyHandle = await mgr.workspaces.openWorkspace(ws.id, { exclusive: true });
      const persisted = new TextDecoder().decode(await verifyHandle.readFile('project/input.txt'));
      await verifyHandle.close();

      return {
        wasmSize: rawBytes.byteLength,
        firstFromCache: firstResolve.fromCache,
        secondFromCache: secondResolve.fromCache,
        tamperCode,
        info,
        bootMs: metrics.bootMs,
        roundTrip,
        persisted,
      };
    });

    expect(res.wasmSize).toBeGreaterThan(500_000);
    expect(res.firstFromCache).toBe(false);
    expect(res.secondFromCache).toBe(true);
    expect(res.tamperCode).toBe('integrity_mismatch');
    expect(res.info.backend).toBe('browser-linux');
    expect(res.info.terminal).toBe(true);
    expect(res.bootMs).toBeGreaterThanOrEqual(0);
    expect(res.roundTrip).toBe('seeded-from-opfs');
    expect(res.persisted).toBe('seeded-from-opfs');
  });

  test('3. runs BrowserLinuxMachine operations, real xterm.js PTY DOM attach, cancel and reload unknown', async ({ page }) => {
    const preReload = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();

      // Minimal serial-framing Linux engine running inside the browser page.
      const files = new Map<string, Uint8Array>();
      const listeners = new Set<(c: Uint8Array) => void>();
      let hangNext = false;
      let interrupts = 0;
      let commandsSent = 0;

      const emit = (s: string) => {
        const b = new TextEncoder().encode(s);
        for (const l of listeners) l(b);
      };

      const engine = {
        kind: 'custom' as const,
        async start(opts: { initialWorkspaceFiles: Map<string, Uint8Array> }) {
          for (const [k, v] of opts.initialWorkspaceFiles) files.set(k, v.slice());
        },
        sendSerial(data: Uint8Array | string) {
          const text = typeof data === 'string' ? data : new TextDecoder().decode(data);
          const m = text.match(/GAM_START:%s\\n' '([^']+)'/);
          if (!m) {
            queueMicrotask(() => emit(`tty:${text}`));
            return;
          }
          const sentinel = m[1]!;
          commandsSent++;
          queueMicrotask(() => {
            emit(`GAM_START:${sentinel}\r\n`);
            if (hangNext) return;
            const out = window.__GAM__.bytesToBase64(new TextEncoder().encode('linux-hello\n'));
            emit(`GAM_OUT:${sentinel}:${out}\r\n`);
            emit(`GAM_ERR:${sentinel}:\r\n`);
            emit(`GAM_EXIT:${sentinel}:0\r\n`);
          });
        },
        onSerialOutput(l: (c: Uint8Array) => void) {
          listeners.add(l);
          return () => listeners.delete(l);
        },
        async syncFromWorkspace(f: Map<string, Uint8Array>) {
          files.clear();
          for (const [k, v] of f) files.set(k, v.slice());
        },
        async syncToWorkspace() {
          return new Map(files);
        },
        interrupt() {
          interrupts++;
        },
        async destroy() {},
        metrics() {
          return { bootMs: 12, memoryBytes: 128 * 1024 * 1024 };
        },
      };

      const machine = await mgr.createMachine({
        backend: 'browser-linux',
        workspace: ws.id,
        engine,
      });

      const okRun = await machine.run({ command: { args: ['/bin/sh', '-c', 'echo linux-hello'] } });

      // Attach real @xterm/xterm terminal into DOM.
      const term = machine.openTerminal({ rows: 24, cols: 80 });
      const mountEl = document.getElementById('terminal-mount')!;
      const xtermAttach = await term.attachXterm(mountEl, { rows: 24, cols: 80 });
      const ptyReceived: string[] = [];
      term.onData((chunk) => ptyReceived.push(new TextDecoder().decode(chunk)));
      term.write('pwd\n');
      await new Promise((r) => setTimeout(r, 30));
      const xtermDomPresent = mountEl.querySelector('.xterm') !== null;
      xtermAttach.dispose();
      await term.close();

      // Concurrent submissions must admit only one serial owner, without
      // persisting an orphan receipt for the rejected request.
      hangNext = true;
      const submissions = await Promise.allSettled([
        machine.submitOperation('linux-cancel', { command: { args: ['sleep', '999'] } }),
        machine.submitOperation('linux-conflict', { command: { args: ['sleep', '999'] } }),
      ]);
      const conflict = submissions[1];
      let missingReceiptCode = '';
      try {
        await machine.queryOperation('linux-conflict');
      } catch (err) {
        missingReceiptCode = window.__GAM__.isGamError(err) ? err.code : 'other';
      }
      const cancelled = await machine.cancelOperation('linux-cancel');

      // Start another hanging op to be interrupted by page.reload().
      await machine.submitOperation('linux-reload', { command: { args: ['sleep', '999'] } });
      const beforeReload = await machine.queryOperation('linux-reload');

      return {
        okState: okRun.receipt.state,
        okOut: new TextDecoder().decode(okRun.stdout).trim(),
        xtermDomPresent,
        ptyEcho: ptyReceived.join(''),
        cancelledState: cancelled.state,
        interrupts,
        commandsSent,
        admitted: submissions.filter((r) => r.status === 'fulfilled').length,
        conflictCode: conflict?.status === 'rejected' && window.__GAM__.isGamError(conflict.reason)
          ? conflict.reason.code : '',
        missingReceiptCode,
        beforeReloadState: beforeReload.state,
      };
    });

    expect(preReload.okState).toBe('succeeded');
    expect(preReload.okOut).toBe('linux-hello');
    expect(preReload.xtermDomPresent).toBe(true);
    expect(preReload.ptyEcho).toContain('tty:pwd\n');
    expect(preReload.cancelledState).toBe('cancelled');
    expect(preReload.interrupts).toBe(1);
    expect(preReload.admitted).toBe(1);
    expect(preReload.commandsSent).toBe(3);
    expect(preReload.conflictCode).toBe('conflict');
    expect(preReload.missingReceiptCode).toBe('not_found');
    expect(preReload.beforeReloadState).toBe('running');

    // Reload page mid-operation: browser drops JS context & Web Lock -> unknown, no replay.
    await page.reload();
    await page.waitForFunction(() => Boolean(window.__GAM__));

    const afterReload = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const q1 = await mgr.operations.query('linux-reload');
      const q2 = await mgr.operations.query('linux-reload');
      return { q1: q1.state, q2: q2.state };
    });
    expect(afterReload.q1).toBe('unknown');
    expect(afterReload.q2).toBe('unknown');
  });

  test('4. hands off shared OPFS workspace from Tier 3 browser-linux to Tier 1 browser-wasi (QuickJS-WASM)', async ({ page }) => {
    const res = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();

      const files = new Map<string, Uint8Array>();
      const listeners = new Set<(c: Uint8Array) => void>();
      const emit = (s: string) => {
        const b = new TextEncoder().encode(s);
        for (const l of listeners) l(b);
      };

      const linuxEngine = {
        kind: 'custom' as const,
        async start(opts: { initialWorkspaceFiles: Map<string, Uint8Array> }) {
          for (const [k, v] of opts.initialWorkspaceFiles) files.set(k, v.slice());
        },
        sendSerial(data: Uint8Array | string) {
          const text = typeof data === 'string' ? data : new TextDecoder().decode(data);
          const m = text.match(/GAM_START:%s\\n' '([^']+)'/);
          if (!m) return;
          const sentinel = m[1]!;
          queueMicrotask(() => {
            emit(`GAM_START:${sentinel}\r\n`);
            files.set(
              'dist/linux-build.json',
              new TextEncoder().encode(JSON.stringify({ builtBy: 'tier3-linux', version: 42 })),
            );
            emit(`GAM_OUT:${sentinel}:${window.__GAM__.bytesToBase64(new TextEncoder().encode('built\n'))}\r\n`);
            emit(`GAM_ERR:${sentinel}:\r\n`);
            emit(`GAM_EXIT:${sentinel}:0\r\n`);
          });
        },
        onSerialOutput(l: (c: Uint8Array) => void) {
          listeners.add(l);
          return () => listeners.delete(l);
        },
        async syncFromWorkspace(f: Map<string, Uint8Array>) {
          files.clear();
          for (const [k, v] of f) files.set(k, v.slice());
        },
        async syncToWorkspace() {
          return new Map(files);
        },
        interrupt() {},
        async destroy() {},
        metrics() {
          return { bootMs: 5 };
        },
      };

      // 1. Mount Tier 3 browser-linux on workspace.
      const linuxMachine = await mgr.createMachine({
        backend: 'browser-linux',
        workspace: ws.id,
        engine: linuxEngine,
      });

      // 2. Confirm Tier 1 cannot mount the same workspace concurrently (exclusive Web Lock).
      let concurrentLockCode = '';
      try {
        await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });
      } catch (err) {
        concurrentLockCode = window.__GAM__.isGamError(err) ? err.code : 'other';
      }

      // 3. Tier 3 produces artifact and flushes to OPFS on close.
      await linuxMachine.run({ command: { args: ['/bin/sh', '-c', 'build'] } });
      await linuxMachine.close();

      // 4. Tier 1 browser-wasi mounts the exact same OPFS workspace and processes the Tier 3 artifact via QuickJS-WASM!
      const wasiMachine = await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });
      const qjsRes = await wasiMachine.run({
        command: {
          args: [
            'quickjs',
            '-e',
            `
            const data = JSON.parse(fs.readFileSync('dist/linux-build.json'));
            fs.writeFileSync('dist/verified.txt', data.builtBy + ':' + data.version + ':verified-by-tier1');
            console.log('handoff-ok');
            `,
          ],
        },
      });
      const verified = new TextDecoder().decode(await wasiMachine.readFile('dist/verified.txt'));
      await wasiMachine.close();

      return {
        concurrentLockCode,
        qjsState: qjsRes.receipt.state,
        qjsOut: new TextDecoder().decode(qjsRes.stdout).trim(),
        verified,
      };
    });

    expect(res.concurrentLockCode).toBe('workspace_locked');
    expect(res.qjsState).toBe('succeeded');
    expect(res.qjsOut).toBe('handoff-ok');
    expect(res.verified).toBe('tier3-linux:42:verified-by-tier1');
  });
});
