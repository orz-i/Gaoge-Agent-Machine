import { GamError } from './errors.js';
import { OPERATION_ID_RE, WORKSPACE_ID_RE } from './types.js';

const WINDOWS_RESERVED_RE = /^(con|prn|aux|nul|com[1-9]|lpt[1-9])$/i;

/**
 * Normalizes a workspace-relative POSIX path and rejects absolute paths,
 * parent traversals (`..`), NUL bytes, and backslashes.
 * Returns `""` for the workspace root (`.` or `./`).
 */
export function normalizeRelativePath(raw: string): string {
  if (typeof raw !== 'string' || raw.length === 0) {
    throw new GamError('invalid_path', 'path must be relative to the workspace');
  }
  if (raw.includes('\0') || raw.includes('\\')) {
    throw new GamError('invalid_path', 'path contains invalid characters');
  }
  if (raw.startsWith('/') || /^[A-Za-z]:/.test(raw)) {
    throw new GamError('invalid_path', 'path must be relative to the workspace');
  }

  const parts = raw.split('/');
  const stack: string[] = [];
  for (const part of parts) {
    if (part === '' || part === '.') {
      continue;
    }
    if (part === '..') {
      if (stack.length === 0) {
        throw new GamError('invalid_path', 'path escapes workspace root');
      }
      stack.pop();
      continue;
    }
    stack.push(part);
  }
  return stack.join('/');
}

/**
 * Splits a validated relative path into segments; empty array means workspace root.
 */
export function splitRelativePath(raw: string): string[] {
  const clean = normalizeRelativePath(raw);
  return clean === '' ? [] : clean.split('/');
}

/**
 * Resolves a path inside the sandboxed WASI root (`/workspace`).
 * Accepts either a relative path (joined with cwd) or an absolute `/workspace/...` path.
 */
export function resolveSandboxPath(raw: string, cwd = ''): string {
  if (typeof raw !== 'string' || raw.length === 0 || raw.includes('\0') || raw.includes('\\')) {
    throw new GamError('invalid_path', 'invalid sandbox path');
  }
  if (raw === '/workspace' || raw === '/workspace/') {
    return '';
  }
  if (raw.startsWith('/workspace/')) {
    return normalizeRelativePath(raw.slice('/workspace/'.length));
  }
  if (raw.startsWith('/')) {
    throw new GamError('invalid_path', 'path escapes /workspace sandbox');
  }
  const cleanCwd = cwd === '' || cwd === '.' ? '' : normalizeRelativePath(cwd);
  const combined = cleanCwd === '' ? raw : `${cleanCwd}/${raw}`;
  return normalizeRelativePath(combined);
}

/**
 * Validates a GAM Operation ID, aligning with Go Core's `operationID` regexp
 * and rejecting Windows reserved device names for cross-platform parity.
 */
export function validateOperationId(id: string): string {
  if (typeof id !== 'string' || !OPERATION_ID_RE.test(id) || WINDOWS_RESERVED_RE.test(id)) {
    throw new GamError('invalid_id', `invalid operation ID: ${String(id)}`);
  }
  return id;
}

export function validateWorkspaceId(id: string): string {
  if (typeof id !== 'string' || !WORKSPACE_ID_RE.test(id)) {
    throw new GamError('not_found', `unmanaged workspace ID: ${String(id)}`);
  }
  return id;
}
