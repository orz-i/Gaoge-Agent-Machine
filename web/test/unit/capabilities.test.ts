import { describe, expect, it } from 'vitest';
import { evaluateCapabilities } from '../../src/capabilities.js';

describe('evaluateCapabilities', () => {
  it('enables Tier 1 without crossOriginIsolated when OPFS sync + Web Locks + Wasm exist', () => {
    const caps = evaluateCapabilities({
      crossOriginIsolated: false,
      sharedArrayBuffer: false,
      opfs: true,
      opfsSyncAccessHandle: true,
      webLocks: true,
      sharedWorker: true,
      fileSystemAccessPicker: true,
      wasmCore: true,
      wasmSharedMemory: false,
      wasmSimd: true,
      deviceMemoryGiB: 8,
    });

    expect(caps.tiers.tier1Wasi.available).toBe(true);
    expect(caps.tiers.tier1Wasi.reasons).toEqual([]);
    expect(caps.tiers.tier2Posix.available).toBe(false);
    expect(caps.tiers.tier2Posix.reasons.some((r) => r.includes('crossOriginIsolated'))).toBe(true);
    expect(caps.tiers.tier3Linux.available).toBe(false);
    expect(caps.tiers.tier3Linux.reasons.some((r) => r.includes('SharedArrayBuffer'))).toBe(true);
  });

  it('reports missing OPFS sync handle clearly for Tier 1', () => {
    const caps = evaluateCapabilities({
      crossOriginIsolated: true,
      sharedArrayBuffer: true,
      opfs: true,
      opfsSyncAccessHandle: false,
      webLocks: true,
      sharedWorker: false,
      fileSystemAccessPicker: false,
      wasmCore: true,
      wasmSharedMemory: true,
      wasmSimd: true,
    });

    expect(caps.tiers.tier1Wasi.available).toBe(false);
    expect(caps.tiers.tier1Wasi.reasons).toContain(
      'OPFS FileSystemSyncAccessHandle in Dedicated Worker is unavailable',
    );
    expect(caps.tiers.tier2Posix.available).toBe(true);
    expect(caps.tiers.tier2Posix.reasons).toEqual([]);
    expect(caps.tiers.tier3Linux.available).toBe(true);
    expect(caps.tiers.tier3Linux.reasons).toEqual([]);
  });
});
