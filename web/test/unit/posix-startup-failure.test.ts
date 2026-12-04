import { describe, expect, it, vi } from 'vitest';
import { BundleCache } from '../../src/bundle-cache.js';
import { isLockHeld } from '../../src/opfs.js';
import { operationLockName, OperationStore } from '../../src/operations.js';
import type { PosixRuntimeAdapter } from '../../src/posix/adapter.js';
import { BrowserPosixMachine } from '../../src/posix/machine.js';
import { workspaceIoLockName, WorkspaceManager } from '../../src/workspace.js';
import { createMemoryStorageProvider } from './memory-storage.js';

describe('POSIX adapter startup failure cleanup', () => {
  for (const phase of ['mark-running', 'hydrate', 'spawn'] as const) {
    it(`records failure and releases both leases when ${phase} fails`, async () => {
      const storage = createMemoryStorageProvider();
      const wm = new WorkspaceManager(storage);
      const ws = await wm.createWorkspace();
      const handle = await wm.openWorkspace(ws.id);
      const ops = new OperationStore(storage);
      const failure = new Error(`${phase} failed`);
      let shouldFail = true;
      let spawned = 0;
      const adapter: PosixRuntimeAdapter = {
        kind: 'custom',
        async start() {},
        async syncFromWorkspace() {
          if (shouldFail && phase === 'hydrate') throw failure;
        },
        async syncToWorkspace() { return new Map(); },
        async spawn() {
          if (shouldFail && phase === 'spawn') throw failure;
          spawned++;
          return {
            writeInput() {},
            kill() {},
            exited: Promise.resolve({ exitCode: 0, stdout: new Uint8Array(), stderr: new Uint8Array() }),
          };
        },
        async destroy() {},
      };
      if (phase === 'mark-running') vi.spyOn(ops, 'markRunning').mockRejectedValueOnce(failure);
      const machine = new BrowserPosixMachine(handle, ops, new BundleCache(storage), storage, adapter, { useWorker: false });
      const request = { command: { args: ['missing-command'] } };
      await expect(machine.submitOperation('failed-start', request)).rejects.toBe(failure);
      expect(await machine.queryOperation('failed-start')).toMatchObject({ state: 'failed', exit_code: -1, error: failure.message });
      expect((await machine.cancelOperation('failed-start')).state).toBe('failed');
      expect(await isLockHeld(storage.locks, operationLockName('failed-start'))).toBe(false);
      expect(await isLockHeld(storage.locks, workspaceIoLockName(ws.id))).toBe(false);
      expect((await machine.submitOperation('failed-start', request)).state).toBe('failed');
      expect(spawned).toBe(0);

      shouldFail = false;
      const next = await machine.run({ command: { args: ['true'] } });
      expect(next.receipt.state).toBe('succeeded');
      expect(spawned).toBe(1);
      await machine.close();
    });
  }

  it('releases the liveness lock even if writing the failure receipt also fails', async () => {
    const storage = createMemoryStorageProvider();
    const wm = new WorkspaceManager(storage);
    const ws = await wm.createWorkspace();
    const handle = await wm.openWorkspace(ws.id);
    const ops = new OperationStore(storage);
    const adapter: PosixRuntimeAdapter = {
      kind: 'custom',
      async start() {},
      async syncFromWorkspace() {},
      async syncToWorkspace() { return new Map(); },
      async spawn() { throw new Error('spawn failed'); },
      async destroy() {},
    };
    vi.spyOn(ops, 'markTerminal').mockRejectedValueOnce(new Error('storage full'));
    const machine = new BrowserPosixMachine(handle, ops, new BundleCache(storage), storage, adapter, { useWorker: false });
    await expect(machine.submitOperation('unrecorded-start', { command: { args: ['missing'] } })).rejects.toThrow('storage full');
    expect(await isLockHeld(storage.locks, operationLockName('unrecorded-start'))).toBe(false);
    expect(await isLockHeld(storage.locks, workspaceIoLockName(ws.id))).toBe(false);
    expect((await machine.queryOperation('unrecorded-start')).state).toBe('unknown');
    await machine.close();
  });
});
