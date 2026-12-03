import { GamError } from './errors.js';
import {
  appendFileBytes,
  base64ToBytes,
  bytesToBase64,
  createBrowserStorageProvider,
  getDirectoryAt,
  isLockHeld,
  isNotFoundError,
  randomHex,
  readFileBytes,
  readJsonFile,
  writeFileBytes,
  writeJsonFile,
  type DirectoryHandleLike,
  type StorageProvider,
} from './opfs.js';
import { normalizeRelativePath, validateOperationId } from './path.js';
import {
  DEFAULT_OUTPUT_CHUNK,
  isTerminalReceipt,
  MAX_OPERATION_INPUT,
  MAX_OPERATION_OUTPUT,
  MAX_OUTPUT_CHUNK,
  type Command,
  type OperationReceipt,
  type OperationRequest,
  type OutputChunk,
  type OutputEvent,
  type OutputStreamName,
} from './types.js';

export const STATE_ROOT_SEGMENTS = ['gam-state', 'operations'] as const;

export function operationLockName(id: string): string {
  return `gam-op-${id}`;
}

export function operationStateLockName(id: string): string {
  return `gam-op-state-${id}`;
}

export interface StoredOperationRecord {
  command: {
    args: string[];
    dir: string;
    env: Record<string, string>;
  };
  input_base64: string;
  workspace: string;
  machine_id: string;
  generation: string;
  worker_token: string;
}

export interface ReserveContext {
  machineId: string;
  generation: string;
  workspace: string;
}

export interface ReserveResult {
  deduplicated: boolean;
  receipt: OperationReceipt;
  workerToken: string;
}

export interface TerminalUpdate {
  state: 'succeeded' | 'failed' | 'cancelled';
  started_at?: string;
  finished_at: string;
  exit_code?: number;
  signal?: string;
  error?: string;
  stdout_truncated?: boolean;
  stderr_truncated?: boolean;
}

function normalizeCommand(cmd: Command): { args: string[]; dir: string; env: Record<string, string> } {
  if (!cmd || !Array.isArray(cmd.args) || cmd.args.length === 0 || !cmd.args[0]) {
    throw new GamError('invalid_path', 'command argv is required');
  }
  const dir = cmd.dir === undefined || cmd.dir === '' || cmd.dir === '.'
    ? ''
    : normalizeRelativePath(cmd.dir);
  const env: Record<string, string> = {};
  if (cmd.env) {
    for (const key of Object.keys(cmd.env).sort()) {
      env[key] = cmd.env[key]!;
    }
  }
  return { args: [...cmd.args], dir, env };
}

function sameRecord(a: StoredOperationRecord, b: StoredOperationRecord): boolean {
  if (
    a.workspace !== b.workspace ||
    a.machine_id !== b.machine_id ||
    a.generation !== b.generation ||
    a.input_base64 !== b.input_base64 ||
    a.command.dir !== b.command.dir ||
    a.command.args.length !== b.command.args.length
  ) {
    return false;
  }
  for (let i = 0; i < a.command.args.length; i++) {
    if (a.command.args[i] !== b.command.args[i]) {
      return false;
    }
  }
  const keysA = Object.keys(a.command.env);
  const keysB = Object.keys(b.command.env);
  if (keysA.length !== keysB.length) {
    return false;
  }
  for (const k of keysA) {
    if (a.command.env[k] !== b.command.env[k]) {
      return false;
    }
  }
  return true;
}

export class OperationStore {
  private readonly storage: StorageProvider;

  constructor(storage: StorageProvider = createBrowserStorageProvider()) {
    this.storage = storage;
  }

  private async opsRoot(create: boolean): Promise<DirectoryHandleLike> {
    const root = await this.storage.getRoot();
    return await getDirectoryAt(root, [...STATE_ROOT_SEGMENTS], create);
  }

  private async opDir(id: string, create: boolean): Promise<DirectoryHandleLike> {
    const root = await this.opsRoot(create);
    return await root.getDirectoryHandle(id, { create });
  }

  private withStateLock<T>(id: string, fn: () => Promise<T>): Promise<T> {
    return this.storage.locks.request(operationStateLockName(id), { mode: 'exclusive' }, () => fn());
  }

