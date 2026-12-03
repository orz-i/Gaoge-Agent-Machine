import type { V86Options } from 'v86';
import { GamError } from '../errors.js';
import type { LinuxMetrics } from '../types.js';
import type { LinuxEngineStartOptions, LinuxVmEngine } from './engine.js';

export interface V86Fs9pLike {
  SearchPath(path: string): { id: number; parentid: number };
  GetInode(id: number): { mode: number; size: number; direntries?: Map<string, number> };
  CreateDirectory(name: string, parentId: number): number;
  CreateBinaryFile?(name: string, parentId: number, data: Uint8Array): Promise<void> | void;
  Unlink?(parentId: number, name: string): number;
  DeleteData?(inodeId: number): Promise<void> | void;
  read_dir?(path: string): string[] | undefined;
}

export interface V86InstanceLike {
  fs9p?: V86Fs9pLike;
  add_listener(event: string, listener: (arg: unknown) => void): void;
  remove_listener(event: string, listener: (arg: unknown) => void): void;
  serial0_send(data: string): void;
  serial_send_bytes?(serial: number, data: Uint8Array): void;
  create_file(file: string, data: Uint8Array): Promise<void>;
  read_file(file: string): Promise<Uint8Array>;
  destroy(): Promise<void>;
}

export type V86ConstructorLike = new (options: V86Options) => V86InstanceLike;

export interface V86EngineConfig {
  /** Workspace mount path inside the 9pfs tree (default: `/workspace`). */
  workspaceMount?: string;
  /** Regex matching the guest shell prompt once Linux finishes booting. */
  bootPrompt?: RegExp;
  /** Skip waiting for a Linux shell prompt after `emulator-ready` (e.g. BIOS-only checks). */
  skipBootPrompt?: boolean;
  /** Optional custom V86 constructor (defaults to dynamic import of `v86`). */
  v86Constructor?: V86ConstructorLike;
  /** Disable x86-to-wasm JIT (useful on constrained environments). */
  disableJit?: boolean;
}

function toArrayBuffer(bytes: Uint8Array): ArrayBuffer {
  const copy = new Uint8Array(bytes.byteLength);
  copy.set(bytes);
  return copy.buffer;
}

function isDirInode(inode: { mode: number }): boolean {
  return (inode.mode & 0o170000) === 0o040000;
}

/**
 * Open-source `v86` x86-to-WASM Linux VM engine with Virtio-9P workspace
 * synchronization and serial0 (`ttyS0`) console transport.
 */
export class V86LinuxEngine implements LinuxVmEngine {
  readonly kind = 'v86' as const;
  private readonly config: V86EngineConfig;
  private readonly workspaceMount: string;
  private readonly listeners = new Set<(chunk: Uint8Array) => void>();
  private readonly trackedPaths = new Set<string>();
  private emulator: V86InstanceLike | null = null;
  private serialHandler: ((byte: unknown) => void) | null = null;
  private bootMs = 0;
  private memoryBytes: number | undefined;
  private lastSyncMs: number | undefined;

  constructor(config: V86EngineConfig = {}) {
    this.config = config;
    this.workspaceMount = (config.workspaceMount ?? '/workspace').replace(/\/+$/, '');
  }

  private async resolveConstructor(): Promise<V86ConstructorLike> {
    if (this.config.v86Constructor) {
      return this.config.v86Constructor;
    }
    const mod = (await import('v86')) as { V86?: V86ConstructorLike; default?: V86ConstructorLike };
    const ctor = mod.V86 ?? mod.default;
    if (!ctor) {
      throw new GamError('internal', 'v86 module did not export V86 constructor');
    }
    return ctor;
  }

