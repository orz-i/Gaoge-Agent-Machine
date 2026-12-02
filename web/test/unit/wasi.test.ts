import { describe, expect, it } from 'vitest';
import { runQuickJsWasm } from '../../src/wasi/quickjs-runner.js';
import { ERRNO_NOTCAPABLE, SandboxVfs } from '../../src/wasi/vfs.js';
import { runWasiPreview1 } from '../../src/wasi/wasi-p1.js';
import {
  buildWasiEchoModule,
  buildWasiFileWriteModule,
} from '../fixtures/wasi-fixtures.js';

describe('WASI Preview 1 host runtime (Tier 1)', () => {
  it('captures stdout, supports non-zero exit code, and enforces memory limit', async () => {
    const vfs = new SandboxVfs();
    const emitted: string[] = [];
    const wasm = buildWasiEchoModule('hello-from-wasi\n', 7, 1);

    const res = await runWasiPreview1(wasm, {
      args: ['echo'],
      vfs,
      onOutput: (stream, chunk) => {
        if (stream === 'stdout') emitted.push(new TextDecoder().decode(chunk));
      },
    });

    expect(res.exitCode).toBe(7);
    expect(new TextDecoder().decode(res.stdout)).toBe('hello-from-wasi\n');
    expect(emitted.join('')).toBe('hello-from-wasi\n');

    // Memory limit check: module requests 4 pages, cap at 2 pages.
    const bigMem = buildWasiEchoModule('x', 0, 4);
    await expect(
      runWasiPreview1(bigMem, { args: ['oom'], vfs, maxMemoryPages: 2 }),
    ).rejects.toThrow(/exceeds limit/);
  });

  it('writes files into SandboxVfs and blocks path traversal with ENOTCAPABLE', async () => {
    const vfs = new SandboxVfs();
    vfs.mkdir('out', true);

    const writeMod = buildWasiFileWriteModule('out/result.txt', 'persisted-by-wasi');
    const ok = await runWasiPreview1(writeMod, { args: ['writer'], vfs });
    expect(ok.exitCode).toBe(0);
    expect(new TextDecoder().decode(vfs.readFile('out/result.txt'))).toBe('persisted-by-wasi');
    expect(vfs.dirtyFiles.has('out/result.txt')).toBe(true);

    // Path traversal attempt must fail with WASI ENOTCAPABLE (76).
    const escapeMod = buildWasiFileWriteModule('../escaped.txt', 'evil');
    const blocked = await runWasiPreview1(escapeMod, { args: ['escape'], vfs });
    expect(blocked.exitCode).toBe(ERRNO_NOTCAPABLE);
    expect(vfs.lookup('escaped.txt')).toBeUndefined();
  });
});

describe('QuickJS-WASM runner (Tier 1)', () => {
  it('executes JS in WASM with sandboxed /workspace fs, stdout/stderr, and exit codes', async () => {
    const vfs = new SandboxVfs();
    vfs.seedFile('input.txt', new TextEncoder().encode('world'));

    const res = await runQuickJsWasm({
      args: [
        'quickjs',
        '-e',
        `
        const name = fs.readFileSync('input.txt');
        fs.mkdirSync('nested');
        fs.writeFileSync('nested/greet.txt', 'hello ' + name);
        console.log('wrote', fs.readdirSync('nested'));
        console.error('warn-line');
        process.exit(3);
        `,
      ],
      vfs,
    });

    expect(res.exitCode).toBe(3);
    expect(new TextDecoder().decode(res.stdout)).toContain('wrote ["greet.txt"]');
    expect(new TextDecoder().decode(res.stderr)).toContain('warn-line');
    expect(new TextDecoder().decode(vfs.readFile('nested/greet.txt'))).toBe('hello world');

    // Escaping /workspace from QuickJS must fail cleanly (exitCode = 1, stderr populated).
    const esc = await runQuickJsWasm({
      args: ['quickjs', '-e', `fs.readFileSync('../secret.txt')`],
      vfs,
    });
    expect(esc.exitCode).toBe(1);
    expect(new TextDecoder().decode(esc.stderr)).toContain('escapes sandbox');
  });
});
