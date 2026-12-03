import { resolveSandboxPath } from '../path.js';
import type { DirectoryHandleLike } from '../opfs.js';
import { readFileBytes, writeFileBytes } from '../opfs.js';

export interface VfsNodeFile {
  kind: 'file';
  data: Uint8Array;
  mtimeNs: bigint;
}

export interface VfsNodeDir {
  kind: 'dir';
  children: Map<string, VfsNode>;
  mtimeNs: bigint;
}

export type VfsNode = VfsNodeFile | VfsNodeDir;

export const ERRNO_SUCCESS = 0;
export const ERRNO_ACCES = 2;
export const ERRNO_BADF = 8;
export const ERRNO_EXIST = 20;
export const ERRNO_INVAL = 28;
export const ERRNO_IO = 29;
export const ERRNO_ISDIR = 31;
export const ERRNO_NOENT = 44;
export const ERRNO_NOSYS = 52;
export const ERRNO_NOTDIR = 54;
export const ERRNO_NOTEMPTY = 55;
export const ERRNO_NOTCAPABLE = 76;

export class VfsError extends Error {
  readonly errno: number;
  constructor(errno: number, message: string) {
    super(message);
    this.errno = errno;
  }
}

function nowNs(): bigint {
  return BigInt(Date.now()) * 1_000_000n;
}

/**
 * Synchronous in-worker POSIX-like VFS strictly rooted at `/workspace`.
 * Hydrated from OPFS before execution and flushed back to OPFS before
 * writing the terminal Operation receipt.
 */
export class SandboxVfs {
  readonly root: VfsNodeDir;
  readonly dirtyFiles = new Set<string>();
  readonly dirtyDirs = new Set<string>();
  readonly deletedPaths = new Set<string>();

  constructor() {
    this.root = { kind: 'dir', children: new Map(), mtimeNs: nowNs() };
  }

  resolve(rawPath: string, baseDir = ''): string {
    try {
      return resolveSandboxPath(rawPath, baseDir);
    } catch {
      throw new VfsError(ERRNO_NOTCAPABLE, `path escapes sandbox: ${rawPath}`);
    }
  }

  private split(rel: string): string[] {
    return rel === '' ? [] : rel.split('/');
  }

  lookup(rel: string): VfsNode | undefined {
    const parts = this.split(rel);
    let cur: VfsNode = this.root;
    for (const part of parts) {
      if (cur.kind !== 'dir') {
        return undefined;
      }
      const next = cur.children.get(part);
      if (!next) {
        return undefined;
      }
      cur = next;
    }
    return cur;
  }

  private lookupParentDir(rel: string): { parent: VfsNodeDir; name: string } {
    const parts = this.split(rel);
    if (parts.length === 0) {
      throw new VfsError(ERRNO_INVAL, 'cannot target root');
    }
    let cur: VfsNode = this.root;
    for (let i = 0; i < parts.length - 1; i++) {
      if (cur.kind !== 'dir') {
        throw new VfsError(ERRNO_NOTDIR, 'parent is not a directory');
      }
      const next = cur.children.get(parts[i]!);
      if (!next) {
        throw new VfsError(ERRNO_NOENT, 'parent directory does not exist');
      }
      cur = next;
    }
    if (cur.kind !== 'dir') {
      throw new VfsError(ERRNO_NOTDIR, 'parent is not a directory');
    }
    return { parent: cur, name: parts[parts.length - 1]! };
  }

  seedFile(rel: string, data: Uint8Array): void {
    const parts = this.split(rel);
    if (parts.length === 0) return;
    let cur = this.root;
    for (let i = 0; i < parts.length - 1; i++) {
      const part = parts[i]!;
      let next = cur.children.get(part);
      if (!next) {
        next = { kind: 'dir', children: new Map(), mtimeNs: nowNs() };
        cur.children.set(part, next);
      }
      if (next.kind !== 'dir') {
        throw new VfsError(ERRNO_NOTDIR, `not a directory: ${part}`);
      }
      cur = next;
    }
    cur.children.set(parts[parts.length - 1]!, {
      kind: 'file',
      data: data.slice(),
      mtimeNs: nowNs(),
    });
  }

