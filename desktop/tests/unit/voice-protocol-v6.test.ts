// conch.voice_control.v6 as the desktop owner speaks it (issue #3576): v5 and
// set_volumes. Every v6 golden of pkg/schema/testdata/voice-control-v6 built
// byte for byte, every command case of the shared conformance document held to
// the owner's own check before a line is written, and every event case of v5's
// and v6's read with Go's verdict. No helper process.
import { describe, expect, it } from 'vitest';

import {
  OWNER_VERSIONS_PRESENCE,
  OWNER_VERSIONS_SHARE_AUDIO,
  SCHEMA_V1,
  SCHEMA_V2,
  SCHEMA_V3,
  SCHEMA_V4,
  SCHEMA_V5,
  SCHEMA_V6,
  Tracker,
  command,
  encodeCommand,
  negotiate,
  parseEventV3,
  startCommand,
  validVolume,
  type Command,
} from '../../main/voice/protocol.ts';
import { VOICE_CONTROL_MAX_ID, VOICE_CONTROL_MAX_LINE_BYTES, VOICE_CONTROL_MAX_VOLUMES_PER_LINE, type VoiceControlHelloV1 } from '../../../web/src/schema/generated.ts';
import { readFixture } from './voice-support.ts';

const dir = 'voice-control-v6';

interface Golden {
  readonly id: number;
  readonly volumes: readonly { readonly principal_id: number; readonly volume_percent: number }[];
  readonly more: boolean;
}

interface Case {
  readonly name: string;
  readonly direction: 'command' | 'event';
  readonly line: string;
  readonly want: { readonly result: 'accept' | 'refuse' | 'skip'; readonly code?: string };
}

describe('v6 commands', () => {
  it.each(['command-set-volumes.json', 'command-set-volumes-more.json', 'command-set-volumes-none.json'])('builds %s', (file) => {
    const golden = readFixture<Golden>(`${dir}/${file}`);
    const c = command(SCHEMA_V6, golden.id, {
      kind: 'set_volumes',
      volumes: golden.volumes.map((v) => ({ principalId: v.principal_id, percent: v.volume_percent })),
      more: golden.more,
    });
    expect(encodeCommand(c as Command).toString()).toBe(`${JSON.stringify(golden)}\n`);
  });

  it('builds the start of a channel', () => {
    const start = readFixture<Record<string, unknown>>(`${dir}/command-start-channel.json`);
    const built = startCommand(SCHEMA_V6, 1, { server: 'https://conch.example.org', channel: 'general', principalId: 7, muted: false, deafened: false });
    expect(JSON.parse(encodeCommand(built as Command).toString())).toEqual({ ...start, credential: 'env' });
  });

  it('carries every v5 command over, an application’s share sound included', () => {
    for (const want of [
      { kind: 'set_mute', muted: true }, { kind: 'set_deafen', deafened: true }, { kind: 'leave' }, { kind: 'get_state' },
      { kind: 'set_devices', input: 'Mic' }, { kind: 'set_talk_mode', talkMode: 'open' }, { kind: 'set_share_audio_mute', muted: true },
      { kind: 'set_share_audio', capturing: true, applicationName: 'Conch', target: { kind: 'app', name: 'Firefox' } }, { kind: 'set_share_audio', capturing: false },
    ] as const) {
      const v6 = JSON.parse(encodeCommand(command(SCHEMA_V6, 9, want) as Command).toString()) as Record<string, unknown>;
      const v5 = JSON.parse(encodeCommand(command(SCHEMA_V5, 9, want) as Command).toString()) as Record<string, unknown>;
      expect(v6).toEqual({ ...v5, schema: SCHEMA_V6 });
    }
  });

  it('no older version has set_volumes', () => {
    for (const version of [SCHEMA_V1, SCHEMA_V2, SCHEMA_V3, SCHEMA_V4, SCHEMA_V5] as const) {
      expect(command(version, 2, { kind: 'set_volumes', volumes: [], more: false })).toBeNull();
    }
  });

  // What a parsed document no longer shows: how a number is spelled, and a key
  // given twice. The owner writes with JSON.stringify, which can say neither;
  // the helper's reader and Go's are held to them.
  const spelling = new Set([
    'set_volumes of a principal with an exponent',
    'set_volumes to a whole number written with a point',
    'set_volumes with a field given twice in an entry',
    'set_volumes with a field given twice',
  ]);
  // Every reader lets a field it does not know pass, so that a later release
  // may add one. A writer adds none: the owner's check holds it to its own.
  const undeclared = new Set(['set_volumes with a field not declared in an entry', 'set_volumes with a field not declared']);
  const cases = readFixture<{ cases: Case[] }>(`${dir}/cases.json`).cases.filter((c) => c.direction === 'command');

  it.each(cases.map((c) => [c.name, c] as const))('%s: Go’s verdict before a line is written', (name, c) => {
    const write = () => encodeCommand(JSON.parse(c.line) as Command);
    if ((c.want.result === 'accept' && !undeclared.has(name)) || spelling.has(name)) expect(write).not.toThrow();
    else expect(write).toThrow(/^voice: refusing to write/);
  });

  it('a refusal repeats no person and no volume', () => {
    const bad = command(SCHEMA_V6, 2, { kind: 'set_volumes', volumes: [{ principalId: 424242, percent: 313 }], more: false }) as Command;
    expect(() => encodeCommand(bad)).toThrow('voice: refusing to write set_volumes: set_volumes holds an entry out of range');
  });

  it('the longest list fits in a line whatever the ids are', () => {
    const volumes = Array.from({ length: VOICE_CONTROL_MAX_VOLUMES_PER_LINE }, (_, i) => ({ principalId: VOICE_CONTROL_MAX_ID - i, percent: 100 }));
    const line = encodeCommand(command(SCHEMA_V6, VOICE_CONTROL_MAX_ID, { kind: 'set_volumes', volumes, more: false }) as Command);
    expect(line.length - 1).toBeLessThanOrEqual(VOICE_CONTROL_MAX_LINE_BYTES);
  });

  it.each([
    [1, 0, true], [VOICE_CONTROL_MAX_ID, 100, true], [0, 50, false], [-1, 50, false], [1.5, 50, false], [VOICE_CONTROL_MAX_ID + 1, 50, false], ['7', 50, false],
    [7, -1, false], [7, 101, false], [7, 0.5, false], [7, -0, false], [7, Number.NaN, false], [7, '50', false], [7, null, false], [undefined, undefined, false],
  ] as const)('validVolume(%s, %s) is %s', (principal, percent, want) => {
    expect(validVolume(principal, percent)).toBe(want);
  });
});

