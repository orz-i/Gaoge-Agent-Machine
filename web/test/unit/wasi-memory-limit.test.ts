import { afterEach, describe, expect, it, vi } from 'vitest';
import { SandboxVfs } from '../../src/wasi/vfs.js';
import { runWasiPreview1 } from '../../src/wasi/wasi-p1.js';
import { buildWasiMemoryGrowModule } from '../fixtures/wasi-fixtures.js';

afterEach(() => vi.restoreAllMocks());

describe('WASI linear-memory hard limit', () => {
  for (const startSection of [false, true]) {
    for (const maximumPages of [undefined, 10]) {
      it(`bounds memory.grow before execution (startSection=${startSection}, maximum=${maximumPages})`, async () => {
        const bytes = buildWasiMemoryGrowModule({ startSection, maximumPages });
        const original = bytes.slice();
        const result = await runWasiPreview1(bytes, {
          args: ['grow'], vfs: new SandboxVfs(), maxMemoryPages: 1,
        });
        expect(result.exitCode).toBe(0);
        expect(bytes).toEqual(original);
      });
    }
  }

  it('allows growth up to the configured bound, then returns -1 without growing', async () => {
    const bytes = buildWasiMemoryGrowModule({
      growths: [
        { pages: 1, expectedPreviousPages: 1 },
        { pages: 1, expectedPreviousPages: 2 },
        { pages: 1, expectedPreviousPages: -1 },
        { pages: 0, expectedPreviousPages: 3 },
      ],
    });
    expect((await runWasiPreview1(bytes, {
      args: ['grow'], vfs: new SandboxVfs(), maxMemoryPages: 3,
    })).exitCode).toBe(0);
  });

  it('does not relax a module maximum smaller than the configured limit', async () => {
    const bytes = buildWasiMemoryGrowModule({
      maximumPages: 2,
      growths: [
        { pages: 2, expectedPreviousPages: -1 },
        { pages: 1, expectedPreviousPages: 1 },
        { pages: 1, expectedPreviousPages: -1 },
      ],
    });
    expect((await runWasiPreview1(bytes, {
      args: ['grow'], vfs: new SandboxVfs(), maxMemoryPages: 5,
    })).exitCode).toBe(0);
  });

  it('rejects an excessive initial memory before instantiation allocates it', async () => {
    const instantiate = vi.spyOn(WebAssembly, 'instantiate');
    const bytes = buildWasiMemoryGrowModule({ initialPages: 4, growths: [] });
    await expect(runWasiPreview1(bytes, {
      args: ['initial'], vfs: new SandboxVfs(), maxMemoryPages: 2,
    })).rejects.toThrow(/exceeds limit/);
    expect(instantiate).not.toHaveBeenCalled();
  });

  it('supports a zero-page fixed memory limit', async () => {
    const bytes = buildWasiMemoryGrowModule({ initialPages: 0, growths: [{ pages: 1, expectedPreviousPages: -1 }] });
    expect((await runWasiPreview1(bytes, {
      args: ['zero'], vfs: new SandboxVfs(), maxMemoryPages: 0,
    })).exitCode).toBe(0);
  });

  it('handles multi-byte memory limits without allocating the declared maximum', async () => {
    const bytes = buildWasiMemoryGrowModule({ maximumPages: 65536, growths: [{ pages: 128, expectedPreviousPages: -1 }] });
    expect((await runWasiPreview1(bytes, {
      args: ['grow'], vfs: new SandboxVfs(), maxMemoryPages: 128,
    })).exitCode).toBe(0);
  });

  for (const limit of [-1, 0.5, NaN, Infinity, 65537]) {
    it(`rejects invalid maxMemoryPages=${limit} before instantiation`, async () => {
      const instantiate = vi.spyOn(WebAssembly, 'instantiate');
      await expect(runWasiPreview1(buildWasiMemoryGrowModule({ growths: [] }), {
        args: ['invalid'], vfs: new SandboxVfs(), maxMemoryPages: limit,
      })).rejects.toThrow(/maxMemoryPages/);
      expect(instantiate).not.toHaveBeenCalled();
    });
  }

  for (const options of [
    { importedMemory: true },
    { memoryCount: 2 },
    { memoryFlags: 3, maximumPages: 2 }, // shared memory
    { memoryFlags: 4 }, // memory64
  ]) {
    it(`rejects unsupported memory declarations before instantiation: ${JSON.stringify(options)}`, async () => {
      const instantiate = vi.spyOn(WebAssembly, 'instantiate');
      await expect(runWasiPreview1(buildWasiMemoryGrowModule({ ...options, growths: [] }), {
        args: ['unsupported'], vfs: new SandboxVfs(), maxMemoryPages: 1,
      })).rejects.toThrow();
      expect(instantiate).not.toHaveBeenCalled();
    });
  }

  it('does not repair an invalid original memory declaration while applying the limit', async () => {
    const bytes = buildWasiMemoryGrowModule({ initialPages: 2, maximumPages: 1, growths: [] });
    await expect(runWasiPreview1(bytes, {
      args: ['invalid'], vfs: new SandboxVfs(), maxMemoryPages: 3,
    })).rejects.toBeInstanceOf(WebAssembly.CompileError);
  });
});
