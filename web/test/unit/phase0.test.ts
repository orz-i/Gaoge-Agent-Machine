import { describe, expect, it } from 'vitest';
import { BundleCache } from '../../src/bundle-cache.js';
import { isGamError } from '../../src/errors.js';
import { sha256Hex, tryAcquireExclusiveLock } from '../../src/opfs.js';
import { operationLockName, OperationStore } from '../../src/operations.js';
import { MAX_OPERATION_INPUT, MAX_OPERATION_OUTPUT, MAX_UPLOAD_BYTES } from '../../src/types.js';
import { WorkspaceManager } from '../../src/workspace.js';
import { createMemoryStorageProvider } from './memory-storage.js';

describe('WorkspaceManager (Phase 0)', () => {
  it('supports lifecycle, file ops, exclusive cross-tier lock, and snapshot transfer', async () => {
    const storage = createMemoryStorageProvider();
    const wm = new WorkspaceManager(storage);

    const ws = await wm.createWorkspace();
    expect((await wm.listWorkspaces()).map((w) => w.id)).toEqual([ws.id]);

    const h1 = await wm.openWorkspace(ws.id);
    await h1.mkdirAll('sub/dir');
    await h1.writeFile('sub/dir/hello.txt', 'hello-gam');

    // Second writable mount must be rejected by cross-tier exclusive lock.
    await expect(wm.openWorkspace(ws.id)).rejects.toMatchObject({ code: 'workspace_locked' });
    // Removing a mounted workspace must also fail.
    await expect(wm.removeWorkspace(ws.id)).rejects.toMatchObject({ code: 'workspace_locked' });

    const list = await h1.list('sub/dir');
    expect(list).toEqual([{ name: 'hello.txt', directory: false, mode: '-rw-r--r--', size: 9 }]);
    expect(new TextDecoder().decode(await h1.readFile('sub/dir/hello.txt'))).toBe('hello-gam');

    // Path traversal rejected.
    await expect(h1.readFile('../escape.txt')).rejects.toMatchObject({ code: 'invalid_path' });

    // Upload limit enforced.
    const oversized = new Uint8Array(MAX_UPLOAD_BYTES + 1);
    await expect(h1.writeFile('big.bin', oversized)).rejects.toMatchObject({ code: 'too_large' });

    const snap = await h1.exportSnapshot();
    expect(new TextDecoder().decode(snap.get('sub/dir/hello.txt'))).toBe('hello-gam');

    await h1.close();

    // After closing first handle, another Machine tier can mount and read persisted files.
    const h2 = await wm.openWorkspace(ws.id);
    expect(new TextDecoder().decode(await h2.readFile('sub/dir/hello.txt'))).toBe('hello-gam');
    await h2.remove('sub');
    expect(await h2.list('.')).toEqual([]);
    await h2.close();

    await wm.removeWorkspace(ws.id);
    expect(await wm.listWorkspaces()).toEqual([]);
  });
});

describe('OperationStore (Phase 0)', () => {
  it('enforces dedupe, conflict, worker token fencing, output truncation, and unknown on dead lock', async () => {
    const storage = createMemoryStorageProvider();
    const ops = new OperationStore(storage);
    const ctx = { machineId: 'm1', generation: 'gen1', workspace: 'gam-workspace-0123456789abcdef0123456789abcdef' };

    // Oversized input rejected.
    await expect(
      ops.reserve(ctx, 'op-big', { command: { args: ['echo'] }, input: new Uint8Array(MAX_OPERATION_INPUT + 1) }),
    ).rejects.toMatchObject({ code: 'too_large' });

    // Reserve + hold Web Lock simulating live worker.
    const r1 = await ops.reserve(ctx, 'job-1', { command: { args: ['echo', 'hi'] } });
    expect(r1.deduplicated).toBe(false);
    expect(r1.receipt.state).toBe('accepted');

    const lock = await tryAcquireExclusiveLock(storage.locks, operationLockName('job-1'));
    expect(lock).not.toBeNull();
    await ops.markRunning('job-1', r1.workerToken);

    // Identical request deduplicates.
    const dup = await ops.reserve(ctx, 'job-1', { command: { args: ['echo', 'hi'] } });
    expect(dup.deduplicated).toBe(true);
    expect(dup.receipt.state).toBe('running');

    // Conflicting request rejected with existing receipt attached.
    let conflictErr: unknown;
    try {
      await ops.reserve(ctx, 'job-1', { command: { args: ['echo', 'other'] } });
    } catch (err) {
      conflictErr = err;
    }
    expect(isGamError(conflictErr, 'conflict')).toBe(true);
    if (isGamError(conflictErr)) {
      expect(conflictErr.receipt?.id).toBe('job-1');
      expect(conflictErr.receipt?.state).toBe('running');
    }

    // Wrong worker token is fenced.
    await expect(ops.markRunning('job-1', 'wrong-token')).rejects.toMatchObject({ code: 'conflict' });

    // Append output up to 8 MiB limit and verify truncation flag.
    const chunkA = new Uint8Array(MAX_OPERATION_OUTPUT - 2).fill(65);
    const aRes = await ops.appendOutput('job-1', 'stdout', chunkA, 0);
    expect(aRes).toEqual({ written: MAX_OPERATION_OUTPUT - 2, truncated: false });
    const chunkB = new TextEncoder().encode('BCDEF');
    const bRes = await ops.appendOutput('job-1', 'stdout', chunkB, aRes.written);
    expect(bRes).toEqual({ written: 2, truncated: true });

    // Simulate worker crash: release Web Lock without writing terminal receipt.
    await lock!.release();
    const afterCrash = await ops.query('job-1');
    expect(afterCrash.state).toBe('unknown');

    // Read tail offset after unknown.
    const tail = await ops.readOutput('job-1', 'stdout', MAX_OPERATION_OUTPUT - 4, 16);
    expect(new TextDecoder().decode(tail.data)).toBe('AABC');
    expect(tail.next_offset).toBe(MAX_OPERATION_OUTPUT);
    expect(tail.complete).toBe(true);
  });
});

describe('BundleCache (Phase 0)', () => {
  it('verifies SHA-256, caches in OPFS, and rejects tampered bytes', async () => {
    const storage = createMemoryStorageProvider();
    const payload = new Uint8Array([0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00]);
    const digest = await sha256Hex(payload);

    let fetchCalls = 0;
    const cache = new BundleCache(storage, async () => {
      fetchCalls++;
      return {
        ok: true,
        status: 200,
        async arrayBuffer() {
          return payload.buffer.slice(0);
        },
      };
    });

    const first = await cache.resolve({ name: 'test.wasm', url: 'https://example.invalid/test.wasm', sha256: digest });
    expect(first.fromCache).toBe(false);
    expect(fetchCalls).toBe(1);

    const second = await cache.resolve({ name: 'test.wasm', url: 'https://example.invalid/test.wasm', sha256: digest });
    expect(second.fromCache).toBe(true);
    expect(fetchCalls).toBe(1);
    expect(await cache.list()).toEqual([digest]);

    // Tampered payload rejected and not cached.
    const badDigest = '0'.repeat(64);
    await expect(
      cache.resolve({ name: 'tampered.wasm', bytes: payload, sha256: badDigest }),
    ).rejects.toMatchObject({ code: 'integrity_mismatch' });
    expect(await cache.list()).toEqual([digest]);
  });
});
