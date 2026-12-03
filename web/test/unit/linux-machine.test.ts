import { describe, expect, it } from 'vitest';
import type { LinuxEngineStartOptions, LinuxVmEngine } from '../../src/linux/engine.js';
import { BrowserLinuxMachine } from '../../src/linux/machine.js';
import { bytesToBase64 } from '../../src/opfs.js';
import { OperationStore } from '../../src/operations.js';
import { WorkspaceManager } from '../../src/workspace.js';
import { createMemoryStorageProvider } from './memory-storage.js';

/**
 * Deterministic in-memory Linux VM engine implementing the serial framing
 * protocol + `/workspace` mutations for fast unit verification.
 */
class SimulatedLinuxEngine implements LinuxVmEngine {
  readonly kind = 'custom' as const;
  readonly files = new Map<string, Uint8Array>();
  readonly listeners = new Set<(chunk: Uint8Array) => void>();
  readonly sent: string[] = [];
  interrupted = 0;
  destroyed = false;
  hangNext = false;
  nextExitCode = 0;
  nextStdout = 'linux-ok\n';
  nextStderr = '';
  nextCreateFile?: { path: string; content: string };
  nextDeleteFile?: string;

  async start(options: LinuxEngineStartOptions): Promise<void> {
    await this.syncFromWorkspace(options.initialWorkspaceFiles);
  }

  emit(text: string): void {
    const bytes = new TextEncoder().encode(text);
    for (const l of this.listeners) l(bytes);
  }

