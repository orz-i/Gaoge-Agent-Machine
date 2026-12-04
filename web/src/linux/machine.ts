import { GamError } from '../errors.js';
import {
  randomHex,
  tryAcquireExclusiveLock,
  type LockLease,
  type StorageProvider,
} from '../opfs.js';
import { operationLockName, OperationStore } from '../operations.js';
import {
  DEFAULT_OUTPUT_CHUNK,
  isTerminalReceipt,
  MAX_OPERATION_OUTPUT,
  MAX_OUTPUT_CHUNK,
  type Entry,
  type LinuxMetrics,
  type MachineInfo,
  type OperationReceipt,
  type OperationRequest,
  type OutputChunk,
  type OutputEvent,
  type OutputStreamName,
  type ProcessResult,
  type TerminalSize,
} from '../types.js';
import { PendingWorkspaceChanges, type WorkspaceHandle } from '../workspace.js';
import type { LinuxVmEngine } from './engine.js';
import { buildSerialCommandScript, SerialFrameParser } from './serial-protocol.js';
import { BrowserLinuxTerminal, type LinuxTerminalOptions } from './terminal.js';

interface ActiveLinuxOperation {
  id: string;
  workerToken: string;
  lock: LockLease;
  unsubscribe: () => void;
  cancelled: boolean;
  finished: boolean;
  cancelResolve: () => void;
  done: Promise<void>;
}

export interface BrowserLinuxMachineOptions {
  imageId?: string;
  workspaceMount?: string;
}

/**
 * Tier 3 (`browser-linux`) GAM Machine running an open-source Linux VM engine
 * (`V86LinuxEngine` / `Container2WasmEngine` / pluggable custom adapter) with
 * exclusive OPFS Workspace ownership, Durable Operations over Web Locks, and PTY.
 */
export class BrowserLinuxMachine {
  private readonly workspaceHandle: WorkspaceHandle;
  private readonly ops: OperationStore;
  private readonly storage: StorageProvider;
  private readonly engine: LinuxVmEngine;
  private readonly workspaceMount: string;
  private machineInfo: MachineInfo;
  private activeOp: ActiveLinuxOperation | null = null;
  private activeTerminal: BrowserLinuxTerminal | null = null;
  private readonly pendingWorkspaceChanges = new PendingWorkspaceChanges();
  private submissionTail: Promise<void> = Promise.resolve();
  private pendingSubmissions = 0;

  constructor(
    workspaceHandle: WorkspaceHandle,
    ops: OperationStore,
    storage: StorageProvider,
    engine: LinuxVmEngine,
    options?: BrowserLinuxMachineOptions,
  ) {
    this.workspaceHandle = workspaceHandle;
    this.ops = ops;
    this.storage = storage;
    this.engine = engine;
    this.workspaceMount = options?.workspaceMount ?? '/workspace';
    this.machineInfo = {
      id: `browser-linux-${randomHex(16)}`,
      backend: 'browser-linux',
      state: 'running',
      workspace: workspaceHandle.id,
      generation: randomHex(16),
      image: options?.imageId,
      terminal: true,
      browser: false,
      desktop: false,
    };
  }

  private ensureRunning(): void {
    if (this.machineInfo.state !== 'running') {
      throw new GamError('closed', 'machine is closed');
    }
  }

  info(): MachineInfo {
    return { ...this.machineInfo };
  }

  metrics(): LinuxMetrics {
    return this.engine.metrics();
  }

  // --- Workspace File API + Explicit Guest Synchronization ---

  list(path = '.'): Promise<Entry[]> {
    this.ensureRunning();
    return this.workspaceHandle.list(path);
  }

  mkdirAll(path: string): Promise<void> {
    this.ensureRunning();
    return this.workspaceHandle.mkdirAll(path);
  }

  stat(path: string): Promise<Entry> {
    this.ensureRunning();
    return this.workspaceHandle.stat(path);
  }

  readFile(path: string): Promise<Uint8Array> {
    this.ensureRunning();
    return this.workspaceHandle.readFile(path);
  }

  writeFile(path: string, data: Uint8Array | string): Promise<number> {
    this.ensureRunning();
    this.pendingWorkspaceChanges.mark(path);
    return this.workspaceHandle.writeFile(path, data);
  }

