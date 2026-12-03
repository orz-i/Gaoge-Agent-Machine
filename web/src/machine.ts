import { BundleCache, type BundleSpec } from './bundle-cache.js';
import { probeCapabilities } from './capabilities.js';
import { GamError } from './errors.js';
import type { LinuxVmEngine } from './linux/engine.js';
import { LinuxImageCache } from './linux/image-cache.js';
import { BrowserLinuxMachine } from './linux/machine.js';
import { V86LinuxEngine, type V86EngineConfig } from './linux/v86-engine.js';
import type { PosixRuntimeAdapter } from './posix/adapter.js';
import { BuiltInPosixAdapter } from './posix/builtin-adapter.js';
import { BrowserPosixMachine } from './posix/machine.js';
import {
  createBrowserStorageProvider,
  isLockHeld,
  randomHex,
  tryAcquireExclusiveLock,
  type StorageProvider,
} from './opfs.js';
import { operationLockName, OperationStore } from './operations.js';
import {
  DEFAULT_OUTPUT_CHUNK,
  isTerminalReceipt,
  MAX_OPERATION_OUTPUT,
  MAX_OUTPUT_CHUNK,
  type BrowserCapabilities,
  type Command,
  type Entry,
  type LinuxImageManifest,
  type MachineBackendKind,
  type MachineInfo,
  type OperationReceipt,
  type OperationRequest,
  type OutputChunk,
  type OutputEvent,
  type OutputStreamName,
  type ProcessResult,
} from './types.js';
import type { WorkerExecuteMessage, WorkerOutgoingMessage, WorkerRunnerKind } from './wasi/worker-entry.js';
import { WorkspaceHandle, workspaceIoLockName, WorkspaceManager } from './workspace.js';

export interface CreateBrowserMachineConfig {
  backend: MachineBackendKind;
  workspace: string;
  /** Allowlisted WASI Preview 1 modules keyed by command name (argv[0]). */
  modules?: Record<string, BundleSpec>;
  /** Optional explicit Pyodide index URL for `python` commands. */
  pyodideIndexURL?: string;
  /** Maximum WebAssembly linear memory pages (64 KiB/page). Default: 2048 (128 MiB). */
  maxMemoryPages?: number;
  /** QuickJS runtime memory cap in bytes. Default: 64 MiB. */
  quickJsMemoryLimitBytes?: number;
  /** Optional custom Worker factory (primarily for tests/bundlers). */
  workerFactory?: () => Worker;
}