describe('v6 negotiation', () => {
  const hello = readFixture<VoiceControlHelloV1>(`${dir}/event-hello-v1-to-v6.json`);
  const older = readFixture<VoiceControlHelloV1>('voice-control-v5/event-hello-v1-to-v5.json');

  it.each([['with share sound', OWNER_VERSIONS_SHARE_AUDIO], ['without it', OWNER_VERSIONS_PRESENCE]] as const)('takes v6 from a v6 helper and v5 from an older one, %s', (_name, offered) => {
    expect(negotiate(hello, offered)).toBe(SCHEMA_V6);
    expect(negotiate(older, offered)).toBe(SCHEMA_V5);
  });

  it('an owner of before v6 still finds v5 in a v6 helper’s hello', () => {
    expect(negotiate(hello, [SCHEMA_V5, SCHEMA_V3, SCHEMA_V2, SCHEMA_V1])).toBe(SCHEMA_V5);
  });
});

describe('v6 events', () => {
  const own = readFixture<{ cases: Case[] }>(`${dir}/cases.json`).cases;
  const carried = readFixture<{ cases: Case[] }>('voice-control-v5/cases.json').cases
    // A v5 line in a v6 session is another session's.
    .map((c) => ({ ...c, name: `v5’s ${c.name}`, line: c.line.replaceAll(SCHEMA_V5, SCHEMA_V6) }));
  const cases = [...own, ...carried].filter((c) => c.direction === 'event');

  it.each(cases.map((c) => [c.name, c] as const))('%s: Go’s verdict', (_name, c) => {
    const parsed = parseEventV3(Buffer.from(c.line), SCHEMA_V6);
    if (c.want.result === 'refuse') {
      expect(parsed.ok).toBe(false);
      if (!parsed.ok) expect(parsed.code).toBe(c.want.code);
      return;
    }
    expect(parsed.ok).toBe(true);
    if (c.want.result === 'skip' && parsed.ok) expect(parsed.event.kind).toBe('unknown');
  });

  it('a v5 line in a v6 session is refused, and the reverse', () => {
    const state = (schema: string) => Buffer.from(JSON.stringify({ ...readFixture<Record<string, unknown>>('voice-control-v5/event-state-share-audio-app.json'), schema }));
    expect(parseEventV3(state(SCHEMA_V5), SCHEMA_V6)).toMatchObject({ ok: false, code: 'unknown_schema' });
    expect(parseEventV3(state(SCHEMA_V6), SCHEMA_V5)).toMatchObject({ ok: false, code: 'unknown_schema' });
  });

  it('the tracker reads a v6 session, its share sound and the microphone’s SID', () => {
    const tracker = new Tracker();
    expect(tracker.read(Buffer.from(JSON.stringify(readFixture(`${dir}/event-hello-v1-to-v6.json`)))).ok).toBe(true);
    tracker.version = SCHEMA_V6;
    tracker.written(command(SCHEMA_V6, 1, { kind: 'set_volumes', volumes: [], more: false }) as Command);
    expect(tracker.read(Buffer.from(JSON.stringify({ schema: SCHEMA_V6, kind: 'ack', seq: 2, id: 1, ok: true })))).toMatchObject({ ok: true, acked: 'set_volumes' });
    const state = { ...readFixture<Record<string, unknown>>('voice-control-v5/event-state-share-audio-app.json'), schema: SCHEMA_V6, participant_sid: 'PA_mic', seq: 3 };
    const read = tracker.read(Buffer.from(JSON.stringify(state)));
    expect(read).toMatchObject({ ok: true, event: { kind: 'state', participantSid: 'PA_mic', selection: { selection: 'app' } } });
  });
});
