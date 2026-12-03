import { GamError } from '../errors.js';
import {
  createBrowserStorageProvider,
  getDirectoryAt,
  isNotFoundError,
  readFileBytes,
  sha256Hex,
  writeFileBytes,
  type DirectoryHandleLike,
  type StorageProvider,
} from '../opfs.js';
import type { FetchLike } from '../bundle-cache.js';
import type { ImageAssetSpec, LinuxImageManifest } from '../types.js';

const SHA256_RE = /^[a-f0-9]{64}$/;
export const IMAGE_CACHE_SEGMENTS = ['gam-cache', 'images'] as const;

export interface ResolvedImageAsset {
  readonly name: string;
  readonly sha256: string;
  readonly bytes: Uint8Array;
  readonly fromCache: boolean;
}

export interface ResolvedLinuxManifest {
  readonly id: string;
  readonly wasm: ResolvedImageAsset;
  readonly bios?: ResolvedImageAsset;
  readonly vgaBios?: ResolvedImageAsset;
  readonly bzimage?: ResolvedImageAsset;
  readonly initrd?: ResolvedImageAsset;
  readonly cdrom?: ResolvedImageAsset;
  readonly hda?: ResolvedImageAsset;
  readonly cmdline?: string;
  readonly memorySizeBytes: number;
  readonly vgaMemorySizeBytes: number;
}

/**
 * OPFS-backed SHA-256 verified binary cache for large Linux VM assets
 * (`v86.wasm`, BIOS images, Linux kernels, initrd/rootfs, container2wasm binaries).
 */
export class LinuxImageCache {
  private readonly storage: StorageProvider;
  private readonly fetcher: FetchLike;
  private readonly inflight = new Map<string, Promise<ResolvedImageAsset>>();

  constructor(
    storage: StorageProvider = createBrowserStorageProvider(),
    fetcher: FetchLike = (url) => fetch(url),
  ) {
    this.storage = storage;
    this.fetcher = fetcher;
  }

  private async cacheDir(create: boolean): Promise<DirectoryHandleLike> {
    const root = await this.storage.getRoot();
    return await getDirectoryAt(root, [...IMAGE_CACHE_SEGMENTS], create);
  }

  async resolveAsset(spec: ImageAssetSpec): Promise<ResolvedImageAsset> {
    const expected = spec.sha256.toLowerCase();
    if (!SHA256_RE.test(expected)) {
      throw new GamError('invalid_id', `image asset ${spec.name} requires a 64-char lowercase hex SHA-256`);
    }

    const pending = this.inflight.get(expected);
    if (pending) {
      const resolved = await pending;
      return { name: spec.name, sha256: resolved.sha256, bytes: resolved.bytes.slice(), fromCache: true };
    }

    const task = this.resolveAssetLocked(spec, expected);
    this.inflight.set(expected, task);
    try {
      return await task;
    } finally {
      if (this.inflight.get(expected) === task) {
        this.inflight.delete(expected);
      }
    }
  }

  private async resolveAssetLocked(spec: ImageAssetSpec, expected: string): Promise<ResolvedImageAsset> {
    const fileName = `${expected}.bin`;
    return await this.storage.locks.request(
      `gam-cache-image-${expected}`,
      { mode: 'exclusive' },
      async () => {
        try {
          const dir = await this.cacheDir(false);
          const fh = await dir.getFileHandle(fileName, { create: false });
          const cached = await readFileBytes(fh);
          if ((await sha256Hex(cached)) === expected) {
            return { name: spec.name, sha256: expected, bytes: cached, fromCache: true };
          }
          await dir.removeEntry(fileName).catch(() => {});
        } catch (err) {
          if (!isNotFoundError(err)) {
            throw err;
          }
        }

        let bytes: Uint8Array;
        if (spec.bytes) {
          bytes = spec.bytes;
        } else if (spec.url) {
          const resp = await this.fetcher(spec.url);
          if (!resp.ok) {
            throw new GamError(
              'not_found',
              `failed to fetch image asset ${spec.name} (${spec.url}): HTTP ${resp.status}`,
            );
          }
          bytes = new Uint8Array(await resp.arrayBuffer());
        } else {
          throw new GamError('invalid_path', `image asset ${spec.name} requires url or bytes`);
        }

        const actual = await sha256Hex(bytes);
        if (actual !== expected) {
          throw new GamError(
            'integrity_mismatch',
            `image asset ${spec.name} SHA-256 mismatch: expected ${expected}, got ${actual}`,
          );
        }

        const dir = await this.cacheDir(true);
        await writeFileBytes(await dir.getFileHandle(fileName, { create: true }), bytes);
        return { name: spec.name, sha256: expected, bytes, fromCache: false };
      },
    );
  }

  async resolveManifest(manifest: LinuxImageManifest): Promise<ResolvedLinuxManifest> {
    const opt = (spec?: ImageAssetSpec) => (spec ? this.resolveAsset(spec) : Promise.resolve(undefined));
    const [wasm, bios, vgaBios, bzimage, initrd, cdrom, hda] = await Promise.all([
      this.resolveAsset(manifest.wasm),
      opt(manifest.bios),
      opt(manifest.vgaBios),
      opt(manifest.bzimage),
      opt(manifest.initrd),
      opt(manifest.cdrom),
      opt(manifest.hda),
    ]);
    return {
      id: manifest.id,
      wasm,
      bios,
      vgaBios,
      bzimage,
      initrd,
      cdrom,
      hda,
      cmdline: manifest.cmdline,
      memorySizeBytes: manifest.memorySizeBytes ?? 128 * 1024 * 1024,
      vgaMemorySizeBytes: manifest.vgaMemorySizeBytes ?? 2 * 1024 * 1024,
    };
  }

  async list(): Promise<string[]> {
    let dir: DirectoryHandleLike;
    try {
      dir = await this.cacheDir(false);
    } catch (err) {
      if (isNotFoundError(err)) return [];
      throw err;
    }
    const hashes: string[] = [];
    for await (const [name, handle] of dir.entries()) {
      if (handle.kind === 'file' && name.endsWith('.bin')) {
        hashes.push(name.slice(0, -'.bin'.length));
      }
    }
    hashes.sort();
    return hashes;
  }

  async evict(sha256: string): Promise<void> {
    const hash = sha256.toLowerCase();
    if (!SHA256_RE.test(hash)) {
      throw new GamError('invalid_id', `invalid image asset SHA-256: ${sha256}`);
    }
    try {
      const dir = await this.cacheDir(false);
      await dir.removeEntry(`${hash}.bin`);
    } catch (err) {
      if (!isNotFoundError(err)) throw err;
    }
  }
}
