import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import type { V86Options } from 'v86';
import { describe, expect, it } from 'vitest';
import { Container2WasmEngine } from '../../src/linux/c2w-engine.js';
import type { ResolvedLinuxManifest } from '../../src/linux/image-cache.js';
import { buildSerialCommandScript, SerialFrameParser } from '../../src/linux/serial-protocol.js';
import { V86LinuxEngine, type V86Fs9pLike, type V86InstanceLike } from '../../src/linux/v86-engine.js';
import {
  WebContainerPosixAdapter,
  type WebContainerFileSystemTree,
  type WebContainerLike,
} from '../../src/posix/webcontainer-adapter.js';
import { runPyodideInWorker } from '../../src/wasi/pyodide-runner.js';
import { ERRNO_INVAL, ERRNO_ISDIR, ERRNO_NOTDIR, ERRNO_NOTEMPTY, SandboxVfs } from '../../src/wasi/vfs.js';

describe('Stage 3 hardening: VFS rename, delta sync, 9pfs cleanup, and c2w errors', () => {
  it('blocks SandboxVfs.rename self-nesting cycle and POSIX target mismatches (M-3)', () => {
    const vfs = new SandboxVfs();
    vfs.mkdir('dir/sub', true);
    vfs.writeFile('dir/keep.txt', new TextEncoder().encode('safe'), { create: true });
    vfs.writeFile('plain.txt', new TextEncoder().encode('file'), { create: true });

    expect(() => vfs.rename('dir', 'dir/sub/moved')).toThrowError(
      expect.objectContaining({ errno: ERRNO_INVAL }),
    );
    // Original tree must remain completely intact after rejected cycle rename.
    expect(new TextDecoder().decode(vfs.readFile('dir/keep.txt'))).toBe('safe');

    // Reject file-over-dir, dir-over-file, and dir-over-nonempty-dir.
    expect(() => vfs.rename('plain.txt', 'dir')).toThrowError(
      expect.objectContaining({ errno: ERRNO_ISDIR }),
    );
    expect(() => vfs.rename('dir', 'plain.txt')).toThrowError(
      expect.objectContaining({ errno: ERRNO_NOTDIR }),
    );
    vfs.mkdir('other', false);
    expect(() => vfs.rename('other', 'dir')).toThrowError(
      expect.objectContaining({ errno: ERRNO_NOTEMPTY }),
    );
  });

  it('propagates Python deletions and avoids dirtying untouched files in Pyodide syncOut (M-2)', async () => {
    const vfs = new SandboxVfs();
    vfs.seedFile('untouched.txt', new TextEncoder().encode('same'));
    vfs.seedFile('obsolete.txt', new TextEncoder().encode('remove-me'));
    vfs.seedDir('olddir');
    vfs.seedFile('modified.txt', new TextEncoder().encode('v1'));

    const fixtureDirUrl = pathToFileURL(resolve(__dirname, '../fixtures/mock-pyodide')).href;
    const res = await runPyodideInWorker({
      indexURL: fixtureDirUrl,
      args: ['python', '-c', 'DELETE_AND_UPDATE'],
      vfs,
    });

    expect(res.exitCode).toBe(0);
    expect(new TextDecoder().decode(res.stdout).trim()).toBe('py-delta-ok');
    expect(vfs.lookup('obsolete.txt')).toBeUndefined();
    expect(vfs.lookup('olddir')).toBeUndefined();
    expect(vfs.deletedPaths.has('obsolete.txt')).toBe(true);
    expect(vfs.deletedPaths.has('olddir')).toBe(true);
    expect(vfs.dirtyFiles.has('untouched.txt')).toBe(false);
    expect(vfs.dirtyFiles.has('modified.txt')).toBe(true);
    expect(vfs.dirtyFiles.has('created.txt')).toBe(true);
    expect(new TextDecoder().decode(vfs.readFile('modified.txt'))).toBe('v2');
    expect(new TextDecoder().decode(vfs.readFile('created.txt'))).toBe('brand-new');
  });

  it('prevents zombie file resurrection in WebContainerPosixAdapter.syncFromWorkspace (M-2)', async () => {
    const store = new Map<string, Uint8Array>();
    const mountTree = (tree: WebContainerFileSystemTree, prefix = '') => {
      for (const [k, node] of Object.entries(tree)) {
        const rel = prefix ? `${prefix}/${k}` : k;
        if ('directory' in node) {
          mountTree(node.directory, rel);
        } else {
          const val = node.file.contents;
          store.set(rel, typeof val === 'string' ? new TextEncoder().encode(val) : val.slice());
        }
      }
    };

    const fakeWc: WebContainerLike = {
      async mount(tree) {
        mountTree(tree);
      },
      fs: {
        async readdir(dirPath) {
          const prefix = dirPath === '.' ? '' : `${dirPath}/`;
          const seen = new Map<string, boolean>();
          for (const k of store.keys()) {
            if (!k.startsWith(prefix)) continue;
            const rest = k.slice(prefix.length);
            const slash = rest.indexOf('/');
            if (slash === -1) seen.set(rest, false);
            else seen.set(rest.slice(0, slash), true);
          }
          return [...seen.entries()].map(([name, isDir]) => ({
            name,
            isDirectory: () => isDir,
            isFile: () => !isDir,
          }));
        },
        async readFile(p) {
          return store.get(p)!.slice();
        },
        async rm(p) {
          store.delete(p);
          for (const k of [...store.keys()]) {
            if (k.startsWith(`${p}/`)) store.delete(k);
          }
        },
      },
      async spawn() {
        throw new Error('unused');
      },
      teardown() {},
    };

    const adapter = new WebContainerPosixAdapter({ boot: async () => fakeWc });
    await adapter.start(
      new Map([
        ['keep.txt', new TextEncoder().encode('yes')],
        ['deleted.txt', new TextEncoder().encode('gone')],
      ]),
    );
    expect(store.has('deleted.txt')).toBe(true);

    // Host removes `deleted.txt` from OPFS -> syncFromWorkspace must unlink it from WebContainer.
    await adapter.syncFromWorkspace(new Map([['keep.txt', new TextEncoder().encode('yes')]]));
    const back = await adapter.syncToWorkspace();
    expect(back.has('deleted.txt')).toBe(false);
    expect(new TextDecoder().decode(back.get('keep.txt'))).toBe('yes');
    await adapter.destroy();
  });

  it('unlinks and frees 9pfs inode data before overwriting files in V86LinuxEngine (M-2)', async () => {
    const freedInodes: number[] = [];
    let nextId = 1;
    const dirs = new Map<string, { id: number; parentid: number; children: Map<string, number> }>([
      ['', { id: 0, parentid: -1, children: new Map() }],
    ]);
    const files = new Map<string, { id: number; parentid: number; data: Uint8Array }>();
    const idToPath = new Map<number, string>([[0, '']]);
    const norm = (p: string) => p.replace(/^\/+|\/+$/g, '');

    const fs9p: V86Fs9pLike = {
      SearchPath(p) {
        const c = norm(p);
        const d = dirs.get(c);
        if (d) return { id: d.id, parentid: d.parentid };
        const f = files.get(c);
        if (f) return { id: f.id, parentid: f.parentid };
        const slash = c.lastIndexOf('/');
        const parent = dirs.get(slash === -1 ? '' : c.slice(0, slash));
        return { id: -1, parentid: parent ? parent.id : -1 };
      },
      GetInode(id) {
        const p = idToPath.get(id) ?? '';
        const d = dirs.get(p);
        if (d) return { mode: 0o040755, size: 0, direntries: d.children };
        return { mode: 0o100644, size: files.get(p)?.data.byteLength ?? 0 };
      },
      CreateDirectory(name, parentId) {
        const pp = idToPath.get(parentId) ?? '';
        const full = pp ? `${pp}/${name}` : name;
        const ex = dirs.get(full);
        if (ex) return ex.id;
        const id = nextId++;
        dirs.set(full, { id, parentid: parentId, children: new Map() });
        idToPath.set(id, full);
        dirs.get(pp)?.children.set(name, id);
        return id;
      },
      Unlink(parentId, name) {
        const pp = idToPath.get(parentId) ?? '';
        const full = pp ? `${pp}/${name}` : name;
        dirs.get(pp)?.children.delete(name);
        files.delete(full);
        return 0;
      },
      DeleteData(id) {
        freedInodes.push(id);
      },
      read_dir(p) {
        return Array.from(dirs.get(norm(p))?.children.keys() ?? []);
      },
    };

    class LeakCheckV86 implements V86InstanceLike {
      readonly fs9p = fs9p;
      private readonly listeners = new Map<string, Set<(arg: unknown) => void>>();
      constructor(_opts: V86Options) {
        queueMicrotask(() => {
          for (const fn of this.listeners.get('emulator-ready') ?? []) fn(undefined);
        });
      }
      add_listener(ev: string, fn: (arg: unknown) => void) {
        const s = this.listeners.get(ev) ?? new Set();
        s.add(fn);
        this.listeners.set(ev, s);
      }
      remove_listener(ev: string, fn: (arg: unknown) => void) {
        this.listeners.get(ev)?.delete(fn);
      }
      serial0_send() {}
      async create_file(path: string, data: Uint8Array) {
        const c = norm(path);
        const slash = c.lastIndexOf('/');
        const pp = slash === -1 ? '' : c.slice(0, slash);
        const name = slash === -1 ? c : c.slice(slash + 1);
        const id = nextId++;
        files.set(c, { id, parentid: dirs.get(pp)!.id, data: data.slice() });
        idToPath.set(id, c);
        dirs.get(pp)!.children.set(name, id);
      }
      async read_file(path: string) {
        return files.get(norm(path))!.data.slice();
      }
      async destroy() {}
    }

    const engine = new V86LinuxEngine({ v86Constructor: LeakCheckV86, skipBootPrompt: true });
    const manifest: ResolvedLinuxManifest = {
      id: 'leak-check',
      wasm: {
        name: 'v86.wasm',
        sha256: '0'.repeat(64),
        bytes: new Uint8Array([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]),
        fromCache: true,
      },
      memorySizeBytes: 64 * 1024 * 1024,
      vgaMemorySizeBytes: 0,
    };

    await engine.start({
      manifest,
      initialWorkspaceFiles: new Map([['a.txt', new TextEncoder().encode('v1')]]),
    });
    const firstId = fs9p.SearchPath('/workspace/a.txt').id;

    // Overwrite `a.txt` via syncFromWorkspace -> must unlink & DeleteData(firstId).
    await engine.syncFromWorkspace(new Map([['a.txt', new TextEncoder().encode('v2')]]));
    expect(freedInodes).toContain(firstId);
    const secondId = fs9p.SearchPath('/workspace/a.txt').id;

    // Remove `a.txt` via syncFromWorkspace -> must unlink & DeleteData(secondId).
    await engine.syncFromWorkspace(new Map());
    expect(freedInodes).toContain(secondId);
    await engine.destroy();
  });

  it('handles corrupted wasm in Container2WasmEngine.sendSerial without unhandled rejection (M-4)', async () => {
    const manifest: ResolvedLinuxManifest = {
      id: 'c2w-corrupt',
      wasm: { name: 'bad.wasm', sha256: 'b'.repeat(64), bytes: new Uint8Array([0, 1, 2, 3]), fromCache: false },
      memorySizeBytes: 64 * 1024 * 1024,
      vgaMemorySizeBytes: 0,
    };

    const engine = new Container2WasmEngine();
    await engine.start({ manifest, initialWorkspaceFiles: new Map() });

    const sentinel = 'deadbeef12345678';
    const parser = new SerialFrameParser(sentinel);
    const parsedPromise = new Promise<{ stdout: Uint8Array; stderr: Uint8Array; exitCode: number }>((resolve) => {
      engine.onSerialOutput((chunk) => {
        const res = parser.feed(chunk);
        if (res) resolve(res);
      });
    });

    const script = buildSerialCommandScript({
      sentinel,
      command: { args: ['echo', 'fail'] },
      workspaceMount: '/workspace',
    });
    engine.sendSerial(script);

    const parsed = await parsedPromise;
    expect(parsed.exitCode).toBe(1);
    expect(new TextDecoder().decode(parsed.stderr)).toContain('container2wasm error:');
    await engine.destroy();
  });
});
