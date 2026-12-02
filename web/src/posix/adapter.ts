import type { Command, OutputStreamName, TerminalSize } from '../types.js';

export interface PosixSpawnOptions {
  command: Command;
  stdin?: Uint8Array;
  terminal?: TerminalSize;
  onOutput?: (stream: OutputStreamName, chunk: Uint8Array) => void;
}

export interface PosixProcessResult {
  exitCode: number;
  stdout: Uint8Array;
  stderr: Uint8Array;
  stdoutTruncated?: boolean;
  stderrTruncated?: boolean;
  cancelled?: boolean;
}

export interface PosixProcessHandle {
  writeInput(data: Uint8Array | string): void;
  resize?(size: TerminalSize): void;
  kill(): void;
  readonly exited: Promise<PosixProcessResult>;
}

/**
 * Pluggable Tier 2 (`browser-posix`) runtime adapter contract.
 * Implemented by:
 * - `BuiltInPosixAdapter` (zero-dependency open-source POSIX shell + WASI/QuickJS)
 * - `WasmerPosixAdapter` (open-source WASIX via `@wasmer/sdk`)
 * - `WebContainerPosixAdapter` (optional commercial/OSS StackBlitz WebContainers)
 */
export interface PosixRuntimeAdapter {
  readonly kind: 'builtin-posix' | 'wasmer-wasix' | 'webcontainer' | 'custom';
  start(initialFiles: Map<string, Uint8Array>): Promise<void>;
  spawn(options: PosixSpawnOptions): Promise<PosixProcessHandle>;
  syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void>;
  syncToWorkspace(): Promise<Map<string, Uint8Array>>;
  destroy(): Promise<void>;
}
