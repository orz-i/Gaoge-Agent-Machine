import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { defineConfig, type Plugin } from 'vite';

function gamHarnessPlugin(): Plugin {
  const v86WasmPath = resolve(__dirname, 'node_modules/v86/build/v86.wasm');
  return {
    name: 'gam-harness-plugin',
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const url = req.url ?? '';
        const isCoi =
          url === '/coi.html' ||
          url.startsWith('/coi.html?') ||
          Boolean(req.headers.referer?.includes('/coi.html'));

        if (isCoi) {
          res.setHeader('Cross-Origin-Opener-Policy', 'same-origin');
          res.setHeader('Cross-Origin-Embedder-Policy', 'require-corp');
          res.setHeader('Cross-Origin-Resource-Policy', 'same-origin');
        }

        if (url === '/v86-assets/v86.wasm') {
          const bytes = readFileSync(v86WasmPath);
          res.setHeader('Content-Type', 'application/wasm');
          res.setHeader('Cross-Origin-Resource-Policy', 'same-origin');
          res.end(bytes);
          return;
        }
        next();
      });
    },
  };
}

export default defineConfig({
  root: resolve(__dirname, 'harness'),
  server: {
    host: '127.0.0.1',
    port: 4173,
    strictPort: true,
    fs: {
      allow: [__dirname],
    },
  },
  worker: {
    format: 'es',
  },
  optimizeDeps: {
    exclude: ['quickjs-emscripten', 'v86'],
  },
  plugins: [gamHarnessPlugin()],
});