interface ActiveWorker {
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

function defaultWorkerFactory(): Worker {
  return new Worker(new URL('./wasi/worker-entry.js', import.meta.url), { type: 'module' });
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

export class BrowserWasiMachine {
  private readonly workspaceHandle: WorkspaceHandle;
  private readonly ops: OperationStore;
  private readonly bundles: BundleCache;
  private readonly storage: StorageProvider;
  private readonly modules: Record<string, BundleSpec>;
  private readonly pyodideIndexURL?: string;
  private readonly maxMemoryPages: number;
  private readonly quickJsMemoryLimitBytes: number;
  private readonly workerFactory: () => Worker;
  private readonly activeWorkers = new Map<string, ActiveWorker>();
  private machineInfo: MachineInfo;

  constructor(
    workspaceHandle: WorkspaceHandle,
    ops: OperationStore,
    bundles: BundleCache,
    storage: StorageProvider,
    config: CreateBrowserMachineConfig,
  ) {
    this.workspaceHandle = workspaceHandle;
    this.ops = ops;
    this.bundles = bundles;
    this.storage = storage;
    this.modules = { ...(config.modules ?? {}) };
    this.pyodideIndexURL = config.pyodideIndexURL;
    this.maxMemoryPages = config.maxMemoryPages ?? 2048;
    this.quickJsMemoryLimitBytes = config.quickJsMemoryLimitBytes ?? 64 * 1024 * 1024;
    this.workerFactory = config.workerFactory ?? defaultWorkerFactory;
    this.machineInfo = {
      id: `browser-wasi-${randomHex(16)}`,
      backend: 'browser-wasi',
      state: 'running',
      workspace: workspaceHandle.id,
      generation: randomHex(16),
      terminal: false,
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
        `workspace ${this.machineInfo.workspace} is currently busy with an active operation`,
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
      await new Promise<void>((resolve) => setTimeout(resolve, 10));
    }
  }

  // --- Workspace File API ---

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
    return this.withWorkspaceIoGuard(() => this.workspaceHandle.writeFile(path, data));
  }

  remove(path: string): Promise<void> {
    this.ensureRunning();
    return this.withWorkspaceIoGuard(() => this.workspaceHandle.remove(path));
  }

  exportSnapshot(): Promise<Map<string, Uint8Array>> {
    this.ensureRunning();
    return this.workspaceHandle.exportSnapshot();
  }

  importSnapshot(files: Iterable<[string, Uint8Array | string]>): Promise<void> {
    this.ensureRunning();
    return this.withWorkspaceIoGuard(() => this.workspaceHandle.importSnapshot(files));
  }

  // --- Durable Operation API ---

  private async resolveRunner(
    cmd: Command,
  ): Promise<{ runner: WorkerRunnerKind; wasmBytes?: Uint8Array }> {
    const argv0 = cmd.args[0] ?? '';
    if (argv0 === 'quickjs') {
      return { runner: 'quickjs' };
    }
    if (argv0 === 'python') {
      if (!this.pyodideIndexURL) {
        throw new GamError(
          'unsupported_capability',
          'python runtime requires explicit pyodideIndexURL configuration',
        );
      }
      return { runner: 'python' };
    }
    const spec = this.modules[argv0];
    if (!spec) {
      throw new GamError(
        'denied',
        `command "${argv0}" is not in the allowlisted WASI module registry`,
      );
    }
    const resolved = await this.bundles.resolve(spec);
    return { runner: 'wasi', wasmBytes: resolved.bytes };
  }

  async submitOperation(id: string, req: OperationRequest): Promise<OperationReceipt> {
    this.ensureRunning();
    const resolved = await this.resolveRunner(req.command);

    const reserved = await this.ops.reserve(
      {
        machineId: this.machineInfo.id,
        generation: this.machineInfo.generation,
        workspace: this.machineInfo.workspace,
      },
      id,
      req,
    );
    if (reserved.deduplicated) {
      return reserved.receipt;
    }

    const worker = this.workerFactory();
    const active: ActiveWorker = {
      worker,
      workerToken: reserved.workerToken,
      stdoutChunks: [],
      stderrChunks: [],
      stdoutBytes: 0,
      stderrBytes: 0,
      stdoutTruncated: false,
      stderrTruncated: false,
      finished: false,
    };
    this.activeWorkers.set(id, active);

    // Wait for the worker to acquire the Web Lock before returning `accepted`,
    // matching GAM's handoff invariant so an immediate Query never sees a false unknown.
    await new Promise<void>((resolve, reject) => {
      let handedOff = false;
      const timer = setTimeout(() => {
        if (!handedOff) {
          handedOff = true;
          worker.terminate();
          active.finished = true;
          this.activeWorkers.delete(id);
          reject(new GamError('outcome_unknown', `worker handoff timed out for operation ${id}`));
        }
      }, 15_000);

      worker.onmessage = (ev: MessageEvent<WorkerOutgoingMessage>) => {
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
            this.activeWorkers.delete(id);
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
          this.activeWorkers.delete(id);
          if (!handedOff) {
            handedOff = true;
            clearTimeout(timer);
            if (msg.type === 'error') {
              reject(new GamError('internal', msg.message));
            } else {
              resolve();
            }
          }
        }
      };

      worker.onerror = (err) => {
        active.finished = true;
        worker.terminate();
        this.activeWorkers.delete(id);
        if (!handedOff) {
          handedOff = true;
          clearTimeout(timer);
          reject(new GamError('internal', err.message || 'dedicated worker failed'));
        }
      };

      const payload: WorkerExecuteMessage = {
        type: 'execute',
        operationId: id,
        workerToken: reserved.workerToken,
        workspaceId: this.machineInfo.workspace,
        runner: resolved.runner,
        wasmBytes: resolved.wasmBytes,
        pyodideIndexURL: this.pyodideIndexURL,
        maxMemoryPages: this.maxMemoryPages,
        quickJsMemoryLimitBytes: this.quickJsMemoryLimitBytes,
      };
      worker.postMessage(payload);
    });

    return await this.ops.query(id);
  }

