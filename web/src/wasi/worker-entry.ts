/// <reference lib="webworker" />

import {
  createBrowserStorageProvider,
  getDirectoryAt,
  writeFileBytes,
  type DirectoryHandleLike,
} from '../opfs.js';
import { operationLockName, OperationStore, STATE_ROOT_SEGMENTS } from '../operations.js';
import { MAX_OPERATION_OUTPUT, type OperationReceipt, type OutputStreamName } from '../types.js';
import { WORKSPACES_ROOT_DIR, workspaceIoLockName } from '../workspace.js';
import { runPyodideInWorker } from './pyodide-runner.js';
import { runQuickJsWasm } from './quickjs-runner.js';
import { flushVfsToOpfs, hydrateVfsFromOpfs } from './vfs.js';
import { runWasiPreview1 } from './wasi-p1.js';

export type WorkerRunnerKind = 'wasi' | 'quickjs' | 'python';

export interface WorkerExecuteMessage {
  type: 'execute';
  operationId: string;
  workerToken: string;
  workspaceId: string;
  runner: WorkerRunnerKind;
  wasmBytes?: Uint8Array;
  pyodideIndexURL?: string;
  maxMemoryPages?: number;
  quickJsMemoryLimitBytes?: number;
}

export type WorkerOutgoingMessage =
  | { type: 'lock-acquired' }
  | { type: 'lock-failed'; message: string }
  | { type: 'output'; stream: OutputStreamName; data: Uint8Array }
  | { type: 'done'; receipt: OperationReceipt }
  | { type: 'error'; message: string };

interface SyncAccessHandleLike {
  truncate(newSize: number): void;
  write(buffer: Uint8Array, options?: { at?: number }): number;
  flush(): void;
  close(): void;
}

interface WorkerFileHandleLike {
  createSyncAccessHandle?: () => Promise<SyncAccessHandleLike>;
}

async function openSyncStream(
  opDir: DirectoryHandleLike,
  stream: OutputStreamName,
): Promise<SyncAccessHandleLike | null> {
  const fh = (await opDir.getFileHandle(`${stream}.bin`, { create: true })) as unknown as WorkerFileHandleLike;
  if (typeof fh.createSyncAccessHandle !== 'function') {
    return null;
  }
  const handle = await fh.createSyncAccessHandle();
  handle.truncate(0);
  handle.flush();
  return handle;
}

function post(msg: WorkerOutgoingMessage): void {
  self.postMessage(msg);
}

self.onmessage = (event: MessageEvent<WorkerExecuteMessage>) => {
  const msg = event.data;
  if (!msg || msg.type !== 'execute') {
    return;
  }
  void handleExecute(msg);
};

