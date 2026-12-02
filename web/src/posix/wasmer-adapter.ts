import { GamError } from '../errors.js';
import type {
  PosixProcessHandle,
  PosixProcessResult,
  PosixRuntimeAdapter,
  PosixSpawnOptions,
} from './adapter.js';

export interface WasmerDirectoryLike {
  writeFile(path: string, contents: Uint8Array | string): Promise<void>;
  readFile(path: string): Promise<Uint8Array>;
  readDir(path: string): Promise<Array<{ name: string; type: 'file' | 'dir' | string }>>;
  createDir(path: string): Promise<void>;
  removeFile?(path: string): Promise<void>;
  removeDir?(path: string): Promise<void>;
}

export interface WasmerInstanceLike {
  stdin?: WritableStream<Uint8Array>;
  stdout?: ReadableStream<Uint8Array>;
  stderr?: ReadableStream<Uint8Array>;
  wait(): Promise<{ ok: boolean; code: number; stdoutBytes?: Uint8Array; stderrBytes?: Uint8Array }>;
  kill?(): void;
  free?(): void;
}

export interface WasmerPackageLike {
  entrypoint?: {
    run(options?: {
      args?: string[];
      env?: Record<string, string>;
      cwd?: string;
      mount?: Record<string, WasmerDirectoryLike>;
      stdin?: Uint8Array | string;
    }): Promise<WasmerInstanceLike>;
  };
}

export interface WasmerPosixAdapterConfig {
  /** Factory creating an in-memory Wasmer Directory (`new Directory()`). */
  createDirectory: () => Promise<WasmerDirectoryLike> | WasmerDirectoryLike;
  /** Explicitly allowlisted WASIX packages keyed by command name (`argv[0]`). */
  packages: Record<string, WasmerPackageLike>;
  workspaceMount?: string;
}

/**
 * Open-source WASIX adapter (`@wasmer/sdk`) plugging into `BrowserPosixMachine`.
 * Requires callers to pass explicitly allowlisted WASIX packages; never fetches
 * arbitrary registry packages implicitly.
 */
export class WasmerPosixAdapter implements PosixRuntimeAdapter {
  readonly kind = 'wasmer-wasix' as const;
  private readonly config: WasmerPosixAdapterConfig;
  private readonly mountPath: string;
  private dir: WasmerDirectoryLike | null = null;

  constructor(config: WasmerPosixAdapterConfig) {
    this.config = config;
    this.mountPath = config.workspaceMount ?? '/workspace';
  }

  async start(initialFiles: Map<string, Uint8Array>): Promise<void> {
    await this.syncFromWorkspace(initialFiles);
  }

  async syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void> {
    const dir = await this.config.createDirectory();
    const createdDirs = new Set<string>();
    for (const [rel, data] of files.entries()) {
      const parts = rel.split('/');
      let prefix = '';
      for (let i = 0; i < parts.length - 1; i++) {
        prefix = prefix === '' ? parts[i]! : `${prefix}/${parts[i]!}`;
        if (!createdDirs.has(prefix)) {
          await dir.createDir(prefix);
          createdDirs.add(prefix);
        }
      }
      await dir.writeFile(rel, data.slice());
    }
    this.dir = dir;
  }

  async syncToWorkspace(): Promise<Map<string, Uint8Array>> {
    if (!this.dir) {
      return new Map();
    }
    const out = new Map<string, Uint8Array>();
    const dir = this.dir;
    const walk = async (rel: string): Promise<void> => {
      const entries = await dir.readDir(rel);
      for (const entry of entries) {
        const child = rel === '' ? entry.name : `${rel}/${entry.name}`;
        if (entry.type === 'dir' || entry.type === 'directory') {
          await walk(child);
        } else {
          out.set(child, new Uint8Array(await dir.readFile(child)));
        }
      }
    };
    await walk('');
    return out;
  }

  async spawn(options: PosixSpawnOptions): Promise<PosixProcessHandle> {
    if (!this.dir) {
      throw new GamError('closed', 'WasmerPosixAdapter is not started');
    }
    const name = options.command.args[0] ?? '';
    const pkg = this.config.packages[name];
    if (!pkg?.entrypoint) {
      throw new GamError('denied', `WASIX command "${name}" is not in the allowlisted package map`);
    }

    const cwd =
      options.command.dir && options.command.dir !== '.'
        ? `${this.mountPath}/${options.command.dir}`
        : this.mountPath;

    const instance = await pkg.entrypoint.run({
      args: options.command.args.slice(1),
      env: options.command.env,
      cwd,
      mount: { [this.mountPath]: this.dir },
      stdin: options.stdin,
    });

    const outChunks: Uint8Array[] = [];
    const errChunks: Uint8Array[] = [];
    let cancelled = false;

    const pump = async (
      stream: ReadableStream<Uint8Array> | undefined,
      streamName: 'stdout' | 'stderr',
      target: Uint8Array[],
    ): Promise<void> => {
      if (!stream) return;
      const reader = stream.getReader();
      try {
        while (true) {
          const { done, value } = await reader.read();
          if (done) break;
          if (value && value.byteLength > 0) {
            const copy = value.slice();
            target.push(copy);
            options.onOutput?.(streamName, copy);
          }
        }
      } finally {
        reader.releaseLock();
      }
    };

    const stdoutDone = pump(instance.stdout, 'stdout', outChunks);
    const stderrDone = pump(instance.stderr, 'stderr', errChunks);

    const exited: Promise<PosixProcessResult> = instance.wait().then(async (res) => {
      await Promise.allSettled([stdoutDone, stderrDone]);
      const merge = (chunks: Uint8Array[], fallback?: Uint8Array): Uint8Array => {
        if (chunks.length === 0 && fallback) return fallback.slice();
        const total = chunks.reduce((acc, c) => acc + c.byteLength, 0);
        const out = new Uint8Array(total);
        let off = 0;
        for (const c of chunks) {
          out.set(c, off);
          off += c.byteLength;
        }
        return out;
      };
      return {
        exitCode: cancelled ? -1 : res.code,
        stdout: merge(outChunks, res.stdoutBytes),
        stderr: merge(errChunks, res.stderrBytes),
        cancelled,
      };
    });

    const stdinWriter = instance.stdin?.getWriter();

    return {
      writeInput: (data) => {
        if (!stdinWriter) return;
        const bytes = typeof data === 'string' ? new TextEncoder().encode(data) : data;
        void stdinWriter.write(bytes);
      },
      kill: () => {
        cancelled = true;
        instance.kill?.();
        instance.free?.();
      },
      exited,
    };
  }

  async destroy(): Promise<void> {
    this.dir = null;
  }
}