  remove(path: string): Promise<void> {
    this.ensureRunning();
    this.pendingWorkspaceChanges.mark(path);
    return this.workspaceHandle.remove(path);
  }

  exportSnapshot(): Promise<Map<string, Uint8Array>> {
    this.ensureRunning();
    return this.workspaceHandle.exportSnapshot();
  }

  async importSnapshot(files: Iterable<[string, Uint8Array | string]>): Promise<void> {
    this.ensureRunning();
    for (const [path, data] of files) {
      this.pendingWorkspaceChanges.mark(path);
      await this.workspaceHandle.writeFile(path, data);
    }
  }

  async syncWorkspaceToGuest(): Promise<void> {
    this.ensureRunning();
    const checkpoint = this.pendingWorkspaceChanges.checkpoint();
    const snapshot = await this.workspaceHandle.exportSnapshot();
    await this.engine.syncFromWorkspace(snapshot);
    this.pendingWorkspaceChanges.acknowledge(checkpoint);
  }

  async flushWorkspaceFromGuest(): Promise<void> {
    const guestFiles = await this.engine.syncToWorkspace();
    const currentOpfs = await this.workspaceHandle.exportSnapshot();

    // Remove OPFS files deleted inside the Linux guest.
    for (const rel of currentOpfs.keys()) {
      if (!guestFiles.has(rel) && !this.pendingWorkspaceChanges.protects(rel)) {
        await this.workspaceHandle.remove(rel).catch(() => {});
      }
    }
    // Persist created/modified guest files into OPFS.
    for (const [rel, data] of guestFiles.entries()) {
      if (!this.pendingWorkspaceChanges.protects(rel)) {
        await this.workspaceHandle.writeFile(rel, data);
      }
    }
  }

  // --- Interactive PTY ---

  openTerminal(
    size: TerminalSize = { rows: 24, cols: 80 },
    options?: LinuxTerminalOptions,
  ): BrowserLinuxTerminal {
    this.ensureRunning();
    if (this.activeTerminal) {
      throw new GamError('conflict', 'an interactive terminal session is already active on this machine');
    }
    if (this.pendingSubmissions > 0 || this.activeOp) {
      throw new GamError('conflict', 'cannot open interactive terminal while a serial operation is active');
    }
    const term = new BrowserLinuxTerminal(
      this.engine,
      () => {
        if (this.activeTerminal === term) {
          this.activeTerminal = null;
        }
      },
      options,
    );
    try {
      term.resize(size);
    } catch (err) {
      void term.close();
      throw err;
    }
    this.activeTerminal = term;
    return term;
  }

  // --- Durable Operations ---

  async submitOperation(id: string, req: OperationRequest): Promise<OperationReceipt> {
    this.ensureRunning();
    // Reserve the startup gate synchronously, before any OPFS await. Concurrent
    // retries queue behind the handoff so deduplication never probes a worker
    // that has not acquired its execution lock yet.
    const previous = this.submissionTail;
    let release!: () => void;
    this.submissionTail = new Promise<void>((resolve) => { release = resolve; });
    this.pendingSubmissions++;
    try {
      await previous;
      this.ensureRunning();
      return await this.submitOperationLocked(id, req);
    } finally {
      this.pendingSubmissions--;
      release();
    }
  }

