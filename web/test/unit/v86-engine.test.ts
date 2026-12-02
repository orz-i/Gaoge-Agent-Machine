import type { V86Options } from 'v86';
import { describe, expect, it } from 'vitest';
import { Container2WasmEngine } from '../../src/linux/c2w-engine.js';
import type { ResolvedLinuxManifest } from '../../src/linux/image-cache.js';
import {
  V86LinuxEngine,
  type V86Fs9pLike,
  type V86InstanceLike,
} from '../../src/linux/v86-engine.js';
import { buildWasiEchoModule } from '../fixtures/wasi-fixtures.js';

class Mock9pFs implements V86Fs9pLike {
  private nextId = 1;
  private readonly dirs = new Map<string, { id: number; parentid: number; children: Map<string, number> }>();
  private readonly files = new Map<string, { id: number; parentid: number; data: Uint8Array }>();
  private readonly idToPath = new Map<number, string>();

  constructor() {
    this.dirs.set('', { id: 0, parentid: -1, children: new Map() });
    this.idToPath.set(0, '');
  }

  private norm(p: string): string {
    return p.replace(/^\/+|\/+$/g, '');
  }

  SearchPath(path: string): { id: number; parentid: number } {
    const clean = this.norm(path);
    const d = this.dirs.get(clean);
    if (d) return { id: d.id, parentid: d.parentid };
    const f = this.files.get(clean);
    if (f) return { id: f.id, parentid: f.parentid };
    const slash = clean.lastIndexOf('/');
    const parentPath = slash === -1 ? '' : clean.slice(0, slash);
    const parent = this.dirs.get(parentPath);
    return { id: -1, parentid: parent ? parent.id : -1 };
  }

  GetInode(id: number) {
    const p = this.idToPath.get(id) ?? '';
    const d = this.dirs.get(p);
    if (d) return { mode: 0o040755, size: 0, direntries: d.children };
    const f = this.files.get(p);
    return { mode: 0o100644, size: f?.data.byteLength ?? 0 };
  }

  CreateDirectory(name: string, parentId: number): number {
    const parentPath = this.idToPath.get(parentId) ?? '';
    const full = parentPath === '' ? name : `${parentPath}/${name}`;
    const existing = this.dirs.get(full);
    if (existing) return existing.id;
    const id = this.nextId++;
    this.dirs.set(full, { id, parentid: parentId, children: new Map() });
    this.idToPath.set(id, full);
    this.dirs.get(parentPath)?.children.set(name, id);
    return id;
  }

  writeFile(path: string, data: Uint8Array): void {
    const clean = this.norm(path);
    const slash = clean.lastIndexOf('/');
    const parentPath = slash === -1 ? '' : clean.slice(0, slash);
    const name = slash === -1 ? clean : clean.slice(slash + 1);
    const parent = this.dirs.get(parentPath);
    if (!parent) throw new Error(`missing parent ${parentPath}`);
    const existing = this.files.get(clean);
    if (existing) {
      existing.data = data.slice();
      return;
    }
    const id = this.nextId++;
    this.files.set(clean, { id, parentid: parent.id, data: data.slice() });
    this.idToPath.set(id, clean);
    parent.children.set(name, id);
  }

  readFile(path: string): Uint8Array {
    const f = this.files.get(this.norm(path));
    if (!f) throw new Error(`not found: ${path}`);
    return f.data.slice();
  }

  Unlink(parentId: number, name: string): number {
    const parentPath = this.idToPath.get(parentId) ?? '';
    const full = parentPath === '' ? name : `${parentPath}/${name}`;
    this.dirs.get(parentPath)?.children.delete(name);
    this.files.delete(full);
    return 0;
  }

  read_dir(path: string): string[] | undefined {
    const d = this.dirs.get(this.norm(path));
    if (!d) return undefined;
    return Array.from(d.children.keys());
  }
}

class FakeV86 implements V86InstanceLike {
  readonly fs9p = new Mock9pFs();
  readonly listeners = new Map<string, Set<(arg: unknown) => void>>();
  readonly sent: string[] = [];
  destroyed = false;

  constructor(options: V86Options) {
    queueMicrotask(async () => {
      // Verify wasm_fn receives OPFS bytes and compiles cleanly if provided.
      if (options.wasm_fn) {
        await options.wasm_fn({});
      }
      this.emit('emulator-ready', undefined);
      setTimeout(() => {
        for (const ch of 'alpine:~ # ') {
          this.emit('serial0-output-byte', ch.charCodeAt(0));
        }
      }, 5);
    });
  }

