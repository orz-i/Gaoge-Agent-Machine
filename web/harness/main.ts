import {
  BrowserMachineManager,
  isGamError,
  probeCapabilities,
  sha256Hex,
} from '../src/index.js';
import {
  buildWasiEchoModule,
  buildWasiFileWriteModule,
  buildWasiInfiniteLoopModule,
} from '../test/fixtures/wasi-fixtures.js';

declare global {
  interface Window {
    __GAM__: {
      BrowserMachineManager: typeof BrowserMachineManager;
      probeCapabilities: typeof probeCapabilities;
      sha256Hex: typeof sha256Hex;
      isGamError: typeof isGamError;
      fixtures: {
        buildWasiEchoModule: typeof buildWasiEchoModule;
        buildWasiFileWriteModule: typeof buildWasiFileWriteModule;
        buildWasiInfiniteLoopModule: typeof buildWasiInfiniteLoopModule;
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
  probeCapabilities,
  sha256Hex,
  isGamError,
  fixtures: {
    buildWasiEchoModule,
    buildWasiFileWriteModule,
    buildWasiInfiniteLoopModule,
  },
  clearAllOpfs,
};
