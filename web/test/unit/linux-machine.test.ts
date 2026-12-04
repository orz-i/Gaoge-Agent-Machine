import { describe, expect, it, vi } from 'vitest';
import type { LinuxEngineStartOptions, LinuxVmEngine } from '../../src/linux/engine.js';
import { BrowserLinuxMachine } from '../../src/linux/machine.js';
import { bytesToBase64, isLockHeld } from '../../src/opfs.js';
import { operationLockName, OperationStore } from '../../src/operations.js';
import { WorkspaceManager } from '../../src/workspace.js';
import { createMemoryStorageProvider } from './memory-storage.js';

/**
 * Deterministic in-memory Linux VM engine implementing the serial framing
 * protocol + `/workspace` mutations for fast unit verification.
 */
class SimulatedLinuxEngine implements LinuxVmEngine {
  readonly kind = 'custom' as const;
  readonly files = new Map<string, Uint8Array>();
  readonly listeners = new Set<(chunk: Uint8Array) => void>();
  readonly sent: string[] = [];
  interrupted = 0;
  destroyed = false;
  hangNext = false;
  nextExitCode = 0;
  nextStdout = 'linux-ok\n';
  nextStderr = '';
  nextCreateFile?: { path: string; content: string };
  nextDeleteFile?: string;

  async start(options: LinuxEngineStartOptions): Promise<void> {
    await this.syncFromWorkspace(options.initialWorkspaceFiles);
  }

  emit(text: string): void {
    const bytes = new TextEncoder().encode(text);
    for (const l of this.listeners) l(bytes);
  }