  async start(options: LinuxEngineStartOptions): Promise<void> {
    if (this.emulator) {
      return;
    }
    const manifest = options.manifest;
    if (!manifest) {
      throw new GamError('invalid_path', 'V86LinuxEngine requires a resolved LinuxImageManifest');
    }

    const t0 = performance.now();
    const V86Ctor = await this.resolveConstructor();
    const wasmBytes = manifest.wasm.bytes;

    const v86Opts: V86Options = {
      wasm_fn: async (imports: WebAssembly.Imports): Promise<WebAssembly.Exports> => {
        const result = await WebAssembly.instantiate(toArrayBuffer(wasmBytes), imports);
        return result.instance.exports;
      },
      memory_size: manifest.memorySizeBytes,
      vga_memory_size: manifest.vgaMemorySizeBytes,
      cmdline:
        manifest.cmdline ??
        'console=ttyS0 tsc=reliable mitigations=off random.trust_cpu=on',
      filesystem: {},
      autostart: true,
      disable_keyboard: true,
      disable_mouse: true,
      disable_speaker: true,
      disable_jit: this.config.disableJit ?? false,
    };

    if (manifest.bios) v86Opts.bios = { buffer: toArrayBuffer(manifest.bios.bytes) };
    if (manifest.vgaBios) v86Opts.vga_bios = { buffer: toArrayBuffer(manifest.vgaBios.bytes) };
    if (manifest.bzimage) v86Opts.bzimage = { buffer: toArrayBuffer(manifest.bzimage.bytes) };
    if (manifest.initrd) v86Opts.initrd = { buffer: toArrayBuffer(manifest.initrd.bytes) };
    if (manifest.cdrom) v86Opts.cdrom = { buffer: toArrayBuffer(manifest.cdrom.bytes) };
    if (manifest.hda) v86Opts.hda = { buffer: toArrayBuffer(manifest.hda.bytes) };

    this.memoryBytes = manifest.memorySizeBytes;

    const emu = new V86Ctor(v86Opts);
    this.emulator = emu;

    this.serialHandler = (raw: unknown) => {
      const byte = typeof raw === 'number' ? raw & 0xff : 0;
      const chunk = new Uint8Array([byte]);
      for (const listener of this.listeners) {
        listener(chunk);
      }
    };
    emu.add_listener('serial0-output-byte', this.serialHandler);

    const bootTimeoutMs = options.bootTimeoutMs ?? 30_000;
    await this.waitForReady(emu, bootTimeoutMs);
    await this.syncFromWorkspace(options.initialWorkspaceFiles);

    if (!this.config.skipBootPrompt && (manifest.bzimage || manifest.cdrom || manifest.hda)) {
      await this.waitForBootPrompt(this.config.bootPrompt ?? /[#\$]\s*$/, bootTimeoutMs);
    }

    this.bootMs = Math.round(performance.now() - t0);
  }

  private waitForReady(emu: V86InstanceLike, timeoutMs: number): Promise<void> {
    return new Promise<void>((resolve, reject) => {
      let settled = false;
      const timer = setTimeout(() => {
        if (!settled) {
          settled = true;
          emu.remove_listener('emulator-ready', onReady);
          reject(new GamError('outcome_unknown', `v86 emulator-ready timed out after ${timeoutMs}ms`));
        }
      }, timeoutMs);
      const onReady = () => {
        if (!settled) {
          settled = true;
          clearTimeout(timer);
          emu.remove_listener('emulator-ready', onReady);
          resolve();
        }
      };
      emu.add_listener('emulator-ready', onReady);
    });
  }

  private waitForBootPrompt(promptRe: RegExp, timeoutMs: number): Promise<void> {
    return new Promise<void>((resolve, reject) => {
      const decoder = new TextDecoder();
      let buf = '';
      let settled = false;
      const timer = setTimeout(() => {
        if (!settled) {
          settled = true;
          off();
          reject(new GamError('outcome_unknown', `Linux guest boot prompt timed out after ${timeoutMs}ms`));
        }
      }, timeoutMs);

      const off = this.onSerialOutput((chunk) => {
        buf += decoder.decode(chunk, { stream: true });
        if (buf.length > 8192) {
          buf = buf.slice(-4096);
        }
        if (promptRe.test(buf) && !settled) {
          settled = true;
          clearTimeout(timer);
          off();
          resolve();
        }
      });
    });
  }

  sendSerial(data: Uint8Array | string): void {
    if (!this.emulator) {
      throw new GamError('closed', 'v86 engine is not running');
    }
    if (typeof data === 'string') {
      this.emulator.serial0_send(data);
    } else if (typeof this.emulator.serial_send_bytes === 'function') {
      this.emulator.serial_send_bytes(0, data);
    } else {
      this.emulator.serial0_send(new TextDecoder().decode(data));
    }
  }

  onSerialOutput(listener: (chunk: Uint8Array) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  private ensure9pDir(fs9p: V86Fs9pLike, fullDirPath: string): void {
    const clean = fullDirPath.replace(/^\/+|\/+$/g, '');
    if (!clean) return;
    const parts = clean.split('/');
    let curPath = '';
    for (const part of parts) {
      const nextPath = `${curPath}/${part}`;
      const found = fs9p.SearchPath(nextPath);
      if (found.id === -1) {
        const parent = curPath === '' ? 0 : fs9p.SearchPath(curPath).id;
        if (parent !== -1) {
          fs9p.CreateDirectory(part, parent);
        }
      }
      curPath = nextPath;
    }
  }

  private async remove9pFile(fs9p: V86Fs9pLike, fullPath: string): Promise<void> {
    if (typeof fs9p.Unlink !== 'function') return;
    const info = fs9p.SearchPath(fullPath);
    if (info.id === -1 || info.parentid === -1) return;
    const inode = fs9p.GetInode(info.id);
    if (isDirInode(inode)) return;
    const name = fullPath.slice(fullPath.lastIndexOf('/') + 1);
    fs9p.Unlink(info.parentid, name);
    if (typeof fs9p.DeleteData === 'function') {
      await fs9p.DeleteData(info.id);
    }
  }

  async syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void> {
    if (!this.emulator) {
      throw new GamError('closed', 'v86 engine is not running');
    }
    const t0 = performance.now();
    const fs9p = this.emulator.fs9p;
    if (fs9p) {
      this.ensure9pDir(fs9p, this.workspaceMount);
    }

    // Remove previously synced files that no longer exist in OPFS.
    if (fs9p) {
      for (const prev of [...this.trackedPaths]) {
        if (!files.has(prev)) {
          await this.remove9pFile(fs9p, `${this.workspaceMount}/${prev}`);
          this.trackedPaths.delete(prev);
        }
      }
    }

    for (const [rel, data] of files.entries()) {
      const cleanRel = rel.replace(/^\/+/, '');
      const fullPath = `${this.workspaceMount}/${cleanRel}`;
      const lastSlash = fullPath.lastIndexOf('/');
      if (fs9p && lastSlash > 0) {
        this.ensure9pDir(fs9p, fullPath.slice(0, lastSlash));
      }
      // Unlink and free prior inode buffer before create_file so v86 9pfs does not leak inodedata on overwrite.
      if (fs9p) {
        await this.remove9pFile(fs9p, fullPath);
      }
      await this.emulator.create_file(fullPath, data.slice());
      this.trackedPaths.add(cleanRel);
    }
    this.lastSyncMs = Math.round(performance.now() - t0);
  }

  async syncToWorkspace(): Promise<Map<string, Uint8Array>> {
    if (!this.emulator) {
      throw new GamError('closed', 'v86 engine is not running');
    }
    const t0 = performance.now();
    const out = new Map<string, Uint8Array>();
    const fs9p = this.emulator.fs9p;

    if (fs9p && typeof fs9p.read_dir === 'function') {
      const walk = async (dirPath: string, relPrefix: string): Promise<void> => {
        const names = fs9p.read_dir?.(dirPath) ?? [];
        for (const name of names) {
          const fullPath = `${dirPath}/${name}`;
          const relPath = relPrefix === '' ? name : `${relPrefix}/${name}`;
          const found = fs9p.SearchPath(fullPath);
          if (found.id === -1) continue;
          const inode = fs9p.GetInode(found.id);
          if (isDirInode(inode)) {
            await walk(fullPath, relPath);
          } else {
            const bytes = await this.emulator!.read_file(fullPath);
            out.set(relPath, new Uint8Array(bytes));
          }
        }
      };
      const mountInfo = fs9p.SearchPath(this.workspaceMount);
      if (mountInfo.id !== -1) {
        await walk(this.workspaceMount, '');
      }
    } else {
      for (const rel of this.trackedPaths) {
        try {
          const bytes = await this.emulator.read_file(`${this.workspaceMount}/${rel}`);
          out.set(rel, new Uint8Array(bytes));
        } catch {
          // Deleted inside guest.
        }
      }
    }

    this.trackedPaths.clear();
    for (const k of out.keys()) {
      this.trackedPaths.add(k);
    }
    this.lastSyncMs = Math.round(performance.now() - t0);
    return out;
  }

  interrupt(): void {
    if (this.emulator) {
      this.sendSerial(new Uint8Array([0x03])); // Ctrl-C (ETX)
    }
  }

  async destroy(): Promise<void> {
    const emu = this.emulator;
    this.emulator = null;
    if (emu) {
      if (this.serialHandler) {
        emu.remove_listener('serial0-output-byte', this.serialHandler);
        this.serialHandler = null;
      }
      await emu.destroy();
    }
    this.listeners.clear();
    this.trackedPaths.clear();
  }

  metrics(): LinuxMetrics {
    return {
      bootMs: this.bootMs,
      memoryBytes: this.memoryBytes,
      lastSyncMs: this.lastSyncMs,
    };
  }
}
