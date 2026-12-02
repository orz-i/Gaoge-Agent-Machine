import { GamError } from '../errors.js';
import { MAX_OPERATION_OUTPUT, type OutputStreamName } from '../types.js';
import type { SandboxVfs } from './vfs.js';

export interface PyodideRunOptions {
  indexURL: string;
  args: string[];
  cwd?: string;
  stdin?: Uint8Array;
  vfs: SandboxVfs;
  onOutput?: (stream: OutputStreamName, chunk: Uint8Array) => void;
}

export interface PyodideRunResult {
  exitCode: number;
  stdout: Uint8Array;
  stderr: Uint8Array;
  stdoutTruncated: boolean;
  stderrTruncated: boolean;
}

interface PyodideInstanceLike {
  FS: {
    mkdirTree(path: string): void;
    writeFile(path: string, data: Uint8Array): void;
    readFile(path: string): Uint8Array;
    readdir(path: string): string[];
    stat(path: string): { mode: number };
    isDir(mode: number): boolean;
    chdir(path: string): void;
  };
  runPythonAsync(code: string): Promise<unknown>;
}

interface PyodideLoaderModule {
  loadPyodide(options: {
    indexURL: string;
    stdout?: (msg: string) => void;
    stderr?: (msg: string) => void;
  }): Promise<PyodideInstanceLike>;
}

/**
 * Explicit-configuration Pyodide adapter for Tier 1 Python workloads.
 * Never phones home to an implicit CDN: callers must supply an allowlisted
 * `pyodideIndexURL` (self-hosted or explicitly trusted origin).
 */
export async function runPyodideInWorker(options: PyodideRunOptions): Promise<PyodideRunResult> {
  if (!options.indexURL) {
    throw new GamError(
      'unsupported_capability',
      'python runtime requires an explicit pyodideIndexURL in BrowserWasiMachineConfig',
    );
  }

  const normalizedUrl = options.indexURL.endsWith('/') ? options.indexURL : `${options.indexURL}/`;
  const mod = (await import(/* @vite-ignore */ `${normalizedUrl}pyodide.mjs`)) as PyodideLoaderModule;

  const encoder = new TextEncoder();
  const decoder = new TextDecoder();
  const outChunks: Uint8Array[] = [];
  const errChunks: Uint8Array[] = [];
  let outLen = 0;
  let errLen = 0;
  let stdoutTruncated = false;
  let stderrTruncated = false;

  const emit = (stream: OutputStreamName, line: string): void => {
    const bytes = encoder.encode(`${line}\n`);
    const cur = stream === 'stdout' ? outLen : errLen;
    const rem = MAX_OPERATION_OUTPUT - cur;
    if (rem <= 0) {
      if (stream === 'stdout') stdoutTruncated = true;
      else stderrTruncated = true;
      return;
    }
    const slice = bytes.byteLength > rem ? bytes.slice(0, rem) : bytes;
    if (bytes.byteLength > rem) {
      if (stream === 'stdout') stdoutTruncated = true;
      else stderrTruncated = true;
    }
    if (stream === 'stdout') {
      outChunks.push(slice);
      outLen += slice.byteLength;
    } else {
      errChunks.push(slice);
      errLen += slice.byteLength;
    }
    options.onOutput?.(stream, slice);
  };

  const pyodide = await mod.loadPyodide({
    indexURL: normalizedUrl,
    stdout: (msg) => emit('stdout', msg),
    stderr: (msg) => emit('stderr', msg),
  });

  // Sync VFS -> Pyodide Emscripten FS under /workspace.
  pyodide.FS.mkdirTree('/workspace');
  const syncIn = (rel: string): void => {
    for (const entry of options.vfs.readdir(rel)) {
      const childRel = rel === '' ? entry.name : `${rel}/${entry.name}`;
      const fullPath = `/workspace/${childRel}`;
      if (entry.kind === 'dir') {
        pyodide.FS.mkdirTree(fullPath);
        syncIn(childRel);
      } else {
        pyodide.FS.writeFile(fullPath, options.vfs.readFile(childRel));
      }
    }
  };
  syncIn('');

  const cwdRel = options.cwd ? options.vfs.resolve(options.cwd, '') : '';
  pyodide.FS.chdir(cwdRel === '' ? '/workspace' : `/workspace/${cwdRel}`);

  const rawArgs = options.args.slice(1);
  let scriptCode = '';
  if (rawArgs[0] === '-c') {
    scriptCode = rawArgs[1] ?? '';
  } else if (rawArgs[0]) {
    const rel = options.vfs.resolve(rawArgs[0], cwdRel);
    scriptCode = decoder.decode(options.vfs.readFile(rel));
  } else {
    scriptCode = decoder.decode(options.stdin ?? new Uint8Array(0));
  }

  let exitCode = 0;
  try {
    await pyodide.runPythonAsync(scriptCode);
  } catch (err) {
    exitCode = 1;
    emit('stderr', err instanceof Error ? err.message : String(err));
  }

  // Sync modified files from Pyodide /workspace back into SandboxVfs.
  const syncOut = (dirPath: string, relPrefix: string): void => {
    for (const name of pyodide.FS.readdir(dirPath)) {
      if (name === '.' || name === '..') continue;
      const full = `${dirPath}/${name}`;
      const rel = relPrefix === '' ? name : `${relPrefix}/${name}`;
      const st = pyodide.FS.stat(full);
      if (pyodide.FS.isDir(st.mode)) {
        options.vfs.mkdir(rel, true);
        syncOut(full, rel);
      } else {
        options.vfs.writeFile(rel, pyodide.FS.readFile(full), { create: true, truncate: true });
      }
    }
  };
  syncOut('/workspace', '');

  const concat = (chunks: Uint8Array[], total: number): Uint8Array => {
    const out = new Uint8Array(total);
    let off = 0;
    for (const c of chunks) {
      out.set(c, off);
      off += c.byteLength;
    }
    return out;
  };

  return {
    exitCode,
    stdout: concat(outChunks, outLen),
    stderr: concat(errChunks, errLen),
    stdoutTruncated,
    stderrTruncated,
  };
}
