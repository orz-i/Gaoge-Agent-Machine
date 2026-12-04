const WASM32_MAX_PAGES = 65536;

function encodeU32(value: number): number[] {
  const bytes: number[] = [];
  do {
    const byte = value & 0x7f;
    value >>>= 7;
    bytes.push(value === 0 ? byte : byte | 0x80);
  } while (value !== 0);
  return bytes;
}

/**
 * Bound the memory type itself, before instantiation can allocate memory or run
 * a Wasm start section. Sampling memory at WASI calls cannot bound memory.grow.
 */
export async function compileWasiModule(
  wasmBytes: Uint8Array,
  maxMemoryPages?: number,
): Promise<WebAssembly.Module> {
  if (maxMemoryPages !== undefined && (
    !Number.isInteger(maxMemoryPages) || maxMemoryPages < 0 || maxMemoryPages > WASM32_MAX_PAGES
  )) {
    throw new RangeError(`maxMemoryPages must be an integer between 0 and ${WASM32_MAX_PAGES}`);
  }

  // Validate the original module before interpreting its binary declarations.
  // Compilation neither allocates linear memory nor executes guest code. Keep
  // a private copy across awaits so caller mutations cannot change what we parse.
  const bytes = new Uint8Array(wasmBytes.byteLength);
  bytes.set(wasmBytes);
  const compiled = await WebAssembly.compile(bytes.buffer);
  if (maxMemoryPages === undefined) return compiled;

  const unsupported = (): Error => new Error(
    'WASI memory limit requires a single, module-defined, unshared wasm32 memory',
  );
  if (WebAssembly.Module.imports(compiled).some((entry) => entry.kind === 'memory')) {
    throw unsupported();
  }

  let offset = 8; // validated Wasm magic + version
  const readU32 = (): number => {
    let value = 0;
    for (let shift = 0; shift < 35; shift += 7) {
      const byte = bytes[offset++];
      if (byte === undefined) throw new WebAssembly.CompileError('truncated Wasm integer');
      value += (byte & 0x7f) * 2 ** shift;
      if ((byte & 0x80) === 0) return value;
    }
    throw new WebAssembly.CompileError('invalid Wasm integer');
  };

  while (offset < bytes.byteLength) {
    const sectionStart = offset;
    const id = bytes[offset++];
    const length = readU32();
    const sectionEnd = offset + length;
    if (id !== 5) { // memory section
      offset = sectionEnd;
      continue;
    }

    // Other memory kinds need different limits/ABI handling. Reject them rather
    // than only bounding the exported memory and leaving hidden memories free.
    const count = readU32();
    if (count !== 1) throw unsupported();
    const flags = readU32();
    if (flags !== 0 && flags !== 1) throw unsupported();
    const initial = readU32();
    const maximum = flags === 1 ? readU32() : undefined;
    if (initial > maxMemoryPages) {
      throw new Error(`WASM linear memory (${initial} pages) exceeds limit (${maxMemoryPages} pages)`);
    }
    if (maximum !== undefined && maximum <= maxMemoryPages) return compiled;

    // Preserve the initial size and all unrelated sections, but add/tighten the
    // maximum. Wasm now returns -1 for growth beyond the cap, even with no host
    // calls or while executing its instantiation-time start function.
    const body = [1, 1, ...encodeU32(initial), ...encodeU32(maxMemoryPages)];
    const section = new Uint8Array([5, ...encodeU32(body.length), ...body]);
    const bounded = new Uint8Array(sectionStart + section.byteLength + bytes.byteLength - sectionEnd);
    bounded.set(bytes.subarray(0, sectionStart));
    bounded.set(section, sectionStart);
    bounded.set(bytes.subarray(sectionEnd), sectionStart + section.byteLength);
    return await WebAssembly.compile(bounded.buffer);
  }

  throw unsupported();
}
