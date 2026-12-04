import { expect, test } from '@playwright/test';

test.describe('GAM Browser Machine Tier 2 (browser-posix) & Full 3-Tier Relay', () => {
  test.beforeEach(async ({ page }) => {
    await page.goto('/coi.html');
    await page.waitForFunction(() => Boolean(window.__GAM__));
    await page.evaluate(() => window.__GAM__.clearAllOpfs());
  });

  test('1. gates Tier 2 behind COI and enables all 3 tiers on COI page', async ({ page }) => {
    await page.goto('/index.html');
    await page.waitForFunction(() => Boolean(window.__GAM__));

    const nonCoi = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();
      let code = '';
      let msg = '';
      try {
        await mgr.createMachine({ backend: 'browser-posix', workspace: ws.id });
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
    expect(coiCaps.tiers.tier1Wasi.available).toBe(true);
    expect(coiCaps.tiers.tier2Posix.available).toBe(true);
    expect(coiCaps.tiers.tier3Linux.available).toBe(true);
  });

  test('2. runs POSIX pipelines with WASI + QuickJS in Dedicated Worker, hard-cancels infinite loop and observes reload unknown', async ({ page }) => {
    const preReload = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();

      const emitWasm = window.__GAM__.fixtures.buildWasiEchoModule('alpha\nbeta\ngamma\n', 0);
      const spinWasm = window.__GAM__.fixtures.buildWasiInfiniteLoopModule('posix-spin\n');

      const m = await mgr.createMachine({
        backend: 'browser-posix',
        workspace: ws.id,
        modules: {
          wasi_emit: { name: 'emit.wasm', bytes: emitWasm, sha256: await window.__GAM__.sha256Hex(emitWasm) },
          wasi_spin: { name: 'spin.wasm', bytes: spinWasm, sha256: await window.__GAM__.sha256Hex(spinWasm) },
        },
      });

      const dec = new TextDecoder();
      const pipeRun = await m.run({
        command: {
          args: [
            '/bin/sh',
            '-c',
            `wasi_emit | grep beta > picked.txt && quickjs -e "const v = fs.readFileSync('picked.txt').trim(); fs.writeFileSync('upper.txt', v.toUpperCase()); console.log('pipe:' + v);"`,
          ],
        },
      });
      const upper = dec.decode(await m.readFile('upper.txt'));

      // Hard-cancel infinite Wasm loop invoked inside POSIX pipeline via worker.terminate().
      await m.submitOperation('posix-cancel', {
        command: { args: ['/bin/sh', '-c', 'wasi_spin'] },
      });
      let seenCancel = '';
      const dl1 = Date.now() + 5000;
      while (Date.now() < dl1 && !seenCancel.includes('posix-spin')) {
        const c = await m.readOutput('posix-cancel', 'stdout', 0, 1024);
        seenCancel = dec.decode(c.data);
        if (!seenCancel.includes('posix-spin')) await new Promise((r) => setTimeout(r, 20));
      }
      const cancelled = await m.cancelOperation('posix-cancel');

      // Start second spinning pipeline to be interrupted by page.reload().
      await m.submitOperation('posix-reload', {
        command: { args: ['/bin/sh', '-c', 'wasi_spin'] },
      });
      let seenReload = '';
      const dl2 = Date.now() + 5000;
      while (Date.now() < dl2 && !seenReload.includes('posix-spin')) {
        const c = await m.readOutput('posix-reload', 'stdout', 0, 1024);
        seenReload = dec.decode(c.data);
        if (!seenReload.includes('posix-spin')) await new Promise((r) => setTimeout(r, 20));
      }

      return {
        info: m.info(),
        pipeState: pipeRun.receipt.state,
        pipeOut: dec.decode(pipeRun.stdout).trim(),
        upper,
        cancelledState: cancelled.state,
        cancelledSignal: cancelled.signal,
      };
    });

    expect(preReload.info.backend).toBe('browser-posix');
    expect(preReload.info.terminal).toBe(true);
    expect(preReload.pipeState).toBe('succeeded');
    expect(preReload.pipeOut).toBe('pipe:beta');
    expect(preReload.upper).toBe('BETA');
    expect(preReload.cancelledState).toBe('cancelled');
    expect(preReload.cancelledSignal).toBe('WORKER_TERMINATE');

    await page.reload();
    await page.waitForFunction(() => Boolean(window.__GAM__));

    const afterReload = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      let receipt = await mgr.operations.query('posix-reload');
      const deadline = Date.now() + 6000;
      while (receipt.state === 'running' && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 50));
        receipt = await mgr.operations.query('posix-reload');
      }
      const out = await mgr.operations.readOutput('posix-reload', 'stdout', 0, 1024);
      return {
        state: receipt.state,
        output: new TextDecoder().decode(out.data),
        complete: out.complete,
      };
    });

    expect(afterReload.state).toBe('unknown');
    expect(afterReload.output).toBe('posix-spin\n');
    expect(afterReload.complete).toBe(true);
  });

  test('3. attaches real xterm.js PTY to BrowserPosixMachine and flushes workspace edits to OPFS', async ({ page }) => {
    const res = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();
      const m = await mgr.createMachine({ backend: 'browser-posix', workspace: ws.id });

      const term = await m.openTerminal({ args: ['/bin/sh'] }, { rows: 24, cols: 80 });
      const mountEl = document.getElementById('terminal-mount')!;
      const xterm = await term.attachXterm(mountEl, { rows: 24, cols: 80 });

      const chunks: string[] = [];
      term.onData((c) => chunks.push(new TextDecoder().decode(c)));
      term.write('mkdir -p notes && echo interactive-ok > notes/pty.txt\r');
      await new Promise((r) => setTimeout(r, 80));

      const xtermMounted = mountEl.querySelector('.xterm') !== null;
      xterm.dispose();
      await term.close();

      const saved = new TextDecoder().decode(await m.readFile('notes/pty.txt')).trim();
      await m.close();
      return { xtermMounted, saved, output: chunks.join('') };
    });

    expect(res.xtermMounted).toBe(true);
    expect(res.saved).toBe('interactive-ok');
    expect(res.output).toContain('/workspace $');
  });

  test('persists an open terminal when the default worker-backed machine closes', async ({ page }) => {
    const saved = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();
      const machine = await mgr.createMachine({ backend: 'browser-posix', workspace: ws.id });
      const term = await machine.openTerminal();
      await new Promise<void>((resolve) => {
        let output = '';
        term.onData((chunk) => {
          output += new TextDecoder().decode(chunk);
          if (output.includes('\r\nsaved\n/workspace $ ')) resolve();
        });
        term.write('echo saved > terminal.txt; cat terminal.txt\r');
      });
      await machine.close();
      const reopened = await mgr.workspaces.openWorkspace(ws.id);
      try {
        return new TextDecoder().decode(await reopened.readFile('terminal.txt'));
      } finally {
        await reopened.close();
      }
    });
    expect(saved).toBe('saved\n');
  });

  test('4. completes full 3-tier OPFS workspace relay: Tier 3 (linux) -> Tier 2 (posix) -> Tier 1 (wasi)', async ({ page }) => {
    const res = await page.evaluate(async () => {
      const mgr = new window.__GAM__.BrowserMachineManager();
      const ws = await mgr.workspaces.createWorkspace();

      // Stage A: Tier 3 (browser-linux) writes pipeline/step1.txt and blocks Tier 2 concurrently.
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
            files.set('pipeline/step1.txt', new TextEncoder().encode('tier3-linux\n'));
            emit(`GAM_OUT:${sentinel}:${window.__GAM__.bytesToBase64(new TextEncoder().encode('step1\n'))}\r\n`);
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
          return { bootMs: 4 };
        },
      };

      const mLinux = await mgr.createMachine({ backend: 'browser-linux', workspace: ws.id, engine: linuxEngine });
      let tier2Blocked = '';
      try {
        await mgr.createMachine({ backend: 'browser-posix', workspace: ws.id });
      } catch (err) {
        tier2Blocked = window.__GAM__.isGamError(err) ? err.code : 'other';
      }
      await mLinux.run({ command: { args: ['/bin/sh', '-c', 'step1'] } });
      await mLinux.close();

      // Stage B: Tier 2 (browser-posix) mounts same OPFS workspace, blocks Tier 1 concurrently, runs POSIX pipeline.
      const mPosix = await mgr.createMachine({ backend: 'browser-posix', workspace: ws.id });
      let tier1Blocked = '';
      try {
        await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });
      } catch (err) {
        tier1Blocked = window.__GAM__.isGamError(err) ? err.code : 'other';
      }
      await mPosix.run({
        command: {
          args: [
            '/bin/sh',
            '-c',
            'cat pipeline/step1.txt | grep tier3 > pipeline/step2.txt && echo tier2-posix >> pipeline/step2.txt',
          ],
        },
      });
      await mPosix.close();

      // Stage C: Tier 1 (browser-wasi) mounts same OPFS workspace and runs QuickJS-WASM to finalize.
      const mWasi = await mgr.createMachine({ backend: 'browser-wasi', workspace: ws.id });
      await mWasi.run({
        command: {
          args: [
            'quickjs',
            '-e',
            `
            const lines = fs.readFileSync('pipeline/step2.txt').trim().split('\\n');
            lines.push('tier1-wasi');
            fs.writeFileSync('pipeline/final.txt', lines.join(' -> '));
            `,
          ],
        },
      });
      const finalText = new TextDecoder().decode(await mWasi.readFile('pipeline/final.txt'));
      await mWasi.close();

      return { tier2Blocked, tier1Blocked, finalText };
    });

    expect(res.tier2Blocked).toBe('workspace_locked');
    expect(res.tier1Blocked).toBe('workspace_locked');
    expect(res.finalText).toBe('tier3-linux -> tier2-posix -> tier1-wasi');
  });
});
