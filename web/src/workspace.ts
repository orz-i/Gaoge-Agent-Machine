import { GamError } from './errors.js';
import {
  createBrowserStorageProvider,
  getDirectoryAt,
  getFileAt,
  isNotFoundError,
  randomHex,
  readFileBytes,
  tryAcquireExclusiveLock,
  writeFileBytes,
  type DirectoryHandleLike,
  type LockLease,
  type StorageProvider,
} from './opfs.js';
import { splitRelativePath, validateWorkspaceId } from './path.js';
import { MAX_UPLOAD_BYTES, WORKSPACE_ID_RE, type Entry, type WorkspaceInfo } from './types.js';

export const WORKSPACES_ROOT_DIR = 'gam-workspaces';

export function workspaceLockName(id: string): string {
  return `gam-ws-${id}`;
}

export function workspaceIoLockName(id: string): string {
  return `gam-ws-io-${id}`;
}

/** OPFS edits not yet hydrated into a runtime must survive its stale snapshots. */
export class PendingWorkspaceChanges {
  private revision = 0;
  private readonly paths = new Map<string, number>();

  mark(path: string): void {
    this.paths.set(splitRelativePath(path).join('/'), ++this.revision);
  }

  checkpoint(): number {
    return this.revision;
  }

  acknowledge(checkpoint: number): void {
    for (const [path, revision] of this.paths) {
      if (revision <= checkpoint) this.paths.delete(path);
    }
  }

  protects(path: string): boolean {
    for (const changed of this.paths.keys()) {
      if (
        changed === '' || changed === path ||
        path.startsWith(`${changed}/`) || changed.startsWith(`${path}/`)
      ) return true;
    }
    return false;
  }
}

export class WorkspaceHandle {
  readonly id: string;
  private readonly dir: DirectoryHandleLike;
  private readonly lease: LockLease | null;
  private closed = false;

  constructor(id: string, dir: DirectoryHandleLike, lease: LockLease | null) {
    this.id = id;
    this.dir = dir;
    this.lease = lease;
  }

  private ensureOpen(): void {
    if (this.closed) {
      throw new GamError('closed', 'workspace handle is closed');
    }
  }

  async list(path = '.'): Promise<Entry[]> {
    this.ensureOpen();
    const segments = splitRelativePath(path);
    let target: DirectoryHandleLike;
    try {
      target = await getDirectoryAt(this.dir, segments, false);
    } catch (err) {
      if (isNotFoundError(err)) {
        throw new GamError('not_found', `directory not found: ${path}`, { cause: err });
      }
      throw err;
    }

    const entries: Entry[] = [];
    for await (const [name, handle] of target.entries()) {
      if (handle.kind === 'directory') {
        entries.push({ name, directory: true, mode: 'drwxr-xr-x', size: 0 });
      } else {
        const f = await handle.getFile();
        entries.push({ name, directory: false, mode: '-rw-r--r--', size: f.size });
      }
    }
    entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    return entries;
  }

  async mkdirAll(path: string): Promise<void> {
    this.ensureOpen();
    const segments = splitRelativePath(path);
    await getDirectoryAt(this.dir, segments, true);
  }

  async stat(path: string): Promise<Entry> {
    this.ensureOpen();
    const segments = splitRelativePath(path);
    if (segments.length === 0) {
      return { name: '.', directory: true, mode: 'drwxr-xr-x', size: 0 };
    }
    const parent = await this.openDirOrNotFound(segments.slice(0, -1), path);
    const name = segments[segments.length - 1]!;
    try {
      const fh = await parent.getFileHandle(name, { create: false });
      const f = await fh.getFile();
      return { name, directory: false, mode: '-rw-r--r--', size: f.size };
    } catch {
      try {
        await parent.getDirectoryHandle(name, { create: false });
        return { name, directory: true, mode: 'drwxr-xr-x', size: 0 };
      } catch (err) {
        if (isNotFoundError(err)) {
          throw new GamError('not_found', `path not found: ${path}`, { cause: err });
        }
        throw err;
      }
    }
  }

  async readFile(path: string): Promise<Uint8Array> {
    this.ensureOpen();
    const segments = splitRelativePath(path);
    if (segments.length === 0) {
      throw new GamError('invalid_path', 'cannot read workspace root as a file');
    }
    try {
      const fh = await getFileAt(this.dir, segments, false);
      return await readFileBytes(fh);
    } catch (err) {
      if (isNotFoundError(err)) {
        throw new GamError('not_found', `file not found: ${path}`, { cause: err });
      }
      throw err;
    }
  }

  async writeFile(path: string, data: Uint8Array | string): Promise<number> {
    this.ensureOpen();
    const segments = splitRelativePath(path);
    if (segments.length === 0) {
      throw new GamError('invalid_path', 'cannot write workspace root as a file');
    }
    const bytes = typeof data === 'string' ? new TextEncoder().encode(data) : data;
    if (bytes.byteLength > MAX_UPLOAD_BYTES) {
      throw new GamError(
        'too_large',
        `upload exceeds ${MAX_UPLOAD_BYTES} byte limit (got ${bytes.byteLength})`,
      );
    }
    const fh = await getFileAt(this.dir, segments, true);
    await writeFileBytes(fh, bytes);
    return bytes.byteLength;
  }

