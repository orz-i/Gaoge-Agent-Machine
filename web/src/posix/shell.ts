import { MAX_OPERATION_OUTPUT, type OutputStreamName } from '../types.js';
import { runQuickJsWasm } from '../wasi/quickjs-runner.js';
import { SandboxVfs, VfsError } from '../wasi/vfs.js';
import { runWasiPreview1 } from '../wasi/wasi-p1.js';

export interface PosixShellOptions {
  vfs: SandboxVfs;
  cwd?: string;
  env?: Record<string, string>;
  stdin?: Uint8Array;
  wasiModules?: Record<string, Uint8Array>;
  maxMemoryPages?: number;
  quickJsMemoryLimitBytes?: number;
  signal?: AbortSignal;
  onOutput?: (stream: OutputStreamName, chunk: Uint8Array) => void;
}

export interface PosixShellResult {
  exitCode: number;
  stdout: Uint8Array;
  stderr: Uint8Array;
  stdoutTruncated: boolean;
  stderrTruncated: boolean;
  cwd: string;
  env: Record<string, string>;
}

interface Redirection {
  kind: '>' | '>>' | '<';
  target: string;
}

interface SimpleCommand {
  argv: string[];
  assignments: Array<[string, string]>;
  redirs: Redirection[];
}

interface PipelineNode {
  commands: SimpleCommand[];
}

interface ChainItem {
  op: 'start' | ';' | '&&' | '||';
  pipeline: PipelineNode;
}

type Token =
  | { kind: 'word'; value: string }
  | { kind: 'op'; value: '|' | '&&' | '||' | ';' | '>' | '>>' | '<' };

const enc = new TextEncoder();
const dec = new TextDecoder();

function tokenize(input: string, env: Record<string, string>, lastExit: number): Token[] {
  const tokens: Token[] = [];
  let i = 0;
  let cur = '';
  let hasWord = false;

  const flush = () => {
    if (hasWord) {
      tokens.push({ kind: 'word', value: cur });
      cur = '';
      hasWord = false;
    }
  };

  const expandVar = (): string => {
    i++; // skip '$'
    if (i >= input.length) return '$';
    if (input[i] === '?') {
      i++;
      return String(lastExit);
    }
    if (input[i] === '{') {
      i++;
      let name = '';
      while (i < input.length && input[i] !== '}') {
        name += input[i++];
      }
      if (input[i] === '}') i++;
      return name === '?' ? String(lastExit) : (env[name] ?? '');
    }
    let name = '';
    while (i < input.length && /[A-Za-z0-9_]/.test(input[i]!)) {
      name += input[i++];
    }
    if (!name) return '$';
    return env[name] ?? '';
  };

  while (i < input.length) {
    const ch = input[i]!;
    if (ch === ' ' || ch === '\t' || ch === '\r' || ch === '\n') {
      flush();
      if (ch === '\n') {
        tokens.push({ kind: 'op', value: ';' });
      }
      i++;
      continue;
    }
    if (ch === '#' && !hasWord) {
      while (i < input.length && input[i] !== '\n') i++;
      continue;
    }
    if (ch === "'") {
      hasWord = true;
      i++;
      while (i < input.length && input[i] !== "'") {
        cur += input[i++];
      }
      if (input[i] === "'") i++;
      continue;
    }
    if (ch === '"') {
      hasWord = true;
      i++;
      while (i < input.length && input[i] !== '"') {
        if (input[i] === '\\' && i + 1 < input.length) {
          const next = input[i + 1]!;
          if (next === '"' || next === '\\' || next === '$' || next === 'n') {
            cur += next === 'n' ? '\n' : next;
            i += 2;
            continue;
          }
        }
        if (input[i] === '$') {
          cur += expandVar();
          continue;
        }
        cur += input[i++];
      }
      if (input[i] === '"') i++;
      continue;
    }
    if (ch === '\\' && i + 1 < input.length) {
      hasWord = true;
      cur += input[i + 1]!;
      i += 2;
      continue;
    }
    if (ch === '$') {
      hasWord = true;
      cur += expandVar();
      continue;
    }
    if (ch === '&' && input[i + 1] === '&') {
      flush();
      tokens.push({ kind: 'op', value: '&&' });
      i += 2;
      continue;
    }
    if (ch === '|' && input[i + 1] === '|') {
      flush();
      tokens.push({ kind: 'op', value: '||' });
      i += 2;
      continue;
    }
    if (ch === '>' && input[i + 1] === '>') {
      flush();
      tokens.push({ kind: 'op', value: '>>' });
      i += 2;
      continue;
    }
    if (ch === '|' || ch === ';' || ch === '>' || ch === '<') {
      flush();
      tokens.push({ kind: 'op', value: ch });
      i++;
      continue;
    }
    hasWord = true;
    cur += ch;
    i++;
  }
  flush();
  return tokens;
}

