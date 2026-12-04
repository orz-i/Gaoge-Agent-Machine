/**
 * Minimal, zero-dependency binary encoders for deterministic WASI Preview 1
 * test modules (used in both unit tests and real-browser Playwright E2E).
 */

function uleb(n: number): number[] {
  const out: number[] = [];
  let v = n >>> 0;
  do {
    let b = v & 0x7f;
    v >>>= 7;
    if (v !== 0) b |= 0x80;
    out.push(b);
  } while (v !== 0);
  return out;
}

function sleb(n: number): number[] {
  const out: number[] = [];
  let v = n;
  let more = true;
  while (more) {
    let b = v & 0x7f;
    v >>= 7;
    if ((v === 0 && (b & 0x40) === 0) || (v === -1 && (b & 0x40) !== 0)) {
      more = false;
    } else {
      b |= 0x80;
    }
    out.push(b);
  }
  return out;
}

function str(s: string): number[] {
  const bytes = Array.from(new TextEncoder().encode(s));
  return [...uleb(bytes.length), ...bytes];
}

function section(id: number, body: number[]): number[] {
  return [id, ...uleb(body.length), ...body];
}

function vec(items: number[][]): number[] {
  const flat: number[] = [];
  for (const item of items) flat.push(...item);
  return [...uleb(items.length), ...flat];
}

function i32Const(n: number): number[] {
  return [0x41, ...sleb(n)];
}

function i64Const(n: number): number[] {
  return [0x42, ...sleb(n)];
}

const I32 = 0x7f;
const I64 = 0x7e;

function funcType(params: number[], results: number[]): number[] {
  return [0x60, ...uleb(params.length), ...params, ...uleb(results.length), ...results];
}

function importFunc(mod: string, name: string, typeIdx: number): number[] {
  return [...str(mod), ...str(name), 0x00, ...uleb(typeIdx)];
}

function exportItem(name: string, kind: number, idx: number): number[] {
  return [...str(name), kind, ...uleb(idx)];
}

function dataSegment(offset: number, bytes: number[]): number[] {
  return [0x00, ...i32Const(offset), 0x0b, ...uleb(bytes.length), ...bytes];
}

function buildWasm(sections: number[][]): Uint8Array {
  const header = [0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00];
  const flat = [...header];
  for (const s of sections) flat.push(...s);
  return new Uint8Array(flat);
}

/**
 * Emits a WASI P1 module that writes `message` to stdout (fd 1) and calls `proc_exit(exitCode)`.
 */
export function buildWasiEchoModule(message: string, exitCode = 0, memoryPages = 1): Uint8Array {
  const msgBytes = Array.from(new TextEncoder().encode(message));
  const msgPtr = 100;
  // iov at 0: { ptr: msgPtr, len: msgBytes.length }
  const iovBytes = [
    msgPtr & 0xff, (msgPtr >> 8) & 0xff, 0, 0,
    msgBytes.length & 0xff, (msgBytes.length >> 8) & 0xff, (msgBytes.length >> 16) & 0xff, (msgBytes.length >> 24) & 0xff,
  ];

  // Types:
  // 0: fd_write (i32, i32, i32, i32) -> i32
  // 1: proc_exit (i32) -> ()
  // 2: _start () -> ()
  const typeSec = section(1, vec([
    funcType([I32, I32, I32, I32], [I32]),
    funcType([I32], []),
    funcType([], []),
  ]));
  const importSec = section(2, vec([
    importFunc('wasi_snapshot_preview1', 'fd_write', 0),
    importFunc('wasi_snapshot_preview1', 'proc_exit', 1),
  ]));
  const funcSec = section(3, vec([[2]]));
  const memSec = section(5, vec([[0x00, ...uleb(memoryPages)]]));
  const exportSec = section(7, vec([
    exportItem('memory', 0x02, 0),
    exportItem('_start', 0x00, 2),
  ]));

  const body = [
    0x00, // 0 locals
    ...i32Const(1), // fd = stdout
    ...i32Const(0), // iovs = 0
    ...i32Const(1), // iovs_len = 1
    ...i32Const(16), // nwritten ptr
    0x10, 0x00, // call fd_write
    0x1a, // drop
    ...i32Const(exitCode),
    0x10, 0x01, // call proc_exit
    0x0b,
  ];
  const codeSec = section(10, vec([[...uleb(body.length), ...body]]));
  const dataSec = section(11, vec([
    dataSegment(0, iovBytes),
    dataSegment(msgPtr, msgBytes),
  ]));

  return buildWasm([typeSec, importSec, funcSec, memSec, exportSec, codeSec, dataSec]);
}

