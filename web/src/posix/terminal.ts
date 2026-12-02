import { GamError } from '../errors.js';
import type { BrowserTerminal, TerminalSize } from '../types.js';
import type { PosixProcessHandle } from './adapter.js';

export interface PosixXtermAttachment {
  dispose(): void;
}

/**
 * Connection-scoped interactive PTY for Tier 2 (`browser-posix`), bridging any
 * `PosixProcessHandle` (BuiltInPosixAdapter, Wasmer WASIX, or WebContainer) to
 * GAM's Terminal contract and optional `@xterm/xterm` DOM mounting.
 */
export class BrowserPosixTerminal implements BrowserTerminal {
  private readonly proc: PosixProcessHandle;
  private readonly listeners = new Set<(chunk: Uint8Array) => void>();
  private readonly onCloseHook: () => Promise<void> | void;
  private closed = false;

  constructor(
    proc: PosixProcessHandle,
    onCloseHook: () => Promise<void> | void,
  ) {
    this.proc = proc;
    this.onCloseHook = onCloseHook;
  }

  /** Internal push hook invoked by the owning machine when stdout/stderr arrives. */
  emitOutput(chunk: Uint8Array): void {
    if (this.closed) return;
    for (const listener of this.listeners) {
      listener(chunk);
    }
  }

  private ensureOpen(): void {
    if (this.closed) {
      throw new GamError('closed', 'terminal session is closed');
    }
  }

  write(data: Uint8Array | string): void {
    this.ensureOpen();
    this.proc.writeInput(data);
  }

  resize(size: TerminalSize): void {
    this.ensureOpen();
    if (
      !Number.isInteger(size.rows) ||
      !Number.isInteger(size.cols) ||
      size.rows <= 0 ||
      size.cols <= 0
    ) {
      throw new GamError('invalid_path', 'terminal rows and cols must be positive integers');
    }
    this.proc.resize?.(size);
  }

  onData(listener: (chunk: Uint8Array) => void): () => void {
    this.ensureOpen();
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  async attachXterm(
    container: HTMLElement,
    options?: { rows?: number; cols?: number },
  ): Promise<PosixXtermAttachment> {
    this.ensureOpen();
    const mod = await import('@xterm/xterm');
    const term = new mod.Terminal({
      rows: options?.rows ?? 24,
      cols: options?.cols ?? 80,
      convertEol: true,
    });
    term.open(container);
    const inputSub = term.onData((text: string) => {
      if (!this.closed) {
        this.write(text);
      }
    });
    const outputOff = this.onData((chunk) => {
      term.write(chunk);
    });
    return {
      dispose: () => {
        outputOff();
        inputSub.dispose();
        term.dispose();
      },
    };
  }

  async close(): Promise<void> {
    if (this.closed) return;
    this.closed = true;
    this.proc.kill();
    this.listeners.clear();
    await this.onCloseHook();
  }
}
