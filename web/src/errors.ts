import type { OperationReceipt } from './types.js';

export type GamErrorCode =
  | 'invalid_path'
  | 'too_large'
  | 'invalid_id'
  | 'not_found'
  | 'conflict'
  | 'outcome_unknown'
  | 'workspace_locked'
  | 'unsupported_capability'
  | 'integrity_mismatch'
  | 'closed'
  | 'denied'
  | 'internal';

export class GamError extends Error {
  readonly code: GamErrorCode;
  readonly receipt?: OperationReceipt;

  constructor(code: GamErrorCode, message: string, options?: { cause?: unknown; receipt?: OperationReceipt }) {
    super(message, options?.cause !== undefined ? { cause: options.cause } : undefined);
    this.name = 'GamError';
    this.code = code;
    this.receipt = options?.receipt;
  }
}

export function isGamError(err: unknown, code?: GamErrorCode): err is GamError {
  if (!(err instanceof GamError)) {
    return false;
  }
  return code === undefined || err.code === code;
}
