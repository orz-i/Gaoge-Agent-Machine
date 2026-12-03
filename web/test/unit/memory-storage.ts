import type {
  DirectoryHandleLike,
  FileHandleLike,
  LockLike,
  LockManagerLike,
  StorageProvider,
  WritableFileStreamLike,
} from '../../src/opfs.js';

function notFoundError(name: string): Error {
  const err = new Error(`entry not found: ${name}`);
  err.name = 'NotFoundError';
  return err;
}

class MemoryFileHandle implements FileHandleLike {
  readonly kind = 'file' as const;
  readonly name: string;
  private data: Uint8Array;

  constructor(name: string, initial = new Uint8Array(0)) {
    this.name = name;
    this.data = initial;
  }

  async getFile() {
    const copy = this.data.slice();
    return {
      size: copy.byteLength,
      async arrayBuffer() {
        return copy.buffer.slice(copy.byteOffset, copy.byteOffset + copy.byteLength);
      },
      async text() {
        return new TextDecoder().decode(copy);
      },
    };
  }

  async createWritable(options?: { keepExistingData?: boolean }): Promise<WritableFileStreamLike> {
    let buf = options?.keepExistingData ? this.data.slice() : new Uint8Array(0);
    return {
      write: async (chunk) => {
        if (typeof chunk === 'string') {
          buf = new TextEncoder().encode(chunk);
          return;
        }
        if (chunk instanceof Uint8Array) {
          buf = chunk.slice();
          return;
        }
        const pos = chunk.position ?? buf.byteLength;
        const needed = Math.max(buf.byteLength, pos + chunk.data.byteLength);
        const next = new Uint8Array(needed);
        next.set(buf, 0);
        next.set(chunk.data, pos);
        buf = next;
      },
      close: async () => {
        this.data = buf;
      },
      abort: async () => {},
    };
  }
}

class MemoryDirectoryHandle implements DirectoryHandleLike {
  readonly kind = 'directory' as const;
  readonly name: string;
  private readonly children = new Map<string, MemoryDirectoryHandle | MemoryFileHandle>();

  constructor(name: string) {
    this.name = name;
  }

  async getDirectoryHandle(name: string, options?: { create?: boolean }): Promise<DirectoryHandleLike> {
    const existing = this.children.get(name);
    if (existing) {
      if (existing.kind !== 'directory') {
        throw new Error(`type mismatch: ${name} is a file`);
      }
      return existing;
    }
    if (!options?.create) {
      throw notFoundError(name);
    }
    const created = new MemoryDirectoryHandle(name);
    this.children.set(name, created);
    return created;
  }

  async getFileHandle(name: string, options?: { create?: boolean }): Promise<FileHandleLike> {
    const existing = this.children.get(name);
    if (existing) {
      if (existing.kind !== 'file') {
        throw new Error(`type mismatch: ${name} is a directory`);
      }
      return existing;
    }
    if (!options?.create) {
      throw notFoundError(name);
    }
    const created = new MemoryFileHandle(name);
    this.children.set(name, created);
    return created;
  }

  async removeEntry(name: string, options?: { recursive?: boolean }): Promise<void> {
    const existing = this.children.get(name);
    if (!existing) {
      throw notFoundError(name);
    }
    if (existing.kind === 'directory' && !options?.recursive && existing.size() > 0) {
      throw new Error(`directory not empty: ${name}`);
    }
    this.children.delete(name);
  }

  size(): number {
    return this.children.size;
  }

  async *entries(): AsyncIterableIterator<[string, DirectoryHandleLike | FileHandleLike]> {
    for (const entry of this.children.entries()) {
      yield entry;
    }
  }
}

class MemoryLockManager implements LockManagerLike {
  private readonly held = new Set<string>();
  private readonly queues = new Map<string, Array<() => void>>();

  async request<T>(
    name: string,
    options: { mode?: 'exclusive' | 'shared'; ifAvailable?: boolean },
    callback: (lock: LockLike | null) => Promise<T> | T,
  ): Promise<T> {
    while (this.held.has(name)) {
      if (options.ifAvailable) {
        return await callback(null);
      }
      await new Promise<void>((resolve) => {
        const q = this.queues.get(name) ?? [];
        q.push(resolve);
        this.queues.set(name, q);
      });
    }
    this.held.add(name);
    try {
      return await callback({ name });
    } finally {
      this.held.delete(name);
      const q = this.queues.get(name);
      const next = q?.shift();
      if (next) {
        next();
      }
    }
  }
}

export function createMemoryStorageProvider(): StorageProvider {
  const root = new MemoryDirectoryHandle('');
  const locks = new MemoryLockManager();
  return {
    async getRoot() {
      return root;
    },
    locks,
  };
}
