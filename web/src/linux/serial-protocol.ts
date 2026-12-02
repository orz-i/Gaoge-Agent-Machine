import { base64ToBytes, bytesToBase64 } from '../opfs.js';
import { normalizeRelativePath } from '../path.js';
import type { Command } from '../types.js';

/**
 * POSIX single-quote shell escaping that safely quotes arbitrary arguments
 * without variable expansion or command substitution.
 */
export function shellQuote(arg: string): string {
  return `'${arg.replace(/'/g, `'\\''`)}'`;
}

export interface SerialCommandSpec {
  sentinel: string;
  command: Command;
  stdin?: Uint8Array;
  workspaceMount?: string;
}

/**
 * Builds a deterministic POSIX `sh` invocation over a raw serial console (`ttyS0`)
 * that cleanly separates stdout, stderr, and exit code using random sentinel framing.
 */
export function buildSerialCommandScript(spec: SerialCommandSpec): string {
  const mount = spec.workspaceMount ?? '/workspace';
  const relDir =
    spec.command.dir && spec.command.dir !== '.' ? normalizeRelativePath(spec.command.dir) : '';
  const workDir = relDir === '' ? mount : `${mount}/${relDir}`;
  const argvLine = spec.command.args.map(shellQuote).join(' ');

  const envParts: string[] = [];
  if (spec.command.env) {
    for (const key of Object.keys(spec.command.env).sort()) {
      if (/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) {
        envParts.push(`${key}=${shellQuote(spec.command.env[key]!)}`);
      }
    }
  }
  const envPrefix = envParts.length > 0 ? `${envParts.join(' ')} ` : '';
  const stdinB64 = spec.stdin && spec.stdin.byteLength > 0 ? bytesToBase64(spec.stdin) : '';
  const tag = spec.sentinel;
  const tmpBase = `/tmp/gam-${tag}`;

  const lines = [
    `printf '\\nGAM_START:%s\\n' ${shellQuote(tag)}`,
    `mkdir -p ${shellQuote(workDir)}`,
    stdinB64
      ? `printf '%s' ${shellQuote(stdinB64)} | base64 -d > ${shellQuote(`${tmpBase}.in`)}`
      : `: > ${shellQuote(`${tmpBase}.in`)}`,
    `(cd ${shellQuote(workDir)} && ${envPrefix}${argvLine} < ${shellQuote(`${tmpBase}.in`)} > ${shellQuote(`${tmpBase}.out`)} 2> ${shellQuote(`${tmpBase}.err`)}); __gam_rc=$?`,
    `printf 'GAM_OUT:%s:%s\\n' ${shellQuote(tag)} "$(base64 ${shellQuote(`${tmpBase}.out`)} | tr -d '\\r\\n')"`,
    `printf 'GAM_ERR:%s:%s\\n' ${shellQuote(tag)} "$(base64 ${shellQuote(`${tmpBase}.err`)} | tr -d '\\r\\n')"`,
    `rm -f ${shellQuote(`${tmpBase}.in`)} ${shellQuote(`${tmpBase}.out`)} ${shellQuote(`${tmpBase}.err`)}`,
    `printf 'GAM_EXIT:%s:%d\\n' ${shellQuote(tag)} "$__gam_rc"`,
  ];
  return `${lines.join('; ')}\n`;
}

export interface ParsedSerialResult {
  stdout: Uint8Array;
  stderr: Uint8Array;
  exitCode: number;
}

/**
 * Stateful line parser for sentinel-framed serial output. Tolerates arbitrary
 * byte chunking, CRLF line endings, echoed shell lines, and kernel noise.
 */
export class SerialFrameParser {
  private readonly sentinel: string;
  private readonly decoder = new TextDecoder();
  private lineBuf = '';
  private started = false;
  private outChunks: Uint8Array[] = [];
  private errChunks: Uint8Array[] = [];
  private doneResult: ParsedSerialResult | null = null;

  constructor(sentinel: string) {
    this.sentinel = sentinel;
  }

  feed(chunk: Uint8Array | string): ParsedSerialResult | null {
    if (this.doneResult) return this.doneResult;
    const text = typeof chunk === 'string' ? chunk : this.decoder.decode(chunk, { stream: true });
    this.lineBuf += text;

    while (true) {
      const nl = this.lineBuf.indexOf('\n');
      if (nl === -1) break;
      const line = this.lineBuf.slice(0, nl).replace(/\r$/, '');
      this.lineBuf = this.lineBuf.slice(nl + 1);
      this.handleLine(line);
      if (this.doneResult) {
        return this.doneResult;
      }
    }
    return null;
  }

  private handleLine(line: string): void {
    const startMarker = `GAM_START:${this.sentinel}`;
    if (line === startMarker) {
      this.started = true;
      return;
    }
    if (!this.started) {
      return;
    }

    const outPrefix = `GAM_OUT:${this.sentinel}:`;
    if (line.startsWith(outPrefix)) {
      const payload = line.slice(outPrefix.length).trim();
      if (payload.length > 0) {
        this.outChunks.push(base64ToBytes(payload));
      }
      return;
    }

    const errPrefix = `GAM_ERR:${this.sentinel}:`;
    if (line.startsWith(errPrefix)) {
      const payload = line.slice(errPrefix.length).trim();
      if (payload.length > 0) {
        this.errChunks.push(base64ToBytes(payload));
      }
      return;
    }

    const exitPrefix = `GAM_EXIT:${this.sentinel}:`;
    if (line.startsWith(exitPrefix)) {
      const parsed = Number.parseInt(line.slice(exitPrefix.length).trim(), 10);
      this.doneResult = {
        stdout: concatBytes(this.outChunks),
        stderr: concatBytes(this.errChunks),
        exitCode: Number.isNaN(parsed) ? -1 : parsed,
      };
    }
  }
}

function concatBytes(parts: Uint8Array[]): Uint8Array {
  const total = parts.reduce((acc, p) => acc + p.byteLength, 0);
  const out = new Uint8Array(total);
  let off = 0;
  for (const p of parts) {
    out.set(p, off);
    off += p.byteLength;
  }
  return out;
}
