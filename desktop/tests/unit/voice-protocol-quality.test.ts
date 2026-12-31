// get_call_quality and call_quality (issue #2826) against pkg/schema's golden
// and conformance fixtures: v4's own, and the same carried into v5 and v6.
import { describe, expect, it } from 'vitest';

import type { VoiceControlHelloV1 } from '../../../web/src/schema/generated.ts';
import {
  SCHEMA_V1,
  SCHEMA_V2,
  SCHEMA_V3,
  SCHEMA_V4,
  SCHEMA_V5,
  SCHEMA_V6,
  Tracker,
  command,
  encodeCommand,
  parseEventV3,
  type Command,
} from '../../main/voice/protocol.ts';
import { readFixture } from './voice-support.ts';

const dir = 'voice-control-v4';
const later = [SCHEMA_V4, SCHEMA_V5, SCHEMA_V6] as const;

interface Case {
  readonly name: string;
  readonly direction: 'command' | 'event';
  readonly line: string;
  readonly want: { readonly result: 'accept' | 'refuse' | 'skip'; readonly code?: string };
}

const bytes = (doc: unknown): Buffer => Buffer.from(JSON.stringify(doc));

describe.each(later)('call quality in %s', (schema) => {
  it('asks with the golden command', () => {
    const golden = readFixture<{ id: number }>(`${dir}/command-get-call-quality.json`);
    const line = encodeCommand(command(schema, golden.id, { kind: 'get_call_quality' }) as Command).toString();
    expect(JSON.parse(line)).toEqual({ ...golden, schema });
    expect(() => encodeCommand({ ...golden, schema, id: 0 } as unknown as Command)).toThrow(/^voice: refusing to write get_call_quality/);
  });

  it.each(['event-call-quality', 'event-call-quality-partial', 'event-call-quality-no-metrics'])('reads %s', (name) => {
    const golden = readFixture<{ seq: number }>(`${dir}/${name}.json`);
    expect(parseEventV3(bytes({ ...golden, schema }), schema)).toEqual({ ok: true, event: { kind: 'call_quality', seq: golden.seq, quality: golden } });
  });

  const cases = readFixture<{ cases: Case[] }>(`${dir}/cases-diagnostics-and-call-quality.json`).cases
    .filter((c) => c.direction === 'event' && c.line.includes('"call_quality"'));
  it('has cases to read', () => { expect(cases.length).toBeGreaterThan(3); });
  it.each(cases.map((c) => [c.name, c] as const))('%s: Go’s verdict', (_name, c) => {
    const parsed = parseEventV3(Buffer.from(c.line.replaceAll(SCHEMA_V4, schema)), schema);
    if (c.want.result === 'accept') expect(parsed).toMatchObject({ ok: true, event: { kind: 'call_quality' } });
    else expect(parsed).toMatchObject({ ok: false, code: c.want.code });
  });
});

describe('call quality before v4', () => {
  it('is never asked for', () => {
    for (const version of [SCHEMA_V1, SCHEMA_V2, SCHEMA_V3] as const) expect(command(version, 2, { kind: 'get_call_quality' })).toBeNull();
  });

  it('is an unknown event', () => {
    const golden = readFixture<{ seq: number }>(`${dir}/event-call-quality.json`);
    expect(parseEventV3(bytes({ ...golden, schema: SCHEMA_V3 }))).toEqual({ ok: true, event: { kind: 'unknown', seq: golden.seq } });
  });
});

it('a call_quality before any command breaks the stream rules, as every other answer', () => {
  const tracker = new Tracker();
  const hello = readFixture<VoiceControlHelloV1>('voice-control-v6/event-hello-v1-to-v6.json');
  expect(tracker.read(bytes({ ...hello, seq: 1 })).ok).toBe(true);
  tracker.version = SCHEMA_V6;
  const golden = readFixture<Record<string, unknown>>(`${dir}/event-call-quality.json`);
  expect(tracker.read(bytes({ ...golden, schema: SCHEMA_V6, seq: 2 }))).toMatchObject({ ok: false });
});
