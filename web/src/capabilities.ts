import type { BrowserCapabilities, TierAvailability } from './types.js';

// Minimal valid WebAssembly module with a single SIMD v128.const instruction
// to verify browser SIMD support without external dependencies.
const WASM_SIMD_PROBE = new Uint8Array([
  0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
  0x01, 0x05, 0x01, 0x60, 0x00, 0x01, 0x7b,
  0x03, 0x02, 0x01, 0x00,
  0x0a, 0x16, 0x01, 0x14, 0x00,
  0xfd, 0x0c,
  0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
  0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
  0x0b,
]);

export interface CapabilityEnvironment {
  crossOriginIsolated: boolean;
  sharedArrayBuffer: boolean;
  opfs: boolean;
  opfsSyncAccessHandle: boolean;
  webLocks: boolean;
  sharedWorker: boolean;
  fileSystemAccessPicker: boolean;
  wasmCore: boolean;
  wasmSharedMemory: boolean;
  wasmSimd: boolean;
  deviceMemoryGiB?: number;
}

/**
 * Pure tier availability evaluator, testable without a live browser DOM.
 */
export function evaluateCapabilities(env: CapabilityEnvironment): BrowserCapabilities {
  const baseReasons: string[] = [];
  if (!env.wasmCore) baseReasons.push('WebAssembly is unavailable');
  if (!env.opfs) baseReasons.push('OPFS (navigator.storage.getDirectory) is unavailable');
  if (!env.webLocks) baseReasons.push('Web Locks API (navigator.locks) is unavailable');

  const tier1Reasons = [...baseReasons];
  if (!env.opfsSyncAccessHandle) {
    tier1Reasons.push('OPFS FileSystemSyncAccessHandle in Dedicated Worker is unavailable');
  }

  const coiReasons = [...baseReasons];
  if (!env.crossOriginIsolated) {
    coiReasons.push('page is not crossOriginIsolated (requires COOP: same-origin and COEP)');
  }
  if (!env.sharedArrayBuffer) {
    coiReasons.push('SharedArrayBuffer is unavailable');
  }
  if (!env.wasmSharedMemory) {
    coiReasons.push('WebAssembly shared memory is unavailable');
  }

  const tier2Reasons = [...coiReasons];
  const tier3Reasons = [...coiReasons];

  const mk = (reasons: string[]): TierAvailability => ({
    available: reasons.length === 0,
    reasons,
  });

  return {
    crossOriginIsolated: env.crossOriginIsolated,
    sharedArrayBuffer: env.sharedArrayBuffer,
    opfs: env.opfs,
    opfsSyncAccessHandle: env.opfsSyncAccessHandle,
    webLocks: env.webLocks,
    sharedWorker: env.sharedWorker,
    fileSystemAccessPicker: env.fileSystemAccessPicker,
    wasm: {
      core: env.wasmCore,
      sharedMemory: env.wasmSharedMemory,
      simd: env.wasmSimd,
    },
    deviceMemoryGiB: env.deviceMemoryGiB,
    tiers: {
      tier1Wasi: mk(tier1Reasons),
      tier2Posix: mk(tier2Reasons),
      tier3Linux: mk(tier3Reasons),
    },
  };
}

let inflightSyncProbe: Promise<boolean> | null = null;

async function probeOpfsSyncAccessHandle(): Promise<boolean> {
  if (typeof Worker === 'undefined' || typeof Blob === 'undefined' || typeof URL === 'undefined') {
    return false;
  }
  if (inflightSyncProbe) {
    return await inflightSyncProbe;
  }
  const run = runOpfsSyncProbeWorker();
  inflightSyncProbe = run;
  try {
    return await run;
  } finally {
    if (inflightSyncProbe === run) {
      inflightSyncProbe = null;
    }
  }
}