function parseChain(tokens: Token[]): ChainItem[] {
  const chain: ChainItem[] = [];
  let idx = 0;

  const parseSimple = (): SimpleCommand | null => {
    const argv: string[] = [];
    const assignments: Array<[string, string]> = [];
    const redirs: Redirection[] = [];

    while (idx < tokens.length) {
      const tok = tokens[idx]!;
      if (tok.kind === 'op') {
        if (tok.value === '>' || tok.value === '>>' || tok.value === '<') {
          idx++;
          const target = tokens[idx];
          if (!target || target.kind !== 'word') {
            throw new Error(`syntax error near redirection ${tok.value}`);
          }
          redirs.push({ kind: tok.value, target: target.value });
          idx++;
          continue;
        }
        break;
      }
      if (argv.length === 0 && /^[A-Za-z_][A-Za-z0-9_]*=/.test(tok.value)) {
        const eq = tok.value.indexOf('=');
        assignments.push([tok.value.slice(0, eq), tok.value.slice(eq + 1)]);
      } else {
        argv.push(tok.value);
      }
      idx++;
    }

    if (argv.length === 0 && assignments.length === 0 && redirs.length === 0) {
      return null;
    }
    return { argv, assignments, redirs };
  };

  let nextOp: ChainItem['op'] = 'start';
  while (idx < tokens.length) {
    while (idx < tokens.length && tokens[idx]!.kind === 'op' && tokens[idx]!.value === ';') {
      idx++;
    }
    if (idx >= tokens.length) break;

    const commands: SimpleCommand[] = [];
    const first = parseSimple();
    if (!first) {
      idx++;
      continue;
    }
    commands.push(first);

    while (idx < tokens.length && tokens[idx]!.kind === 'op' && tokens[idx]!.value === '|') {
      idx++;
      const next = parseSimple();
      if (!next) throw new Error('syntax error: expected command after |');
      commands.push(next);
    }

    chain.push({ op: nextOp, pipeline: { commands } });

    const sep = tokens[idx];
    if (sep && sep.kind === 'op' && (sep.value === ';' || sep.value === '&&' || sep.value === '||')) {
      nextOp = sep.value;
      idx++;
    } else {
      nextOp = ';';
    }
  }

  return chain;
}

class StreamCollector {
  private readonly chunks: Uint8Array[] = [];
  length = 0;
  truncated = false;

  append(data: Uint8Array, onEmit?: (written: Uint8Array) => void): void {
    if (data.byteLength === 0) return;
    const rem = MAX_OPERATION_OUTPUT - this.length;
    if (rem <= 0) {
      this.truncated = true;
      return;
    }
    const slice = data.byteLength > rem ? data.slice(0, rem) : data.slice();
    if (data.byteLength > rem) this.truncated = true;
    this.chunks.push(slice);
    this.length += slice.byteLength;
    onEmit?.(slice);
  }

  concat(): Uint8Array {
    const out = new Uint8Array(this.length);
    let off = 0;
    for (const c of this.chunks) {
      out.set(c, off);
      off += c.byteLength;
    }
    return out;
  }
}

