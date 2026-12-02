import { describe, expect, it } from 'vitest';
import { isGamError } from '../../src/errors.js';
import {
  normalizeRelativePath,
  resolveSandboxPath,
  splitRelativePath,
  validateOperationId,
  validateWorkspaceId,
} from '../../src/path.js';

describe('normalizeRelativePath', () => {
  it('accepts valid relative paths and root markers', () => {
    expect(normalizeRelativePath('.')).toBe('');
    expect(normalizeRelativePath('./')).toBe('');
    expect(normalizeRelativePath('a/b/c.txt')).toBe('a/b/c.txt');
    expect(normalizeRelativePath('./a/./b/../c.txt')).toBe('a/c.txt');
    expect(splitRelativePath('.')).toEqual([]);
    expect(splitRelativePath('dir/file.txt')).toEqual(['dir', 'file.txt']);
  });

  it('rejects traversal, absolute paths, NUL bytes and backslashes', () => {
    const bad = ['', '/', '/etc/passwd', '../secret', 'a/../../b', 'a\\b', 'a\0b', 'C:/Windows'];
    for (const p of bad) {
      let caught: unknown;
      try {
        normalizeRelativePath(p);
      } catch (err) {
        caught = err;
      }
      expect(isGamError(caught, 'invalid_path'), `expected invalid_path for ${JSON.stringify(p)}`).toBe(true);
    }
  });
});

describe('resolveSandboxPath', () => {
  it('resolves relative and /workspace-prefixed paths inside sandbox', () => {
    expect(resolveSandboxPath('/workspace')).toBe('');
    expect(resolveSandboxPath('/workspace/sub/a.txt')).toBe('sub/a.txt');
    expect(resolveSandboxPath('a.txt', 'sub')).toBe('sub/a.txt');
    expect(resolveSandboxPath('../b.txt', 'sub')).toBe('b.txt');
  });

  it('rejects escaping /workspace', () => {
    for (const p of ['/etc/passwd', '/gam-state/operations/x', '../outside', '/workspace/../gam-state']) {
      expect(() => resolveSandboxPath(p, '')).toThrow(/escape|invalid|relative/);
    }
  });
});

describe('ID validators', () => {
  it('validates operation IDs matching GAM Go rules', () => {
    expect(validateOperationId('job-1_A')).toBe('job-1_A');
    for (const bad of ['', '-bad', 'a/b', 'NUL', 'con', 'COM1', 'x'.repeat(129)]) {
      let caught: unknown;
      try {
        validateOperationId(bad);
      } catch (err) {
        caught = err;
      }
      expect(isGamError(caught, 'invalid_id'), `expected invalid_id for ${JSON.stringify(bad)}`).toBe(true);
    }
  });

  it('validates workspace IDs', () => {
    const valid = 'gam-workspace-0123456789abcdef0123456789abcdef';
    expect(validateWorkspaceId(valid)).toBe(valid);
    expect(() => validateWorkspaceId('workspace-1')).toThrow();
  });
});
