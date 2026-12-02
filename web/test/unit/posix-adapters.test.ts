import { describe, expect, it } from 'vitest';
import { BuiltInPosixAdapter } from '../../src/posix/builtin-adapter.js';
import {
  WasmerPosixAdapter,
  type WasmerDirectoryLike,
} from '../../src/posix/wasmer-adapter.js';
import {
  filesToFileSystemTree,
  WebContainerPosixAdapter,
  type WebContainerFileSystemTree,
  type WebContainerLike,
} from '../../src/posix/webcontainer-adapter.js';

describe('BuiltInPosixAdapter (Phase 3)', () => {
  it('supports interactive shell PTY sessions and syncs workspace edits', async () => {
    const adapter = new BuiltInPosixAdapter();
    await adapter.start(new Map([['seed.txt', new TextEncoder().encode('hello')]]));

    const out: string[] = [];
    const proc = await adapter.spawn({
      command: { args: ['/bin/sh'] },
      terminal: { rows: 24, cols: 80 },
      onOutput: (_s, chunk) => out.push(new TextDecoder().decode(chunk)),
    });

    proc.writeInput('cat seed.txt > copy.txt\r');
    proc.writeInput('pwd\r');
    proc.writeInput('exit 0\r');

    const res = await proc.exited;
    expect(res.exitCode).toBe(0);
    expect(out.join('')).toContain('/workspace');
    const synced = await adapter.syncToWorkspace();
    expect(new TextDecoder().decode(synced.get('copy.txt'))).toBe('hello');
    await adapter.destroy();
  });
});

describe('WasmerPosixAdapter (Phase 3)', () => {
  it('hydrates Directory, runs allowlisted WASIX package, streams output, and syncs back', async () => {
    const files = new Map<string, Uint8Array>();
    const dir: WasmerDirectoryLike = {
      async writeFile(p, c) {
        files.set(p, typeof c === 'string' ? new TextEncoder().encode(c) : c.slice());
      },
      async readFile(p) {
        return files.get(p)!.slice();
      },
      async readDir(p) {
        const prefix = p === '' ? '' : `${p}/`;
        const seen = new Set<string>();
        const res: Array<{ name: string; type: 'file' | 'dir' }> = [];
        for (const k of files.keys()) {
          if (!k.startsWith(prefix)) continue;
          const rest = k.slice(prefix.length);
          const slash = rest.indexOf('/');
          const name = slash === -1 ? rest : rest.slice(0, slash);
          if (seen.has(name)) continue;
          seen.add(name);
          res.push({ name, type: slash === -1 ? 'file' : 'dir' });
        }
        return res;
      },
      async createDir() {},
    };

    const adapter = new WasmerPosixAdapter({
      createDirectory: () => dir,
      packages: {
        wasix_tool: {
          entrypoint: {
            async run(opts) {
              const mounted = opts?.mount?.['/workspace'];
              await mounted?.writeFile('from-wasix.txt', 'wasix-ok');
              return {
                stdout: new ReadableStream({
                  start(c) {
                    c.enqueue(new TextEncoder().encode('wasix-stdout\n'));
                    c.close();
                  },
                }),
                async wait() {
                  return { ok: true, code: 0 };
                },
              };
            },
          },
        },
      },
    });

    await adapter.start(new Map([['a/in.txt', new TextEncoder().encode('1')]]));
    const proc = await adapter.spawn({ command: { args: ['wasix_tool', '--flag'] } });
    const res = await proc.exited;
    expect(res.exitCode).toBe(0);
    expect(new TextDecoder().decode(res.stdout)).toBe('wasix-stdout\n');

    const back = await adapter.syncToWorkspace();
    expect(new TextDecoder().decode(back.get('from-wasix.txt'))).toBe('wasix-ok');
    await adapter.destroy();
  });
});

describe('WebContainerPosixAdapter (Phase 3)', () => {
  it('converts flat maps to FileSystemTree, mounts, spawns, resizes, and syncs back', async () => {
    const flat = new Map([['src/index.js', new TextEncoder().encode('console.log(1)')]]);
    const tree = filesToFileSystemTree(flat);
    expect('directory' in tree.src!).toBe(true);

    const store = new Map<string, Uint8Array>();
    let resized: { cols: number; rows: number } | undefined;
    let tornDown = false;

    const flattenTree = (node: WebContainerFileSystemTree, prefix = '') => {
      for (const [name, entry] of Object.entries(node)) {
        const rel = prefix === '' ? name : `${prefix}/${name}`;
        if ('directory' in entry) {
          flattenTree(entry.directory, rel);
        } else {
          const c = entry.file.contents;
          store.set(rel, typeof c === 'string' ? new TextEncoder().encode(c) : c.slice());
        }
      }
    };

    const fakeWc: WebContainerLike = {
      async mount(t) {
        flattenTree(t);
      },
      fs: {
        async readdir(path) {
          const prefix = path === '.' ? '' : `${path}/`;
          const seen = new Set<string>();
          const out: Array<{ name: string; isDirectory(): boolean; isFile(): boolean }> = [];
          for (const k of store.keys()) {
            if (!k.startsWith(prefix)) continue;
            const rest = k.slice(prefix.length);
            const slash = rest.indexOf('/');
            const name = slash === -1 ? rest : rest.slice(0, slash);
            if (seen.has(name)) continue;
            seen.add(name);
            const isDir = slash !== -1;
            out.push({ name, isDirectory: () => isDir, isFile: () => !isDir });
          }
          return out;
        },
        async readFile(path) {
          return store.get(path)!.slice();
        },
        async rm(path) {
          store.delete(path);
        },
      },
      async spawn(cmd, args) {
        store.set('dist/bundle.js', new TextEncoder().encode(`${cmd}:${args.join(',')}`));
        return {
          input: new WritableStream(),
          output: new ReadableStream({
            start(c) {
              c.enqueue('vite built\n');
              c.close();
            },
          }),
          exit: Promise.resolve(0),
          resize(d) {
            resized = d;
          },
          kill() {},
        };
      },
      teardown() {
        tornDown = true;
      },
    };

    const adapter = new WebContainerPosixAdapter({ boot: async () => fakeWc });
    await adapter.start(flat);

    const proc = await adapter.spawn({ command: { args: ['npm', 'run', 'build'] } });
    proc.resize?.({ rows: 30, cols: 100 });
    const res = await proc.exited;
    expect(res.exitCode).toBe(0);
    expect(new TextDecoder().decode(res.stdout)).toBe('vite built\n');
    expect(resized).toEqual({ rows: 30, cols: 100 });

    const out = await adapter.syncToWorkspace();
    expect(new TextDecoder().decode(out.get('dist/bundle.js'))).toBe('npm:run,build');

    await adapter.destroy();
    expect(tornDown).toBe(true);
  });
});
