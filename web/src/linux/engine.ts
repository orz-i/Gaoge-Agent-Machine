import type { ResolvedLinuxManifest } from './image-cache.js';
import type { LinuxMetrics } from '../types.js';

export interface LinuxEngineStartOptions {
  manifest?: ResolvedLinuxManifest;
  initialWorkspaceFiles: Map<string, Uint8Array>;
  bootTimeoutMs?: number;
}

/**
 * Pluggable browser-hosted Linux VM engine contract.
 * Implemented by `V86LinuxEngine` (open-source x86+9pfs), `Container2WasmEngine`
 * (OCI->Wasm), and open to optional future adapters (e.g. commercial CheerpX).
 */
export interface LinuxVmEngine {
  readonly kind: 'v86' | 'container2wasm' | 'custom';
  start(options: LinuxEngineStartOptions): Promise<void>;
  sendSerial(data: Uint8Array | string): void;
  onSerialOutput(listener: (chunk: Uint8Array) => void): () => void;
  syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void>;
  syncToWorkspace(): Promise<Map<string, Uint8Array>>;
  interrupt(): void;
  destroy(): Promise<void>;
  metrics(): LinuxMetrics;
}
