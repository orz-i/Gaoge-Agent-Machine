import { MAX_OPERATION_OUTPUT, type OutputStreamName } from '../types.js';
import { compileWasiModule } from './memory-limit.js';
import {
  ERRNO_BADF,
  ERRNO_INVAL,
  ERRNO_ISDIR,
  ERRNO_NOENT,
  ERRNO_NOSYS,
  ERRNO_NOTCAPABLE,
  ERRNO_NOTDIR,
  ERRNO_SUCCESS,
  SandboxVfs,
  VfsError,
  type VfsNode,
} from './vfs.js';

const FILETYPE_CHARACTER_DEVICE = 2;
const FILETYPE_DIRECTORY = 3;
const FILETYPE_REGULAR_FILE = 4;

const OFLAGS_CREAT = 1 << 0;
const OFLAGS_DIRECTORY = 1 << 1;
const OFLAGS_EXCL = 1 << 2;
const OFLAGS_TRUNC = 1 << 3;

const FDFLAGS_APPEND = 1 << 0;

const WHENCE_SET = 0;
const WHENCE_CUR = 1;
const WHENCE_END = 2;

const PREOPEN_FD = 3;
const PREOPEN_PATH = '/workspace';

class WasiExit extends Error {
  readonly code: number;
  constructor(code: number) {
    super(`WASI proc_exit(${code})`);
    this.code = code;
  }
}

interface OpenFd {
  kind: 'stdin' | 'stdout' | 'stderr' | 'dir' | 'file';
  path: string;
  offset: number;
  append: boolean;
}

export interface WasiRunOptions {
  args: string[];
  env?: Record<string, string>;
  cwd?: string;
  stdin?: Uint8Array;
  vfs: SandboxVfs;
  /** Hard wasm32 linear-memory cap (64 KiB pages), applied before instantiation. */
  maxMemoryPages?: number;
  onOutput?: (stream: OutputStreamName, chunk: Uint8Array) => void;
}

export interface WasiRunResult {
  exitCode: number;
  stdout: Uint8Array;
  stderr: Uint8Array;
  stdoutTruncated: boolean;
  stderrTruncated: boolean;
}

class BoundedBuffer {
  private chunks: Uint8Array[] = [];
  length = 0;
  truncated = false;

  append(data: Uint8Array, onEmit?: (written: Uint8Array) => void): void {
    if (data.byteLength === 0) return;
    const remaining = MAX_OPERATION_OUTPUT - this.length;
    if (remaining <= 0) {
      this.truncated = true;
      return;
    }
    const slice = data.byteLength > remaining ? data.slice(0, remaining) : data.slice();
    if (data.byteLength > remaining) {
      this.truncated = true;
    }
    this.chunks.push(slice);
    this.length += slice.byteLength;
    onEmit?.(slice);
  }

  concat(): Uint8Array {
    const out = new Uint8Array(this.length);
    let offset = 0;
    for (const c of this.chunks) {
      out.set(c, offset);
      offset += c.byteLength;
    }
    return out;
  }
}

/**
 * Self-contained WASI Preview 1 (`wasi_snapshot_preview1`) host runtime
 * targeting browser WebAssembly engines with strict `/workspace` sandboxing.
 */