/** No host calls: assert memory.grow results inside Wasm, including its start section. */
export function buildWasiMemoryGrowModule(options: {
  initialPages?: number;
  maximumPages?: number;
  growths?: { pages: number; expectedPreviousPages: number }[];
  startSection?: boolean;
  memoryCount?: number;
  memoryFlags?: number;
  importedMemory?: boolean;
} = {}): Uint8Array {
  const flags = options.memoryFlags ?? (options.maximumPages === undefined ? 0 : 1);
  const limits = [
    ...uleb(flags),
    ...uleb(options.initialPages ?? 1),
    ...((flags & 1) !== 0 ? uleb(options.maximumPages ?? 1) : []),
  ];
  const sections = [section(1, vec([funcType([], [])]))];
  if (options.importedMemory) {
    sections.push(section(2, vec([[...str('env'), ...str('memory'), 0x02, ...limits]])));
  }
  sections.push(section(3, vec(options.startSection ? [[0], [0]] : [[0]])));
  if (!options.importedMemory) {
    sections.push(section(5, vec(Array.from({ length: options.memoryCount ?? 1 }, () => limits))));
  }
  sections.push(section(7, vec([
    exportItem('memory', 0x02, 0),
    exportItem('_start', 0x00, options.startSection ? 1 : 0),
  ])));
  if (options.startSection) sections.push(section(8, [0]));
  const body = [0x00]; // 0 locals
  for (const growth of options.growths ?? [{ pages: 3, expectedPreviousPages: -1 }]) {
    body.push(
      ...i32Const(growth.pages),
      0x40, 0x00, // memory.grow 0
      ...i32Const(growth.expectedPreviousPages),
      0x47, // i32.ne
      0x04, 0x40, // if (result != expected)
      0x00, // unreachable
      0x0b, // end if
    );
  }
  body.push(0x0b);
  const bodies = [[...uleb(body.length), ...body]];
  if (options.startSection) bodies.push([0x02, 0x00, 0x0b]); // empty _start
  sections.push(section(10, vec(bodies)));
  // Preserve unrelated sections, including multi-byte lengths, during rewriting.
  sections.push(section(0, [...str('memory-limit-fixture'), ...new Array<number>(150).fill(0)]));
  return buildWasm(sections);
}

/**
 * Emits a WASI P1 module that writes `banner` to stdout then spins forever (`loop br 0`).
 * Used to verify true `worker.terminate()` hard cancellation and reload `unknown` semantics.
 */
export function buildWasiInfiniteLoopModule(banner = 'spin-started\n'): Uint8Array {
  const msgBytes = Array.from(new TextEncoder().encode(banner));
  const msgPtr = 100;
  const iovBytes = [
    msgPtr & 0xff, (msgPtr >> 8) & 0xff, 0, 0,
    msgBytes.length & 0xff, (msgBytes.length >> 8) & 0xff, 0, 0,
  ];

  const typeSec = section(1, vec([
    funcType([I32, I32, I32, I32], [I32]),
    funcType([], []),
  ]));
  const importSec = section(2, vec([
    importFunc('wasi_snapshot_preview1', 'fd_write', 0),
  ]));
  const funcSec = section(3, vec([[1]]));
  const memSec = section(5, vec([[0x00, 1]]));
  const exportSec = section(7, vec([
    exportItem('memory', 0x02, 0),
    exportItem('_start', 0x00, 1),
  ]));

  const body = [
    0x00,
    ...i32Const(1),
    ...i32Const(0),
    ...i32Const(1),
    ...i32Const(16),
    0x10, 0x00, // call fd_write
    0x1a, // drop
    0x03, 0x40, // loop (empty blocktype)
    0x0c, 0x00, // br 0
    0x0b, // end loop
    0x0b, // end func
  ];
  const codeSec = section(10, vec([[...uleb(body.length), ...body]]));
  const dataSec = section(11, vec([
    dataSegment(0, iovBytes),
    dataSegment(msgPtr, msgBytes),
  ]));

  return buildWasm([typeSec, importSec, funcSec, memSec, exportSec, codeSec, dataSec]);
}

