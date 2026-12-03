// Minimal in-memory mock of Pyodide's Emscripten FS & runPythonAsync for unit tests.
export async function loadPyodide(options) {
  const dirs = new Set(['/', '/workspace']);
  const files = new Map();

  const norm = (p) => {
    const clean = p.replace(/\/+/g, '/').replace(/\/$/, '');
    return clean === '' ? '/' : clean;
  };

  const FS = {
    mkdirTree(path) {
      const parts = norm(path).split('/').filter(Boolean);
      let cur = '';
      for (const part of parts) {
        cur += `/${part}`;
        dirs.add(cur);
      }
    },
    writeFile(path, data) {
      const p = norm(path);
      const parent = p.slice(0, p.lastIndexOf('/')) || '/';
      this.mkdirTree(parent);
      files.set(p, new Uint8Array(data));
    },
    readFile(path) {
      const data = files.get(norm(path));
      if (!data) throw new Error(`ENOENT: ${path}`);
      return data.slice();
    },
    readdir(path) {
      const base = norm(path);
      const prefix = base === '/' ? '/' : `${base}/`;
      const names = new Set(['.', '..']);
      for (const d of dirs) {
        if (d.startsWith(prefix)) {
          const rest = d.slice(prefix.length);
          if (rest && !rest.includes('/')) names.add(rest);
        }
      }
      for (const f of files.keys()) {
        if (f.startsWith(prefix)) {
          const rest = f.slice(prefix.length);
          if (rest && !rest.includes('/')) names.add(rest);
        }
      }
      return [...names];
    },
    stat(path) {
      const p = norm(path);
      if (dirs.has(p)) return { mode: 0o040755 };
      if (files.has(p)) return { mode: 0o100644 };
      throw new Error(`ENOENT: ${path}`);
    },
    isDir(mode) {
      return (mode & 0o170000) === 0o040000;
    },
    chdir() {},
  };

  return {
    FS,
    async runPythonAsync(code) {
      // Tiny test DSL executed by unit test: mutate FS to simulate os.remove, write, and untouched files.
      if (code.includes('DELETE_AND_UPDATE')) {
        files.delete('/workspace/obsolete.txt');
        dirs.delete('/workspace/olddir');
        files.set('/workspace/modified.txt', new TextEncoder().encode('v2'));
        files.set('/workspace/created.txt', new TextEncoder().encode('brand-new'));
        options.stdout?.('py-delta-ok');
      }
    },
  };
}
