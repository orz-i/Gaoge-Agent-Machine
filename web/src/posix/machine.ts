import type { BundleCache, BundleSpec } from '../bundle-cache.js';
import { GamError } from '../errors.js';
import {
  isLockHeld,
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
  type Command,
  type Entry,
  type MachineInfo,
  type OperationReceipt,
  type OperationRequest,
  type OutputChunk,
  type OutputEvent,
  type OutputStreamName,
  type ProcessResult,
  type TerminalSize,
} from '../types.js';
import { PendingWorkspaceChanges, workspaceIoLockName, type WorkspaceHandle } from '../workspace.js';
import type { PosixProcessHandle, PosixRuntimeAdapter } from './adapter.js';
import { BuiltInPosixAdapter } from './builtin-adapter.js';
import { BrowserPosixTerminal } from './terminal.js';
import type { PosixWorkerExecuteMessage, PosixWorkerOutgoingMessage } from './worker-entry.js';

export interface BrowserPosixMachineOptions {
  /** Allowlisted WASI P1 modules available inside POSIX pipelines & interactive shell. */
  modules?: Record<string, BundleSpec>;
  maxMemoryPages?: number;
  quickJsMemoryLimitBytes?: number;
  /** Use Dedicated Web Worker isolation for BuiltInPosixAdapter durable operations (default: true in browsers). */
  useWorker?: boolean;
  workerFactory?: () => Worker;
}

interface ActivePosixWorker {
  kind: 'worker';
  worker: Worker;
  workerToken: string;
  stdoutChunks: Uint8Array[];
  stderrChunks: Uint8Array[];
  stdoutBytes: number;
  stderrBytes: number;
  stdoutTruncated: boolean;
  stderrTruncated: boolean;
  finished: boolean;
}

interface ActivePosixProc {
  kind: 'adapter';
  proc: PosixProcessHandle;
  workerToken: string;
  lock: LockLease;
  ioLease: LockLease;
  cancelled: boolean;
  finished: boolean;
}

type ActivePosixOp = ActivePosixWorker | ActivePosixProc;

function defaultPosixWorkerFactory(): Worker {
  return new Worker(new URL('./worker-entry.js', import.meta.url), { type: 'module' });
}

function concatSlice(chunks: Uint8Array[], total: number, offset: number, limit: number): Uint8Array {
  const start = Math.min(offset, total);
  const end = Math.min(start + limit, total);
  const out = new Uint8Array(Math.max(0, end - start));
  let cur = 0;
  let dstOff = 0;
  for (const c of chunks) {
    const cEnd = cur + c.byteLength;
    if (cEnd > start && cur < end) {
      const s = Math.max(0, start - cur);
      const e = Math.min(c.byteLength, end - cur);
      out.set(c.subarray(s, e), dstOff);
      dstOff += e - s;
    }
    cur = cEnd;
    if (cur >= end) break;
  }
  return out;
}

/**
 * Tier 2 (`browser-posix`) GAM Machine offering lightweight POSIX shell pipelines,
 * interactive PTY (`terminal: true`), pluggable runtime adapters (`BuiltInPosixAdapter`,
 * `WasmerPosixAdapter`, `WebContainerPosixAdapter`), exclusive OPFS Workspace locking,
 * and Durable Operations with Web Locks liveness.
 */
export class BrowserPosixMachine {
  private readonly workspaceHandle: WorkspaceHandle;
  private readonly ops: OperationStore;
  private readonly bundles: BundleCache;
  private readonly storage: StorageProvider;
  private readonly adapter: PosixRuntimeAdapter;
  private readonly moduleSpecs: Record<string, BundleSpec>;
  private readonly maxMemoryPages: number;
  private readonly quickJsMemoryLimitBytes: number;
  private readonly useWorker: boolean;
  private readonly workerFactory: () => Worker;
  private readonly activeOps = new Map<string, ActivePosixOp>();
  private readonly activeTerminals = new Set<BrowserPosixTerminal>();
  private readonly pendingWorkspaceChanges = new PendingWorkspaceChanges();
  private machineInfo: MachineInfo;