interface ExecState {
  vfs: SandboxVfs;
  cwd: string;
  env: Record<string, string>;
  wasiModules: Record<string, Uint8Array>;
  maxMemoryPages?: number;
  quickJsMemoryLimitBytes?: number;
  signal?: AbortSignal;
  exitRequested?: number;
}

interface StepResult {
  exitCode: number;
  stdout: Uint8Array;
  stderr: Uint8Array;
  streamedStdout?: boolean;
  streamedStderr?: boolean;
  stdoutTruncated?: boolean;
  stderrTruncated?: boolean;
}

async function runSingleCommand(
  cmd: SimpleCommand,
  stdin: Uint8Array,
  state: ExecState,
  liveOutput?: (stream: OutputStreamName, chunk: Uint8Array) => void,
): Promise<StepResult> {
  if (state.signal?.aborted) {
    return { exitCode: 130, stdout: new Uint8Array(0), stderr: enc.encode('interrupted\n') };
  }

  // Variable-only assignment updates shell env.
  if (cmd.argv.length === 0) {
    for (const [k, v] of cmd.assignments) {
      state.env[k] = v;
    }
    return { exitCode: 0, stdout: new Uint8Array(0), stderr: new Uint8Array(0) };
  }

  // Handle input redirections first.
  let effectiveStdin = stdin;
  for (const r of cmd.redirs) {
    if (r.kind === '<') {
      try {
        const rel = state.vfs.resolve(r.target, state.cwd);
        effectiveStdin = state.vfs.readFile(rel);
      } catch (err) {
        return {
          exitCode: 1,
          stdout: new Uint8Array(0),
          stderr: enc.encode(`sh: ${r.target}: ${err instanceof Error ? err.message : String(err)}\n`),
        };
      }
    }
  }

  const localEnv: Record<string, string> = { ...state.env };
  for (const [k, v] of cmd.assignments) {
    localEnv[k] = v;
  }

  const hasStdoutRedir = cmd.redirs.some((r) => r.kind === '>' || r.kind === '>>');
  const streamHook = liveOutput
    ? (stream: OutputStreamName, chunk: Uint8Array) => {
        if (stream === 'stderr' || !hasStdoutRedir) {
          liveOutput(stream, chunk);
        }
      }
    : undefined;

  const res = await dispatchArgv(cmd.argv, effectiveStdin, state, localEnv, streamHook);

  // Apply output redirections (`>`, `>>`).
  let finalStdout = res.stdout;
  for (const r of cmd.redirs) {
    if (r.kind === '>' || r.kind === '>>') {
      try {
        const rel = state.vfs.resolve(r.target, state.cwd);
        if (r.kind === '>>' && state.vfs.lookup(rel)?.kind === 'file') {
          const prev = state.vfs.readFile(rel);
          const merged = new Uint8Array(prev.byteLength + finalStdout.byteLength);
          merged.set(prev, 0);
          merged.set(finalStdout, prev.byteLength);
          state.vfs.writeFile(rel, merged, { create: true, truncate: true });
        } else {
          state.vfs.writeFile(rel, finalStdout, { create: true, truncate: true });
        }
        finalStdout = new Uint8Array(0);
      } catch (err) {
        return {
          exitCode: 1,
          stdout: new Uint8Array(0),
          stderr: enc.encode(
            `${dec.decode(res.stderr)}sh: ${r.target}: ${err instanceof Error ? err.message : String(err)}\n`,
          ),
        };
      }
    }
  }

  return {
    exitCode: res.exitCode,
    stdout: finalStdout,
    stderr: res.stderr,
    streamedStdout: hasStdoutRedir ? false : res.streamedStdout,
    streamedStderr: res.streamedStderr,
    stdoutTruncated: hasStdoutRedir ? false : res.stdoutTruncated,
    stderrTruncated: res.stderrTruncated,
  };
}

