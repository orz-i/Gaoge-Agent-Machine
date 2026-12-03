import { GamError } from './errors.js';
import {
  createBrowserStorageProvider,
  getDirectoryAt,
  isNotFoundError,
  readFileBytes,
  sha256Hex,
  writeFileBytes,
  type DirectoryHandleLike,
  type StorageProvider,
} from './opfs.js';

const SHA256_RE = /^[a-f0-9]{64}$/;
export const BUNDLE_CACHE_SEGMENTS = ['gam-cache', 'bundles'] as const;

export interface BundleSpec {
  readonly name: string;
  readonly sha256: string;
  readonly url?: string;
  readonly bytes?: Uint8Array;
}

export interface ResolvedBundle {
  readonly name: string;
  readonly sha256: string;
  readonly bytes: Uint8Array;
  readonly fromCache: boolean;
}

export type FetchLike = (input: string) => Promise<{
  ok: boolean;
  status: number;
  arrayBuffer(): Promise<ArrayBuffer>;
}>;

export class BundleCache {
  private readonly storage: StorageProvider;
  private readonly fetcher: FetchLike;
  private readonly inflight = new Map<string, Promise<ResolvedBundle>>();

  constructor(
    storage: StorageProvider = createBrowserStorageProvider(),
    fetcher: FetchLike = (url) => fetch(url),
  ) {
    this.storage = storage;
    this.fetcher = fetcher;
  }

  private async cacheDir(create: boolean): Promise<DirectoryHandleLike> {
    const root = await this.storage.getRoot();
    return await getDirectoryAt(root, [...BUNDLE_CACHE_SEGMENTS], create);
  }

  async resolve(spec: BundleSpec): Promise<ResolvedBundle> {
    const expected = spec.sha256.toLowerCase();
    if (!SHA256_RE.test(expected)) {
      throw new GamError('invalid_id', `bundle ${spec.name} requires a 64-char lowercase hex SHA-256`);
    }

    const pending = this.inflight.get(expected);
    if (pending) {
      const resolved = await pending;
      return { name: spec.name, sha256: resolved.sha256, bytes: resolved.bytes.slice(), fromCache: true };
    }

    const task = this.resolveLocked(spec, expected);
    this.inflight.set(expected, task);
    try {
      return await task;
    } finally {
      if (this.inflight.get(expected) === task) {
        this.inflight.delete(expected);
      }
    }
  }

  private async resolveLocked(spec: BundleSpec, expected: string): Promise<ResolvedBundle> {
    const fileName = `${expected}.wasm`;
    return await this.storage.locks.request(
      `gam-cache-bundle-${expected}`,
      { mode: 'exclusive' },
      async () => {
        // 1. Check OPFS cache and re-verify integrity.
        try {
          const dir = await this.cacheDir(false);
          const fh = await dir.getFileHandle(fileName, { create: false });
          const cached = await readFileBytes(fh);
          const digest = await sha256Hex(cached);
          if (digest === expected) {
            return { name: spec.name, sha256: expected, bytes: cached, fromCache: true };
          }
          await dir.removeEntry(fileName).catch(() => {});
        } catch (err) {
          if (!isNotFoundError(err)) {
            throw err;
          }
        }

        // 2. Load fresh bytes from inline payload or allowlisted URL.
        let bytes: Uint8Array;
        if (spec.bytes) {
          bytes = spec.bytes;
        } else if (spec.url) {
          const resp = await this.fetcher(spec.url);
          if (!resp.ok) {
            throw new GamError(
              'not_found',
              `failed to fetch bundle ${spec.name} (${spec.url}): HTTP ${resp.status}`,
            );
          }
          bytes = new Uint8Array(await resp.arrayBuffer());
        } else {
          throw new GamError('invalid_path', `bundle ${spec.name} must provide either url or bytes`);
        }

        // 3. Enforce SHA-256 digest before persisting.
        const actual = await sha256Hex(bytes);
        if (actual !== expected) {
          throw new GamError(
            'integrity_mismatch',
            `bundle ${spec.name} SHA-256 mismatch: expected ${expected}, got ${actual}`,
          );
        }

        const dir = await this.cacheDir(true);
        await writeFileBytes(await dir.getFileHandle(fileName, { create: true }), bytes);
        return { name: spec.name, sha256: expected, bytes, fromCache: false };
      },
    );
  }

  async list(): Promise<string[]> {
    let dir: DirectoryHandleLike;
    try {
      dir = await this.cacheDir(false);
    } catch (err) {
      if (isNotFoundError(err)) {
        return [];
      }
      throw err;
    }
    const hashes: string[] = [];
    for await (const [name, handle] of dir.entries()) {
      if (handle.kind === 'file' && name.endsWith('.wasm')) {
        hashes.push(name.slice(0, -'.wasm'.length));
      }
    }
    hashes.sort();
    return hashes;
  }

  async evict(sha256: string): Promise<void> {
    const hash = sha256.toLowerCase();
    if (!SHA256_RE.test(hash)) {
      throw new GamError('invalid_id', `invalid bundle SHA-256: ${sha256}`);
    }
    try {
      const dir = await this.cacheDir(false);
      await dir.removeEntry(`${hash}.wasm`);
    } catch (err) {
      if (!isNotFoundError(err)) {
        throw err;
      }
    }
  }
}
