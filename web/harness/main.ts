import {
  BrowserLinuxMachine,
  BrowserMachineManager,
  bytesToBase64,
  Container2WasmEngine,
  isGamError,
  LinuxImageCache,
  probeCapabilities,
  sha256Hex,
  V86LinuxEngine,
} from '../src/index.js';
import {
  buildWasiEchoModule,
  buildWasiFileWriteModule,
  buildWasiInfiniteLoopModule,
  buildWasiMemoryGrowModule,
} from '../test/fixtures/wasi-fixtures.js';

declare global {
  interface Window {
    __GAM__: {
      BrowserMachineManager: typeof BrowserMachineManager;
      BrowserLinuxMachine: typeof BrowserLinuxMachine;
      V86LinuxEngine: typeof V86LinuxEngine;
      Container2WasmEngine: typeof Container2WasmEngine;
      LinuxImageCache: typeof LinuxImageCache;
      probeCapabilities: typeof probeCapabilities;
      sha256Hex: typeof sha256Hex;
      bytesToBase64: typeof bytesToBase64;
      isGamError: typeof isGamError;
      fixtures: {
        buildWasiEchoModule: typeof buildWasiEchoModule;
        buildWasiFileWriteModule: typeof buildWasiFileWriteModule;
        buildWasiInfiniteLoopModule: typeof buildWasiInfiniteLoopModule;
        buildWasiMemoryGrowModule: typeof buildWasiMemoryGrowModule;
      };
      clearAllOpfs: () => Promise<void>;
    };
  }
}

async function clearAllOpfs(): Promise<void> {
  const root = await navigator.storage.getDirectory();
  for (const name of ['gam-workspaces', 'gam-state', 'gam-cache', '.gam-probe']) {
    await root.removeEntry(name, { recursive: true }).catch(() => {});
  }
}

window.__GAM__ = {
  BrowserMachineManager,
  BrowserLinuxMachine,
  V86LinuxEngine,
  Container2WasmEngine,
  LinuxImageCache,
  probeCapabilities,
  sha256Hex,
  bytesToBase64,
  isGamError,
  fixtures: {
    buildWasiEchoModule,
    buildWasiFileWriteModule,
    buildWasiInfiniteLoopModule,
    buildWasiMemoryGrowModule,
  },
  clearAllOpfs,
};