async function dispatchArgv(
  argv: string[],
  stdin: Uint8Array,
  state: ExecState,
  env: Record<string, string>,
  liveOutput?: (stream: OutputStreamName, chunk: Uint8Array) => void,
): Promise<StepResult> {
  const name = argv[0]!;
  const args = argv.slice(1);
  const ok = (text = ''): StepResult => ({ exitCode: 0, stdout: enc.encode(text), stderr: new Uint8Array(0) });
  const fail = (code: number, msg: string): StepResult => ({
    exitCode: code,
    stdout: new Uint8Array(0),
    stderr: enc.encode(msg.endsWith('\n') ? msg : `${msg}\n`),
  });

  try {
    switch (name) {
      case 'true':
        return ok();
      case 'false':
        return { exitCode: 1, stdout: new Uint8Array(0), stderr: new Uint8Array(0) };
      case 'exit': {
        const code = args[0] ? Number.parseInt(args[0], 10) || 0 : 0;
        state.exitRequested = code;
        return { exitCode: code, stdout: new Uint8Array(0), stderr: new Uint8Array(0) };
      }
      case 'echo': {
        let noNewline = false;
        let start = 0;
        if (args[0] === '-n') {
          noNewline = true;
          start = 1;
        }
        const text = args.slice(start).join(' ');
        return ok(noNewline ? text : `${text}\n`);
      }
      case 'printf': {
        const fmt = (args[0] ?? '').replace(/\\n/g, '\n').replace(/\\t/g, '\t');
        let argIdx = 1;
        const out = fmt.replace(/%[sd]/g, (spec) => {
          const val = args[argIdx++] ?? '';
          return spec === '%d' ? String(Number.parseInt(val, 10) || 0) : val;
        });
        return ok(out);
      }
      case 'pwd':
        return ok(state.cwd === '' ? '/workspace\n' : `/workspace/${state.cwd}\n`);
      case 'cd': {
        const target = args[0] ?? '/workspace';
        const rel = state.vfs.resolve(target, state.cwd);
        const node = state.vfs.stat(rel);
        if (node.kind !== 'dir') return fail(1, `cd: ${target}: Not a directory`);
        state.cwd = rel;
        state.env.PWD = rel === '' ? '/workspace' : `/workspace/${rel}`;
        return ok();
      }
      case 'env': {
        const lines = Object.keys(env)
          .sort()
          .map((k) => `${k}=${env[k]}`);
        return ok(lines.length > 0 ? `${lines.join('\n')}\n` : '');
      }
      case 'export': {
        for (const item of args) {
          const eq = item.indexOf('=');
          if (eq > 0) {
            state.env[item.slice(0, eq)] = item.slice(eq + 1);
          }
        }
        return ok();
      }
      case 'ls': {
        const paths = args.filter((a) => !a.startsWith('-'));
        const target = paths[0] ?? '.';
        const rel = state.vfs.resolve(target, state.cwd);
        const node = state.vfs.stat(rel);
        if (node.kind === 'file') {
          return ok(`${target}\n`);
        }
        const entries = state.vfs.readdir(rel).map((e) => e.name);
        return ok(entries.length > 0 ? `${entries.join('\n')}\n` : '');
      }
      case 'mkdir': {
        const recursive = args.includes('-p');
        const targets = args.filter((a) => !a.startsWith('-'));
        for (const t of targets) {
          state.vfs.mkdir(state.vfs.resolve(t, state.cwd), recursive);
        }
        return ok();
      }
      case 'touch': {
        for (const t of args) {
          const rel = state.vfs.resolve(t, state.cwd);
          if (!state.vfs.lookup(rel)) {
            state.vfs.writeFile(rel, new Uint8Array(0), { create: true });
          }
        }
        return ok();
      }
      case 'cat': {
        if (args.length === 0) {
          return { exitCode: 0, stdout: stdin, stderr: new Uint8Array(0) };
        }
        const parts: Uint8Array[] = [];
        for (const p of args) {
          if (p === '-') {
            parts.push(stdin);
          } else {
            parts.push(state.vfs.readFile(state.vfs.resolve(p, state.cwd)));
          }
        }
        const total = parts.reduce((acc, b) => acc + b.byteLength, 0);
        const merged = new Uint8Array(total);
        let off = 0;
        for (const b of parts) {
          merged.set(b, off);
          off += b.byteLength;
        }
        return { exitCode: 0, stdout: merged, stderr: new Uint8Array(0) };
      }
      case 'rm': {
        const recursive = args.some((a) => a.startsWith('-') && (a.includes('r') || a.includes('R')));
        const force = args.some((a) => a.startsWith('-') && a.includes('f'));
        const targets = args.filter((a) => !a.startsWith('-'));
        for (const t of targets) {
          const rel = state.vfs.resolve(t, state.cwd);
          const node = state.vfs.lookup(rel);
          if (!node) {
            if (!force) return fail(1, `rm: ${t}: No such file or directory`);
            continue;
          }
          if (node.kind === 'dir') {
            if (!recursive) return fail(1, `rm: ${t}: is a directory`);
            state.vfs.rmdir(rel, true);
          } else {
            state.vfs.unlink(rel);
          }
        }
        return ok();
      }
      case 'cp': {
        const targets = args.filter((a) => !a.startsWith('-'));
        if (targets.length !== 2) return fail(1, 'cp: expected source and destination');
        const src = state.vfs.readFile(state.vfs.resolve(targets[0]!, state.cwd));
        state.vfs.writeFile(state.vfs.resolve(targets[1]!, state.cwd), src, { create: true, truncate: true });
        return ok();
      }
      case 'mv': {
        if (args.length !== 2) return fail(1, 'mv: expected source and destination');
        state.vfs.rename(
          state.vfs.resolve(args[0]!, state.cwd),
          state.vfs.resolve(args[1]!, state.cwd),
        );
        return ok();
      }
      case 'wc': {
        const linesOnly = args.includes('-l');
        const bytesOnly = args.includes('-c');
        const files = args.filter((a) => !a.startsWith('-'));
        const data = files[0] ? state.vfs.readFile(state.vfs.resolve(files[0], state.cwd)) : stdin;
        const text = dec.decode(data);
        const lineCount = (text.match(/\n/g) ?? []).length;
        const wordCount = text.trim() === '' ? 0 : text.trim().split(/\s+/).length;
        if (linesOnly) return ok(`${lineCount}\n`);
        if (bytesOnly) return ok(`${data.byteLength}\n`);
        return ok(`${lineCount} ${wordCount} ${data.byteLength}\n`);
      }
      case 'grep': {
        const ignoreCase = args.includes('-i');
        const invert = args.includes('-v');
        const positional = args.filter((a) => !a.startsWith('-'));
        const pattern = positional[0];
        if (pattern === undefined) return fail(2, 'grep: pattern required');
        const re = new RegExp(pattern, ignoreCase ? 'i' : '');
        const data = positional[1]
          ? state.vfs.readFile(state.vfs.resolve(positional[1], state.cwd))
          : stdin;
        const lines = dec.decode(data).split('\n');
        if (lines[lines.length - 1] === '') lines.pop();
        const matched = lines.filter((l) => (invert ? !re.test(l) : re.test(l)));
        return {
          exitCode: matched.length > 0 ? 0 : 1,
          stdout: enc.encode(matched.length > 0 ? `${matched.join('\n')}\n` : ''),
          stderr: new Uint8Array(0),
        };
      }
      case 'sort': {
        const reverse = args.includes('-r');
        const files = args.filter((a) => !a.startsWith('-'));
        const data = files[0] ? state.vfs.readFile(state.vfs.resolve(files[0], state.cwd)) : stdin;
        const lines = dec.decode(data).split('\n');
        if (lines[lines.length - 1] === '') lines.pop();
        lines.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
        if (reverse) lines.reverse();
        return ok(lines.length > 0 ? `${lines.join('\n')}\n` : '');
      }
      case 'head':
      case 'tail': {
        let count = 10;
        const files: string[] = [];
        for (let i = 0; i < args.length; i++) {
          if (args[i] === '-n' && args[i + 1]) {
            count = Number.parseInt(args[++i]!, 10) || 10;
          } else if (!args[i]!.startsWith('-')) {
            files.push(args[i]!);
          }
        }
        const data = files[0] ? state.vfs.readFile(state.vfs.resolve(files[0], state.cwd)) : stdin;
        const lines = dec.decode(data).split('\n');
        if (lines[lines.length - 1] === '') lines.pop();
        const slice = name === 'head' ? lines.slice(0, count) : lines.slice(-count);
        return ok(slice.length > 0 ? `${slice.join('\n')}\n` : '');
      }
      case 'sleep': {
        const secs = Number.parseFloat(args[0] ?? '0');
        const ms = Math.max(0, Math.round(secs * 1000));
        await new Promise<void>((resolve) => {
          const timer = setTimeout(resolve, ms);
          state.signal?.addEventListener(
            'abort',
            () => {
              clearTimeout(timer);
              resolve();
            },
            { once: true },
          );
        });
        return state.signal?.aborted ? fail(130, 'interrupted') : ok();
      }
      case 'sh':
      case '/bin/sh':
      case 'bash': {
        let script = '';
        if (args[0] === '-c') {
          script = args[1] ?? '';
        } else if (args[0]) {
          script = dec.decode(state.vfs.readFile(state.vfs.resolve(args[0], state.cwd)));
        } else {
          script = dec.decode(stdin);
        }
        const sub = await executePosixShell(script, {
          vfs: state.vfs,
          cwd: state.cwd,
          env,
          stdin,
          wasiModules: state.wasiModules,
          maxMemoryPages: state.maxMemoryPages,
          quickJsMemoryLimitBytes: state.quickJsMemoryLimitBytes,
          signal: state.signal,
          onOutput: liveOutput,
        });
        return {
          exitCode: sub.exitCode,
          stdout: sub.stdout,
          stderr: sub.stderr,
          streamedStdout: Boolean(liveOutput),
          streamedStderr: Boolean(liveOutput),
          stdoutTruncated: sub.stdoutTruncated,
          stderrTruncated: sub.stderrTruncated,
        };
      }
      case 'quickjs':
      case 'node': {
        const qRes = await runQuickJsWasm({
          args: ['quickjs', ...args],
          cwd: state.cwd,
          env,
          stdin,
          vfs: state.vfs,
          memoryLimitBytes: state.quickJsMemoryLimitBytes,
          onOutput: liveOutput,
        });
        return {
          exitCode: qRes.exitCode,
          stdout: qRes.stdout,
          stderr: qRes.stderr,
          streamedStdout: Boolean(liveOutput),
          streamedStderr: Boolean(liveOutput),
          stdoutTruncated: qRes.stdoutTruncated,
          stderrTruncated: qRes.stderrTruncated,
        };
      }
      default: {
        const wasmBytes = state.wasiModules[name];
        if (!wasmBytes) {
          return fail(127, `sh: ${name}: command not found`);
        }
        const wRes = await runWasiPreview1(wasmBytes, {
          args: argv,
          cwd: state.cwd,
          env,
          stdin,
          vfs: state.vfs,
          maxMemoryPages: state.maxMemoryPages,
          onOutput: liveOutput,
        });
        return {
          exitCode: wRes.exitCode,
          stdout: wRes.stdout,
          stderr: wRes.stderr,
          streamedStdout: Boolean(liveOutput),
          streamedStderr: Boolean(liveOutput),
          stdoutTruncated: wRes.stdoutTruncated,
          stderrTruncated: wRes.stderrTruncated,
        };
      }
    }
  } catch (err) {
    if (err instanceof VfsError) {
      return fail(1, `${name}: ${err.message}`);
    }
    return fail(1, `${name}: ${err instanceof Error ? err.message : String(err)}`);
  }
}