  /**
   * Read-only pre-check for idempotent deduplication or conflict without
   * mutating OPFS when the operation ID does not yet exist.
   */
  async checkExisting(
    ctx: ReserveContext,
    rawId: string,
    req: OperationRequest,
  ): Promise<OperationReceipt | null> {
    const id = validateOperationId(rawId);
    const command = normalizeCommand(req.command);
    const inputBytes = req.input ?? new Uint8Array(0);
    if (inputBytes.byteLength > MAX_OPERATION_INPUT) {
      throw new GamError(
        'too_large',
        `operation input exceeds ${MAX_OPERATION_INPUT} byte limit`,
      );
    }
    const candidate: StoredOperationRecord = {
      command,
      input_base64: inputBytes.byteLength > 0 ? bytesToBase64(inputBytes) : '',
      workspace: ctx.workspace,
      machine_id: ctx.machineId,
      generation: ctx.generation,
      worker_token: '',
    };

    return await this.withStateLock(id, async () => {
      try {
        const existingDir = await this.opDir(id, false);
        const reqHandle = await existingDir.getFileHandle('request.json', { create: false });
        const existing = await readJsonFile<StoredOperationRecord>(reqHandle);
        const currentReceipt = await this.queryLocked(id);
        if (sameRecord(existing, candidate)) {
          return currentReceipt;
        }
        throw new GamError(
          'conflict',
          `operation ID ${id} is already bound to another request or generation`,
          { receipt: currentReceipt },
        );
      } catch (err) {
        if (isNotFoundError(err)) {
          return null;
        }
        throw err;
      }
    });
  }

  async reserve(ctx: ReserveContext, rawId: string, req: OperationRequest): Promise<ReserveResult> {
    const id = validateOperationId(rawId);
    const command = normalizeCommand(req.command);
    const inputBytes = req.input ?? new Uint8Array(0);
    if (inputBytes.byteLength > MAX_OPERATION_INPUT) {
      throw new GamError(
        'too_large',
        `operation input exceeds ${MAX_OPERATION_INPUT} byte limit`,
      );
    }

    const workerToken = randomHex(32);
    const candidate: StoredOperationRecord = {
      command,
      input_base64: inputBytes.byteLength > 0 ? bytesToBase64(inputBytes) : '',
      workspace: ctx.workspace,
      machine_id: ctx.machineId,
      generation: ctx.generation,
      worker_token: workerToken,
    };

    // Serialize reservation and all receipt state transitions for this operation ID.
    return await this.withStateLock(id, async () => {
      try {
        const existingDir = await this.opDir(id, false);
        const reqHandle = await existingDir.getFileHandle('request.json', { create: false });
        const existing = await readJsonFile<StoredOperationRecord>(reqHandle);
        const currentReceipt = await this.queryLocked(id);
        if (sameRecord(existing, candidate)) {
          return { deduplicated: true, receipt: currentReceipt, workerToken: existing.worker_token };
        }
        throw new GamError(
          'conflict',
          `operation ID ${id} is already bound to another request or generation`,
          { receipt: currentReceipt },
        );
      } catch (err) {
        if (!isNotFoundError(err)) {
          throw err;
        }
      }

      const dir = await this.opDir(id, true);
      const receipt: OperationReceipt = {
        id,
        machine_id: ctx.machineId,
        generation: ctx.generation,
        state: 'accepted',
        accepted_at: new Date().toISOString(),
      };
      await writeJsonFile(await dir.getFileHandle('request.json', { create: true }), candidate);
      await writeFileBytes(await dir.getFileHandle('stdout.bin', { create: true }), new Uint8Array(0));
      await writeFileBytes(await dir.getFileHandle('stderr.bin', { create: true }), new Uint8Array(0));
      await writeJsonFile(await dir.getFileHandle('receipt.json', { create: true }), receipt);
      return { deduplicated: false, receipt, workerToken };
    });
  }

  async readRecord(rawId: string): Promise<{ record: StoredOperationRecord; input: Uint8Array }> {
    const id = validateOperationId(rawId);
    try {
      const dir = await this.opDir(id, false);
      const record = await readJsonFile<StoredOperationRecord>(
        await dir.getFileHandle('request.json', { create: false }),
      );
      const input = record.input_base64 ? base64ToBytes(record.input_base64) : new Uint8Array(0);
      return { record, input };
    } catch (err) {
      if (isNotFoundError(err)) {
        throw new GamError('not_found', `operation not found: ${id}`, { cause: err });
      }
      throw err;
    }
  }

