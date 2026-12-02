import { GamError } from './errors.js';

export interface LockLike {
  readonly name: string;
}

export interface LockManagerLike {
  request<T>(
    name: string,
    options: { mode?: 'exclusive' | 'shared'; ifAvailable?: boolean },
    callback: (lock: LockLike | null) => Promise<T> | T,
  ): Promise<T>;
}

export interface LockLease {
  readonly name: string;
  release(): Promise<void>;
}

export interface DirectoryHandleLike {
  readonly kind: 'directory';
  readonly name: string;
  getDirectoryHandle(name: string, options?: { create?: boolean }): Promise<DirectoryHandleLike>;
  getFileHandle(name: string, options?: { create?: boolean }): Promise<FileHandleLike>;
  removeEntry(name: string, options?: { recursive?: boolean }): Promise<void>;
  entries(): AsyncIterableIterator<[string, DirectoryHandleLike | FileHandleLike]>;
}

export interface WritableFileStreamLike {
  write(data: Uint8Array | string | { type: 'write'; position?: number; data: Uint8Array }): Promise<void>;
  close(): Promise<void>;
  abort?(reason?: unknown): Promise<void>;
}

export interface FileHandleLike {
  readonly kind: 'file';
  readonly name: string;
  getFile(): Promise<{ readonly size: number; arrayBuffer(): Promise<ArrayBuffer>; text(): Promise<string> }>;
  createWritable(options?: { keepExistingData?: boolean }): Promise<WritableFileStreamLike>;
}

export interface StorageProvider {
  getRoot(): Promise<DirectoryHandleLike>;
  readonly locks: LockManagerLike;
}

export function createBrowserStorageProvider(): StorageProvider {
  return {
    async getRoot(): Promise<DirectoryHandleLike> {
      const storage = navigator?.storage;
      if (!storage || typeof storage.getDirectory !== 'function') {
        throw new GamError('unsupported_capability', 'OPFS (navigator.storage.getDirectory) is unavailable');
      }
      return (await storage.getDirectory()) as unknown as DirectoryHandleLike;
    },
    get locks(): LockManagerLike {
      const locks = navigator?.locks;
      if (!locks || typeof locks.request !== 'function') {
        throw new GamError('unsupported_capability', 'Web Locks API (navigator.locks) is unavailable');
      }
      return locks as unknown as LockManagerLike;
    },
  };
}

export async function tryAcquireExclusiveLock(
  locks: LockManagerLike,
  name: string,
): Promise<LockLease | null> {
  return await new Promise<LockLease | null>((resolve, reject) => {
    let released = false;
    const outer = locks.request(name, { mode: 'exclusive', ifAvailable: true }, (lock) => {
      if (!lock) {
        resolve(null);
        return;
      }
      return new Promise<void>((releaseLock) => {
        resolve({
          name,
          release: async () => {
            if (!released) {
              released = true;
              releaseLock();
            }
            await outer;
          },
        });
      });
    });
    outer.catch((err) => {
      if (!released) {
        reject(err);
      }
    });
  });
}

export async function isLockHeld(locks: LockManagerLike, name: string): Promise<boolean> {
  return await locks.request(name, { mode: 'exclusive', ifAvailable: true }, (lock) => lock === null);
}

export async function getDirectoryAt(
  root: DirectoryHandleLike,
  segments: string[],
  create: boolean,
): Promise<DirectoryHandleLike> {
  let current = root;
  for (const seg of segments) {
    current = await current.getDirectoryHandle(seg, { create });
  }
  return current;
}

export async function getFileAt(
  root: DirectoryHandleLike,
  segments: string[],
  create: boolean,
): Promise<FileHandleLike> {
  if (segments.length === 0) {
    throw new GamError('invalid_path', 'file path is required');
  }
  const dir = await getDirectoryAt(root, segments.slice(0, -1), create);
  const name = segments[segments.length - 1]!;
  return await dir.getFileHandle(name, { create });
}

export function isNotFoundError(err: unknown): boolean {
  if (err instanceof GamError && err.code === 'not_found') {
    return true;
  }
  if (err && typeof err === 'object' && 'name' in err) {
    const name = (err as { name?: unknown }).name;
    return name === 'NotFoundError';
  }
  return false;
}

export async function readFileBytes(handle: FileHandleLike): Promise<Uint8Array> {
  const file = await handle.getFile();
  return new Uint8Array(await file.arrayBuffer());
}

export async function writeFileBytes(handle: FileHandleLike, data: Uint8Array): Promise<void> {
  const writable = await handle.createWritable();
  try {
    await writable.write(data);
    await writable.close();
  } catch (err) {
    await writable.abort?.(err).catch(() => {});
    throw err;
  }
}

export async function appendFileBytes(
  handle: FileHandleLike,
  offset: number,
  data: Uint8Array,
): Promise<void> {
  const writable = await handle.createWritable({ keepExistingData: true });
  try {
    await writable.write({ type: 'write', position: offset, data });
    await writable.close();
  } catch (err) {
    await writable.abort?.(err).catch(() => {});
    throw err;
  }
}

export async function readJsonFile<T>(handle: FileHandleLike): Promise<T> {
  const file = await handle.getFile();
  const text = await file.text();
  return JSON.parse(text) as T;
}

export async function writeJsonFile(handle: FileHandleLike, value: unknown): Promise<void> {
  const encoded = new TextEncoder().encode(JSON.stringify(value));
  await writeFileBytes(handle, encoded);
}

export function randomHex(bytes: number): string {
  const buf = new Uint8Array(bytes);
  crypto.getRandomValues(buf);
  let out = '';
  for (const b of buf) {
    out += b.toString(16).padStart(2, '0');
  }
  return out;
}

export async function sha256Hex(data: Uint8Array): Promise<string> {
  const copy = new Uint8Array(data.byteLength);
  copy.set(data);
  const digest = await crypto.subtle.digest('SHA-256', copy.buffer);
  const view = new Uint8Array(digest);
  let out = '';
  for (const b of view) {
    out += b.toString(16).padStart(2, '0');
  }
  return out;
}

export function bytesToBase64(bytes: Uint8Array): string {
  let binary = '';
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return btoa(binary);
}

export function base64ToBytes(b64: string): Uint8Array {
  const binary = atob(b64);
  const out = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    out[i] = binary.charCodeAt(i);
  }
  return out;
}