  sendSerial(data: Uint8Array | string): void {
    const text = typeof data === 'string' ? data : new TextDecoder().decode(data);
    this.sent.push(text);

    const startMatch = text.match(/GAM_START:%s\\n' '([^']+)'/);
    if (!startMatch) {
      // Interactive PTY echo
      queueMicrotask(() => this.emit(`echo:${text}`));
      return;
    }

    const sentinel = startMatch[1]!;
    queueMicrotask(() => {
      this.emit(`GAM_START:${sentinel}\r\n`);
      if (this.hangNext) {
        return;
      }
      if (this.nextCreateFile) {
        this.files.set(
          this.nextCreateFile.path,
          new TextEncoder().encode(this.nextCreateFile.content),
        );
      }
      if (this.nextDeleteFile) {
        this.files.delete(this.nextDeleteFile);
      }
      const outB64 = bytesToBase64(new TextEncoder().encode(this.nextStdout));
      const errB64 = bytesToBase64(new TextEncoder().encode(this.nextStderr));
      this.emit(`GAM_OUT:${sentinel}:${outB64}\r\n`);
      this.emit(`GAM_ERR:${sentinel}:${errB64}\r\n`);
      this.emit(`GAM_EXIT:${sentinel}:${this.nextExitCode}\r\n`);
    });
  }

  onSerialOutput(listener: (chunk: Uint8Array) => void): () => void {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  }

  async syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void> {
    this.files.clear();
    for (const [k, v] of files.entries()) {
      this.files.set(k, v.slice());
    }
  }

  async syncToWorkspace(): Promise<Map<string, Uint8Array>> {
    const out = new Map<string, Uint8Array>();
    for (const [k, v] of this.files.entries()) {
      out.set(k, v.slice());
    }
    return out;
  }

  interrupt(): void {
    this.interrupted++;
  }

  async destroy(): Promise<void> {
    this.destroyed = true;
  }

  metrics() {
    return { bootMs: 42, memoryBytes: 128 * 1024 * 1024 };
  }
}

async function createLinuxFixture() {
  const storage = createMemoryStorageProvider();
  const wm = new WorkspaceManager(storage);
  const ops = new OperationStore(storage);
  const ws = await wm.createWorkspace();
  const handle = await wm.openWorkspace(ws.id);
  const engine = new SimulatedLinuxEngine();
  await engine.start({ initialWorkspaceFiles: new Map() });
  const machine = new BrowserLinuxMachine(handle, ops, storage, engine);
  return { storage, wm, ws, ops, engine, machine };
}

describe('BrowserLinuxMachine & BrowserLinuxTerminal (Phase 2)', () => {
  it('atomically admits only one of two concurrent serial operations', async () => {
    const { machine, engine, ops } = await createLinuxFixture();
    engine.hangNext = true;
    const ids = ['concurrent-a', 'concurrent-b'];
    const results = await Promise.allSettled(ids.map((id) => machine.submitOperation(id, { command: { args: ['sleep', '10'] } })));
    expect(results.filter((r) => r.status === 'fulfilled')).toHaveLength(1);
    expect(results.filter((r) => r.status === 'rejected')).toHaveLength(1);
    expect(engine.sent).toHaveLength(1);
    const winner = results.findIndex((r) => r.status === 'fulfilled');
    const loser = 1 - winner;
    expect(results[loser]).toMatchObject({ status: 'rejected', reason: { code: 'conflict' } });
    await expect(ops.query(ids[loser]!)).rejects.toMatchObject({ code: 'not_found' });
    expect((await machine.cancelOperation(ids[winner]!)).state).toBe('cancelled');
    engine.hangNext = false;
    expect((await machine.run({ command: { args: ['true'] } })).receipt.state).toBe('succeeded');
    await machine.close();
  });

  it('deduplicates concurrent retries only after the first submission hands off', async () => {
    const { machine, engine } = await createLinuxFixture();
    engine.hangNext = true;
    const request = { command: { args: ['sleep', '10'] } };
    const results = await Promise.all([
      machine.submitOperation('same-id', request),
      machine.submitOperation('same-id', request),
    ]);
    expect(results.map((r) => r.state)).toEqual(['running', 'running']);
    expect(engine.sent).toHaveLength(1);
    expect((await machine.cancelOperation('same-id')).state).toBe('cancelled');
    await machine.close();
  });

  it('blocks PTY handoff during startup and never dispatches after close', async () => {
    const { machine, engine, storage } = await createLinuxFixture();
    let entered!: () => void;
    let release!: () => void;
    const syncing = new Promise<void>((resolve) => { entered = resolve; });
    const blocked = new Promise<void>((resolve) => { release = resolve; });
    vi.spyOn(engine, 'syncFromWorkspace').mockImplementationOnce(async () => {
      entered();
      await blocked;
    });
    const submitted = machine.submitOperation('close-startup', { command: { args: ['true'] } });
    await syncing;
    expect(() => machine.openTerminal()).toThrow(/serial operation/);
    const closing = machine.close();
    release();
    expect((await submitted).state).toBe('failed');
    await closing;
    expect(engine.sent).toHaveLength(0);
    expect(engine.destroyed).toBe(true);
    expect(await isLockHeld(storage.locks, operationLockName('close-startup'))).toBe(false);
  });

  it('retains serial ownership until completed output and workspace have persisted', async () => {
    const { machine, engine } = await createLinuxFixture();
    let entered!: () => void;
    let release!: () => void;
    const flushing = new Promise<void>((resolve) => { entered = resolve; });
    const blocked = new Promise<void>((resolve) => { release = resolve; });
    vi.spyOn(engine, 'syncToWorkspace').mockImplementationOnce(async () => {
      entered();
      await blocked;
      return new Map();
    });
    const running = machine.run({ command: { args: ['true'] } });
    await flushing;
    await expect(machine.submitOperation('too-early', { command: { args: ['true'] } })).rejects.toMatchObject({ code: 'conflict' });
    expect(() => machine.openTerminal()).toThrow(/serial operation/);
    release();
    expect((await running).receipt.state).toBe('succeeded');
    expect((await machine.run({ command: { args: ['true'] } })).receipt.state).toBe('succeeded');
    await machine.close();
  });

  it('releases the execution lock when startup or receipt persistence fails', async () => {
    const { machine, engine, ops, storage } = await createLinuxFixture();
    vi.spyOn(ops, 'markRunning').mockRejectedValueOnce(new Error('storage offline'));
    vi.spyOn(ops, 'markTerminal').mockRejectedValueOnce(new Error('cannot persist failure'));
    await expect(machine.submitOperation('failed-startup', { command: { args: ['true'] } })).rejects.toThrow('cannot persist failure');
    expect(engine.sent).toHaveLength(0);
    expect(await isLockHeld(storage.locks, operationLockName('failed-startup'))).toBe(false);
    expect((await machine.queryOperation('failed-startup')).state).toBe('unknown');
    await machine.close();
  });

  it('does not dispatch an operation cancelled during workspace hydration', async () => {
    const { machine, engine } = await createLinuxFixture();
    let entered!: () => void;
    let release!: () => void;
    const syncing = new Promise<void>((resolve) => { entered = resolve; });
    const blocked = new Promise<void>((resolve) => { release = resolve; });
    vi.spyOn(engine, 'syncFromWorkspace').mockImplementationOnce(async () => {
      entered();
      await blocked;
    });
    const submitted = machine.submitOperation('cancel-startup', { command: { args: ['true'] } });
    await syncing;
    expect((await machine.cancelOperation('cancel-startup')).state).toBe('cancelled');
    expect(() => machine.openTerminal()).toThrow(/serial operation/);
    release();
    expect((await submitted).state).toBe('cancelled');
    expect(engine.sent).toHaveLength(0);
    expect(engine.interrupted).toBe(1);
    expect((await machine.run({ command: { args: ['true'] } })).receipt.state).toBe('succeeded');
    await machine.close();
  });

  it('waits for completion persistence before destroying the guest on close', async () => {
    const { machine, engine, storage } = await createLinuxFixture();
    let entered!: () => void;
    let release!: () => void;
    const flushing = new Promise<void>((resolve) => { entered = resolve; });
    const blocked = new Promise<void>((resolve) => { release = resolve; });
    vi.spyOn(engine, 'syncToWorkspace').mockImplementationOnce(async () => {
      entered();
      await blocked;
      return new Map();
    });
    await machine.submitOperation('close-completing', { command: { args: ['true'] } });
    await flushing;
    const closing = machine.close();
    expect(engine.destroyed).toBe(false);
    expect(await isLockHeld(storage.locks, operationLockName('close-completing'))).toBe(true);
    release();
    await closing;
    expect((await machine.queryOperation('close-completing')).state).toBe('succeeded');
    expect(await isLockHeld(storage.locks, operationLockName('close-completing'))).toBe(false);
    expect(engine.destroyed).toBe(true);
  });

  it('releases serial ownership when writing the completed receipt fails', async () => {
    const { machine, engine, ops, storage } = await createLinuxFixture();
    vi.spyOn(ops, 'markTerminal').mockRejectedValueOnce(new Error('storage full'));
    const result = await machine.run({ command: { args: ['true'] } });
    expect(result.receipt.state).toBe('unknown');
    expect(await isLockHeld(storage.locks, operationLockName(result.receipt.id))).toBe(false);
    expect(engine.listeners.size).toBe(0);
    expect((await machine.run({ command: { args: ['true'] } })).receipt.state).toBe('succeeded');
    await machine.close();
  });

  it('still interrupts and releases the operation if cancellation storage fails', async () => {
    const { machine, engine, ops, storage } = await createLinuxFixture();
    engine.hangNext = true;
    await machine.submitOperation('cancel-storage-failure', { command: { args: ['sleep', '10'] } });
    vi.spyOn(ops, 'cancelWithLock').mockRejectedValueOnce(new Error('storage offline'));
    await machine.close();
    expect(engine.interrupted).toBe(1);
    expect(engine.destroyed).toBe(true);
    expect(engine.listeners.size).toBe(0);
    expect(await isLockHeld(storage.locks, operationLockName('cancel-storage-failure'))).toBe(false);
    expect((await machine.queryOperation('cancel-storage-failure')).state).toBe('unknown');
  });

  it('runs durable operations, syncs guest creates/deletes back to OPFS, supports PTY and cancel', async () => {
    const storage = createMemoryStorageProvider();
    const wm = new WorkspaceManager(storage);
    const ops = new OperationStore(storage);
    const ws = await wm.createWorkspace();
    const wsHandle = await wm.openWorkspace(ws.id, { exclusive: true });
    const engine = new SimulatedLinuxEngine();
    await engine.start({ initialWorkspaceFiles: new Map() });

    const m = new BrowserLinuxMachine(wsHandle, ops, storage, engine, { imageId: 'alpine-3.20' });
    expect(m.info().backend).toBe('browser-linux');
    expect(m.info().terminal).toBe(true);
    expect(m.info().image).toBe('alpine-3.20');

    // Seed file to be deleted by guest and expect guest to create a new file.
    await m.writeFile('obsolete.txt', 'old');
    engine.nextCreateFile = { path: 'dist/artifact.txt', content: 'built-in-linux' };
    engine.nextDeleteFile = 'obsolete.txt';
    engine.nextStdout = 'build complete\n';
    engine.nextStderr = 'minor warning\n';
    engine.nextExitCode = 0;

    const r1 = await m.run({ command: { args: ['/bin/sh', '-c', 'make'] } });
    expect(r1.receipt.state).toBe('succeeded');
    expect(r1.result.exit_code).toBe(0);
    expect(new TextDecoder().decode(r1.stdout)).toBe('build complete\n');
    expect(new TextDecoder().decode(r1.stderr)).toBe('minor warning\n');
    expect(new TextDecoder().decode(await m.readFile('dist/artifact.txt'))).toBe('built-in-linux');
    await expect(m.readFile('obsolete.txt')).rejects.toMatchObject({ code: 'not_found' });

    // Non-zero exit code is observed failed receipt.
    engine.nextCreateFile = undefined;
    engine.nextDeleteFile = undefined;
    engine.nextExitCode = 9;
    const rFail = await m.run({ command: { args: ['/bin/sh', '-c', 'exit 9'] } });
    expect(rFail.receipt.state).toBe('failed');
    expect(rFail.result.exit_code).toBe(9);

    // Cancel hanging operation -> sends Ctrl-C, releases Web Lock, records cancelled.
    engine.hangNext = true;
    await m.submitOperation('op-hang', { command: { args: ['sleep', '999'] } });
    const dup = await m.submitOperation('op-hang', { command: { args: ['sleep', '999'] } });
    expect(dup.state).toBe('running');
    await expect(
      m.submitOperation('op-hang', { command: { args: ['sleep', '1'] } }),
    ).rejects.toMatchObject({ code: 'conflict' });
    // PTY cannot open while operation owns serial0.
    expect(() => m.openTerminal()).toThrow(/serial operation/);

    const cancelled = await m.cancelOperation('op-hang');
    expect(cancelled.state).toBe('cancelled');
    expect(cancelled.signal).toBe('SIGINT');
    expect(engine.interrupted).toBe(1);

    // Interactive PTY works once operation finishes (safe default: resize does not inject raw stty into stdin).
    const sentBeforePty = engine.sent.length;
    const term = m.openTerminal({ rows: 30, cols: 100 });
    expect(term.size()).toEqual({ rows: 30, cols: 100 });
    expect(engine.sent.length).toBe(sentBeforePty);
    // Operation cannot start while PTY is open.
    await expect(m.submitOperation('op-blocked', { command: { args: ['ls'] } })).rejects.toMatchObject({
      code: 'conflict',
    });

    const ptyOut: string[] = [];
    term.onData((chunk) => ptyOut.push(new TextDecoder().decode(chunk)));
    term.write('uname -a\n');
    await new Promise((r) => setTimeout(r, 10));
    expect(ptyOut.join('')).toContain('echo:uname -a\n');
    await term.close();

    // Explicit opt-in for stty resize injection on idle shell prompt.
    const sttyTerm = m.openTerminal({ rows: 40, cols: 120 }, { injectSttyResize: true });
    expect(engine.sent[engine.sent.length - 1]).toBe('stty rows 40 cols 120\n');
    await sttyTerm.close();

    // Closing Machine flushes workspace, destroys VM, and releases exclusive workspace lock.
    await m.close();
    expect(engine.destroyed).toBe(true);
    const reacquired = await wm.openWorkspace(ws.id, { exclusive: true });
    expect(new TextDecoder().decode(await reacquired.readFile('dist/artifact.txt'))).toBe('built-in-linux');
    await reacquired.close();
  });
});