  async markRunning(rawId: string, workerToken: string, startedAt?: string): Promise<OperationReceipt> {
    const id = validateOperationId(rawId);
    return await this.withStateLock(id, async () => {
      const dir = await this.opDir(id, false);
      const record = await readJsonFile<StoredOperationRecord>(
        await dir.getFileHandle('request.json', { create: false }),
      );
      if (record.worker_token !== workerToken) {
        throw new GamError('conflict', 'operation worker reservation token mismatch');
      }
      const receiptHandle = await dir.getFileHandle('receipt.json', { create: false });
      const receipt = await readJsonFile<OperationReceipt>(receiptHandle);
      if (isTerminalReceipt(receipt)) {
        return receipt;
      }
      const updated: OperationReceipt = {
        ...receipt,
        state: 'running',
        started_at: startedAt ?? new Date().toISOString(),
      };
      await writeJsonFile(receiptHandle, updated);
      return updated;
    });
  }

  private async markTerminalLocked(
    id: string,
    workerToken: string,
    update: TerminalUpdate,
  ): Promise<OperationReceipt> {
    const dir = await this.opDir(id, false);
    const record = await readJsonFile<StoredOperationRecord>(
      await dir.getFileHandle('request.json', { create: false }),
    );
    if (record.worker_token !== workerToken) {
      throw new GamError('conflict', 'operation worker reservation token mismatch');
    }
    const receiptHandle = await dir.getFileHandle('receipt.json', { create: false });
    const receipt = await readJsonFile<OperationReceipt>(receiptHandle);
    if (isTerminalReceipt(receipt)) {
      return receipt;
    }
    const updated: OperationReceipt = {
      ...receipt,
      state: update.state,
      started_at: update.started_at ?? receipt.started_at,
      finished_at: update.finished_at,
      exit_code: update.exit_code,
      signal: update.signal,
      error: update.error,
      stdout_truncated: update.stdout_truncated || receipt.stdout_truncated || undefined,
      stderr_truncated: update.stderr_truncated || receipt.stderr_truncated || undefined,
    };
    await writeJsonFile(receiptHandle, updated);
    return updated;
  }

  async markTerminal(
    rawId: string,
    workerToken: string,
    update: TerminalUpdate,
  ): Promise<OperationReceipt> {
    const id = validateOperationId(rawId);
    return await this.withStateLock(id, () => this.markTerminalLocked(id, workerToken, update));
  }

  /**
   * Atomically terminates a live operation and records `cancelled` while holding
   * the per-operation state lock so concurrent `query()` / `streamEvents()` calls
   * can never observe the released execution lock and overwrite the receipt with `unknown`.
   */
  async cancelWithLock(
    rawId: string,
    workerToken: string,
    terminateAndAwaitRelease: () => Promise<void>,
    update: Omit<TerminalUpdate, 'state'>,
  ): Promise<OperationReceipt> {
    const id = validateOperationId(rawId);
    return await this.withStateLock(id, async () => {
      const dir = await this.opDir(id, false);
      const receiptHandle = await dir.getFileHandle('receipt.json', { create: false });
      const current = await readJsonFile<OperationReceipt>(receiptHandle);
      if (isTerminalReceipt(current)) {
        return current;
      }
      await terminateAndAwaitRelease();
      return await this.markTerminalLocked(id, workerToken, {
        ...update,
        state: 'cancelled',
      });
    });
  }

  async appendOutput(
    rawId: string,
    stream: OutputStreamName,
    data: Uint8Array,
    currentLength: number,
  ): Promise<{ written: number; truncated: boolean }> {
    const id = validateOperationId(rawId);
    if (data.byteLength === 0) {
      return { written: 0, truncated: false };
    }
    const remaining = MAX_OPERATION_OUTPUT - currentLength;
    if (remaining <= 0) {
      return { written: 0, truncated: true };
    }
    const toWrite = data.byteLength > remaining ? data.subarray(0, remaining) : data;
    const truncated = data.byteLength > remaining;
    const dir = await this.opDir(id, false);
    const fh = await dir.getFileHandle(`${stream}.bin`, { create: true });
    await appendFileBytes(fh, currentLength, toWrite);
    return { written: toWrite.byteLength, truncated };
  }