  constructor(
    workspaceHandle: WorkspaceHandle,
    ops: OperationStore,
    bundles: BundleCache,
    storage: StorageProvider,
    adapter: PosixRuntimeAdapter,
    options?: BrowserPosixMachineOptions,
  ) {
    this.workspaceHandle = workspaceHandle;
    this.ops = ops;
    this.bundles = bundles;
    this.storage = storage;
    this.adapter = adapter;
    this.moduleSpecs = { ...(options?.modules ?? {}) };
    this.maxMemoryPages = options?.maxMemoryPages ?? 2048;
    this.quickJsMemoryLimitBytes = options?.quickJsMemoryLimitBytes ?? 64 * 1024 * 1024;
    this.useWorker =
      options?.useWorker ??
      (adapter.kind === 'builtin-posix' && typeof Worker !== 'undefined');
    this.workerFactory = options?.workerFactory ?? defaultPosixWorkerFactory;
    this.machineInfo = {
      id: `browser-posix-${randomHex(16)}`,
      backend: 'browser-posix',
      state: 'running',
      workspace: workspaceHandle.id,
      generation: randomHex(16),
      image: adapter.kind,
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

  private async withWorkspaceIoGuard<T>(fn: () => Promise<T>): Promise<T> {
    const lease = await tryAcquireExclusiveLock(
      this.storage.locks,
      workspaceIoLockName(this.machineInfo.workspace),
    );
    if (!lease) {
      throw new GamError(
        'conflict',
        `workspace ${this.machineInfo.workspace} is currently busy with an active operation or terminal`,
      );
    }
    try {
      return await fn();
    } finally {
      await lease.release();
    }
  }

  private async waitForLockRelease(name: string, timeoutMs = 5000): Promise<void> {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      const held = await isLockHeld(this.storage.locks, name);
      if (!held) return;
      await new Promise<void>((r) => setTimeout(r, 10));
    }
  }

  // --- Workspace File API & Adapter Sync ---

  list(path = '.'): Promise<Entry[]> {
    this.ensureRunning();
    return this.workspaceHandle.list(path);
  }

  mkdirAll(path: string): Promise<void> {
    this.ensureRunning();
    return this.withWorkspaceIoGuard(() => this.workspaceHandle.mkdirAll(path));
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
    return this.withWorkspaceIoGuard(() => {
      this.pendingWorkspaceChanges.mark(path);
      return this.workspaceHandle.writeFile(path, data);
    });
  }

  remove(path: string): Promise<void> {
    this.ensureRunning();
    return this.withWorkspaceIoGuard(() => {
      this.pendingWorkspaceChanges.mark(path);
      return this.workspaceHandle.remove(path);
    });
  }

  exportSnapshot(): Promise<Map<string, Uint8Array>> {
    this.ensureRunning();
    return this.workspaceHandle.exportSnapshot();
  }

  importSnapshot(files: Iterable<[string, Uint8Array | string]>): Promise<void> {
    this.ensureRunning();
    return this.withWorkspaceIoGuard(async () => {
      for (const [path, data] of files) {
        this.pendingWorkspaceChanges.mark(path);
        await this.workspaceHandle.writeFile(path, data);
      }
    });
  }

  async syncWorkspaceToRuntime(): Promise<void> {
    this.ensureRunning();
    const checkpoint = this.pendingWorkspaceChanges.checkpoint();
    const snapshot = await this.workspaceHandle.exportSnapshot();
    await this.adapter.syncFromWorkspace(snapshot);
    this.pendingWorkspaceChanges.acknowledge(checkpoint);
  }

  async flushWorkspaceFromRuntime(): Promise<void> {
    const runtimeFiles = await this.adapter.syncToWorkspace();
    const currentOpfs = await this.workspaceHandle.exportSnapshot();
    for (const rel of currentOpfs.keys()) {
      if (!runtimeFiles.has(rel) && !this.pendingWorkspaceChanges.protects(rel)) {
        await this.workspaceHandle.remove(rel).catch(() => {});
      }
    }
    for (const [rel, data] of runtimeFiles.entries()) {
      if (!this.pendingWorkspaceChanges.protects(rel)) {
        await this.workspaceHandle.writeFile(rel, data);
      }
    }
  }

  private async resolveWasiModules(): Promise<Record<string, Uint8Array>> {
    const resolved: Record<string, Uint8Array> = {};
    for (const [name, spec] of Object.entries(this.moduleSpecs)) {
      const b = await this.bundles.resolve(spec);
      resolved[name] = b.bytes;
    }
    if (this.adapter instanceof BuiltInPosixAdapter) {
      this.adapter.setWasiModules(resolved);
    }
    return resolved;
  }

  // --- Interactive PTY ---

  async openTerminal(
    command: Command = { args: ['/bin/sh'] },
    size: TerminalSize = { rows: 24, cols: 80 },
  ): Promise<BrowserPosixTerminal> {
    this.ensureRunning();
    if (
      !Number.isInteger(size.rows) ||
      !Number.isInteger(size.cols) ||
      size.rows <= 0 ||
      size.cols <= 0
    ) {
      throw new GamError('invalid_path', 'terminal rows and cols must be positive integers');
    }

    const ioLease = await tryAcquireExclusiveLock(
      this.storage.locks,
      workspaceIoLockName(this.machineInfo.workspace),
    );
    if (!ioLease) {
      throw new GamError(
        'conflict',
        `workspace ${this.machineInfo.workspace} is currently busy with an active operation or terminal`,
      );
    }

    try {
      await this.resolveWasiModules();
      await this.syncWorkspaceToRuntime();

      let terminal!: BrowserPosixTerminal;
      const proc = await this.adapter.spawn({
        command,
        terminal: size,
        onOutput: (_stream, chunk) => {
          terminal?.emitOutput(chunk);
        },
      });

      terminal = new BrowserPosixTerminal(proc, async () => {
        this.activeTerminals.delete(terminal);
        try {
          // Machine.close() marks the machine stopped before closing terminals,
          // but their adapter is still alive and must persist its final edits.
          await this.flushWorkspaceFromRuntime().catch(() => {});
        } finally {
          await ioLease.release();
        }
      });
      this.activeTerminals.add(terminal);
      return terminal;
    } catch (err) {
      await ioLease.release();
      throw err;
    }
  }

  // --- Durable Operations ---

  async submitOperation(id: string, req: OperationRequest): Promise<OperationReceipt> {
    this.ensureRunning();
    const wasiModules = await this.resolveWasiModules();
    const ctx = {
      machineId: this.machineInfo.id,
      generation: this.machineInfo.generation,
      workspace: this.machineInfo.workspace,
    };

    if (this.useWorker) {
      const reserved = await this.ops.reserve(ctx, id, req);
      if (reserved.deduplicated) {
        return reserved.receipt;
      }
      return await this.submitInWorker(id, reserved.workerToken, wasiModules);
    }

    // In-thread adapter mode: check deduplication before acquiring workspace IO lock
    // so conflicting concurrent submissions never leave orphan accepted receipts.
    const existing = await this.ops.checkExisting(ctx, id, req);
    if (existing) {
      return existing;
    }
    const ioLease = await tryAcquireExclusiveLock(
      this.storage.locks,
      workspaceIoLockName(this.machineInfo.workspace),
    );
    if (!ioLease) {
      throw new GamError(
        'conflict',
        `workspace ${this.machineInfo.workspace} is currently busy with an active operation or terminal`,
      );
    }
    try {
      const reserved = await this.ops.reserve(ctx, id, req);
      if (reserved.deduplicated) {
        await ioLease.release();
        return reserved.receipt;
      }
      return await this.submitInAdapter(id, reserved.workerToken, req, ioLease);
    } catch (err) {
      await ioLease.release();
      throw err;
    }
  }

  private async submitInWorker(
    id: string,
    workerToken: string,
    wasiModules: Record<string, Uint8Array>,
  ): Promise<OperationReceipt> {
    const worker = this.workerFactory();
    const active: ActivePosixWorker = {
      kind: 'worker',
      worker,
      workerToken,
      stdoutChunks: [],
      stderrChunks: [],
      stdoutBytes: 0,
      stderrBytes: 0,
      stdoutTruncated: false,
      stderrTruncated: false,
      finished: false,
    };
    this.activeOps.set(id, active);

    await new Promise<void>((resolve, reject) => {
      let handedOff = false;
      const timer = setTimeout(() => {
        if (!handedOff) {
          handedOff = true;
          worker.terminate();
          active.finished = true;
          this.activeOps.delete(id);
          reject(new GamError('outcome_unknown', `POSIX worker handoff timed out for operation ${id}`));
        }
      }, 15_000);

      worker.onmessage = (ev: MessageEvent<PosixWorkerOutgoingMessage>) => {
        const msg = ev.data;
        if (!msg) return;
        if (msg.type === 'lock-acquired') {
          if (!handedOff) {
            handedOff = true;
            clearTimeout(timer);
            resolve();
          }
          return;
        }
        if (msg.type === 'lock-failed') {
          if (!handedOff) {
            handedOff = true;
            clearTimeout(timer);
            worker.terminate();
            active.finished = true;
            this.activeOps.delete(id);
            reject(new GamError('conflict', msg.message));
          }
          return;
        }
        if (msg.type === 'output') {
          if (msg.stream === 'stdout') {
            if (active.stdoutBytes < MAX_OPERATION_OUTPUT) {
              const rem = MAX_OPERATION_OUTPUT - active.stdoutBytes;
              const slice = msg.data.byteLength > rem ? msg.data.subarray(0, rem) : msg.data;
              active.stdoutChunks.push(slice);
              active.stdoutBytes += slice.byteLength;
              if (msg.data.byteLength > rem) active.stdoutTruncated = true;
            } else {
              active.stdoutTruncated = true;
            }
          } else {
            if (active.stderrBytes < MAX_OPERATION_OUTPUT) {
              const rem = MAX_OPERATION_OUTPUT - active.stderrBytes;
              const slice = msg.data.byteLength > rem ? msg.data.subarray(0, rem) : msg.data;
              active.stderrChunks.push(slice);
              active.stderrBytes += slice.byteLength;
              if (msg.data.byteLength > rem) active.stderrTruncated = true;
            } else {
              active.stderrTruncated = true;
            }
          }
          return;
        }
        if (msg.type === 'done' || msg.type === 'error') {
          active.finished = true;
          worker.terminate();
          this.activeOps.delete(id);
          if (!handedOff) {
            handedOff = true;
            clearTimeout(timer);
            if (msg.type === 'error') reject(new GamError('internal', msg.message));
            else resolve();
          }
        }
      };

      worker.onerror = (err) => {
        active.finished = true;
        worker.terminate();
        this.activeOps.delete(id);
        if (!handedOff) {
          handedOff = true;
          clearTimeout(timer);
          reject(new GamError('internal', err.message || 'POSIX worker failed'));
        }
      };

      const payload: PosixWorkerExecuteMessage = {
        type: 'execute',
        operationId: id,
        workerToken,
        workspaceId: this.machineInfo.workspace,
        wasiModules,
        maxMemoryPages: this.maxMemoryPages,
        quickJsMemoryLimitBytes: this.quickJsMemoryLimitBytes,
      };
      worker.postMessage(payload);
    });

    return await this.ops.query(id);
  }

  private async submitInAdapter(
    id: string,
    workerToken: string,
    req: OperationRequest,
    ioLease: LockLease,
  ): Promise<OperationReceipt> {
    const lock = await tryAcquireExclusiveLock(this.storage.locks, operationLockName(id));
    if (!lock) {
      await ioLease.release();
      throw new GamError('conflict', `operation lock ${id} is already held`);
    }

    const startedAt = new Date().toISOString();
    let proc: PosixProcessHandle;
    try {
      await this.ops.markRunning(id, workerToken, startedAt);
      await this.syncWorkspaceToRuntime();
      proc = await this.adapter.spawn({
        command: req.command,
        stdin: req.input,
      });
    } catch (err) {
      // No supervisor owns this operation yet. Persist failure before releasing
      // its liveness lock; the caller releases the workspace IO lease on error.
      try {
        await this.ops.markTerminal(id, workerToken, {
          state: 'failed',
          started_at: startedAt,
          finished_at: new Date().toISOString(),
          exit_code: -1,
          error: err instanceof Error ? err.message : String(err),
        });
      } finally {
        await lock.release();
      }
      throw err;
    }
    const active: ActivePosixProc = {
      kind: 'adapter',
      proc,
      workerToken,
      lock,
      ioLease,
      cancelled: false,
      finished: false,
    };
    this.activeOps.set(id, active);

    void (async () => {
      try {
        const res = await proc.exited;
        if (active.cancelled) return;
        let stdoutTruncated = Boolean(res.stdoutTruncated);
        let stderrTruncated = Boolean(res.stderrTruncated);
        if (res.stdout.byteLength > 0) {
          const outRes = await this.ops.appendOutput(id, 'stdout', res.stdout, 0);
          stdoutTruncated = stdoutTruncated || outRes.truncated;
        }
        if (res.stderr.byteLength > 0) {
          const errRes = await this.ops.appendOutput(id, 'stderr', res.stderr, 0);
          stderrTruncated = stderrTruncated || errRes.truncated;
        }
        await this.flushWorkspaceFromRuntime();
        await this.ops.markTerminal(id, workerToken, {
          state: res.cancelled ? 'cancelled' : res.exitCode === 0 ? 'succeeded' : 'failed',
          started_at: startedAt,
          finished_at: new Date().toISOString(),
          exit_code: res.exitCode,
          stdout_truncated: stdoutTruncated,
          stderr_truncated: stderrTruncated,
        });
      } catch (err) {
        if (!active.cancelled) {
          await this.ops.markTerminal(id, workerToken, {
            state: 'failed',
            started_at: startedAt,
            finished_at: new Date().toISOString(),
            exit_code: -1,
            error: err instanceof Error ? err.message : String(err),
          });
        }
      } finally {
        active.finished = true;
        this.activeOps.delete(id);
        await lock.release();
        await ioLease.release();
      }
    })();

    return await this.ops.query(id);
  }

  queryOperation(id: string): Promise<OperationReceipt> {
    return this.ops.query(id);
  }

  async cancelOperation(id: string): Promise<OperationReceipt> {
    const active = this.activeOps.get(id);
    if (!active || active.finished) {
      return await this.ops.query(id);
    }

    if (active.kind === 'worker') {
      return await this.ops.cancelWithLock(
        id,
        active.workerToken,
        async () => {
          active.finished = true;
          this.activeOps.delete(id);
          active.worker.terminate();
          await this.waitForLockRelease(operationLockName(id), 5000);
        },
        {
          finished_at: new Date().toISOString(),
          exit_code: -1,
          signal: 'WORKER_TERMINATE',
          stdout_truncated: active.stdoutTruncated,
          stderr_truncated: active.stderrTruncated,
        },
      );
    }

    return await this.ops.cancelWithLock(
      id,
      active.workerToken,
      async () => {
        active.cancelled = true;
        active.finished = true;
        this.activeOps.delete(id);
        active.proc.kill();
        await active.lock.release();
        await active.ioLease.release();
      },
      {
        finished_at: new Date().toISOString(),
        exit_code: -1,
        signal: 'SIGKILL',
      },
    );
  }

  async readOutput(
    id: string,
    stream: OutputStreamName,
    offset = 0,
    limit = DEFAULT_OUTPUT_CHUNK,
  ): Promise<OutputChunk> {
    const active = this.activeOps.get(id);
    if (active && active.kind === 'worker' && !active.finished) {
      const clamped = Math.min(Math.max(1, Math.floor(limit)), MAX_OUTPUT_CHUNK);
      const chunks = stream === 'stdout' ? active.stdoutChunks : active.stderrChunks;
      const total = stream === 'stdout' ? active.stdoutBytes : active.stderrBytes;
      const data = concatSlice(chunks, total, offset, clamped);
      return {
        data,
        next_offset: Math.min(offset, total) + data.byteLength,
        complete: false,
      };
    }
    return await this.ops.readOutput(id, stream, offset, limit);
  }

  async *streamEvents(
    id: string,
    stdoutOffset = 0,
    stderrOffset = 0,
    options?: { pollIntervalMs?: number; signal?: AbortSignal },
  ): AsyncGenerator<OutputEvent> {
    const pollMs = options?.pollIntervalMs ?? 20;
    let outOff = stdoutOffset;
    let errOff = stderrOffset;

    while (true) {
      if (options?.signal?.aborted) return;
      let emitted = false;
      const outChunk = await this.readOutput(id, 'stdout', outOff, DEFAULT_OUTPUT_CHUNK);
      if (outChunk.data.byteLength > 0) {
        outOff = outChunk.next_offset;
        emitted = true;
        yield { stream: 'stdout', chunk: outChunk };
      }
      const errChunk = await this.readOutput(id, 'stderr', errOff, DEFAULT_OUTPUT_CHUNK);
      if (errChunk.data.byteLength > 0) {
        errOff = errChunk.next_offset;
        emitted = true;
        yield { stream: 'stderr', chunk: errChunk };
      }

      const receipt = await this.queryOperation(id);
      if (
        (isTerminalReceipt(receipt) || receipt.state === 'unknown') &&
        outChunk.complete &&
        errChunk.complete
      ) {
        const finalOut = await this.readOutput(id, 'stdout', outOff, MAX_OUTPUT_CHUNK);
        if (finalOut.data.byteLength > 0) yield { stream: 'stdout', chunk: finalOut };
        const finalErr = await this.readOutput(id, 'stderr', errOff, MAX_OUTPUT_CHUNK);
        if (finalErr.data.byteLength > 0) yield { stream: 'stderr', chunk: finalErr };
        yield { receipt };
        return;
      }

      if (!emitted) {
        await new Promise<void>((r) => setTimeout(r, pollMs));
      }
    }
  }

  async run(
    req: OperationRequest,
    options?: { signal?: AbortSignal },
  ): Promise<{ result: ProcessResult; stdout: Uint8Array; stderr: Uint8Array; receipt: OperationReceipt }> {
    const id = `posix-run-${randomHex(12)}`;
    await this.submitOperation(id, req);

    const onAbort = () => {
      void this.cancelOperation(id);
    };
    options?.signal?.addEventListener('abort', onAbort, { once: true });

    const outParts: Uint8Array[] = [];
    const errParts: Uint8Array[] = [];
    let finalReceipt: OperationReceipt | undefined;

    try {
      for await (const ev of this.streamEvents(id, 0, 0)) {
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
    if (this.machineInfo.state === 'stopped') return;
    this.machineInfo = { ...this.machineInfo, state: 'stopped' };

    for (const term of [...this.activeTerminals]) {
      await term.close();
    }
    this.activeTerminals.clear();

    for (const id of [...this.activeOps.keys()]) {
      await this.cancelOperation(id).catch(() => {});
    }

    await this.waitForLockRelease(workspaceIoLockName(this.machineInfo.workspace), 5000);

    if (!this.useWorker) {
      await this.flushWorkspaceFromRuntime().catch(() => {});
    }
    await this.adapter.destroy();
    await this.workspaceHandle.close();
  }
}