  private async submitOperationLocked(id: string, req: OperationRequest): Promise<OperationReceipt> {
    if (this.activeTerminal) {
      throw new GamError('conflict', 'close the active interactive terminal before submitting an operation');
    }

    const ctx = {
      machineId: this.machineInfo.id,
      generation: this.machineInfo.generation,
      workspace: this.machineInfo.workspace,
    };

    // Check idempotent deduplication / request mismatch before checking busy serial console,
    // and never persist an orphan `accepted` record when the console is already busy.
    const existing = await this.ops.checkExisting(ctx, id, req);
    if (existing) {
      return existing;
    }

    if (this.activeOp) {
      throw new GamError('conflict', `another operation (${this.activeOp.id}) is currently using the VM serial console`);
    }

    const reserved = await this.ops.reserve(ctx, id, req);
    if (reserved.deduplicated) {
      return reserved.receipt;
    }

    // Hold Web Lock before returning accepted (zero-race handoff invariant).
    const lock = await tryAcquireExclusiveLock(this.storage.locks, operationLockName(id));
    if (!lock) {
      throw new GamError('conflict', `operation lock ${id} is already held`);
    }

    const sentinel = randomHex(16);
    const parser = new SerialFrameParser(sentinel);
    const startedAt = new Date().toISOString();
    let resolveDone!: () => void;
    const donePromise = new Promise<void>((r) => {
      resolveDone = r;
    });

    let active: ActiveLinuxOperation | undefined;
    try {
      await this.ops.markRunning(id, reserved.workerToken, startedAt);
      const unsubscribe = this.engine.onSerialOutput((chunk) => {
        if (!active || active.cancelled || active.finished) return;
        const parsed = parser.feed(chunk);
        if (parsed) {
          active.finished = true;
          unsubscribe();
          // A storage failure leaves an honest unknown receipt once the
          // execution lock is released; do not leak an unhandled rejection.
          void this.completeOperation(active, startedAt, parsed)
            .catch(() => {})
            .finally(resolveDone);
        }
      });
      active = {
        id,
        workerToken: reserved.workerToken,
        lock,
        unsubscribe,
        cancelled: false,
        finished: false,
        cancelResolve: resolveDone,
        done: donePromise,
      };
      this.activeOp = active;

      // Hydrate OPFS workspace into guest 9pfs and dispatch framed command.
      await this.syncWorkspaceToGuest();
      if (active.cancelled) return await this.ops.query(id);
      this.ensureRunning();
      const script = buildSerialCommandScript({
        sentinel,
        command: req.command,
        stdin: req.input,
        workspaceMount: this.workspaceMount,
      });
      this.engine.sendSerial(script);
    } catch (err) {
      if (active) {
        active.finished = true;
        active.unsubscribe();
      }
      try {
        await this.ops.markTerminal(id, reserved.workerToken, {
          state: 'failed',
          started_at: startedAt,
          finished_at: new Date().toISOString(),
          exit_code: -1,
          error: err instanceof Error ? err.message : String(err),
        });
      } finally {
        if (this.activeOp === active) this.activeOp = null;
        await lock.release();
        resolveDone();
      }
    }

    return await this.ops.query(id);
  }

  private async completeOperation(
    active: ActiveLinuxOperation,
    startedAt: string,
    parsed: { stdout: Uint8Array; stderr: Uint8Array; exitCode: number },
  ): Promise<void> {
    let stdoutTruncated = false;
    let stderrTruncated = false;
    let flushErr: string | undefined;

    try {
      if (parsed.stdout.byteLength > 0) {
        const res = await this.ops.appendOutput(active.id, 'stdout', parsed.stdout, 0);
        stdoutTruncated = res.truncated || parsed.stdout.byteLength > MAX_OPERATION_OUTPUT;
      }
      if (parsed.stderr.byteLength > 0) {
        const res = await this.ops.appendOutput(active.id, 'stderr', parsed.stderr, 0);
        stderrTruncated = res.truncated || parsed.stderr.byteLength > MAX_OPERATION_OUTPUT;
      }
      await this.flushWorkspaceFromGuest();
    } catch (err) {
      flushErr = err instanceof Error ? err.message : String(err);
    } finally {
      try {
        if (!active.cancelled) {
          await this.ops.markTerminal(active.id, active.workerToken, {
            state: flushErr === undefined && parsed.exitCode === 0 ? 'succeeded' : 'failed',
            started_at: startedAt,
            finished_at: new Date().toISOString(),
            exit_code: flushErr === undefined ? parsed.exitCode : -1,
            error: flushErr,
            stdout_truncated: stdoutTruncated,
            stderr_truncated: stderrTruncated,
          });
        }
      } finally {
        if (this.activeOp === active) this.activeOp = null;
        await active.lock.release();
      }
    }
  }

  queryOperation(id: string): Promise<OperationReceipt> {
    return this.ops.query(id);
  }

