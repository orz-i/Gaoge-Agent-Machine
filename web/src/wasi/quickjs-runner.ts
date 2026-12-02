import { getQuickJS } from 'quickjs-emscripten';
import { MAX_OPERATION_OUTPUT, type OutputStreamName } from '../types.js';
import type { SandboxVfs } from './vfs.js';

export interface QuickJsRunOptions {
  args: string[];
  cwd?: string;
  env?: Record<string, string>;
  stdin?: Uint8Array;
  vfs: SandboxVfs;
  memoryLimitBytes?: number;
  onOutput?: (stream: OutputStreamName, chunk: Uint8Array) => void;
}

export interface QuickJsRunResult {
  exitCode: number;
  stdout: Uint8Array;
  stderr: Uint8Array;
  stdoutTruncated: boolean;
  stderrTruncated: boolean;
}

class QuickJsExit extends Error {
  readonly code: number;
  constructor(code: number) {
    super(`exit(${code})`);
    this.code = code;
  }
}

/**
 * Executes JavaScript inside a real QuickJS WebAssembly sandbox with
 * synchronous `/workspace` VFS bindings (fs, console, process, env).
 */
export async function runQuickJsWasm(options: QuickJsRunOptions): Promise<QuickJsRunResult> {
  const QuickJS = await getQuickJS();
  const runtime = QuickJS.newRuntime();
  if (options.memoryLimitBytes !== undefined) {
    runtime.setMemoryLimit(options.memoryLimitBytes);
  }
  const vm = runtime.newContext();

  const encoder = new TextEncoder();
  const decoder = new TextDecoder();
  const cwd = options.cwd ? options.vfs.resolve(options.cwd, '') : '';

  const outChunks: Uint8Array[] = [];
  const errChunks: Uint8Array[] = [];
  let outLen = 0;
  let errLen = 0;
  let stdoutTruncated = false;
  let stderrTruncated = false;

  const emit = (stream: OutputStreamName, text: string): void => {
    const bytes = encoder.encode(text);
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

  let code = '';
  let scriptArgs: string[] = [];
  const rawArgs = options.args.slice(1); // strip 'quickjs'
  if (rawArgs[0] === '-e' || rawArgs[0] === '--eval') {
    code = rawArgs[1] ?? '';
    scriptArgs = rawArgs.slice(2);
  } else if (rawArgs[0]) {
    const rel = options.vfs.resolve(rawArgs[0], cwd);
    code = decoder.decode(options.vfs.readFile(rel));
    scriptArgs = rawArgs.slice(1);
  } else {
    code = decoder.decode(options.stdin ?? new Uint8Array(0));
  }

  let exitCode = 0;
  let exitRequested = false;

  try {
    // Wire host console / print functions.
    const emitOutFn = vm.newFunction('__gamStdout', (msgHandle) => {
      emit('stdout', vm.getString(msgHandle));
    });
    vm.setProp(vm.global, '__gamStdout', emitOutFn);
    emitOutFn.dispose();

    const emitErrFn = vm.newFunction('__gamStderr', (msgHandle) => {
      emit('stderr', vm.getString(msgHandle));
    });
    vm.setProp(vm.global, '__gamStderr', emitErrFn);
    emitErrFn.dispose();

    const exitFn = vm.newFunction('__gamExit', (codeHandle) => {
      exitCode = Math.trunc(vm.getNumber(codeHandle));
      exitRequested = true;
      throw new QuickJsExit(exitCode);
    });
    vm.setProp(vm.global, '__gamExit', exitFn);
    exitFn.dispose();

    // Wire sandboxed /workspace VFS functions.
    const readTextFn = vm.newFunction('__gamReadText', (pathHandle) => {
      const rel = options.vfs.resolve(vm.getString(pathHandle), cwd);
      return vm.newString(decoder.decode(options.vfs.readFile(rel)));
    });
    vm.setProp(vm.global, '__gamReadText', readTextFn);
    readTextFn.dispose();

    const writeTextFn = vm.newFunction('__gamWriteText', (pathHandle, textHandle) => {
      const rel = options.vfs.resolve(vm.getString(pathHandle), cwd);
      options.vfs.writeFile(rel, encoder.encode(vm.getString(textHandle)), { create: true, truncate: true });
    });
    vm.setProp(vm.global, '__gamWriteText', writeTextFn);
    writeTextFn.dispose();

    const mkdirFn = vm.newFunction('__gamMkdir', (pathHandle) => {
      const rel = options.vfs.resolve(vm.getString(pathHandle), cwd);
      options.vfs.mkdir(rel, true);
    });
    vm.setProp(vm.global, '__gamMkdir', mkdirFn);
    mkdirFn.dispose();

    const readdirFn = vm.newFunction('__gamReaddir', (pathHandle) => {
      const rel = options.vfs.resolve(vm.getString(pathHandle), cwd);
      const list = options.vfs.readdir(rel).map((e) => e.name);
      return vm.newString(JSON.stringify(list));
    });
    vm.setProp(vm.global, '__gamReaddir', readdirFn);
    readdirFn.dispose();

    const rmFn = vm.newFunction('__gamRm', (pathHandle) => {
      const rel = options.vfs.resolve(vm.getString(pathHandle), cwd);
      const node = options.vfs.stat(rel);
      if (node.kind === 'dir') options.vfs.rmdir(rel, true);
      else options.vfs.unlink(rel);
    });
    vm.setProp(vm.global, '__gamRm', rmFn);
    rmFn.dispose();

    const stdinText = decoder.decode(options.stdin ?? new Uint8Array(0));
    const bootstrap = `
      globalThis.console = {
        log: (...a) => __gamStdout(a.map((v) => typeof v === 'string' ? v : JSON.stringify(v)).join(' ') + '\\n'),
        error: (...a) => __gamStderr(a.map((v) => typeof v === 'string' ? v : JSON.stringify(v)).join(' ') + '\\n'),
      };
      globalThis.fs = {
        readFileSync: (p) => __gamReadText(String(p)),
        writeFileSync: (p, d) => __gamWriteText(String(p), String(d)),
        mkdirSync: (p) => __gamMkdir(String(p)),
        readdirSync: (p = '.') => JSON.parse(__gamReaddir(String(p))),
        rmSync: (p) => __gamRm(String(p)),
      };
      globalThis.process = {
        argv: ${JSON.stringify(['quickjs', ...scriptArgs])},
        env: ${JSON.stringify(options.env ?? {})},
        stdinText: ${JSON.stringify(stdinText)},
        exit: (c = 0) => __gamExit(Number(c) || 0),
      };
    `;
    const bootRes = vm.evalCode(bootstrap, '<gam-bootstrap>');
    if (bootRes.error) {
      const errObj = vm.dump(bootRes.error);
      bootRes.error.dispose();
      throw new Error(`QuickJS bootstrap failed: ${String(errObj)}`);
    }
    bootRes.value.dispose();

    const evalRes = vm.evalCode(code, '<user-script>');
    if (evalRes.error) {
      const errVal = vm.dump(evalRes.error);
      evalRes.error.dispose();
      if (!exitRequested) {
        exitCode = 1;
        const msg =
          errVal && typeof errVal === 'object' && 'message' in errVal
            ? String((errVal as { message?: unknown }).message)
            : String(errVal);
        emit('stderr', `${msg}\n`);
      }
    } else {
      evalRes.value.dispose();
    }
  } finally {
    vm.dispose();
    runtime.dispose();
  }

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