/**
 * Executes a POSIX shell script string (supporting pipelines `|`, `&&`, `||`, `;`,
 * redirections `>`, `>>`, `<`, `$VAR`/`$?`, coreutils, QuickJS-WASM, and WASI P1 modules).
 */
export async function executePosixShell(
  script: string,
  options: PosixShellOptions,
): Promise<PosixShellResult> {
  const cwd = options.cwd ? options.vfs.resolve(options.cwd, '') : '';
  const state: ExecState = {
    vfs: options.vfs,
    cwd,
    env: {
      PWD: cwd === '' ? '/workspace' : `/workspace/${cwd}`,
      PATH: '/usr/bin:/bin',
      ...(options.env ?? {}),
    },
    wasiModules: options.wasiModules ?? {},
    maxMemoryPages: options.maxMemoryPages,
    quickJsMemoryLimitBytes: options.quickJsMemoryLimitBytes,
    signal: options.signal,
  };

  const stdoutCol = new StreamCollector();
  const stderrCol = new StreamCollector();
  let liveOutBytes = 0;
  let liveErrBytes = 0;
  const emitBoundedLive = options.onOutput
    ? (stream: OutputStreamName, chunk: Uint8Array) => {
        if (chunk.byteLength === 0) return;
        if (stream === 'stdout') {
          const rem = MAX_OPERATION_OUTPUT - liveOutBytes;
          if (rem <= 0) {
            stdoutCol.truncated = true;
            return;
          }
          const slice = chunk.byteLength > rem ? chunk.slice(0, rem) : chunk;
          if (chunk.byteLength > rem) stdoutCol.truncated = true;
          liveOutBytes += slice.byteLength;
          options.onOutput?.('stdout', slice);
        } else {
          const rem = MAX_OPERATION_OUTPUT - liveErrBytes;
          if (rem <= 0) {
            stderrCol.truncated = true;
            return;
          }
          const slice = chunk.byteLength > rem ? chunk.slice(0, rem) : chunk;
          if (chunk.byteLength > rem) stderrCol.truncated = true;
          liveErrBytes += slice.byteLength;
          options.onOutput?.('stderr', slice);
        }
      }
    : undefined;

  let lastExit = 0;

  // Evaluate statement-by-statement so `$?` and env updates propagate across `;`, `&&`, `||`.
  const segments = splitTopLevelSegments(script);

  for (const seg of segments) {
    if (state.exitRequested !== undefined || state.signal?.aborted) break;
    if (seg.op === '&&' && lastExit !== 0) continue;
    if (seg.op === '||' && lastExit === 0) continue;

    const tokens = tokenize(seg.text, state.env, lastExit);
    const items = parseChain(tokens);
    for (const item of items) {
      if (state.exitRequested !== undefined || state.signal?.aborted) break;
      if (item.op === '&&' && lastExit !== 0) continue;
      if (item.op === '||' && lastExit === 0) continue;

      let pipeInput = options.stdin ?? new Uint8Array(0);
      let stepRes: StepResult = { exitCode: 0, stdout: new Uint8Array(0), stderr: new Uint8Array(0) };

      for (let cIdx = 0; cIdx < item.pipeline.commands.length; cIdx++) {
        const isLast = cIdx === item.pipeline.commands.length - 1;
        const stageLive = emitBoundedLive
          ? (stream: OutputStreamName, chunk: Uint8Array) => {
              if (stream === 'stderr' || isLast) {
                emitBoundedLive(stream, chunk);
              }
            }
          : undefined;
        stepRes = await runSingleCommand(item.pipeline.commands[cIdx]!, pipeInput, state, stageLive);
        if (stepRes.stderrTruncated) stderrCol.truncated = true;
        if (stepRes.stderr.byteLength > 0) {
          stderrCol.append(
            stepRes.stderr,
            stepRes.streamedStderr ? undefined : (w) => emitBoundedLive?.('stderr', w),
          );
        }
        pipeInput = stepRes.stdout;
      }

      if (stepRes.stdoutTruncated) stdoutCol.truncated = true;
      if (stepRes.stdout.byteLength > 0) {
        stdoutCol.append(
          stepRes.stdout,
          stepRes.streamedStdout ? undefined : (w) => emitBoundedLive?.('stdout', w),
        );
      }
      lastExit = stepRes.exitCode;
    }
  }

  return {
    exitCode: state.exitRequested ?? lastExit,
    stdout: stdoutCol.concat(),
    stderr: stderrCol.concat(),
    stdoutTruncated: stdoutCol.truncated,
    stderrTruncated: stderrCol.truncated,
    cwd: state.cwd,
    env: state.env,
  };
}