async function handleExecute(msg: WorkerExecuteMessage): Promise<void> {
  const storage = createBrowserStorageProvider();
  const ops = new OperationStore(storage);

  try {
    await storage.locks.request(
      operationLockName(msg.operationId),
      { mode: 'exclusive', ifAvailable: true },
      async (lock) => {
        if (!lock) {
          post({ type: 'lock-failed', message: `operation lock ${msg.operationId} is already held` });
          return;
        }
        post({ type: 'lock-acquired' });

        const startedAt = new Date().toISOString();
        const { record, input } = await ops.readRecord(msg.operationId);
        if (record.worker_token !== msg.workerToken) {
          post({ type: 'error', message: 'operation worker reservation token mismatch' });
          return;
        }
        await ops.markRunning(msg.operationId, msg.workerToken, startedAt);

        const opfsRoot = await storage.getRoot();
        const opDir = await getDirectoryAt(opfsRoot, [...STATE_ROOT_SEGMENTS, msg.operationId], false);
        const wsDir = await getDirectoryAt(opfsRoot, [WORKSPACES_ROOT_DIR, msg.workspaceId], false);

        const stdoutSync = await openSyncStream(opDir, 'stdout');
        const stderrSync = await openSyncStream(opDir, 'stderr');
        let stdoutOffset = 0;
        let stderrOffset = 0;
        let streamStdoutTruncated = false;
        let streamStderrTruncated = false;

        const onOutput = (stream: OutputStreamName, chunk: Uint8Array): void => {
          if (chunk.byteLength === 0) return;
          if (stream === 'stdout') {
            const rem = MAX_OPERATION_OUTPUT - stdoutOffset;
            if (rem <= 0) {
              streamStdoutTruncated = true;
              return;
            }
            const slice = chunk.byteLength > rem ? chunk.subarray(0, rem) : chunk;
            if (chunk.byteLength > rem) streamStdoutTruncated = true;
            if (stdoutSync) {
              stdoutSync.write(slice, { at: stdoutOffset });
              stdoutSync.flush();
            }
            stdoutOffset += slice.byteLength;
            post({ type: 'output', stream, data: slice.slice() });
          } else {
            const rem = MAX_OPERATION_OUTPUT - stderrOffset;
            if (rem <= 0) {
              streamStderrTruncated = true;
              return;
            }
            const slice = chunk.byteLength > rem ? chunk.subarray(0, rem) : chunk;
            if (chunk.byteLength > rem) streamStderrTruncated = true;
            if (stderrSync) {
              stderrSync.write(slice, { at: stderrOffset });
              stderrSync.flush();
            }
            stderrOffset += slice.byteLength;
            post({ type: 'output', stream, data: slice.slice() });
          }
        };

        let exitCode = -1;
        let stdoutBytes: Uint8Array = new Uint8Array(0);
        let stderrBytes: Uint8Array = new Uint8Array(0);
        let stdoutTruncated = false;
        let stderrTruncated = false;
        let execError: string | undefined;

        try {
          // Serialize OPFS hydrate -> execute -> flush per workspace so concurrent
          // operations within the same machine execute in FIFO order without lost updates.
          await storage.locks.request(
            workspaceIoLockName(msg.workspaceId),
            { mode: 'exclusive' },
            async () => {
              const vfs = await hydrateVfsFromOpfs(wsDir);

              if (msg.runner === 'wasi') {
                if (!msg.wasmBytes) {
                  throw new Error('WASI runner requires wasmBytes');
                }
                const res = await runWasiPreview1(msg.wasmBytes, {
                  args: record.command.args,
                  env: record.command.env,
                  cwd: record.command.dir,
                  stdin: input,
                  vfs,
                  maxMemoryPages: msg.maxMemoryPages,
                  onOutput,
                });
                exitCode = res.exitCode;
                stdoutBytes = res.stdout;
                stderrBytes = res.stderr;
                stdoutTruncated = res.stdoutTruncated || streamStdoutTruncated;
                stderrTruncated = res.stderrTruncated || streamStderrTruncated;
              } else if (msg.runner === 'quickjs') {
                const res = await runQuickJsWasm({
                  args: record.command.args,
                  env: record.command.env,
                  cwd: record.command.dir,
                  stdin: input,
                  vfs,
                  memoryLimitBytes: msg.quickJsMemoryLimitBytes,
                  onOutput,
                });
                exitCode = res.exitCode;
                stdoutBytes = res.stdout;
                stderrBytes = res.stderr;
                stdoutTruncated = res.stdoutTruncated || streamStdoutTruncated;
                stderrTruncated = res.stderrTruncated || streamStderrTruncated;
              } else if (msg.runner === 'python') {
                const res = await runPyodideInWorker({
                  indexURL: msg.pyodideIndexURL ?? '',
                  args: record.command.args,
                  cwd: record.command.dir,
                  stdin: input,
                  vfs,
                  onOutput,
                });
                exitCode = res.exitCode;
                stdoutBytes = res.stdout;
                stderrBytes = res.stderr;
                stdoutTruncated = res.stdoutTruncated || streamStdoutTruncated;
                stderrTruncated = res.stderrTruncated || streamStderrTruncated;
              } else {
                throw new Error(`unsupported worker runner: ${String(msg.runner)}`);
              }

              await flushVfsToOpfs(vfs, wsDir);
            },
          );
        } catch (err) {
          execError = err instanceof Error ? err.message : String(err);
          exitCode = -1;
          stdoutTruncated = stdoutTruncated || streamStdoutTruncated;
          stderrTruncated = stderrTruncated || streamStderrTruncated;
        } finally {
          stdoutSync?.close();
          stderrSync?.close();
        }

        // Fallback durability write if SyncAccessHandle was unavailable.
        if (!stdoutSync && stdoutBytes.byteLength > 0) {
          await writeFileBytes(await opDir.getFileHandle('stdout.bin', { create: true }), stdoutBytes);
        }
        if (!stderrSync && stderrBytes.byteLength > 0) {
          await writeFileBytes(await opDir.getFileHandle('stderr.bin', { create: true }), stderrBytes);
        }

        const finishedAt = new Date().toISOString();
        const receipt = await ops.markTerminal(msg.operationId, msg.workerToken, {
          state: execError === undefined && exitCode === 0 ? 'succeeded' : 'failed',
          started_at: startedAt,
          finished_at: finishedAt,
          exit_code: exitCode,
          error: execError,
          stdout_truncated: stdoutTruncated,
          stderr_truncated: stderrTruncated,
        });
        post({ type: 'done', receipt });
      },
    );
  } catch (err) {
    post({ type: 'error', message: err instanceof Error ? err.message : String(err) });
  }
}