  private async queryLocked(id: string): Promise<OperationReceipt> {
    let dir: DirectoryHandleLike;
    let receipt: OperationReceipt;
    try {
      dir = await this.opDir(id, false);
      receipt = await readJsonFile<OperationReceipt>(
        await dir.getFileHandle('receipt.json', { create: false }),
      );
    } catch (err) {
      if (isNotFoundError(err)) {
        throw new GamError('not_found', `operation not found: ${id}`, { cause: err });
      }
      throw err;
    }

    if (isTerminalReceipt(receipt) || receipt.state === 'unknown') {
      return receipt;
    }

    const alive = await isLockHeld(this.storage.locks, operationLockName(id));
    if (alive) {
      return receipt;
    }

    // Re-read once to close the window where a worker wrote its terminal receipt
    // and released the Web Lock immediately before our probe.
    const latest = await readJsonFile<OperationReceipt>(
      await dir.getFileHandle('receipt.json', { create: false }),
    );
    if (isTerminalReceipt(latest) || latest.state === 'unknown') {
      return latest;
    }

    const unknownReceipt: OperationReceipt = {
      ...latest,
      state: 'unknown',
      error: latest.error ?? 'operation worker terminated without a terminal receipt',
    };
    await writeJsonFile(await dir.getFileHandle('receipt.json', { create: false }), unknownReceipt);
    return unknownReceipt;
  }

  async query(rawId: string): Promise<OperationReceipt> {
    const id = validateOperationId(rawId);
    return await this.withStateLock(id, () => this.queryLocked(id));
  }

  async readOutput(
    rawId: string,
    stream: OutputStreamName,
    offset = 0,
    limit = DEFAULT_OUTPUT_CHUNK,
  ): Promise<OutputChunk> {
    const id = validateOperationId(rawId);
    if (offset < 0 || !Number.isInteger(offset)) {
      throw new GamError('invalid_path', 'output offset must be a non-negative integer');
    }
    const clampedLimit = Math.min(Math.max(1, Math.floor(limit)), MAX_OUTPUT_CHUNK);
    const receipt = await this.query(id);

    const dir = await this.opDir(id, false);
    let bytes: Uint8Array;
    try {
      bytes = await readFileBytes(await dir.getFileHandle(`${stream}.bin`, { create: false }));
    } catch (err) {
      if (isNotFoundError(err)) {
        bytes = new Uint8Array(0);
      } else {
        throw err;
      }
    }

    const start = Math.min(offset, bytes.byteLength);
    const end = Math.min(start + clampedLimit, bytes.byteLength);
    const slice = bytes.slice(start, end);
    const done = isTerminalReceipt(receipt) || receipt.state === 'unknown';
    return {
      data: slice,
      next_offset: end,
      complete: done && end >= bytes.byteLength,
    };
  }

  async *streamEvents(
    rawId: string,
    stdoutOffset = 0,
    stderrOffset = 0,
    options?: { pollIntervalMs?: number; signal?: AbortSignal },
  ): AsyncGenerator<OutputEvent> {
    const id = validateOperationId(rawId);
    const pollMs = options?.pollIntervalMs ?? 25;
    let outOff = stdoutOffset;
    let errOff = stderrOffset;

    while (true) {
      if (options?.signal?.aborted) {
        return;
      }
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

      const receipt = await this.query(id);
      if (
        (isTerminalReceipt(receipt) || receipt.state === 'unknown') &&
        outChunk.complete &&
        errChunk.complete
      ) {
        // Drain any final bytes written just before terminal receipt.
        const finalOut = await this.readOutput(id, 'stdout', outOff, MAX_OUTPUT_CHUNK);
        if (finalOut.data.byteLength > 0) {
          outOff = finalOut.next_offset;
          yield { stream: 'stdout', chunk: finalOut };
        }
        const finalErr = await this.readOutput(id, 'stderr', errOff, MAX_OUTPUT_CHUNK);
        if (finalErr.data.byteLength > 0) {
          errOff = finalErr.next_offset;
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
}
