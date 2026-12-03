import { describe, expect, it } from 'vitest';
import { BundleCache } from '../../src/bundle-cache.js';
import type { LinuxVmEngine } from '../../src/linux/engine.js';
import { LinuxImageCache } from '../../src/linux/image-cache.js';
import { BrowserLinuxMachine } from '../../src/linux/machine.js';
import { bytesToBase64, sha256Hex, tryAcquireExclusiveLock } from '../../src/opfs.js';
import { operationLockName, OperationStore } from '../../src/operations.js';
import { BuiltInPosixAdapter } from '../../src/posix/builtin-adapter.js';
import { BrowserPosixMachine } from '../../src/posix/machine.js';
import { executePosixShell } from '../../src/posix/shell.js';
import { MAX_OPERATION_OUTPUT } from '../../src/types.js';
import { SandboxVfs } from '../../src/wasi/vfs.js';
import { WorkspaceManager } from '../../src/workspace.js';
import { createMemoryStorageProvider } from './memory-storage.js';

describe('Stage 2 hardening: concurrency locks, lifecycle, output bounds & cache dedupe', () => {
  it('prevents concurrent query() from overwriting cancelled receipt with unknown (H-4)', async () => {
    const storage = createMemoryStorageProvider();
    const ops = new OperationStore(storage);

    const reserved = await ops.reserve(
      { machineId: 'm-1', generation: 'g-1', workspace: 'gam-workspace-1' },
      'op-cancel-race',
      { command: { args: ['sleep', '30'] } },
    );

    const execLease = await tryAcquireExclusiveLock(storage.locks, operationLockName('op-cancel-race'));
    expect(execLease).not.toBeNull();
    await ops.markRunning('op-cancel-race', reserved.workerToken);

    // Start cancelWithLock (which releases execLease after a delay) and bombard with query().
    const cancelPromise = ops.cancelWithLock(
      'op-cancel-race',
      reserved.workerToken,
      async () => {
        await execLease!.release();
        // Deliberately yield so concurrent query() calls attempt to enter while lock is free.
        await new Promise((r) => setTimeout(r, 20));
      },
      {
        finished_at: new Date().toISOString(),
        exit_code: -1,
        signal: 'WORKER_TERMINATE',
      },
    );

    const queryPromises = Array.from({ length: 5 }, () => ops.query('op-cancel-race'));
    const [cancelled, ...queried] = await Promise.all([cancelPromise, ...queryPromises]);

    expect(cancelled.state).toBe('cancelled');
    for (const q of queried) {
      expect(q.state).toBe('cancelled');
    }
  });

  it('guards workspace mutations against active PTY/ops and records cancelled on close (H-5, H-6, L-3)', async () => {
    const storage = createMemoryStorageProvider();
    const wm = new WorkspaceManager(storage);
    const ops = new OperationStore(storage);
    const bundles = new BundleCache(storage);

    const ws = await wm.createWorkspace();
    const wsHandle = await wm.openWorkspace(ws.id, { exclusive: true });
    const adapter = new BuiltInPosixAdapter();
    await adapter.start(new Map());

    const m = new BrowserPosixMachine(wsHandle, ops, bundles, storage, adapter, { useWorker: false });

    const term = await m.openTerminal({ args: ['/bin/sh'] });
    await expect(m.writeFile('blocked.txt', 'x')).rejects.toMatchObject({ code: 'conflict' });
    await expect(m.openTerminal({ args: ['/bin/sh'] })).rejects.toMatchObject({ code: 'conflict' });
    await expect(m.submitOperation('op-while-pty', { command: { args: ['echo', 'hi'] } })).rejects.toMatchObject({
      code: 'conflict',
    });
    await term.close();

    // After terminal closes, IO lock is released and operation ID was NOT stranded as orphan.
    await m.writeFile('ok.txt', 'hello');
    const r = await m.submitOperation('op-while-pty', { command: { args: ['cat', 'ok.txt'] } });
    expect(['accepted', 'running', 'succeeded']).toContain(r.state);

    // Wait for op-while-pty to finish, then start a long sleep and close() machine.
    let done = await m.queryOperation('op-while-pty');
    while (done.state === 'accepted' || done.state === 'running') {
      await new Promise((res) => setTimeout(res, 10));
      done = await m.queryOperation('op-while-pty');
    }
    expect(done.state).toBe('succeeded');

    await m.submitOperation('op-close-cancel', { command: { args: ['sleep', '30'] } });
    await m.close();

    const closedReceipt = await ops.query('op-close-cancel');
    expect(closedReceipt.state).toBe('cancelled');
  });

  it('does not strand orphan accepted receipts when BrowserLinuxMachine serial console is busy (H-6, L-3)', async () => {
    const storage = createMemoryStorageProvider();
    const wm = new WorkspaceManager(storage);
    const ops = new OperationStore(storage);

    const ws = await wm.createWorkspace();
    const wsHandle = await wm.openWorkspace(ws.id, { exclusive: true });

    const listeners = new Set<(c: Uint8Array) => void>();
    const pendingSentinels: string[] = [];
    const emit = (s: string) => {
      const b = new TextEncoder().encode(s);
      for (const l of listeners) l(b);
    };

    const engine: LinuxVmEngine = {
      kind: 'custom',
      async start() {},
      sendSerial(data) {
        const text = typeof data === 'string' ? data : new TextDecoder().decode(data);
        const match = text.match(/GAM_START:%s\\n' '([^']+)'/);
        if (match) pendingSentinels.push(match[1]!);
      },
      onSerialOutput(l) {
        listeners.add(l);
        return () => listeners.delete(l);
      },
      async syncFromWorkspace() {},
      async syncToWorkspace() {
        return new Map();
      },
      interrupt() {},
      async destroy() {},
      metrics() {
        return { bootMs: 1 };
      },
    };

    const m = new BrowserLinuxMachine(wsHandle, ops, storage, engine);
    await m.submitOperation('linux-op-1', { command: { args: ['sleep', '10'] } });

    // Submitting a second operation while serial console is busy must fail without stranding op-2 in OPFS.
    await expect(
      m.submitOperation('linux-op-2', { command: { args: ['echo', 'ok'] } }),
    ).rejects.toMatchObject({ code: 'conflict' });
    await expect(ops.query('linux-op-2')).rejects.toMatchObject({ code: 'not_found' });

    // Complete op-1, then retry op-2 with the exact same ID -> should succeed now.
    const s1 = pendingSentinels.shift()!;
    emit(`GAM_START:${s1}\r\nGAM_OUT:${s1}:${bytesToBase64(new TextEncoder().encode('done1'))}\r\nGAM_ERR:${s1}:\r\nGAM_EXIT:${s1}:0\r\n`);
    let q1 = await m.queryOperation('linux-op-1');
    while (q1.state === 'running' || q1.state === 'accepted') {
      await new Promise((r) => setTimeout(r, 10));
      q1 = await m.queryOperation('linux-op-1');
    }
    expect(q1.state).toBe('succeeded');

    await m.submitOperation('linux-op-2', { command: { args: ['echo', 'ok'] } });
    // Closing the machine while linux-op-2 is active must record cancelled durably.
    await m.close();
    const q2 = await ops.query('linux-op-2');
    expect(q2.state).toBe('cancelled');
  });

  it('caps combined output across compound POSIX shell commands at MAX_OPERATION_OUTPUT (M-1)', async () => {
    const vfs = new SandboxVfs();
    // Create a 5 MiB file and cat it twice (10 MiB > 8 MiB MAX_OPERATION_OUTPUT).
    const fiveMiB = new Uint8Array(5 * 1024 * 1024);
    fiveMiB.fill(0x61); // 'a'
    vfs.seedFile('big.txt', fiveMiB);

    let liveTotal = 0;
    const res = await executePosixShell('cat big.txt ; cat big.txt', {
      vfs,
      onOutput: (stream, chunk) => {
        if (stream === 'stdout') liveTotal += chunk.byteLength;
      },
    });

    expect(res.exitCode).toBe(0);
    expect(res.stdout.byteLength).toBe(MAX_OPERATION_OUTPUT);
    expect(liveTotal).toBe(MAX_OPERATION_OUTPUT);
    expect(res.stdoutTruncated).toBe(true);
  });

  it('deduplicates concurrent BundleCache and LinuxImageCache fetches per SHA-256 (M-5)', async () => {
    const storage = createMemoryStorageProvider();
    const payload = new TextEncoder().encode('cached-binary-payload');
    const hash = await sha256Hex(payload);

    let bundleFetches = 0;
    const bundles = new BundleCache(storage, async () => {
      bundleFetches++;
      await new Promise((r) => setTimeout(r, 25));
      return {
        ok: true,
        status: 200,
        async arrayBuffer() {
          return payload.buffer.slice(payload.byteOffset, payload.byteOffset + payload.byteLength);
        },
      };
    });

    const [b1, b2, b3] = await Promise.all([
      bundles.resolve({ name: 'mod', url: 'https://example.invalid/mod.wasm', sha256: hash }),
      bundles.resolve({ name: 'mod', url: 'https://example.invalid/mod.wasm', sha256: hash }),
      bundles.resolve({ name: 'mod', url: 'https://example.invalid/mod.wasm', sha256: hash }),
    ]);
    expect(bundleFetches).toBe(1);
    expect(b1.bytes).toEqual(payload);
    expect(b2.bytes).toEqual(payload);
    expect(b3.bytes).toEqual(payload);

    let imageFetches = 0;
    const images = new LinuxImageCache(storage, async () => {
      imageFetches++;
      await new Promise((r) => setTimeout(r, 25));
      return {
        ok: true,
        status: 200,
        async arrayBuffer() {
          return payload.buffer.slice(payload.byteOffset, payload.byteOffset + payload.byteLength);
        },
      };
    });

    const [i1, i2] = await Promise.all([
      images.resolveAsset({ name: 'v86.wasm', url: 'https://example.invalid/v86.wasm', sha256: hash }),
      images.resolveAsset({ name: 'v86.wasm', url: 'https://example.invalid/v86.wasm', sha256: hash }),
    ]);
    expect(imageFetches).toBe(1);
    expect(i1.bytes).toEqual(payload);
    expect(i2.bytes).toEqual(payload);
  });
});
