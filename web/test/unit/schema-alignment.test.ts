import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import {
  fromWireCommand,
  fromWireTerminalSize,
  isTerminalReceipt,
  MAX_OPERATION_INPUT,
  MAX_OPERATION_OUTPUT,
  MAX_OUTPUT_CHUNK,
  MAX_UPLOAD_BYTES,
  toWireCommand,
  toWireMachine,
  toWireTerminalSize,
  type MachineInfo,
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
      required?: string[];
      properties?: Record<string, unknown>;
    }
  >;
}

describe('GAM v1 JSON Schema alignment (Go <-> Browser TypeScript)', () => {
  const schemaPath = resolve(__dirname, '../../../api/v1/schema.json');
  const schema = JSON.parse(readFileSync(schemaPath, 'utf8')) as GamSchema;

  it('matches canonical byte limits declared in api/v1/schema.json', () => {
    expect(schema['x-gam-limits'].max_upload_bytes).toBe(268435456);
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

  it('preserves canonical wire field names across core schema definitions', () => {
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

    const machineProps = Object.keys(schema.$defs.Machine?.properties ?? {}).sort();
    expect(machineProps).toEqual(['backend', 'browser', 'desktop', 'id', 'image', 'state', 'terminal', 'workspace']);

    const cmdProps = Object.keys(schema.$defs.Command?.properties ?? {}).sort();
    expect(cmdProps).toEqual(['Args', 'Dir']);

    const sizeProps = Object.keys(schema.$defs.TerminalSize?.properties ?? {}).sort();
    expect(sizeProps).toEqual(['Cols', 'Rows']);
  });

  it('round-trips Command, TerminalSize, and MachineInfo cleanly against Go api/v1 schema.json', () => {
    const assertMatchesSchema = (defName: string, obj: Record<string, unknown>) => {
      const def = schema.$defs[defName]!;
      for (const req of def.required ?? []) {
        expect(Object.prototype.hasOwnProperty.call(obj, req), `${defName} missing required ${req}`).toBe(true);
      }
      for (const key of Object.keys(obj)) {
        expect(Object.prototype.hasOwnProperty.call(def.properties ?? {}, key), `${defName} undocumented ${key}`).toBe(
          true,
        );
      }
    };

    const wireCmd = toWireCommand({ args: ['echo', 'hi'], dir: 'src', env: { FOO: '1' } });
    assertMatchesSchema('Command', wireCmd as unknown as Record<string, unknown>);
    expect(fromWireCommand(wireCmd)).toEqual({ args: ['echo', 'hi'], dir: 'src' });

    const wireSize = toWireTerminalSize({ rows: 30, cols: 100 });
    assertMatchesSchema('TerminalSize', wireSize as unknown as Record<string, unknown>);
    expect(fromWireTerminalSize(wireSize)).toEqual({ rows: 30, cols: 100 });

    const info: MachineInfo = {
      id: 'browser-wasi-1',
      backend: 'browser-wasi',
      state: 'running',
      workspace: 'gam-workspace-0123456789abcdef0123456789abcdef',
      generation: 'gen-1',
      terminal: false,
      browser: false,
      desktop: false,
    };
    const wireMachine = toWireMachine(info);
    assertMatchesSchema('Machine', wireMachine as unknown as Record<string, unknown>);
    expect((wireMachine as unknown as Record<string, unknown>).generation).toBeUndefined();
  });
});