  seedDir(rel: string): void {
    const parts = this.split(rel);
    let cur = this.root;
    for (const part of parts) {
      let next = cur.children.get(part);
      if (!next) {
        next = { kind: 'dir', children: new Map(), mtimeNs: nowNs() };
        cur.children.set(part, next);
      }
      if (next.kind !== 'dir') {
        throw new VfsError(ERRNO_NOTDIR, `not a directory: ${part}`);
      }
      cur = next;
    }
  }

  stat(rel: string): VfsNode {
    const node = this.lookup(rel);
    if (!node) {
      throw new VfsError(ERRNO_NOENT, `no such entry: ${rel}`);
    }
    return node;
  }

  readFile(rel: string): Uint8Array {
    const node = this.stat(rel);
    if (node.kind !== 'file') {
      throw new VfsError(ERRNO_ISDIR, `is a directory: ${rel}`);
    }
    return node.data;
  }

  writeFile(rel: string, data: Uint8Array, options?: { create?: boolean; exclusive?: boolean; truncate?: boolean }): VfsNodeFile {
    const { parent, name } = this.lookupParentDir(rel);
    const existing = parent.children.get(name);
    if (existing) {
      if (options?.exclusive) {
        throw new VfsError(ERRNO_EXIST, `already exists: ${rel}`);
      }
      if (existing.kind !== 'file') {
        throw new VfsError(ERRNO_ISDIR, `is a directory: ${rel}`);
      }
      existing.data = data.slice();
      existing.mtimeNs = nowNs();
      this.markFileDirty(rel);
      return existing;
    }
    if (options?.create === false) {
      throw new VfsError(ERRNO_NOENT, `no such file: ${rel}`);
    }
    const created: VfsNodeFile = { kind: 'file', data: data.slice(), mtimeNs: nowNs() };
    parent.children.set(name, created);
    this.markFileDirty(rel);
    return created;
  }

  ensureFile(rel: string, options: { create: boolean; exclusive: boolean; truncate: boolean }): VfsNodeFile {
    const { parent, name } = this.lookupParentDir(rel);
    const existing = parent.children.get(name);
    if (existing) {
      if (options.create && options.exclusive) {
        throw new VfsError(ERRNO_EXIST, `already exists: ${rel}`);
      }
      if (existing.kind !== 'file') {
        throw new VfsError(ERRNO_ISDIR, `is a directory: ${rel}`);
      }
      if (options.truncate) {
        existing.data = new Uint8Array(0);
        existing.mtimeNs = nowNs();
        this.markFileDirty(rel);
      }
      return existing;
    }
    if (!options.create) {
      throw new VfsError(ERRNO_NOENT, `no such file: ${rel}`);
    }
    const created: VfsNodeFile = { kind: 'file', data: new Uint8Array(0), mtimeNs: nowNs() };
    parent.children.set(name, created);
    this.markFileDirty(rel);
    return created;
  }

  mkdir(rel: string, recursive = false): void {
    if (rel === '') {
      if (recursive) return;
      throw new VfsError(ERRNO_EXIST, 'root already exists');
    }
    if (recursive) {
      const parts = this.split(rel);
      let cur = this.root;
      let prefix = '';
      for (const part of parts) {
        prefix = prefix === '' ? part : `${prefix}/${part}`;
        let next = cur.children.get(part);
        if (!next) {
          next = { kind: 'dir', children: new Map(), mtimeNs: nowNs() };
          cur.children.set(part, next);
          this.markDirDirty(prefix);
        } else if (next.kind !== 'dir') {
          throw new VfsError(ERRNO_NOTDIR, `not a directory: ${prefix}`);
        }
        cur = next;
      }
      return;
    }
    const { parent, name } = this.lookupParentDir(rel);
    if (parent.children.has(name)) {
      throw new VfsError(ERRNO_EXIST, `already exists: ${rel}`);
    }
    parent.children.set(name, { kind: 'dir', children: new Map(), mtimeNs: nowNs() });
    this.markDirDirty(rel);
  }