/**
 * Executes an argument vector directly (or delegates to `executePosixShell` when argv[0] is sh/bash).
 */
export async function executePosixArgv(
  argv: string[],
  options: PosixShellOptions,
): Promise<PosixShellResult> {
  if (argv.length === 0) {
    throw new Error('command argv is required');
  }
  const cwd = options.cwd ? options.vfs.resolve(options.cwd, '') : '';
  const state: ExecState = {
    vfs: options.vfs,
    cwd,
    env: {
      PWD: cwd === '' ? '/workspace' : `/workspace/${cwd}`,
      PATH: '/usr/bin:/bin',
      ...(options.env ?? {}),
    },
    wasiModules: options.wasiModules ?? {},
    maxMemoryPages: options.maxMemoryPages,
    quickJsMemoryLimitBytes: options.quickJsMemoryLimitBytes,
    signal: options.signal,
  };

  const stdoutCol = new StreamCollector();
  const stderrCol = new StreamCollector();
  const res = await dispatchArgv(argv, options.stdin ?? new Uint8Array(0), state, state.env, options.onOutput);
  if (res.stdoutTruncated) stdoutCol.truncated = true;
  if (res.stderrTruncated) stderrCol.truncated = true;
  if (res.stdout.byteLength > 0) {
    stdoutCol.append(
      res.stdout,
      res.streamedStdout ? undefined : (w) => options.onOutput?.('stdout', w),
    );
  }
  if (res.stderr.byteLength > 0) {
    stderrCol.append(
      res.stderr,
      res.streamedStderr ? undefined : (w) => options.onOutput?.('stderr', w),
    );
  }
  return {
    exitCode: state.exitRequested ?? res.exitCode,
    stdout: stdoutCol.concat(),
    stderr: stderrCol.concat(),
    stdoutTruncated: stdoutCol.truncated,
    stderrTruncated: stderrCol.truncated,
    cwd: state.cwd,
    env: state.env,
  };
}