  async remove(path: string): Promise<void> {
    this.ensureOpen();
    const segments = splitRelativePath(path);
    if (segments.length === 0) {
      throw new GamError('invalid_path', 'cannot remove workspace root via file API');
    }
    const parent = await this.openDirOrNotFound(segments.slice(0, -1), path);
    const name = segments[segments.length - 1]!;
    try {
      await parent.removeEntry(name, { recursive: true });
    } catch (err) {
      if (isNotFoundError(err)) {
        throw new GamError('not_found', `path not found: ${path}`, { cause: err });
      }
      throw err;
    }
  }

  async exportSnapshot(): Promise<Map<string, Uint8Array>> {
    this.ensureOpen();
    const result = new Map<string, Uint8Array>();
    const walk = async (dir: DirectoryHandleLike, prefix: string): Promise<void> => {
      for await (const [name, handle] of dir.entries()) {
        const rel = prefix === '' ? name : `${prefix}/${name}`;
        if (handle.kind === 'directory') {
          await walk(handle, rel);
        } else {
          result.set(rel, await readFileBytes(handle));
        }
      }
    };
    await walk(this.dir, '');
    return result;
  }

  async importSnapshot(files: Iterable<[string, Uint8Array | string]>): Promise<void> {
    this.ensureOpen();
    for (const [relPath, content] of files) {
      await this.writeFile(relPath, content);
    }
  }

  async close(): Promise<void> {
    if (this.closed) {
      return;
    }
    this.closed = true;
    if (this.lease) {
      await this.lease.release();
    }
  }

  private async openDirOrNotFound(
    segments: string[],
    originalPath: string,
  ): Promise<DirectoryHandleLike> {
    try {
      return await getDirectoryAt(this.dir, segments, false);
    } catch (err) {
      if (isNotFoundError(err)) {
        throw new GamError('not_found', `path not found: ${originalPath}`, { cause: err });
      }
      throw err;
    }
  }
}

export class WorkspaceManager {
  private readonly storage: StorageProvider;

  constructor(storage: StorageProvider = createBrowserStorageProvider()) {
    this.storage = storage;
  }

  async requestPersistence(): Promise<boolean> {
    const storage = typeof navigator !== 'undefined' ? navigator.storage : undefined;
    if (!storage || typeof storage.persist !== 'function') {
      return false;
    }
    try {
      return await storage.persist();
    } catch {
      return false;
    }
  }

  private async workspacesRoot(create: boolean): Promise<DirectoryHandleLike> {
    const root = await this.storage.getRoot();
    return await root.getDirectoryHandle(WORKSPACES_ROOT_DIR, { create });
  }

  async createWorkspace(): Promise<WorkspaceInfo> {
    const id = `gam-workspace-${randomHex(16)}`;
    const root = await this.workspacesRoot(true);
    await root.getDirectoryHandle(id, { create: true });
    return { id };
  }

  async listWorkspaces(): Promise<WorkspaceInfo[]> {
    let root: DirectoryHandleLike;
    try {
      root = await this.workspacesRoot(false);
    } catch (err) {
      if (isNotFoundError(err)) {
        return [];
      }
      throw err;
    }
    const out: WorkspaceInfo[] = [];
    for await (const [name, handle] of root.entries()) {
      if (handle.kind === 'directory' && WORKSPACE_ID_RE.test(name)) {
        out.push({ id: name });
      }
    }
    out.sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    return out;
  }

  async openWorkspace(
    id: string,
    options?: { exclusive?: boolean },
  ): Promise<WorkspaceHandle> {
    validateWorkspaceId(id);
    const exclusive = options?.exclusive ?? true;
    let lease: LockLease | null = null;
    if (exclusive) {
      lease = await tryAcquireExclusiveLock(this.storage.locks, workspaceLockName(id));
      if (!lease) {
        throw new GamError(
          'workspace_locked',
          `workspace ${id} is currently mounted by another writable machine`,
        );
      }
    }
    try {
      const root = await this.workspacesRoot(false);
      const dir = await root.getDirectoryHandle(id, { create: false });
      return new WorkspaceHandle(id, dir, lease);
    } catch (err) {
      if (lease) {
        await lease.release();
      }
      if (isNotFoundError(err)) {
        throw new GamError('not_found', `workspace not found: ${id}`, { cause: err });
      }
      throw err;
    }
  }

  async removeWorkspace(id: string): Promise<void> {
    validateWorkspaceId(id);
    const lease = await tryAcquireExclusiveLock(this.storage.locks, workspaceLockName(id));
    if (!lease) {
      throw new GamError(
        'workspace_locked',
        `cannot remove workspace ${id}: currently mounted by an active machine`,
      );
    }
    try {
      const root = await this.workspacesRoot(false);
      await root.removeEntry(id, { recursive: true });
    } catch (err) {
      if (isNotFoundError(err)) {
        throw new GamError('not_found', `workspace not found: ${id}`, { cause: err });
      }
      throw err;
    } finally {
      await lease.release();
    }
  }
}
