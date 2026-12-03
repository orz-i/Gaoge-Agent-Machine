import { GamError } from '../errors.js';
import type { TerminalSize } from '../types.js';
import type {
  PosixProcessHandle,
  PosixProcessResult,
  PosixRuntimeAdapter,
  PosixSpawnOptions,
} from './adapter.js';

export type WebContainerTreeNode =
  | { file: { contents: Uint8Array | string } }
  | { directory: Record<string, WebContainerTreeNode> };

export type WebContainerFileSystemTree = Record<string, WebContainerTreeNode>;

export interface WebContainerDirEntLike {
  readonly name: string;
  isDirectory(): boolean;
  isFile(): boolean;
}

export interface WebContainerProcessLike {
  readonly input: WritableStream<string>;
  readonly output: ReadableStream<string>;
  readonly exit: Promise<number>;
  resize(dimensions: { cols: number; rows: number }): void;
  kill(): void;
}

export interface WebContainerLike {
  mount(tree: WebContainerFileSystemTree): Promise<void>;
  fs: {
    readdir(path: string, options: { withFileTypes: true }): Promise<WebContainerDirEntLike[]>;
    readFile(path: string): Promise<Uint8Array>;
    rm(path: string, options?: { recursive?: boolean; force?: boolean }): Promise<void>;
  };
  spawn(
    command: string,
    args: string[],
    options?: {
      cwd?: string;
      env?: Record<string, string>;
      terminal?: { cols: number; rows: number };
    },
  ): Promise<WebContainerProcessLike>;
  teardown(): void;
}

export interface WebContainerPosixAdapterConfig {
  /** Caller-supplied boot function (e.g. `() => WebContainer.boot()`). */
  boot: () => Promise<WebContainerLike>;
}

/**
 * Converts a flat OPFS snapshot (`Map<relPath, Uint8Array>`) into StackBlitz
 * WebContainer's nested `FileSystemTree` format.
 */
export function filesToFileSystemTree(files: Map<string, Uint8Array>): WebContainerFileSystemTree {
  const root: WebContainerFileSystemTree = {};
  for (const [rel, data] of files.entries()) {
    const parts = rel.replace(/^\/+/, '').split('/').filter(Boolean);
    if (parts.length === 0) continue;
    let cur = root;
    for (let i = 0; i < parts.length - 1; i++) {
      const seg = parts[i]!;
      const existing = cur[seg];
      if (!existing || !('directory' in existing)) {
        cur[seg] = { directory: {} };
      }
      cur = (cur[seg] as { directory: WebContainerFileSystemTree }).directory;
    }
    cur[parts[parts.length - 1]!] = { file: { contents: data.slice() } };
  }
  return root;
}

/**
 * Zero-dependency structural adapter for optional commercial/OSS StackBlitz
 * WebContainers (`@webcontainer/api`). Keeps GAM itself 100% free of commercial
 * SDK dependencies while supporting seamless OPFS workspace sync and PTY bridging.
 */
export class WebContainerPosixAdapter implements PosixRuntimeAdapter {
  readonly kind = 'webcontainer' as const;
  private readonly config: WebContainerPosixAdapterConfig;
  private wc: WebContainerLike | null = null;
  private readonly syncedPaths = new Set<string>();

  constructor(config: WebContainerPosixAdapterConfig) {
    this.config = config;
  }

  async start(initialFiles: Map<string, Uint8Array>): Promise<void> {
    this.wc = await this.config.boot();
    this.syncedPaths.clear();
    await this.syncFromWorkspace(initialFiles);
  }

  async syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void> {
    if (!this.wc) {
      throw new GamError('closed', 'WebContainerPosixAdapter is not started');
    }
    // Remove entries previously synced into WebContainer that no longer exist in OPFS
    // so `wc.mount()` (which merges) cannot resurrect deleted files on the next syncToWorkspace().
    const normalized = new Map<string, Uint8Array>();
    for (const [rel, data] of files.entries()) {
      const clean = rel.replace(/^\/+/, '');
      if (clean) normalized.set(clean, data);
    }
    for (const prev of [...this.syncedPaths]) {
      if (!normalized.has(prev)) {
        await this.wc.fs.rm(prev, { recursive: true, force: true }).catch(() => {});
        this.syncedPaths.delete(prev);
      }
    }
    await this.wc.mount(filesToFileSystemTree(normalized));
    for (const rel of normalized.keys()) {
      this.syncedPaths.add(rel);
    }
  }

  async syncToWorkspace(): Promise<Map<string, Uint8Array>> {
    if (!this.wc) {
      return new Map();
    }
    const wc = this.wc;
    const out = new Map<string, Uint8Array>();
    const walk = async (dirPath: string, relPrefix: string): Promise<void> => {
      const entries = await wc.fs.readdir(dirPath, { withFileTypes: true });
      for (const entry of entries) {
        const full = dirPath === '.' ? entry.name : `${dirPath}/${entry.name}`;
        const rel = relPrefix === '' ? entry.name : `${relPrefix}/${entry.name}`;
        if (entry.isDirectory()) {
          await walk(full, rel);
        } else if (entry.isFile()) {
          out.set(rel, new Uint8Array(await wc.fs.readFile(full)));
        }
      }
    };
    await walk('.', '');
    this.syncedPaths.clear();
    for (const k of out.keys()) {
      this.syncedPaths.add(k);
    }
    return out;
  }

  async spawn(options: PosixSpawnOptions): Promise<PosixProcessHandle> {
    if (!this.wc) {
      throw new GamError('closed', 'WebContainerPosixAdapter is not started');
    }
    const [cmd, ...args] = options.command.args;
    if (!cmd) {
      throw new GamError('invalid_path', 'command argv is required');
    }

    const proc = await this.wc.spawn(cmd, args, {
      cwd: options.command.dir || undefined,
      env: options.command.env,
      terminal: options.terminal,
    });

    const enc = new TextEncoder();
    const outChunks: Uint8Array[] = [];
    let cancelled = false;

    const reader = proc.output.getReader();
    const outputDone = (async () => {
      try {
        while (true) {
          const { done, value } = await reader.read();
          if (done) break;
          if (value) {
            const bytes = enc.encode(value);
            outChunks.push(bytes);
            options.onOutput?.('stdout', bytes);
          }
        }
      } finally {
        reader.releaseLock();
      }
    })();

    const writer = proc.input.getWriter();
    if (options.stdin && options.stdin.byteLength > 0) {
      void writer.write(new TextDecoder().decode(options.stdin));
    }

    const exited: Promise<PosixProcessResult> = proc.exit.then(async (code) => {
      await outputDone.catch(() => {});
      writer.releaseLock();
      const total = outChunks.reduce((acc, c) => acc + c.byteLength, 0);
      const stdout = new Uint8Array(total);
      let off = 0;
      for (const c of outChunks) {
        stdout.set(c, off);
        off += c.byteLength;
      }
      return {
        exitCode: cancelled ? -1 : code,
        stdout,
        stderr: new Uint8Array(0),
        cancelled,
      };
    });

    return {
      writeInput: (data) => {
        const text = typeof data === 'string' ? data : new TextDecoder().decode(data);
        void writer.write(text);
      },
      resize: (size: TerminalSize) => {
        proc.resize({ cols: size.cols, rows: size.rows });
      },
      kill: () => {
        cancelled = true;
        proc.kill();
      },
      exited,
    };
  }

  async destroy(): Promise<void> {
    if (this.wc) {
      this.wc.teardown();
      this.wc = null;
    }
  }
}