async function runOpfsSyncProbeWorker(): Promise<boolean> {
  const probeFile = `sync-check-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
  const code = `
    self.onmessage = async (ev) => {
      const fileName = String(ev.data || 'sync-check');
      const runProbe = async () => {
        let root = null;
        let dir = null;
        let handle = null;
        let ok = false;
        try {
          root = await navigator.storage.getDirectory();
          dir = await root.getDirectoryHandle('.gam-probe', { create: true });
          const fh = await dir.getFileHandle(fileName, { create: true });
          ok = typeof fh.createSyncAccessHandle === 'function';
          if (ok) {
            handle = await fh.createSyncAccessHandle();
          }
        } catch {
          ok = false;
        } finally {
          try { handle?.close(); } catch {}
          if (dir) {
            await dir.removeEntry(fileName).catch(() => {});
          }
          if (root) {
            await root.removeEntry('.gam-probe').catch(() => {});
          }
        }
        return ok;
      };
      try {
        const ok = navigator.locks && typeof navigator.locks.request === 'function'
          ? await navigator.locks.request('gam-capability-probe', { mode: 'exclusive' }, runProbe)
          : await runProbe();
        self.postMessage(ok);
      } catch {
        self.postMessage(false);
      }
    };
  `;
  const url = URL.createObjectURL(new Blob([code], { type: 'text/javascript' }));
  try {
    return await new Promise<boolean>((resolve) => {
      const w = new Worker(url);
      const timer = setTimeout(() => {
        w.terminate();
        resolve(false);
      }, 3000);
      w.onmessage = (ev) => {
        clearTimeout(timer);
        w.terminate();
        resolve(Boolean(ev.data));
      };
      w.onerror = () => {
        clearTimeout(timer);
        w.terminate();
        resolve(false);
      };
      w.postMessage(probeFile);
    });
  } finally {
    URL.revokeObjectURL(url);
  }
}

function probeWasmSharedMemory(): boolean {
  if (typeof WebAssembly === 'undefined' || typeof SharedArrayBuffer === 'undefined') {
    return false;
  }
  try {
    const mem = new WebAssembly.Memory({ initial: 1, maximum: 1, shared: true });
    return mem.buffer instanceof SharedArrayBuffer;
  } catch {
    return false;
  }
}

function probeWasmSimd(): boolean {
  if (typeof WebAssembly === 'undefined' || typeof WebAssembly.validate !== 'function') {
    return false;
  }
  try {
    return WebAssembly.validate(WASM_SIMD_PROBE);
  } catch {
    return false;
  }
}

/**
 * Performs a read-only browser capability probe without mutating user settings.
 */
export async function probeCapabilities(): Promise<BrowserCapabilities> {
  const g = globalThis as unknown as Record<string, unknown>;
  const nav = typeof navigator !== 'undefined' ? (navigator as unknown as Record<string, unknown>) : {};
  const storage = nav.storage as { getDirectory?: unknown } | undefined;

  const opfs = typeof storage?.getDirectory === 'function';
  const opfsSyncAccessHandle = opfs ? await probeOpfsSyncAccessHandle() : false;
  const deviceMemory = typeof nav.deviceMemory === 'number' ? nav.deviceMemory : undefined;

  return evaluateCapabilities({
    crossOriginIsolated: Boolean(g.crossOriginIsolated),
    sharedArrayBuffer: typeof SharedArrayBuffer !== 'undefined',
    opfs,
    opfsSyncAccessHandle,
    webLocks: typeof (nav.locks as { request?: unknown } | undefined)?.request === 'function',
    sharedWorker: typeof g.SharedWorker === 'function',
    fileSystemAccessPicker: typeof g.showDirectoryPicker === 'function',
    wasmCore: typeof WebAssembly === 'object' && typeof WebAssembly.instantiate === 'function',
    wasmSharedMemory: probeWasmSharedMemory(),
    wasmSimd: probeWasmSimd(),
    deviceMemoryGiB: deviceMemory,
  });
}