function splitTopLevelSegments(script: string): Array<{ op: 'start' | ';' | '&&' | '||'; text: string }> {
  const out: Array<{ op: 'start' | ';' | '&&' | '||'; text: string }> = [];
  let inSingle = false;
  let inDouble = false;
  let start = 0;
  let nextOp: 'start' | ';' | '&&' | '||' = 'start';

  const push = (end: number) => {
    const text = script.slice(start, end).trim();
    if (text.length > 0) {
      out.push({ op: nextOp, text });
    }
  };

  for (let i = 0; i < script.length; i++) {
    const ch = script[i]!;
    if (ch === '\\' && !inSingle) {
      i++;
      continue;
    }
    if (ch === "'" && !inDouble) {
      inSingle = !inSingle;
      continue;
    }
    if (ch === '"' && !inSingle) {
      inDouble = !inDouble;
      continue;
    }
    if (inSingle || inDouble) continue;

    if (ch === '&' && script[i + 1] === '&') {
      push(i);
      nextOp = '&&';
      i++;
      start = i + 1;
    } else if (ch === '|' && script[i + 1] === '|') {
      push(i);
      nextOp = '||';
      i++;
      start = i + 1;
    } else if (ch === ';' || ch === '\n') {
      push(i);
      nextOp = ';';
      start = i + 1;
    }
  }
  push(script.length);
  return out;
}
