import { describe, expect, it } from 'vitest';
import { BundleCache } from '../../src/bundle-cache.js';
import type { LinuxVmEngine } from '../../src/linux/engine.js';
import { BrowserLinuxMachine } from '../../src/linux/machine.js';
import { OperationStore } from '../../src/operations.js';
import { BuiltInPosixAdapter } from '../../src/posix/builtin-adapter.js';
import { BrowserPosixMachine } from '../../src/posix/machine.js';
import { PendingWorkspaceChanges, WorkspaceManager } from '../../src/workspace.js';
import { createMemoryStorageProvider } from './memory-storage.js';

const enc = new TextEncoder();
const dec = new TextDecoder();

describe('workspace shutdown persistence', () => {
  for (const useWorker of [false, true]) {
    it(`flushes an open POSIX terminal when the machine closes (useWorker=${useWorker})`, async () => {
      const storage = createMemoryStorageProvider();
      const wm = new WorkspaceManager(storage);
      const ws = await wm.createWorkspace();
      const handle = await wm.openWorkspace(ws.id);
      const adapter = new BuiltInPosixAdapter();
      await adapter.start(new Map());
      const machine = new BrowserPosixMachine(handle, new OperationStore(storage), new BundleCache(storage), storage, adapter, { useWorker });
      const term = await machine.openTerminal();
      await new Promise<void>((resolve) => {
        let output = '';
        term.onData((chunk) => {
          output += dec.decode(chunk);
          if (output.includes('\r\nsaved\n/workspace $ ')) resolve();
        });
        term.write('echo saved > terminal.txt; cat terminal.txt\r');
      });
      await machine.close();
      const reopened = await wm.openWorkspace(ws.id);
      expect(dec.decode(await reopened.readFile('terminal.txt'))).toBe('saved\n');
      await reopened.close();
    });
  }

  for (const backend of ['posix', 'linux'] as const) {
    it(`${backend}: preserves unsynced file API edits while flushing independent runtime edits`, async () => {
      const storage = createMemoryStorageProvider();
      const wm = new WorkspaceManager(storage);
      const ws = await wm.createWorkspace();
      const handle = await wm.openWorkspace(ws.id);
      await handle.importSnapshot([
        ['existing.txt', 'old'],
        ['deleted.txt', 'delete me'],
        ['removed/sub.txt', 'delete subtree'],
      ]);
      const initial = await handle.exportSnapshot();
      const ops = new OperationStore(storage);
      let machine: BrowserPosixMachine | BrowserLinuxMachine;
      if (backend === 'posix') {
        const adapter = new BuiltInPosixAdapter();
        await adapter.start(initial);
        machine = new BrowserPosixMachine(handle, ops, new BundleCache(storage), storage, adapter, { useWorker: false });
        const proc = await adapter.spawn({ command: { args: ['sh', '-c', 'echo runtime > runtime.txt'] } });
        expect((await proc.exited).exitCode).toBe(0);
      } else {
        const runtimeFiles = new Map(initial);
        runtimeFiles.set('runtime.txt', enc.encode('runtime\n'));
        const engine: LinuxVmEngine = {
          kind: 'custom',
          async start() {},
          sendSerial() {},
          onSerialOutput() { return () => {}; },
          async syncFromWorkspace(files) {
            runtimeFiles.clear();
            for (const [path, data] of files) runtimeFiles.set(path, data.slice());
          },
          async syncToWorkspace() { return new Map(runtimeFiles); },
          interrupt() {},
          async destroy() {},
          metrics() { return { bootMs: 0 }; },
        };
        machine = new BrowserLinuxMachine(handle, ops, storage, engine);
      }
      await machine.writeFile('./existing.txt', 'new');
      await machine.writeFile('new.txt', 'created');
      await machine.remove('deleted.txt');
      await machine.remove('removed');
      await machine.importSnapshot([['imported.txt', 'imported']]);
      await machine.close();

      const reopened = await wm.openWorkspace(ws.id);
      const snapshot = await reopened.exportSnapshot();
      expect(dec.decode(snapshot.get('existing.txt'))).toBe('new');
      expect(dec.decode(snapshot.get('new.txt'))).toBe('created');
      expect(dec.decode(snapshot.get('imported.txt'))).toBe('imported');
      expect(dec.decode(snapshot.get('runtime.txt'))).toBe('runtime\n');
      expect(snapshot.has('deleted.txt')).toBe(false);
      expect(snapshot.has('removed/sub.txt')).toBe(false);
      await reopened.close();
    });
  }

  it('acknowledges only edits covered by a successful hydration checkpoint', () => {
    const pending = new PendingWorkspaceChanges();
    pending.mark('old.txt');
    const checkpoint = pending.checkpoint();
    pending.mark('new.txt');
    pending.mark('old.txt');
    pending.acknowledge(checkpoint);
    expect(pending.protects('old.txt')).toBe(true);
    expect(pending.protects('new.txt')).toBe(true);
    pending.acknowledge(pending.checkpoint());
    expect(pending.protects('old.txt')).toBe(false);
    expect(pending.protects('new.txt')).toBe(false);
  });

  it('allows runtime changes after file API edits have been hydrated', async () => {
    const storage = createMemoryStorageProvider();
    const wm = new WorkspaceManager(storage);
    const ws = await wm.createWorkspace();
    const handle = await wm.openWorkspace(ws.id);
    const adapter = new BuiltInPosixAdapter();
    await adapter.start(new Map());
    const machine = new BrowserPosixMachine(handle, new OperationStore(storage), new BundleCache(storage), storage, adapter, { useWorker: false });
    await machine.writeFile('file.txt', 'before');
    const run = await machine.run({ command: { args: ['sh', '-c', 'echo after > file.txt'] } });
    expect(run.receipt.state).toBe('succeeded');
    expect(dec.decode(await machine.readFile('file.txt'))).toBe('after\n');
    await machine.close();
  });
});