  emit(event: string, arg: unknown): void {
    for (const fn of this.listeners.get(event) ?? []) {
      fn(arg);
    }
  }

  add_listener(event: string, listener: (arg: unknown) => void): void {
    const set = this.listeners.get(event) ?? new Set();
    set.add(listener);
    this.listeners.set(event, set);
  }

  remove_listener(event: string, listener: (arg: unknown) => void): void {
    this.listeners.get(event)?.delete(listener);
  }

  serial0_send(data: string): void {
    this.sent.push(data);
  }

  async create_file(file: string, data: Uint8Array): Promise<void> {
    this.fs9p.writeFile(file, data);
  }

  async read_file(file: string): Promise<Uint8Array> {
    return this.fs9p.readFile(file);
  }

  async destroy(): Promise<void> {
    this.destroyed = true;
  }
}

// Minimal valid empty WebAssembly module (8 bytes) for wasm_fn verification.
const EMPTY_WASM = new Uint8Array([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]);

describe('V86LinuxEngine (Phase 2)', () => {
  it('boots via wasm_fn, syncs nested 9pfs workspace files bidirectionally, and handles serial + Ctrl-C', async () => {
    let instance!: FakeV86;
    const engine = new V86LinuxEngine({
      v86Constructor: class extends FakeV86 {
        constructor(opts: V86Options) {
          super(opts);
          instance = this;
        }
      },
    });

    const manifest: ResolvedLinuxManifest = {
      id: 'alpine-fake',
      wasm: { name: 'v86.wasm', sha256: '0'.repeat(64), bytes: EMPTY_WASM, fromCache: true },
      bzimage: { name: 'bzImage', sha256: '1'.repeat(64), bytes: new Uint8Array([1, 2]), fromCache: true },
      memorySizeBytes: 128 * 1024 * 1024,
      vgaMemorySizeBytes: 2 * 1024 * 1024,
    };

    const initial = new Map<string, Uint8Array>([
      ['src/hello.txt', new TextEncoder().encode('from-host')],
    ]);

    await engine.start({ manifest, initialWorkspaceFiles: initial });

    // Verify nested file was hydrated into 9pfs `/workspace/src/hello.txt`.
    expect(new TextDecoder().decode(await instance.read_file('/workspace/src/hello.txt'))).toBe('from-host');

    // Simulate guest creating a new file in 9pfs.
    instance.fs9p.CreateDirectory('build', instance.fs9p.SearchPath('/workspace').id);
    await instance.create_file('/workspace/build/out.txt', new TextEncoder().encode('from-guest'));

    const syncedBack = await engine.syncToWorkspace();
    expect(new TextDecoder().decode(syncedBack.get('src/hello.txt'))).toBe('from-host');
    expect(new TextDecoder().decode(syncedBack.get('build/out.txt'))).toBe('from-guest');

    // Verify serial send and Ctrl-C interrupt.
    engine.sendSerial('ls\n');
    engine.interrupt();
    expect(instance.sent).toEqual(['ls\n', '\x03']);

    await engine.destroy();
    expect(instance.destroyed).toBe(true);
  });
});

describe('Container2WasmEngine (Phase 2)', () => {
  it('runs a WASI module and streams serial output', async () => {
    const wasm = buildWasiEchoModule('c2w-hello\n', 0);
    const manifest: ResolvedLinuxManifest = {
      id: 'c2w-test',
      wasm: { name: 'c2w.wasm', sha256: 'a'.repeat(64), bytes: wasm, fromCache: false },
      memorySizeBytes: 64 * 1024 * 1024,
      vgaMemorySizeBytes: 0,
    };

    const engine = new Container2WasmEngine();
    await engine.start({
      manifest,
      initialWorkspaceFiles: new Map([['a.txt', new TextEncoder().encode('ok')]]),
    });

    const received = await new Promise<string>((resolve) => {
      engine.onSerialOutput((chunk) => resolve(new TextDecoder().decode(chunk)));
      engine.sendSerial('ignored\n');
    });
    expect(received).toBe('c2w-hello\n');
    const out = await engine.syncToWorkspace();
    expect(new TextDecoder().decode(out.get('a.txt'))).toBe('ok');
    await engine.destroy();
  });
});
