import { describe, expect, it } from 'vitest';
import { executePosixArgv, executePosixShell } from '../../src/posix/shell.js';
import { SandboxVfs } from '../../src/wasi/vfs.js';
import { buildWasiEchoModule } from '../fixtures/wasi-fixtures.js';

describe('Built-in POSIX Shell engine (Phase 3)', () => {
  it('supports pipelines, redirections, logical chaining, env vars, and coreutils', async () => {
    const vfs = new SandboxVfs();
    const res = await executePosixShell(
      `
      mkdir -p work
      cd work
      printf 'banana\\napple\\ncherry\\napple\\n' > fruits.txt
      cat fruits.txt | sort | grep -v banana > sorted.txt
      wc -l sorted.txt
      FOO=gam-posix
      echo "env=$FOO rc=$?"
      false || echo recovered
      true && echo chained
      `,
      { vfs },
    );

    expect(res.exitCode).toBe(0);
    const out = new TextDecoder().decode(res.stdout);
    expect(out).toContain('3\n');
    expect(out).toContain('env=gam-posix rc=0');
    expect(out).toContain('recovered');
    expect(out).toContain('chained');
    expect(new TextDecoder().decode(vfs.readFile('work/sorted.txt'))).toBe('apple\napple\ncherry\n');
  });

  it('composes real WASI P1 modules and QuickJS-WASM inside POSIX pipelines', async () => {
    const vfs = new SandboxVfs();
    const wasiEcho = buildWasiEchoModule('alpha\nbeta\ngamma\n', 0);

    const res = await executePosixArgv(
      [
        '/bin/sh',
        '-c',
        `wasi_emit | grep beta > matched.txt && quickjs -e "const v = fs.readFileSync('matched.txt').trim(); fs.writeFileSync('final.txt', v.toUpperCase()); console.log('done:' + v);"`,
      ],
      {
        vfs,
        wasiModules: { wasi_emit: wasiEcho },
      },
    );

    expect(res.exitCode).toBe(0);
    expect(new TextDecoder().decode(res.stdout).trim()).toBe('done:beta');
    expect(new TextDecoder().decode(vfs.readFile('final.txt'))).toBe('BETA');
  });

  it('prevents sandbox escape via cd or redirection', async () => {
    const vfs = new SandboxVfs();
    const res = await executePosixShell('echo evil > ../outside.txt', { vfs });
    expect(res.exitCode).toBe(1);
    expect(new TextDecoder().decode(res.stderr)).toContain('escapes sandbox');
  });
});
