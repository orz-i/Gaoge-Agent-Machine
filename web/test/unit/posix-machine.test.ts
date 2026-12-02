import { describe, expect, it } from 'vitest';
import { BundleCache } from '../../src/bundle-cache.js';
import { sha256Hex } from '../../src/opfs.js';
import { OperationStore } from '../../src/operations.js';
import { BuiltInPosixAdapter } from '../../src/posix/builtin-adapter.js';
import { BrowserPosixMachine } from '../../src/posix/machine.js';
import { WorkspaceManager } from '../../src/workspace.js';
import { buildWasiEchoModule } from '../fixtures/wasi-fixtures.js';
import { createMemoryStorageProvider } from './memory-storage.js';

describe('BrowserPosixMachine (Phase 3)', () => {
  it('runs durable POSIX pipelines with WASI+QuickJS, interactive PTY, cancel, and OPFS sync', async () => {
    const storage = createMemoryStorageProvider();
    const wm = new WorkspaceManager(storage);
    const ops = new OperationStore(storage);
    const bundles = new BundleCache(storage);

    const ws = await wm.createWorkspace();
    const wsHandle = await wm.openWorkspace(ws.id, { exclusive: true });
    const adapter = new BuiltInPosixAdapter();
    await adapter.start(new Map());

    const wasiMod = buildWasiEchoModule('one\ntwo\nthree\n', 0);
    const wasiHash = await sha256Hex(wasiMod);

    const m = new BrowserPosixMachine(wsHandle, ops, bundles, storage, adapter, {
      useWorker: false,
      modules: {
        nums: { name: 'nums.wasm', bytes: wasiMod, sha256: wasiHash },
      },
    });

    expect(m.info().backend).toBe('browser-posix');
    expect(m.info().terminal).toBe(true);

    // Run POSIX pipeline combining WASI P1 + grep + redirection + QuickJS-WASM.
    const r1 = await m.run({
      command: {
        args: [
          '/bin/sh',
          '-c',
          `nums | grep two > picked.txt && quickjs -e "fs.writeFileSync('out.txt', fs.readFileSync('picked.txt').trim() + '!')"`,
        ],
      },
    });
    expect(r1.receipt.state).toBe('succeeded');
    expect(new TextDecoder().decode(await m.readFile('out.txt'))).toBe('two!');

    // Dedupe + conflict + cancel on sleeping command.
    await m.submitOperation('posix-sleep', { command: { args: ['sleep', '30'] } });
    const dup = await m.submitOperation('posix-sleep', { command: { args: ['sleep', '30'] } });
    expect(['accepted', 'running']).toContain(dup.state);
    await expect(
      m.submitOperation('posix-sleep', { command: { args: ['sleep', '1'] } }),
    ).rejects.toMatchObject({ code: 'conflict' });
    const cancelled = await m.cancelOperation('posix-sleep');
    expect(cancelled.state).toBe('cancelled');

    // Interactive PTY writes into workspace and flushes to OPFS on terminal close.
    const term = await m.openTerminal({ args: ['/bin/sh'] }, { rows: 24, cols: 80 });
    const ptyOut: string[] = [];
    term.onData((c) => ptyOut.push(new TextDecoder().decode(c)));
    term.write('echo pty-persisted > pty.txt\r');
    await new Promise((r) => setTimeout(r, 30));
    await term.close();

    expect(new TextDecoder().decode(await m.readFile('pty.txt')).trim()).toBe('pty-persisted');
    await m.close();

    // Exclusive workspace lock released on close.
    const recheck = await wm.openWorkspace(ws.id, { exclusive: true });
    expect(new TextDecoder().decode(await recheck.readFile('pty.txt')).trim()).toBe('pty-persisted');
    await recheck.close();
  });
});
