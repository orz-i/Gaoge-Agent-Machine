import { describe, expect, it } from 'vitest';
import { LinuxImageCache } from '../../src/linux/image-cache.js';
import {
  buildSerialCommandScript,
  SerialFrameParser,
  shellQuote,
} from '../../src/linux/serial-protocol.js';
import { bytesToBase64, sha256Hex } from '../../src/opfs.js';
import { createMemoryStorageProvider } from './memory-storage.js';

describe('LinuxImageCache (Phase 2)', () => {
  it('verifies SHA-256 across manifest assets, caches in OPFS, and rejects tampering', async () => {
    const storage = createMemoryStorageProvider();
    const wasmBytes = new Uint8Array([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]);
    const biosBytes = new Uint8Array([0x55, 0xaa, 0x01, 0x02]);
    const wasmHash = await sha256Hex(wasmBytes);
    const biosHash = await sha256Hex(biosBytes);

    let fetches = 0;
    const cache = new LinuxImageCache(storage, async (url) => {
      fetches++;
      const payload = url.endsWith('.wasm') ? wasmBytes : biosBytes;
      return {
        ok: true,
        status: 200,
        async arrayBuffer() {
          return payload.buffer.slice(0);
        },
      };
    });

    const manifest = {
      id: 'alpine-test',
      wasm: { name: 'v86.wasm', url: 'https://example.invalid/v86.wasm', sha256: wasmHash },
      bios: { name: 'seabios.bin', url: 'https://example.invalid/seabios.bin', sha256: biosHash },
    };

    const r1 = await cache.resolveManifest(manifest);
    expect(r1.wasm.fromCache).toBe(false);
    expect(r1.bios?.fromCache).toBe(false);
    expect(fetches).toBe(2);

    const r2 = await cache.resolveManifest(manifest);
    expect(r2.wasm.fromCache).toBe(true);
    expect(r2.bios?.fromCache).toBe(true);
    expect(fetches).toBe(2);
    expect(await cache.list()).toEqual([biosHash, wasmHash].sort());

    await expect(
      cache.resolveAsset({ name: 'bad.bin', bytes: biosBytes, sha256: 'f'.repeat(64) }),
    ).rejects.toMatchObject({ code: 'integrity_mismatch' });
  });
});

describe('Serial framing protocol (Phase 2)', () => {
  it('safely quotes shell arguments and parses chunked CRLF serial frames', () => {
    expect(shellQuote(`it's $HOME`)).toBe(`'it'\\''s $HOME'`);

    const script = buildSerialCommandScript({
      sentinel: 'abc123',
      command: { args: ['/bin/sh', '-c', "echo 'hi'"], dir: 'sub', env: { FOO: 'bar baz' } },
      stdin: new TextEncoder().encode('hello-in'),
    });
    expect(script).toContain('GAM_START:');
    expect(script).toContain(`cd '/workspace/sub'`);
    expect(script).toContain(`FOO='bar baz'`);
    expect(script).toContain(bytesToBase64(new TextEncoder().encode('hello-in')));

    const parser = new SerialFrameParser('abc123');
    const outB64 = bytesToBase64(new TextEncoder().encode('stdout-line\n'));
    const errB64 = bytesToBase64(new TextEncoder().encode('stderr-line\n'));

    // Simulate echoed command noise + CRLF + arbitrary byte splits.
    const wire = [
      "~ # printf '\\nGAM_START:%s\\n' 'abc123'\r\n",
      'GAM_START:abc123\r\n',
      `GAM_OUT:abc123:${outB64}\r\n`,
      `GAM_ERR:abc123:${errB64}\r\n`,
      'GAM_EXIT:abc123:42\r\n',
    ].join('');

    let parsed = null;
    for (let i = 0; i < wire.length; i += 7) {
      parsed = parser.feed(wire.slice(i, i + 7));
    }
    expect(parsed).not.toBeNull();
    expect(parsed!.exitCode).toBe(42);
    expect(new TextDecoder().decode(parsed!.stdout)).toBe('stdout-line\n');
    expect(new TextDecoder().decode(parsed!.stderr)).toBe('stderr-line\n');
  });
});
