import { GamError } from '../errors.js';
import { SandboxVfs } from '../wasi/vfs.js';
import type {
  PosixProcessHandle,
  PosixProcessResult,
  PosixRuntimeAdapter,
  PosixSpawnOptions,
} from './adapter.js';
import { executePosixArgv, executePosixShell } from './shell.js';

export interface BuiltInPosixAdapterConfig {
  /** Allowlisted WASI Preview 1 module binaries keyed by command name. */
  wasiModules?: Record<string, Uint8Array>;
  maxMemoryPages?: number;
  quickJsMemoryLimitBytes?: number;
}

const enc = new TextEncoder();
const dec = new TextDecoder();

/**
 * Pure open-source, zero-commercial-license Tier 2 POSIX adapter.
 * Provides interactive shell PTY and POSIX pipelines composing coreutils,
 * QuickJS-WASM, and allowlisted WASI Preview 1 binaries against `/workspace`.
 */
export class BuiltInPosixAdapter implements PosixRuntimeAdapter {
  readonly kind = 'builtin-posix' as const;
  private readonly config: BuiltInPosixAdapterConfig;
  private vfs = new SandboxVfs();
  private started = false;

  constructor(config: BuiltInPosixAdapterConfig = {}) {
    this.config = config;
  }

  setWasiModules(modules: Record<string, Uint8Array>): void {
    this.config.wasiModules = { ...modules };
  }

  async start(initialFiles: Map<string, Uint8Array>): Promise<void> {
    await this.syncFromWorkspace(initialFiles);
    this.started = true;
  }

  async syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void> {
    this.vfs = new SandboxVfs();
    for (const [rel, data] of files.entries()) {
      this.vfs.seedFile(rel, data);
    }
  }

  async syncToWorkspace(): Promise<Map<string, Uint8Array>> {
    const out = new Map<string, Uint8Array>();
    const walk = (rel: string): void => {
      for (const entry of this.vfs.readdir(rel)) {
        const child = rel === '' ? entry.name : `${rel}/${entry.name}`;
        if (entry.kind === 'dir') {
          walk(child);
        } else {
          out.set(child, this.vfs.readFile(child).slice());
        }
      }
    };
    walk('');
    return out;
  }

  async spawn(options: PosixSpawnOptions): Promise<PosixProcessHandle> {
    if (!this.started) {
      throw new GamError('closed', 'BuiltInPosixAdapter is not started');
    }
    const argv = options.command.args;
    const isInteractiveShell =
      Boolean(options.terminal) &&
      (argv[0] === 'sh' || argv[0] === '/bin/sh' || argv[0] === 'bash') &&
      argv.length === 1;

    if (isInteractiveShell) {
      return this.spawnInteractiveShell(options);
    }

    const abortController = new AbortController();
    const exited = executePosixArgv(argv, {
      vfs: this.vfs,
      cwd: options.command.dir,
      env: options.command.env,
      stdin: options.stdin,
      wasiModules: this.config.wasiModules,
      maxMemoryPages: this.config.maxMemoryPages,
      quickJsMemoryLimitBytes: this.config.quickJsMemoryLimitBytes,
      signal: abortController.signal,
      onOutput: options.onOutput,
    }).then((res): PosixProcessResult => ({
      exitCode: abortController.signal.aborted ? -1 : res.exitCode,
      stdout: res.stdout,
      stderr: res.stderr,
      stdoutTruncated: res.stdoutTruncated,
      stderrTruncated: res.stderrTruncated,
      cancelled: abortController.signal.aborted,
    }));

    return {
      writeInput() {
        // Non-interactive commands consume stdin from options.stdin.
      },
      kill() {
        abortController.abort();
      },
      exited,
    };
  }

  private spawnInteractiveShell(options: PosixSpawnOptions): PosixProcessHandle {
    let cwd = options.command.dir ? this.vfs.resolve(options.command.dir, '') : '';
    let env: Record<string, string> = {
      PWD: cwd === '' ? '/workspace' : `/workspace/${cwd}`,
      TERM: 'xterm-256color',
      LINES: String(options.terminal?.rows ?? 24),
      COLUMNS: String(options.terminal?.cols ?? 80),
      ...(options.command.env ?? {}),
    };

    let lineBuf = '';
    let closed = false;
    let runningAbort: AbortController | null = null;
    let queue: Promise<void> = Promise.resolve();
    let resolveExit!: (res: PosixProcessResult) => void;
    const exited = new Promise<PosixProcessResult>((resolve) => {
      resolveExit = resolve;
    });

    const emit = (text: string) => {
      if (!closed) {
        options.onOutput?.('stdout', enc.encode(text));
      }
    };

    const prompt = () => {
      const dir = cwd === '' ? '/workspace' : `/workspace/${cwd}`;
      emit(`${dir} $ `);
    };

    const finish = (exitCode: number, cancelled = false) => {
      if (closed) return;
      closed = true;
      runningAbort?.abort();
      resolveExit({
        exitCode,
        stdout: new Uint8Array(0),
        stderr: new Uint8Array(0),
        cancelled,
      });
    };

    const executeLine = async (line: string) => {
      if (closed) return;
      const trimmed = line.trim();
      if (trimmed.length === 0) {
        prompt();
        return;
      }
      if (trimmed === 'exit' || trimmed.startsWith('exit ')) {
        const code = Number.parseInt(trimmed.slice(4).trim(), 10) || 0;
        finish(code, false);
        return;
      }

      runningAbort = new AbortController();
      try {
        const res = await executePosixShell(trimmed, {
          vfs: this.vfs,
          cwd,
          env,
          wasiModules: this.config.wasiModules,
          maxMemoryPages: this.config.maxMemoryPages,
          quickJsMemoryLimitBytes: this.config.quickJsMemoryLimitBytes,
          signal: runningAbort.signal,
          onOutput: (stream, chunk) => {
            if (!closed) options.onOutput?.(stream, chunk);
          },
        });
        cwd = res.cwd;
        env = res.env;
      } finally {
        runningAbort = null;
      }
      if (!closed) {
        prompt();
      }
    };

    // Emit initial prompt asynchronously so listeners attached immediately receive it.
    queueMicrotask(() => prompt());

    return {
      writeInput: (data: Uint8Array | string) => {
        if (closed) return;
        const text = typeof data === 'string' ? data : dec.decode(data);
        for (const ch of text) {
          if (ch === '\x03') {
            // Ctrl-C
            emit('^C\r\n');
            lineBuf = '';
            if (runningAbort) {
              runningAbort.abort();
            } else {
              prompt();
            }
            continue;
          }
          if (ch === '\x04' && lineBuf.length === 0) {
            // Ctrl-D on empty line
            emit('exit\r\n');
            finish(0, false);
            return;
          }
          if (ch === '\x7f' || ch === '\b') {
            if (lineBuf.length > 0) {
              lineBuf = lineBuf.slice(0, -1);
              emit('\b \b');
            }
            continue;
          }
          if (ch === '\r' || ch === '\n') {
            const line = lineBuf;
            lineBuf = '';
            emit('\r\n');
            queue = queue.then(() => executeLine(line));
            continue;
          }
          lineBuf += ch;
          emit(ch);
        }
      },
      resize: (size) => {
        env.LINES = String(size.rows);
        env.COLUMNS = String(size.cols);
      },
      kill: () => {
        finish(-1, true);
      },
      exited,
    };
  }

  async destroy(): Promise<void> {
    this.started = false;
  }
}