  queryOperation(id: string): Promise<OperationReceipt> {
    return this.ops.query(id);
  }

  async cancelOperation(id: string): Promise<OperationReceipt> {
    const active = this.activeWorkers.get(id);
    if (!active) {
      return await this.ops.query(id);
    }

    // Hold per-operation state lock across worker termination, Web Lock release,
    // and receipt persistence so concurrent query()/streamEvents() cannot write `unknown`.
    return await this.ops.cancelWithLock(
      id,
      active.workerToken,
      async () => {
        active.worker.terminate();
        active.finished = true;
        this.activeWorkers.delete(id);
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

  async readOutput(
    id: string,
    stream: OutputStreamName,
    offset = 0,
    limit = DEFAULT_OUTPUT_CHUNK,
  ): Promise<OutputChunk> {
    const active = this.activeWorkers.get(id);
    if (active && !active.finished) {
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
        if (finalOut.data.byteLength > 0) {
          yield { stream: 'stdout', chunk: finalOut };
        }
        const finalErr = await this.readOutput(id, 'stderr', errOff, MAX_OUTPUT_CHUNK);
        if (finalErr.data.byteLength > 0) {
          yield { stream: 'stderr', chunk: finalErr };
        }
        yield { receipt };
        return;
      }

      if (!emitted) {
        await new Promise<void>((resolve) => setTimeout(resolve, pollMs));
      }
    }
  }

  /**
   * Convenience helper running a command to completion via a fresh durable operation.
   */
  async run(
    req: OperationRequest,
    options?: { signal?: AbortSignal },
  ): Promise<{ result: ProcessResult; stdout: Uint8Array; stderr: Uint8Array; receipt: OperationReceipt }> {
    const id = `run-${randomHex(12)}`;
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
    if (this.machineInfo.state === 'stopped') {
      return;
    }
    this.machineInfo = { ...this.machineInfo, state: 'stopped' };
    for (const id of [...this.activeWorkers.keys()]) {
      await this.cancelOperation(id).catch(() => {});
    }
    await this.waitForLockRelease(workspaceIoLockName(this.machineInfo.workspace), 5000);
    await this.workspaceHandle.close();
  }
}

export interface CreateBrowserPosixConfig {
  backend: 'browser-posix';
  workspace: string;
  /** Optional custom adapter (`WasmerPosixAdapter`, `WebContainerPosixAdapter`, etc.). Defaults to `BuiltInPosixAdapter`. */
  adapter?: PosixRuntimeAdapter;
  /** Allowlisted WASI P1 modules available inside POSIX pipelines & interactive shell. */
  modules?: Record<string, BundleSpec>;
  maxMemoryPages?: number;
  quickJsMemoryLimitBytes?: number;
  useWorker?: boolean;
  workerFactory?: () => Worker;
}

export interface CreateBrowserLinuxConfig {
  backend: 'browser-linux';
  workspace: string;
  /** SHA-256 verified Linux image manifest cached in OPFS. */
  image?: LinuxImageManifest;
  /** Optional custom LinuxVmEngine (e.g. Container2WasmEngine or CheerpX adapter). */
  engine?: LinuxVmEngine;
  /** Configuration passed to the default `V86LinuxEngine`. */
  v86?: V86EngineConfig;
  /** Boot timeout in milliseconds (default: 30_000). */
  bootTimeoutMs?: number;
}

export class BrowserMachineManager {
  readonly storage: StorageProvider;
  readonly workspaces: WorkspaceManager;
  readonly operations: OperationStore;
  readonly bundles: BundleCache;
  readonly images: LinuxImageCache;

  constructor(storage: StorageProvider = createBrowserStorageProvider()) {
    this.storage = storage;
    this.workspaces = new WorkspaceManager(storage);
    this.operations = new OperationStore(storage);
    this.bundles = new BundleCache(storage);
    this.images = new LinuxImageCache(storage);
  }

  probeCapabilities(): Promise<BrowserCapabilities> {
    return probeCapabilities();
  }

  async createLinuxMachine(config: CreateBrowserLinuxConfig): Promise<BrowserLinuxMachine> {
    const caps = await this.probeCapabilities();
    if (!caps.tiers.tier3Linux.available) {
      throw new GamError(
        'unsupported_capability',
        `browser-linux unavailable: ${caps.tiers.tier3Linux.reasons.join('; ')}`,
      );
    }
    if (!config.engine && !config.image) {
      throw new GamError('invalid_path', 'browser-linux requires an image manifest or custom engine');
    }

    const resolvedManifest = config.image ? await this.images.resolveManifest(config.image) : undefined;
    const wsHandle = await this.workspaces.openWorkspace(config.workspace, { exclusive: true });
    const engine = config.engine ?? new V86LinuxEngine(config.v86);

    try {
      const initialFiles = await wsHandle.exportSnapshot();
      await engine.start({
        manifest: resolvedManifest,
        initialWorkspaceFiles: initialFiles,
        bootTimeoutMs: config.bootTimeoutMs,
      });
      return new BrowserLinuxMachine(wsHandle, this.operations, this.storage, engine, {
        imageId: config.image?.id,
        workspaceMount: config.v86?.workspaceMount,
      });
    } catch (err) {
      await engine.destroy().catch(() => {});
      await wsHandle.close().catch(() => {});
      throw err;
    }
  }

  async createPosixMachine(config: CreateBrowserPosixConfig): Promise<BrowserPosixMachine> {
    const caps = await this.probeCapabilities();
    if (!caps.tiers.tier2Posix.available) {
      throw new GamError(
        'unsupported_capability',
        `browser-posix unavailable: ${caps.tiers.tier2Posix.reasons.join('; ')}`,
      );
    }

    const wsHandle = await this.workspaces.openWorkspace(config.workspace, { exclusive: true });
    const adapter =
      config.adapter ??
      new BuiltInPosixAdapter({
        maxMemoryPages: config.maxMemoryPages,
        quickJsMemoryLimitBytes: config.quickJsMemoryLimitBytes,
      });

    try {
      const initialFiles = await wsHandle.exportSnapshot();
      await adapter.start(initialFiles);
      return new BrowserPosixMachine(wsHandle, this.operations, this.bundles, this.storage, adapter, {
        modules: config.modules,
        maxMemoryPages: config.maxMemoryPages,
        quickJsMemoryLimitBytes: config.quickJsMemoryLimitBytes,
        useWorker: config.useWorker,
        workerFactory: config.workerFactory,
      });
    } catch (err) {
      await adapter.destroy().catch(() => {});
      await wsHandle.close().catch(() => {});
      throw err;
    }
  }

  async createMachine(config: CreateBrowserLinuxConfig): Promise<BrowserLinuxMachine>;
  async createMachine(config: CreateBrowserPosixConfig): Promise<BrowserPosixMachine>;
  async createMachine(config: CreateBrowserMachineConfig): Promise<BrowserWasiMachine>;
  async createMachine(
    config: CreateBrowserMachineConfig | CreateBrowserPosixConfig | CreateBrowserLinuxConfig,
  ): Promise<BrowserWasiMachine | BrowserPosixMachine | BrowserLinuxMachine> {
    if (config.backend === 'browser-linux') {
      return await this.createLinuxMachine(config as CreateBrowserLinuxConfig);
    }
    if (config.backend === 'browser-posix') {
      return await this.createPosixMachine(config as CreateBrowserPosixConfig);
    }

    const caps = await this.probeCapabilities();
    if (config.backend !== 'browser-wasi') {
      throw new GamError('unsupported_capability', `unknown browser backend: ${String(config.backend)}`);
    }
    if (!caps.tiers.tier1Wasi.available) {
      throw new GamError(
        'unsupported_capability',
        `browser-wasi unavailable: ${caps.tiers.tier1Wasi.reasons.join('; ')}`,
      );
    }

    const wsHandle = await this.workspaces.openWorkspace(config.workspace, { exclusive: true });
    return new BrowserWasiMachine(wsHandle, this.operations, this.bundles, this.storage, config);
  }
}
