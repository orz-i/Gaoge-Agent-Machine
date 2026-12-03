import { GamError } from '../errors.js';
import type { BrowserTerminal, TerminalSize } from '../types.js';
import type { LinuxVmEngine } from './engine.js';

export interface XtermAttachment {
  dispose(): void;
}

export interface LinuxTerminalOptions {
  /**
   * When true, `resize()` injects `stty rows R cols C\n` onto guest serial0.
   * Defaults to false so resizing never injects raw text into foreground interactive programs
   * (e.g. vi, python REPL, cat) reading serial stdin.
   */
  injectSttyResize?: boolean;
}

/**
 * Connection-scoped interactive serial PTY bound to a running `BrowserLinuxMachine`.
 * Aligns with GAM's Terminal contract: positive resize validation, bidirectional
 * byte streaming, explicit Close release, and optional `@xterm/xterm` DOM attachment.
 */
export class BrowserLinuxTerminal implements BrowserTerminal {
  private readonly engine: LinuxVmEngine;
  private readonly onCloseHook: () => void;
  private readonly injectSttyResize: boolean;
  private readonly listeners = new Set<(chunk: Uint8Array) => void>();
  private readonly unsubscribeEngine: () => void;
  private currentSize: TerminalSize = { rows: 24, cols: 80 };
  private closed = false;

  constructor(
    engine: LinuxVmEngine,
    onCloseHook: () => void,
    options?: LinuxTerminalOptions,
  ) {
    this.engine = engine;
    this.onCloseHook = onCloseHook;
    this.injectSttyResize = options?.injectSttyResize ?? false;
    this.unsubscribeEngine = this.engine.onSerialOutput((chunk) => {
      if (this.closed) return;
      for (const listener of this.listeners) {
        listener(chunk);
      }
    });
  }

  private ensureOpen(): void {
    if (this.closed) {
      throw new GamError('closed', 'terminal session is closed');
    }
  }

  size(): TerminalSize {
    return { ...this.currentSize };
  }

  write(data: Uint8Array | string): void {
    this.ensureOpen();
    this.engine.sendSerial(data);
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
    this.currentSize = { rows: size.rows, cols: size.cols };
    if (this.injectSttyResize) {
      this.engine.sendSerial(`stty rows ${size.rows} cols ${size.cols}\n`);
    }
  }

  onData(listener: (chunk: Uint8Array) => void): () => void {
    this.ensureOpen();
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  /**
   * Attaches an `@xterm/xterm` UI terminal directly to this PTY session in the browser.
   */
  async attachXterm(
    container: HTMLElement,
    options?: { rows?: number; cols?: number },
  ): Promise<XtermAttachment> {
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
    this.unsubscribeEngine();
    this.listeners.clear();
    this.onCloseHook();
  }
}