/**
 * Emits a WASI P1 module that opens `relPath` via `path_open(fd=3, CREAT|TRUNC)`,
 * writes `content` to it, closes it, and calls `proc_exit(errno)` (0 on success,
 * or WASI errno such as 76 ENOTCAPABLE when escaping sandbox).
 */
export function buildWasiFileWriteModule(relPath: string, content: string): Uint8Array {
  const pathBytes = Array.from(new TextEncoder().encode(relPath));
  const contentBytes = Array.from(new TextEncoder().encode(content));
  const pathPtr = 128;
  const contentPtr = 256;
  const openedFdPtr = 64;
  const nwrittenPtr = 72;
  const iovPtr = 80;
  const iovBytes = [
    contentPtr & 0xff, (contentPtr >> 8) & 0xff, 0, 0,
    contentBytes.length & 0xff, (contentBytes.length >> 8) & 0xff, 0, 0,
  ];

  // Types:
  // 0: path_open(i32, i32, i32, i32, i32, i64, i64, i32, i32) -> i32
  // 1: fd_write(i32, i32, i32, i32) -> i32
  // 2: fd_close(i32) -> i32
  // 3: proc_exit(i32) -> ()
  // 4: _start() -> ()
  const typeSec = section(1, vec([
    funcType([I32, I32, I32, I32, I32, I64, I64, I32, I32], [I32]),
    funcType([I32, I32, I32, I32], [I32]),
    funcType([I32], [I32]),
    funcType([I32], []),
    funcType([], []),
  ]));
  const importSec = section(2, vec([
    importFunc('wasi_snapshot_preview1', 'path_open', 0),
    importFunc('wasi_snapshot_preview1', 'fd_write', 1),
    importFunc('wasi_snapshot_preview1', 'fd_close', 2),
    importFunc('wasi_snapshot_preview1', 'proc_exit', 3),
  ]));
  const funcSec = section(3, vec([[4]]));
  const memSec = section(5, vec([[0x00, 1]]));
  const exportSec = section(7, vec([
    exportItem('memory', 0x02, 0),
    exportItem('_start', 0x00, 4),
  ]));

  // Local 0: i32 (errno)
  const body = [
    0x01, 0x01, I32,
    // local0 = path_open(3, 0, pathPtr, pathLen, CREAT|TRUNC=9, ~0, ~0, 0, openedFdPtr)
    ...i32Const(3),
    ...i32Const(0),
    ...i32Const(pathPtr),
    ...i32Const(pathBytes.length),
    ...i32Const(9), // OFLAGS_CREAT | OFLAGS_TRUNC
    ...i64Const(0),
    ...i64Const(0),
    ...i32Const(0),
    ...i32Const(openedFdPtr),
    0x10, 0x00, // call path_open
    0x22, 0x00, // local.tee 0
    0x04, 0x40, // if (errno != 0)
    0x20, 0x00, // local.get 0
    0x10, 0x03, // call proc_exit(errno)
    0x0b, // end if
    // fd_write(mem[openedFdPtr], iovPtr, 1, nwrittenPtr)
    ...i32Const(openedFdPtr),
    0x28, 0x02, 0x00, // i32.load
    ...i32Const(iovPtr),
    ...i32Const(1),
    ...i32Const(nwrittenPtr),
    0x10, 0x01, // call fd_write
    0x1a, // drop
    // fd_close(mem[openedFdPtr])
    ...i32Const(openedFdPtr),
    0x28, 0x02, 0x00,
    0x10, 0x02, // call fd_close
    0x1a, // drop
    ...i32Const(0),
    0x10, 0x03, // proc_exit(0)
    0x0b,
  ];

  const codeSec = section(10, vec([[...uleb(body.length), ...body]]));
  const dataSec = section(11, vec([
    dataSegment(iovPtr, iovBytes),
    dataSegment(pathPtr, pathBytes),
    dataSegment(contentPtr, contentBytes),
  ]));

  return buildWasm([typeSec, importSec, funcSec, memSec, exportSec, codeSec, dataSec]);
}
