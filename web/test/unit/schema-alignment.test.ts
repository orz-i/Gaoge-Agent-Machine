import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import {
  isTerminalReceipt,
  MAX_OPERATION_INPUT,
  MAX_OPERATION_OUTPUT,
  MAX_OUTPUT_CHUNK,
  MAX_UPLOAD_BYTES,
  type OperationReceipt,
  type OperationState,
} from '../../src/types.js';

interface GamSchema {
  'x-gam-limits': {
    max_upload_bytes: number;
    max_operation_input_bytes: number;
    max_operation_output_bytes: number;
    max_output_chunk_bytes: number;
  };
  $defs: Record<
    string,
    {
      enum?: string[];
      properties?: Record<string, unknown>;
    }
  >;
}

describe('GAM v1 JSON Schema alignment (Go <-> Browser TypeScript)', () => {
  const schemaPath = resolve(__dirname, '../../../api/v1/schema.json');
  const schema = JSON.parse(readFileSync(schemaPath, 'utf8')) as GamSchema;

  it('matches canonical byte limits declared in api/v1/schema.json', () => {
    expect(MAX_UPLOAD_BYTES).toBe(schema['x-gam-limits'].max_upload_bytes);
    expect(MAX_OPERATION_INPUT).toBe(schema['x-gam-limits'].max_operation_input_bytes);
    expect(MAX_OPERATION_OUTPUT).toBe(schema['x-gam-limits'].max_operation_output_bytes);
    expect(MAX_OUTPUT_CHUNK).toBe(schema['x-gam-limits'].max_output_chunk_bytes);
  });

  it('matches OperationState enum and terminal semantics with Go api/v1', () => {
    const schemaStates = schema.$defs.OperationState?.enum ?? [];
    expect(schemaStates).toEqual([
      'accepted',
      'running',
      'succeeded',
      'failed',
      'cancelled',
      'unknown',
    ]);

    for (const s of schemaStates as OperationState[]) {
      const receipt: OperationReceipt = {
        id: 'op-1',
        machine_id: 'm-1',
        generation: 'g-1',
        state: s,
        accepted_at: new Date().toISOString(),
      };
      const expectedTerminal = s === 'succeeded' || s === 'failed' || s === 'cancelled';
      expect(isTerminalReceipt(receipt)).toBe(expectedTerminal);
    }
  });

  it('preserves canonical wire field names for Entry, OperationReceipt, OutputChunk and ProcessResult', () => {
    const entryProps = Object.keys(schema.$defs.Entry?.properties ?? {}).sort();
    expect(entryProps).toEqual(['directory', 'mode', 'name', 'size']);

    const receiptProps = Object.keys(schema.$defs.OperationReceipt?.properties ?? {}).sort();
    expect(receiptProps).toEqual([
      'accepted_at',
      'error',
      'exit_code',
      'finished_at',
      'generation',
      'id',
      'machine_id',
      'signal',
      'started_at',
      'state',
      'stderr_truncated',
      'stdout_truncated',
    ]);

    const chunkProps = Object.keys(schema.$defs.OutputChunk?.properties ?? {}).sort();
    expect(chunkProps).toEqual(['complete', 'data', 'next_offset']);

    const procProps = Object.keys(schema.$defs.ProcessResult?.properties ?? {}).sort();
    expect(procProps).toEqual(['cancelled', 'exit_code', 'finished_at', 'signal', 'started_at']);
  });
});
