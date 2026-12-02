/**
 * GAM v1 Browser Machine contracts aligned with Go Core (api/v1 & machine/).
 */

export const MAX_UPLOAD_BYTES = 64 * 1024 * 1024; // 64 MiB
export const MAX_OPERATION_INPUT = 8 * 1024 * 1024; // 8 MiB
export const MAX_OPERATION_OUTPUT = 8 * 1024 * 1024; // 8 MiB per stream
export const MAX_OUTPUT_CHUNK = 1 * 1024 * 1024; // 1 MiB
export const DEFAULT_OUTPUT_CHUNK = 32 * 1024; // 32 KiB

export const OPERATION_ID_RE = /^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/;
export const WORKSPACE_ID_RE = /^gam-workspace-[a-f0-9]{32}$/;

export type MachineState = 'creating' | 'running' | 'stopped' | 'deleting' | 'deleted' | 'error';

export type MachineBackendKind = 'browser-wasi' | 'browser-posix' | 'browser-linux';

export type OperationState =
  | 'accepted'
  | 'running'
  | 'succeeded'
  | 'failed'
  | 'cancelled'
  | 'unknown';

export interface MachineInfo {
  id: string;
  backend: MachineBackendKind;
  state: MachineState;
  workspace: string;
  generation: string;
  image?: string;
  terminal: boolean;
  browser: boolean;
  desktop: boolean;
}

export interface WorkspaceInfo {
  id: string;
}

export interface Entry {
  name: string;
  directory: boolean;
  mode: string;
  size: number;
}

export interface Command {
  args: string[];
  dir?: string;
  env?: Record<string, string>;
}

export interface ProcessResult {
  started_at: string;
  finished_at: string;
  exit_code: number;
  signal?: string;
  cancelled: boolean;
}

export interface OperationRequest {
  command: Command;
  /** Optional raw stdin payload (bounded by MAX_OPERATION_INPUT). */
  input?: Uint8Array;
}

export interface OperationReceipt {
  id: string;
  machine_id: string;
  generation: string;
  state: OperationState;
  accepted_at: string;
  started_at?: string;
  finished_at?: string;
  exit_code?: number;
  signal?: string;
  error?: string;
  stdout_truncated?: boolean;
  stderr_truncated?: boolean;
}

export function isTerminalReceipt(receipt: OperationReceipt): boolean {
  return (
    receipt.state === 'succeeded' ||
    receipt.state === 'failed' ||
    receipt.state === 'cancelled'
  );
}

export type OutputStreamName = 'stdout' | 'stderr';

export interface OutputChunk {
  data: Uint8Array;
  next_offset: number;
  complete: boolean;
}

export interface OutputEvent {
  stream?: OutputStreamName;
  chunk?: OutputChunk;
  receipt?: OperationReceipt;
  error?: { code: string; message: string };
}

export interface TierAvailability {
  available: boolean;
  reasons: string[];
}

export interface BrowserCapabilities {
  crossOriginIsolated: boolean;
  sharedArrayBuffer: boolean;
  opfs: boolean;
  opfsSyncAccessHandle: boolean;
  webLocks: boolean;
  sharedWorker: boolean;
  fileSystemAccessPicker: boolean;
  wasm: {
    core: boolean;
    sharedMemory: boolean;
    simd: boolean;
  };
  deviceMemoryGiB?: number;
  tiers: {
    tier1Wasi: TierAvailability;
    tier2Posix: TierAvailability;
    tier3Linux: TierAvailability;
  };
}

export interface TerminalSize {
  rows: number;
  cols: number;
}

export interface BrowserTerminal {
  write(data: Uint8Array | string): void;
  resize(size: TerminalSize): void;
  onData(listener: (chunk: Uint8Array) => void): () => void;
  close(): Promise<void>;
}

export interface ImageAssetSpec {
  readonly name: string;
  readonly sha256: string;
  readonly url?: string;
  readonly bytes?: Uint8Array;
}

export interface LinuxImageManifest {
  readonly id: string;
  readonly wasm: ImageAssetSpec;
  readonly bios?: ImageAssetSpec;
  readonly vgaBios?: ImageAssetSpec;
  readonly bzimage?: ImageAssetSpec;
  readonly initrd?: ImageAssetSpec;
  readonly cdrom?: ImageAssetSpec;
  readonly hda?: ImageAssetSpec;
  readonly cmdline?: string;
  readonly memorySizeBytes?: number;
  readonly vgaMemorySizeBytes?: number;
}

export interface LinuxMetrics {
  bootMs: number;
  memoryBytes?: number;
  lastSyncMs?: number;
}
