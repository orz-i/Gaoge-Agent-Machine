import { existsSync, readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { describe, expect, it } from 'vitest';

const distDir = resolve(__dirname, '../../dist');

describe('dist/ ESM package artifact verification', () => {
  it('emits .js worker specifiers pointing to existing compiled worker bundles', () => {
    const workerCallers = [
      resolve(distDir, 'machine.js'),
      resolve(distDir, 'posix/machine.js'),
    ];

    for (const filePath of workerCallers) {
      expect(existsSync(filePath), `missing built file: ${filePath}`).toBe(true);
      const src = readFileSync(filePath, 'utf8');
      const matches = [...src.matchAll(/new URL\(['"]([^'"]+)['"],\s*import\.meta\.url\)/g)];
      expect(matches.length, `expected worker URL in ${filePath}`).toBeGreaterThan(0);

      for (const m of matches) {
        const spec = m[1]!;
        expect(spec.endsWith('.ts'), `broken .ts specifier in dist: ${spec}`).toBe(false);
        expect(spec.endsWith('.js'), `expected .js specifier in dist: ${spec}`).toBe(true);
        const resolved = resolve(dirname(filePath), spec);
        expect(existsSync(resolved), `worker target does not exist: ${resolved}`).toBe(true);
      }
    }
  });

  it('imports dist/index.js cleanly in native Node ESM and exports Tier 1/2/3 entrypoints', async () => {
    const indexPath = resolve(distDir, 'index.js');
    expect(existsSync(indexPath)).toBe(true);
    const mod = (await import(pathToFileURL(indexPath).href)) as Record<string, unknown>;
    expect(typeof mod.BrowserMachineManager).toBe('function');
    expect(typeof mod.BrowserWasiMachine).toBe('function');
    expect(typeof mod.BrowserPosixMachine).toBe('function');
    expect(typeof mod.BrowserLinuxMachine).toBe('function');
    expect(typeof mod.probeCapabilities).toBe('function');
  });
});