  async cancelOperation(id: string): Promise<OperationReceipt> {
    const active = this.activeOp;
    if (!active || active.id !== id || active.finished) {
      return await this.ops.query(id);
    }

    // Claim cancellation before awaiting storage, so serial completion cannot
    // start a competing workspace flush while cancellation releases its lock.
    active.cancelled = true;
    active.finished = true;
    let interrupted = false;
    const terminate = async (): Promise<void> => {
      try {
        if (!interrupted) {
          interrupted = true;
          active.unsubscribe();
          this.engine.interrupt();
        }
      } finally {
        await active.lock.release();
      }
    };
    try {
      return await this.ops.cancelWithLock(
        id,
        active.workerToken,
        terminate,
        {
          finished_at: new Date().toISOString(),
          exit_code: -1,
          signal: 'SIGINT',
        },
      );
    } finally {
      // Storage can fail before cancelWithLock invokes terminate. Never leave
      // the serial console or close() waiting on an abandoned live operation.
      try {
        await terminate();
      } finally {
        if (this.activeOp === active) this.activeOp = null;
        active.cancelResolve();
      }
    }
  }

  readOutput(
    id: string,
    stream: OutputStreamName,
    offset = 0,
    limit = DEFAULT_OUTPUT_CHUNK,
  ): Promise<OutputChunk> {
    return this.ops.readOutput(id, stream, offset, limit);
  }

  streamEvents(
    id: string,
    stdoutOffset = 0,
    stderrOffset = 0,
    options?: { pollIntervalMs?: number; signal?: AbortSignal },
  ): AsyncGenerator<OutputEvent> {
    return this.ops.streamEvents(id, stdoutOffset, stderrOffset, options);
  }

  async run(
    req: OperationRequest,
    options?: { signal?: AbortSignal },
  ): Promise<{ result: ProcessResult; stdout: Uint8Array; stderr: Uint8Array; receipt: OperationReceipt }> {
    const id = `linux-run-${randomHex(12)}`;
    await this.submitOperation(id, req);

    const onAbort = () => {
      void this.cancelOperation(id);
    };
    options?.signal?.addEventListener('abort', onAbort, { once: true });

    const outParts: Uint8Array[] = [];
    const errParts: Uint8Array[] = [];
    let finalReceipt: OperationReceipt | undefined;

    try {
      for await (const ev of this.streamEvents(id, 0, 0, { pollIntervalMs: 15 })) {
        if (ev.stream === 'stdout' && ev.chunk) outParts.push(ev.chunk.data);
        if (ev.stream === 'stderr' && ev.chunk) errParts.push(ev.chunk.data);
        if (ev.receipt) finalReceipt = ev.receipt;
      }
    } finally {
      options?.signal?.removeEventListener('abort', onAbort);
    }

    const receipt = finalReceipt ?? (await this.queryOperation(id));
    const merge = (parts: Uint8Array[]): Uint8Array => {
      const len = parts.reduce((acc, p) => acc + p.byteLength, 0);
      const out = new Uint8Array(len);
      let off = 0;
      for (const p of parts) {
        out.set(p, off);
        off += p.byteLength;
      }
      return out;
    };

    return {
      result: {
        started_at: receipt.started_at ?? receipt.accepted_at,
        finished_at: receipt.finished_at ?? new Date().toISOString(),
        exit_code: receipt.exit_code ?? -1,
        signal: receipt.signal,
        cancelled: receipt.state === 'cancelled',
      },
      stdout: merge(outParts),
      stderr: merge(errParts),
      receipt,
    };
  }

  async close(): Promise<void> {
    if (this.machineInfo.state === 'stopped') {
      return;
    }
    this.machineInfo = { ...this.machineInfo, state: 'stopped' };
    // Let in-flight startup unwind before cancellation/destruction; queued
    // submissions recheck the stopped state and cannot dispatch new commands.
    await this.submissionTail;

    if (this.activeTerminal) {
      await this.activeTerminal.close();
      this.activeTerminal = null;
    }

    const active = this.activeOp;
    if (active) {
      if (!active.finished) await this.cancelOperation(active.id).catch(() => {});
      await active.done;
    }

    // Flush any pending guest workspace writes back to OPFS before tearing down the VM.
    try {
      await this.flushWorkspaceFromGuest();
    } catch {
      // Best-effort flush during shutdown if engine already exited.
    }

    await this.engine.destroy();
    await this.workspaceHandle.close();
  }
}

export function isLinuxTerminalReceipt(receipt: OperationReceipt): boolean {
  return isTerminalReceipt(receipt);
}

export { MAX_OUTPUT_CHUNK };