  unlink(rel: string): void {
    const { parent, name } = this.lookupParentDir(rel);
    const existing = parent.children.get(name);
    if (!existing) {
      throw new VfsError(ERRNO_NOENT, `no such file: ${rel}`);
    }
    if (existing.kind !== 'file') {
      throw new VfsError(ERRNO_ISDIR, `cannot unlink directory: ${rel}`);
    }
    parent.children.delete(name);
    this.markDeleted(rel);
  }

  rmdir(rel: string, recursive = false): void {
    const { parent, name } = this.lookupParentDir(rel);
    const existing = parent.children.get(name);
    if (!existing) {
      throw new VfsError(ERRNO_NOENT, `no such directory: ${rel}`);
    }
    if (existing.kind !== 'dir') {
      throw new VfsError(ERRNO_NOTDIR, `not a directory: ${rel}`);
    }
    if (!recursive && existing.children.size > 0) {
      throw new VfsError(ERRNO_NOTEMPTY, `directory not empty: ${rel}`);
    }
    parent.children.delete(name);
    this.markDeleted(rel);
  }

  rename(oldRel: string, newRel: string): void {
    const src = this.lookupParentDir(oldRel);
    const node = src.parent.children.get(src.name);
    if (!node) {
      throw new VfsError(ERRNO_NOENT, `no such entry: ${oldRel}`);
    }
    if (oldRel === newRel) {
      return;
    }
    if (node.kind === 'dir' && newRel.startsWith(`${oldRel}/`)) {
      throw new VfsError(ERRNO_INVAL, `cannot move directory into itself: ${oldRel} -> ${newRel}`);
    }
    const dst = this.lookupParentDir(newRel);
    const existingDst = dst.parent.children.get(dst.name);
    if (existingDst) {
      if (node.kind === 'dir' && existingDst.kind !== 'dir') {
        throw new VfsError(ERRNO_NOTDIR, `cannot replace non-directory with directory: ${newRel}`);
      }
      if (node.kind === 'file' && existingDst.kind === 'dir') {
        throw new VfsError(ERRNO_ISDIR, `cannot replace directory with file: ${newRel}`);
      }
      if (existingDst.kind === 'dir' && existingDst.children.size > 0) {
        throw new VfsError(ERRNO_NOTEMPTY, `target directory not empty: ${newRel}`);
      }
    }
    src.parent.children.delete(src.name);
    dst.parent.children.set(dst.name, node);
    this.markDeleted(oldRel);
    this.markSubtreeDirty(newRel, node);
  }

  readdir(rel: string): Array<{ name: string; kind: 'file' | 'dir' }> {
    const node = this.stat(rel);
    if (node.kind !== 'dir') {
      throw new VfsError(ERRNO_NOTDIR, `not a directory: ${rel}`);
    }
    const entries: Array<{ name: string; kind: 'file' | 'dir' }> = [];
    for (const [name, child] of node.children.entries()) {
      entries.push({ name, kind: child.kind });
    }
    entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    return entries;
  }

  markFileDirty(rel: string): void {
    this.deletedPaths.delete(rel);
    this.dirtyFiles.add(rel);
  }

  private markDirDirty(rel: string): void {
    this.deletedPaths.delete(rel);
    this.dirtyDirs.add(rel);
  }

  private markDeleted(rel: string): void {
    this.dirtyFiles.delete(rel);
    this.dirtyDirs.delete(rel);
    const prefix = `${rel}/`;
    for (const f of [...this.dirtyFiles]) {
      if (f.startsWith(prefix)) this.dirtyFiles.delete(f);
    }
    for (const d of [...this.dirtyDirs]) {
      if (d.startsWith(prefix)) this.dirtyDirs.delete(d);
    }
    this.deletedPaths.add(rel);
  }