export async function runWasiPreview1(
  wasmBytes: Uint8Array,
  options: WasiRunOptions,
): Promise<WasiRunResult> {
  const encoder = new TextEncoder();
  const decoder = new TextDecoder();
  const stdinBytes = options.stdin ?? new Uint8Array(0);
  const stdoutBuf = new BoundedBuffer();
  const stderrBuf = new BoundedBuffer();

  const args = options.args.length > 0 ? options.args : ['module.wasm'];
  const envEntries: string[] = [];
  const cwdRel = options.cwd ? options.vfs.resolve(options.cwd, '') : '';
  const mergedEnv: Record<string, string> = {
    PWD: cwdRel === '' ? PREOPEN_PATH : `${PREOPEN_PATH}/${cwdRel}`,
    ...(options.env ?? {}),
  };
  for (const [k, v] of Object.entries(mergedEnv)) {
    envEntries.push(`${k}=${v}`);
  }

  const fds = new Map<number, OpenFd>([
    [0, { kind: 'stdin', path: '', offset: 0, append: false }],
    [1, { kind: 'stdout', path: '', offset: 0, append: true }],
    [2, { kind: 'stderr', path: '', offset: 0, append: true }],
    [PREOPEN_FD, { kind: 'dir', path: cwdRel, offset: 0, append: false }],
  ]);
  let nextFd = 4;

  let memory!: WebAssembly.Memory;
  const view = () => new DataView(memory.buffer);
  const u8 = () => new Uint8Array(memory.buffer);

  const checkMemoryLimit = (): void => {
    if (options.maxMemoryPages !== undefined) {
      const currentPages = memory.buffer.byteLength / 65536;
      if (currentPages > options.maxMemoryPages) {
        throw new Error(
          `WASM linear memory (${currentPages} pages) exceeds limit (${options.maxMemoryPages} pages)`,
        );
      }
    }
  };

  const readString = (ptr: number, len: number): string => {
    return decoder.decode(u8().subarray(ptr, ptr + len));
  };

  const writeFilestat = (bufPtr: number, node: VfsNode): void => {
    const dv = view();
    dv.setBigUint64(bufPtr + 0, 1n, true); // dev
    dv.setBigUint64(bufPtr + 8, 1n, true); // ino
    dv.setUint8(bufPtr + 16, node.kind === 'dir' ? FILETYPE_DIRECTORY : FILETYPE_REGULAR_FILE);
    dv.setBigUint64(bufPtr + 24, 1n, true); // nlink
    dv.setBigUint64(bufPtr + 32, node.kind === 'file' ? BigInt(node.data.byteLength) : 0n, true);
    dv.setBigUint64(bufPtr + 40, node.mtimeNs, true); // atim
    dv.setBigUint64(bufPtr + 48, node.mtimeNs, true); // mtim
    dv.setBigUint64(bufPtr + 56, node.mtimeNs, true); // ctim
  };

  const mapErr = (err: unknown): number => {
    if (err instanceof VfsError) return err.errno;
    return ERRNO_INVAL;
  };

  const resolveFromDirFd = (dirFd: number, pathPtr: number, pathLen: number): string => {
    const entry = fds.get(dirFd);
    if (!entry || entry.kind !== 'dir') {
      throw new VfsError(ERRNO_BADF, 'invalid directory fd');
    }
    const raw = readString(pathPtr, pathLen);
    return options.vfs.resolve(raw, entry.path);
  };

  const wasiImports: Record<string, WebAssembly.ImportValue> = {
    args_sizes_get(argcPtr: number, argvBufSizePtr: number): number {
      const dv = view();
      let bufSize = 0;
      for (const a of args) {
        bufSize += encoder.encode(a).byteLength + 1;
      }
      dv.setUint32(argcPtr, args.length, true);
      dv.setUint32(argvBufSizePtr, bufSize, true);
      return ERRNO_SUCCESS;
    },

    args_get(argvPtr: number, argvBufPtr: number): number {
      const dv = view();
      const mem = u8();
      let ptr = argvBufPtr;
      for (let i = 0; i < args.length; i++) {
        dv.setUint32(argvPtr + i * 4, ptr, true);
        const encoded = encoder.encode(args[i]!);
        mem.set(encoded, ptr);
        mem[ptr + encoded.byteLength] = 0;
        ptr += encoded.byteLength + 1;
      }
      return ERRNO_SUCCESS;
    },

    environ_sizes_get(countPtr: number, bufSizePtr: number): number {
      const dv = view();
      let bufSize = 0;
      for (const e of envEntries) {
        bufSize += encoder.encode(e).byteLength + 1;
      }
      dv.setUint32(countPtr, envEntries.length, true);
      dv.setUint32(bufSizePtr, bufSize, true);
      return ERRNO_SUCCESS;
    },

    environ_get(environPtr: number, environBufPtr: number): number {
      const dv = view();
      const mem = u8();
      let ptr = environBufPtr;
      for (let i = 0; i < envEntries.length; i++) {
        dv.setUint32(environPtr + i * 4, ptr, true);
        const encoded = encoder.encode(envEntries[i]!);
        mem.set(encoded, ptr);
        mem[ptr + encoded.byteLength] = 0;
        ptr += encoded.byteLength + 1;
      }
      return ERRNO_SUCCESS;
    },

    clock_res_get(_id: number, resPtr: number): number {
      view().setBigUint64(resPtr, 1_000_000n, true);
      return ERRNO_SUCCESS;
    },

    clock_time_get(id: number, _precision: bigint, timePtr: number): number {
      const ns =
        id === 0
          ? BigInt(Date.now()) * 1_000_000n
          : BigInt(Math.floor((typeof performance !== 'undefined' ? performance.now() : Date.now()) * 1_000_000));
      view().setBigUint64(timePtr, ns, true);
      return ERRNO_SUCCESS;
    },

    random_get(bufPtr: number, bufLen: number): number {
      const mem = u8();
      const target = mem.subarray(bufPtr, bufPtr + bufLen);
      // Web Crypto getRandomValues caps at 65536 bytes per call.
      for (let off = 0; off < target.byteLength; off += 65536) {
        const end = Math.min(off + 65536, target.byteLength);
        crypto.getRandomValues(target.subarray(off, end));
      }
      return ERRNO_SUCCESS;
    },

    sched_yield(): number {
      return ERRNO_SUCCESS;
    },

    proc_exit(code: number): never {
      throw new WasiExit(code >>> 0);
    },

    fd_prestat_get(fd: number, bufPtr: number): number {
      if (fd !== PREOPEN_FD) {
        return ERRNO_BADF;
      }
      const dv = view();
      dv.setUint8(bufPtr, 0); // preopentype::dir
      dv.setUint32(bufPtr + 4, encoder.encode(PREOPEN_PATH).byteLength, true);
      return ERRNO_SUCCESS;
    },

    fd_prestat_dir_name(fd: number, pathPtr: number, pathLen: number): number {
      if (fd !== PREOPEN_FD) {
        return ERRNO_BADF;
      }
      const encoded = encoder.encode(PREOPEN_PATH);
      if (pathLen < encoded.byteLength) {
        return ERRNO_INVAL;
      }
      u8().set(encoded, pathPtr);
      return ERRNO_SUCCESS;
    },

    fd_fdstat_get(fd: number, bufPtr: number): number {
      const entry = fds.get(fd);
      if (!entry) return ERRNO_BADF;
      const dv = view();
      const filetype =
        entry.kind === 'dir'
          ? FILETYPE_DIRECTORY
          : entry.kind === 'file'
            ? FILETYPE_REGULAR_FILE
            : FILETYPE_CHARACTER_DEVICE;
      dv.setUint8(bufPtr + 0, filetype);
      dv.setUint16(bufPtr + 2, entry.append ? FDFLAGS_APPEND : 0, true);
      dv.setBigUint64(bufPtr + 8, 0xffffffffffffffffn, true); // rights_base
      dv.setBigUint64(bufPtr + 16, 0xffffffffffffffffn, true); // rights_inheriting
      return ERRNO_SUCCESS;
    },

    fd_fdstat_set_flags(fd: number, flags: number): number {
      const entry = fds.get(fd);
      if (!entry) return ERRNO_BADF;
      entry.append = (flags & FDFLAGS_APPEND) !== 0;
      return ERRNO_SUCCESS;
    },

    fd_fdstat_set_rights(fd: number): number {
      return fds.has(fd) ? ERRNO_SUCCESS : ERRNO_BADF;
    },

    fd_close(fd: number): number {
      if (fd <= PREOPEN_FD) return ERRNO_SUCCESS;
      return fds.delete(fd) ? ERRNO_SUCCESS : ERRNO_BADF;
    },

    fd_sync(fd: number): number {
      return fds.has(fd) ? ERRNO_SUCCESS : ERRNO_BADF;
    },

    fd_datasync(fd: number): number {
      return fds.has(fd) ? ERRNO_SUCCESS : ERRNO_BADF;
    },

    fd_write(fd: number, iovsPtr: number, iovsLen: number, nwrittenPtr: number): number {
      checkMemoryLimit();
      const entry = fds.get(fd);
      if (!entry) return ERRNO_BADF;
      const dv = view();
      const mem = u8();
      let total = 0;

      if (entry.kind === 'stdout' || entry.kind === 'stderr') {
        const stream: OutputStreamName = entry.kind;
        const targetBuf = stream === 'stdout' ? stdoutBuf : stderrBuf;
        for (let i = 0; i < iovsLen; i++) {
          const ptr = dv.getUint32(iovsPtr + i * 8, true);
          const len = dv.getUint32(iovsPtr + i * 8 + 4, true);
          const chunk = mem.subarray(ptr, ptr + len);
          targetBuf.append(chunk, (written) => options.onOutput?.(stream, written));
          total += len;
        }
        dv.setUint32(nwrittenPtr, total, true);
        return ERRNO_SUCCESS;
      }

      if (entry.kind !== 'file') {
        return ERRNO_BADF;
      }
      try {
        const node = options.vfs.stat(entry.path);
        if (node.kind !== 'file') return ERRNO_ISDIR;
        let data = node.data;
        let pos = entry.append ? data.byteLength : entry.offset;

        for (let i = 0; i < iovsLen; i++) {
          const ptr = dv.getUint32(iovsPtr + i * 8, true);
          const len = dv.getUint32(iovsPtr + i * 8 + 4, true);
          const chunk = mem.subarray(ptr, ptr + len);
          const needed = pos + len;
          if (needed > data.byteLength) {
            const grown = new Uint8Array(needed);
            grown.set(data, 0);
            data = grown;
          }
          data.set(chunk, pos);
          pos += len;
          total += len;
        }
        node.data = data;
        node.mtimeNs = BigInt(Date.now()) * 1_000_000n;
        entry.offset = pos;
        options.vfs.markFileDirty(entry.path);
        dv.setUint32(nwrittenPtr, total, true);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    fd_pwrite(fd: number, iovsPtr: number, iovsLen: number, offset: bigint, nwrittenPtr: number): number {
      const entry = fds.get(fd);
      if (!entry || entry.kind !== 'file') return ERRNO_BADF;
      const saved = entry.offset;
      const savedAppend = entry.append;
      entry.offset = Number(offset);
      entry.append = false;
      const code = (wasiImports.fd_write as (...a: number[]) => number)(fd, iovsPtr, iovsLen, nwrittenPtr);
      entry.offset = saved;
      entry.append = savedAppend;
      return code;
    },

    fd_read(fd: number, iovsPtr: number, iovsLen: number, nreadPtr: number): number {
      const entry = fds.get(fd);
      if (!entry) return ERRNO_BADF;
      const dv = view();
      const mem = u8();
      let source: Uint8Array;
      if (entry.kind === 'stdin') {
        source = stdinBytes;
      } else if (entry.kind === 'file') {
        try {
          source = options.vfs.readFile(entry.path);
        } catch (err) {
          return mapErr(err);
        }
      } else {
        return ERRNO_BADF;
      }

      let total = 0;
      for (let i = 0; i < iovsLen; i++) {
        const ptr = dv.getUint32(iovsPtr + i * 8, true);
        const len = dv.getUint32(iovsPtr + i * 8 + 4, true);
        const avail = Math.max(0, source.byteLength - entry.offset);
        const toCopy = Math.min(len, avail);
        if (toCopy > 0) {
          mem.set(source.subarray(entry.offset, entry.offset + toCopy), ptr);
          entry.offset += toCopy;
          total += toCopy;
        }
        if (toCopy < len) break;
      }
      dv.setUint32(nreadPtr, total, true);
      return ERRNO_SUCCESS;
    },

    fd_pread(fd: number, iovsPtr: number, iovsLen: number, offset: bigint, nreadPtr: number): number {
      const entry = fds.get(fd);
      if (!entry || entry.kind !== 'file') return ERRNO_BADF;
      const saved = entry.offset;
      entry.offset = Number(offset);
      const code = (wasiImports.fd_read as (...a: number[]) => number)(fd, iovsPtr, iovsLen, nreadPtr);
      entry.offset = saved;
      return code;
    },

    fd_seek(fd: number, offset: bigint, whence: number, newOffsetPtr: number): number {
      const entry = fds.get(fd);
      if (!entry || entry.kind !== 'file') return ERRNO_BADF;
      let size = 0;
      try {
        size = options.vfs.readFile(entry.path).byteLength;
      } catch (err) {
        return mapErr(err);
      }
      const delta = Number(offset);
      let next = entry.offset;
      if (whence === WHENCE_SET) next = delta;
      else if (whence === WHENCE_CUR) next = entry.offset + delta;
      else if (whence === WHENCE_END) next = size + delta;
      else return ERRNO_INVAL;
      if (next < 0) return ERRNO_INVAL;
      entry.offset = next;
      view().setBigUint64(newOffsetPtr, BigInt(next), true);
      return ERRNO_SUCCESS;
    },

    fd_tell(fd: number, offsetPtr: number): number {
      const entry = fds.get(fd);
      if (!entry || entry.kind !== 'file') return ERRNO_BADF;
      view().setBigUint64(offsetPtr, BigInt(entry.offset), true);
      return ERRNO_SUCCESS;
    },

    fd_filestat_get(fd: number, bufPtr: number): number {
      const entry = fds.get(fd);
      if (!entry) return ERRNO_BADF;
      if (entry.kind === 'stdin' || entry.kind === 'stdout' || entry.kind === 'stderr') {
        const dv = view();
        for (let i = 0; i < 64; i += 8) dv.setBigUint64(bufPtr + i, 0n, true);
        dv.setUint8(bufPtr + 16, FILETYPE_CHARACTER_DEVICE);
        return ERRNO_SUCCESS;
      }
      try {
        writeFilestat(bufPtr, options.vfs.stat(entry.path));
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    fd_filestat_set_size(fd: number, size: bigint): number {
      const entry = fds.get(fd);
      if (!entry || entry.kind !== 'file') return ERRNO_BADF;
      try {
        const node = options.vfs.stat(entry.path);
        if (node.kind !== 'file') return ERRNO_ISDIR;
        const target = Number(size);
        const next = new Uint8Array(target);
        next.set(node.data.subarray(0, Math.min(target, node.data.byteLength)), 0);
        node.data = next;
        options.vfs.markFileDirty(entry.path);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    fd_readdir(fd: number, bufPtr: number, bufLen: number, cookie: bigint, bufUsedPtr: number): number {
      const entry = fds.get(fd);
      if (!entry || entry.kind !== 'dir') return ERRNO_BADF;
      try {
        const items = options.vfs.readdir(entry.path);
        const dv = view();
        const mem = u8();
        let offset = 0;
        const startIdx = Number(cookie);

        for (let i = startIdx; i < items.length; i++) {
          const item = items[i]!;
          const nameBytes = encoder.encode(item.name);
          const entryHeader = new Uint8Array(24);
          const hdv = new DataView(entryHeader.buffer);
          hdv.setBigUint64(0, BigInt(i + 1), true); // d_next
          hdv.setBigUint64(8, BigInt(i + 1), true); // d_ino
          hdv.setUint32(16, nameBytes.byteLength, true); // d_namlen
          hdv.setUint8(20, item.kind === 'dir' ? FILETYPE_DIRECTORY : FILETYPE_REGULAR_FILE);

          const full = new Uint8Array(24 + nameBytes.byteLength);
          full.set(entryHeader, 0);
          full.set(nameBytes, 24);
          const toCopy = Math.min(full.byteLength, bufLen - offset);
          mem.set(full.subarray(0, toCopy), bufPtr + offset);
          offset += toCopy;
          if (offset >= bufLen) break;
        }
        dv.setUint32(bufUsedPtr, offset, true);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    path_open(
      dirFd: number,
      _dirFlags: number,
      pathPtr: number,
      pathLen: number,
      oflags: number,
      _fsRightsBase: bigint,
      _fsRightsInheriting: bigint,
      fdFlags: number,
      openedFdPtr: number,
    ): number {
      try {
        const rel = resolveFromDirFd(dirFd, pathPtr, pathLen);
        const wantDir = (oflags & OFLAGS_DIRECTORY) !== 0;
        const create = (oflags & OFLAGS_CREAT) !== 0;
        const exclusive = (oflags & OFLAGS_EXCL) !== 0;
        const truncate = (oflags & OFLAGS_TRUNC) !== 0;

        const existing = options.vfs.lookup(rel);
        if (existing?.kind === 'dir') {
          if (create && exclusive) return ERRNO_INVAL;
          const fd = nextFd++;
          fds.set(fd, { kind: 'dir', path: rel, offset: 0, append: false });
          view().setUint32(openedFdPtr, fd, true);
          return ERRNO_SUCCESS;
        }
        if (wantDir) {
          return existing ? ERRNO_NOTDIR : ERRNO_NOENT;
        }
        options.vfs.ensureFile(rel, { create, exclusive, truncate });
        const fd = nextFd++;
        fds.set(fd, {
          kind: 'file',
          path: rel,
          offset: 0,
          append: (fdFlags & FDFLAGS_APPEND) !== 0,
        });
        view().setUint32(openedFdPtr, fd, true);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    path_filestat_get(dirFd: number, _flags: number, pathPtr: number, pathLen: number, bufPtr: number): number {
      try {
        const rel = resolveFromDirFd(dirFd, pathPtr, pathLen);
        writeFilestat(bufPtr, options.vfs.stat(rel));
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    path_filestat_set_times(dirFd: number, _flags: number, pathPtr: number, pathLen: number): number {
      try {
        const rel = resolveFromDirFd(dirFd, pathPtr, pathLen);
        options.vfs.stat(rel);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    path_create_directory(dirFd: number, pathPtr: number, pathLen: number): number {
      try {
        const rel = resolveFromDirFd(dirFd, pathPtr, pathLen);
        options.vfs.mkdir(rel, false);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    path_unlink_file(dirFd: number, pathPtr: number, pathLen: number): number {
      try {
        const rel = resolveFromDirFd(dirFd, pathPtr, pathLen);
        options.vfs.unlink(rel);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    path_remove_directory(dirFd: number, pathPtr: number, pathLen: number): number {
      try {
        const rel = resolveFromDirFd(dirFd, pathPtr, pathLen);
        options.vfs.rmdir(rel, false);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    path_rename(
      oldFd: number,
      oldPathPtr: number,
      oldPathLen: number,
      newFd: number,
      newPathPtr: number,
      newPathLen: number,
    ): number {
      try {
        const oldRel = resolveFromDirFd(oldFd, oldPathPtr, oldPathLen);
        const newRel = resolveFromDirFd(newFd, newPathPtr, newPathLen);
        options.vfs.rename(oldRel, newRel);
        return ERRNO_SUCCESS;
      } catch (err) {
        return mapErr(err);
      }
    },

    path_readlink(): number {
      return ERRNO_NOENT;
    },

    path_symlink(): number {
      return ERRNO_NOTCAPABLE;
    },

    path_link(): number {
      return ERRNO_NOTCAPABLE;
    },

    poll_oneoff(inPtr: number, outPtr: number, nsubscriptions: number, neventsPtr: number): number {
      const dv = view();
      let events = 0;
      for (let i = 0; i < nsubscriptions; i++) {
        const subOff = inPtr + i * 48;
        const userdata = dv.getBigUint64(subOff, true);
        const tag = dv.getUint8(subOff + 8);
        const evOff = outPtr + events * 32;
        dv.setBigUint64(evOff, userdata, true);
        dv.setUint16(evOff + 8, ERRNO_SUCCESS, true);
        dv.setUint8(evOff + 10, tag);
        events++;
      }
      dv.setUint32(neventsPtr, events, true);
      return ERRNO_SUCCESS;
    },

    sock_accept(): number {
      return ERRNO_NOSYS;
    },

    sock_shutdown(): number {
      return ERRNO_NOSYS;
    },
  };

  const compiled = await compileWasiModule(wasmBytes, options.maxMemoryPages);
  const instance = await WebAssembly.instantiate(compiled, {
    wasi_snapshot_preview1: wasiImports,
  });

  const exportedMemory = instance.exports.memory;
  if (!(exportedMemory instanceof WebAssembly.Memory)) {
    throw new Error('WASI module does not export linear memory');
  }
  memory = exportedMemory;
  checkMemoryLimit();

  const start = instance.exports._start;
  if (typeof start !== 'function') {
    throw new Error('WASI module does not export _start');
  }

  let exitCode = 0;
  try {
    (start as () => void)();
  } catch (err) {
    if (err instanceof WasiExit) {
      exitCode = err.code;
    } else {
      throw err;
    }
  }

  return {
    exitCode,
    stdout: stdoutBuf.concat(),
    stderr: stderrBuf.concat(),
    stdoutTruncated: stdoutBuf.truncated,
    stderrTruncated: stderrBuf.truncated,
  };
}
