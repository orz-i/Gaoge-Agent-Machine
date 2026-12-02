import { resolve } from 'node:path';
import { defineConfig, type Plugin } from 'vite';

function conditionalCoiHeaders(): Plugin {
  return {
    name: 'gam-conditional-coi-headers',
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const url = req.url ?? '';
        if (url === '/coi.html' || url.startsWith('/coi.html?') || req.headers.referer?.includes('/coi.html')) {
          res.setHeader('Cross-Origin-Opener-Policy', 'same-origin');
          res.setHeader('Cross-Origin-Embedder-Policy', 'require-corp');
          res.setHeader('Cross-Origin-Resource-Policy', 'same-origin');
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
    exclude: ['quickjs-emscripten'],
  },
  plugins: [conditionalCoiHeaders()],
});