  sendSerial(data: Uint8Array | string): void {
    const text = typeof data === 'string' ? data : new TextDecoder().decode(data);
    this.sent.push(text);

    const startMatch = text.match(/GAM_START:%s\\n' '([^']+)'/);
    if (!startMatch) {
      // Interactive PTY echo
      queueMicrotask(() => this.emit(`echo:${text}`));
      return;
    }

    const sentinel = startMatch[1]!;
    queueMicrotask(() => {
      this.emit(`GAM_START:${sentinel}\r\n`);
      if (this.hangNext) {
        return;
      }
      if (this.nextCreateFile) {
        this.files.set(
          this.nextCreateFile.path,
          new TextEncoder().encode(this.nextCreateFile.content),
        );
      }
      if (this.nextDeleteFile) {
        this.files.delete(this.nextDeleteFile);
      }
      const outB64 = bytesToBase64(new TextEncoder().encode(this.nextStdout));
      const errB64 = bytesToBase64(new TextEncoder().encode(this.nextStderr));
      this.emit(`GAM_OUT:${sentinel}:${outB64}\r\n`);
      this.emit(`GAM_ERR:${sentinel}:${errB64}\r\n`);
      this.emit(`GAM_EXIT:${sentinel}:${this.nextExitCode}\r\n`);
    });
  }

  onSerialOutput(listener: (chunk: Uint8Array) => void): () => void {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  }

  async syncFromWorkspace(files: Map<string, Uint8Array>): Promise<void> {
    this.files.clear();
    for (const [k, v] of files.entries()) {
      this.files.set(k, v.slice());
    }
  }

  async syncToWorkspace(): Promise<Map<string, Uint8Array>> {
    const out = new Map<string, Uint8Array>();
    for (const [k, v] of this.files.entries()) {
      out.set(k, v.slice());
    }
    return out;
  }

  interrupt(): void {
    this.interrupted++;
  }

  async destroy(): Promise<void> {
    this.destroyed = true;
  }

  metrics() {
    return { bootMs: 42, memoryBytes: 128 * 1024 * 1024 };
  }
}

describe('BrowserLinuxMachine & BrowserLinuxTerminal (Phase 2)', () => {
  it('runs durable operations, syncs guest creates/deletes back to OPFS, supports PTY and cancel', async () => {
    const storage = createMemoryStorageProvider();
    const wm = new WorkspaceManager(storage);
    const ops = new OperationStore(storage);
    const ws = await wm.createWorkspace();
    const wsHandle = await wm.openWorkspace(ws.id, { exclusive: true });
    const engine = new SimulatedLinuxEngine();
    await engine.start({ initialWorkspaceFiles: new Map() });

    const m = new BrowserLinuxMachine(wsHandle, ops, storage, engine, { imageId: 'alpine-3.20' });
    expect(m.info().backend).toBe('browser-linux');
    expect(m.info().terminal).toBe(true);
    expect(m.info().image).toBe('alpine-3.20');

    // Seed file to be deleted by guest and expect guest to create a new file.
    await m.writeFile('obsolete.txt', 'old');
    engine.nextCreateFile = { path: 'dist/artifact.txt', content: 'built-in-linux' };
    engine.nextDeleteFile = 'obsolete.txt';
    engine.nextStdout = 'build complete\n';
    engine.nextStderr = 'minor warning\n';
    engine.nextExitCode = 0;

    const r1 = await m.run({ command: { args: ['/bin/sh', '-c', 'make'] } });
    expect(r1.receipt.state).toBe('succeeded');
    expect(r1.result.exit_code).toBe(0);
    expect(new TextDecoder().decode(r1.stdout)).toBe('build complete\n');
    expect(new TextDecoder().decode(r1.stderr)).toBe('minor warning\n');
    expect(new TextDecoder().decode(await m.readFile('dist/artifact.txt'))).toBe('built-in-linux');
    await expect(m.readFile('obsolete.txt')).rejects.toMatchObject({ code: 'not_found' });

    // Non-zero exit code is observed failed receipt.
    engine.nextCreateFile = undefined;
    engine.nextDeleteFile = undefined;
    engine.nextExitCode = 9;
    const rFail = await m.run({ command: { args: ['/bin/sh', '-c', 'exit 9'] } });
    expect(rFail.receipt.state).toBe('failed');
    expect(rFail.result.exit_code).toBe(9);

    // Cancel hanging operation -> sends Ctrl-C, releases Web Lock, records cancelled.
    engine.hangNext = true;
    await m.submitOperation('op-hang', { command: { args: ['sleep', '999'] } });
    const dup = await m.submitOperation('op-hang', { command: { args: ['sleep', '999'] } });
    expect(dup.state).toBe('running');
    await expect(
      m.submitOperation('op-hang', { command: { args: ['sleep', '1'] } }),
    ).rejects.toMatchObject({ code: 'conflict' });
    // PTY cannot open while operation owns serial0.
    expect(() => m.openTerminal()).toThrow(/serial operation/);

    const cancelled = await m.cancelOperation('op-hang');
    expect(cancelled.state).toBe('cancelled');
    expect(cancelled.signal).toBe('SIGINT');
    expect(engine.interrupted).toBe(1);

    // Interactive PTY works once operation finishes (safe default: resize does not inject raw stty into stdin).
    const sentBeforePty = engine.sent.length;
    const term = m.openTerminal({ rows: 30, cols: 100 });
    expect(term.size()).toEqual({ rows: 30, cols: 100 });
    expect(engine.sent.length).toBe(sentBeforePty);
    // Operation cannot start while PTY is open.
    await expect(m.submitOperation('op-blocked', { command: { args: ['ls'] } })).rejects.toMatchObject({
      code: 'conflict',
    });

    const ptyOut: string[] = [];
    term.onData((chunk) => ptyOut.push(new TextDecoder().decode(chunk)));
    term.write('uname -a\n');
    await new Promise((r) => setTimeout(r, 10));
    expect(ptyOut.join('')).toContain('echo:uname -a\n');
    await term.close();

    // Explicit opt-in for stty resize injection on idle shell prompt.
    const sttyTerm = m.openTerminal({ rows: 40, cols: 120 }, { injectSttyResize: true });
    expect(engine.sent[engine.sent.length - 1]).toBe('stty rows 40 cols 120\n');
    await sttyTerm.close();

    // Closing Machine flushes workspace, destroys VM, and releases exclusive workspace lock.
    await m.close();
    expect(engine.destroyed).toBe(true);
    const reacquired = await wm.openWorkspace(ws.id, { exclusive: true });
    expect(new TextDecoder().decode(await reacquired.readFile('dist/artifact.txt'))).toBe('built-in-linux');
    await reacquired.close();
  });
});