  private markSubtreeDirty(rel: string, node: VfsNode): void {
    if (node.kind === 'file') {
      this.markFileDirty(rel);
      return;
    }
    this.markDirDirty(rel);
    for (const [name, child] of node.children.entries()) {
      this.markSubtreeDirty(rel === '' ? name : `${rel}/${name}`, child);
    }
  }
}

export async function hydrateVfsFromOpfs(dir: DirectoryHandleLike): Promise<SandboxVfs> {
  const vfs = new SandboxVfs();
  const walk = async (handle: DirectoryHandleLike, prefix: string): Promise<void> => {
    for await (const [name, entry] of handle.entries()) {
      const rel = prefix === '' ? name : `${prefix}/${name}`;
      if (entry.kind === 'directory') {
        vfs.seedDir(rel);
        await walk(entry, rel);
      } else {
        vfs.seedFile(rel, await readFileBytes(entry));
      }
    }
  };
  await walk(dir, '');
  return vfs;
}

interface SyncAccessHandleLike {
  truncate(newSize: number): void;
  write(buffer: Uint8Array, options?: { at?: number }): number;
  flush(): void;
  close(): void;
}

interface WorkerFileHandleLike {
  createSyncAccessHandle?: () => Promise<SyncAccessHandleLike>;
}

async function writeOpfsFileInWorker(
  workspaceDir: DirectoryHandleLike,
  rel: string,
  data: Uint8Array,
): Promise<void> {
  const parts = rel.split('/');
  let cur = workspaceDir;
  for (let i = 0; i < parts.length - 1; i++) {
    cur = await cur.getDirectoryHandle(parts[i]!, { create: true });
  }
  const fh = await cur.getFileHandle(parts[parts.length - 1]!, { create: true });
  const workerHandle = fh as unknown as WorkerFileHandleLike;
  if (typeof workerHandle.createSyncAccessHandle === 'function') {
    const sync = await workerHandle.createSyncAccessHandle();
    try {
      sync.truncate(0);
      if (data.byteLength > 0) {
        sync.write(data, { at: 0 });
      }
      sync.flush();
    } finally {
      sync.close();
    }
    return;
  }
  await writeFileBytes(fh, data);
}

export async function flushVfsToOpfs(vfs: SandboxVfs, workspaceDir: DirectoryHandleLike): Promise<void> {
  // 1. Apply deletions first (deepest paths first or top-level recursive).
  const deletions = [...vfs.deletedPaths].sort((a, b) => a.length - b.length);
  for (const rel of deletions) {
    const parts = rel.split('/');
    try {
      let cur = workspaceDir;
      for (let i = 0; i < parts.length - 1; i++) {
        cur = await cur.getDirectoryHandle(parts[i]!, { create: false });
      }
      await cur.removeEntry(parts[parts.length - 1]!, { recursive: true });
    } catch {
      // Already removed or parent removed.
    }
  }

  // 2. Create dirty directories (shallowest first).
  const dirs = [...vfs.dirtyDirs].sort((a, b) => a.length - b.length);
  for (const rel of dirs) {
    if (!vfs.lookup(rel)) continue;
    let cur = workspaceDir;
    for (const part of rel.split('/')) {
      cur = await cur.getDirectoryHandle(part, { create: true });
    }
  }

  // 3. Persist dirty files via OPFS SyncAccessHandle when in Dedicated Worker.
  for (const rel of vfs.dirtyFiles) {
    const node = vfs.lookup(rel);
    if (!node || node.kind !== 'file') continue;
    await writeOpfsFileInWorker(workspaceDir, rel, node.data);
  }

  vfs.deletedPaths.clear();
  vfs.dirtyDirs.clear();
  vfs.dirtyFiles.clear();
}
