import { GamError } from '../errors.js';
import { bytesToBase64 } from '../opfs.js';
import type { LinuxMetrics } from '../types.js';
import { SandboxVfs } from '../wasi/vfs.js';
import { runWasiPreview1 } from '../wasi/wasi-p1.js';
import type { LinuxEngineStartOptions, LinuxVmEngine } from './engine.js';

export interface Container2WasmConfig {
  /** Entrypoint argv passed to the container2wasm WASI module (default: `['/bin/sh']`). */
  args?: string[];
  /** Maximum WebAssembly linear memory pages (64 KiB/page). Default: 8192 (512 MiB). */
  maxMemoryPages?: number;
}

/**
 * Open-source `container2wasm` (OCI -> Wasm) Tier 3 engine adapter.
 * Bridges converted Linux OCI `.wasm` images onto the same `LinuxVmEngine`
 * lifecycle and `/workspace` sync contract as `V86LinuxEngine`.
 */
export class Container2WasmEngine implements LinuxVmEngine {
  readonly kind = 'container2wasm' as const;
  private readonly config: Container2WasmConfig;
  private readonly listeners = new Set<(chunk: Uint8Array) => void>();
  private vfs = new SandboxVfs();
  private wasmBytes: Uint8Array | null = null;
  private bootMs = 0;
  private lastSyncMs: number | undefined;
  private memoryBytes: number | undefined;
  private running = false;

  constructor(config: Container2WasmConfig = {}) {
    this.config = config;
  }

  async start(options: LinuxEngineStartOptions): Promise<void> {
    if (!options.manifest) {
      throw new GamError('invalid_path', 'Container2WasmEngine requires a resolved LinuxImageManifest');
    }
    const t0 = performance.now();
    this.wasmBytes = options.manifest.wasm.bytes;
    this.memoryBytes = options.manifest.memorySizeBytes;
    await this.syncFromWorkspace(options.initialWorkspaceFiles);
    this.running = true;
    this.bootMs = Math.round(performance.now() - t0);
  }

  sendSerial(data: Uint8Array | string): void {
    if (!this.running || !this.wasmBytes) {
      throw new GamError('closed', 'container2wasm engine is not running');
    }
    const text = typeof data === 'string' ? data : new TextDecoder().decode(data);
    const stdin = typeof data === 'string' ? new TextEncoder().encode(data) : data;
    const sentinelMatch = text.match(/GAM_START:%s\\n' '([^']+)'/);
    const emit = (chunk: Uint8Array) => {
      for (const listener of this.listeners) {
        listener(chunk);
      }
    };

    void runWasiPreview1(this.wasmBytes, {
      args: this.config.args ?? ['/bin/sh'],
      stdin,
      vfs: this.vfs,
      maxMemoryPages: this.config.maxMemoryPages ?? 8192,
      onOutput: (_stream, chunk) => emit(chunk),
    }).catch((err) => {
      const msg = err instanceof Error ? err.message : String(err);
      const enc = new TextEncoder();
      if (sentinelMatch) {
        const sentinel = sentinelMatch[1]!;
        const errB64 = bytesToBase64(enc.encode(`container2wasm error: ${msg}\n`));
        emit(enc.encode(`GAM_START:${sentinel}\r\nGAM_OUT:${sentinel}:\r\nGAM_ERR:${sentinel}:${errB64}\r\nGAM_EXIT:${sentinel}:1\r\n`));
      } else {
        emit(enc.encode(`container2wasm error: ${msg}\n`));
      }
    });
  }

  onSerialOutput(listener: (chunk: Uint8Array) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  async syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void> {
    const t0 = performance.now();
    this.vfs = new SandboxVfs();
    for (const [rel, data] of files.entries()) {
      this.vfs.seedFile(rel, data);
    }
    this.lastSyncMs = Math.round(performance.now() - t0);
  }

  async syncToWorkspace(): Promise<Map<string, Uint8Array>> {
    const t0 = performance.now();
    const out = new Map<string, Uint8Array>();
    const walk = (rel: string): void => {
      for (const entry of this.vfs.readdir(rel)) {
        const childRel = rel === '' ? entry.name : `${rel}/${entry.name}`;
        if (entry.kind === 'dir') {
          walk(childRel);
        } else {
          out.set(childRel, this.vfs.readFile(childRel).slice());
        }
      }
    };
    walk('');
    this.lastSyncMs = Math.round(performance.now() - t0);
    return out;
  }

  interrupt(): void {
    // Non-blocking fallback: hard termination happens on destroy().
  }

  async destroy(): Promise<void> {
    this.running = false;
    this.wasmBytes = null;
    this.listeners.clear();
  }

  metrics(): LinuxMetrics {
    return {
      bootMs: this.bootMs,
      memoryBytes: this.memoryBytes,
      lastSyncMs: this.lastSyncMs,
    };
  }
}
