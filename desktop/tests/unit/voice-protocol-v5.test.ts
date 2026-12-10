// conch.voice_control.v5 as the desktop owner speaks it (issue #2557): every
// v5 golden of pkg/schema/testdata/voice-control-v5 built or read byte for
// byte, and every event case of Go's conformance document read with Go's
// verdict. No helper process.
import { readdirSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

import {
  OWNER_VERSIONS_SHARE_AUDIO,
  OWNER_VERSIONS,
  OWNER_VERSIONS_PRESENCE,
  SCHEMA_V2,
  SCHEMA_V3,
  SCHEMA_V4,
  SCHEMA_V5,
  command,
  encodeCommand,
  negotiate,
  parseEventV3,
  startCommand,
  type Command,
  type ShareTarget,
} from '../../main/voice/protocol.ts';
import type { VoiceControlHelloV1 } from '../../../web/src/schema/generated.ts';
import { fixture, readFixture } from './voice-support.ts';

const dir = 'voice-control-v5';
const line = (value: unknown): Buffer => Buffer.from(JSON.stringify(value));

interface Case {
  readonly name: string;
  readonly direction: 'command' | 'event';
  readonly line: string;
  readonly want: { readonly result: 'accept' | 'refuse'; readonly code?: string };
}

describe('v5 commands', () => {
  const targets: [string, ShareTarget][] = [
    ['command-set-share-audio-window.json', { kind: 'window', title: 'Big Buck Bunny — Mozilla Firefox' }],
    ['command-set-share-audio-app.json', { kind: 'app', name: 'Jellyfin Media Player' }],
    // The picked window with no title: the application scope and nothing to match.
    ['command-set-share-audio-application.json', { kind: 'window' }],
    ['command-set-share-audio-system.json', { kind: 'system' }],
  ];

  it.each(targets)('builds %s byte for byte from its target', (file, target) => {
    const golden = readFixture<{ id: number; application_name: string } & Record<string, unknown>>(`${dir}/${file}`);
    const c = command(SCHEMA_V5, golden.id, { kind: 'set_share_audio', capturing: true, applicationName: golden.application_name, target });
    expect(c).not.toBeNull();
    expect(JSON.parse(encodeCommand(c as Command).toString())).toEqual(golden);
  });

  it('builds the stop and the start of a channel', () => {
    const stop = readFixture<{ id: number }>(`${dir}/command-set-share-audio-stop.json`);
    expect(JSON.parse(encodeCommand(command(SCHEMA_V5, stop.id, { kind: 'set_share_audio', capturing: false }) as Command).toString())).toEqual(stop);
    const start = readFixture<Record<string, unknown>>(`${dir}/command-start-channel.json`);
    const built = startCommand(SCHEMA_V5, 1, { server: 'https://conch.example.org', channel: 'general', principalId: 7, muted: false, deafened: false });
    expect(JSON.parse(encodeCommand(built as Command).toString())).toEqual({ ...start, credential: 'env' });
  });

  it('carries every other command over from v4 in v5', () => {
    for (const want of [{ kind: 'set_mute', muted: true }, { kind: 'leave' }, { kind: 'set_share_audio_mute', muted: true }, { kind: 'get_state' }] as const) {
      const c = command(SCHEMA_V5, 9, want);
      expect(c?.schema).toBe(SCHEMA_V5);
      expect(() => encodeCommand(c as Command)).not.toThrow();
    }
  });

  it('v3 and v4 cannot name an application: an application target is no command there', () => {
    for (const version of [SCHEMA_V3, SCHEMA_V4] as const) {
      for (const target of [{ kind: 'window', title: 'x' }, { kind: 'window' }, { kind: 'app', name: 'Firefox' }] as const) {
        expect(command(version, 2, { kind: 'set_share_audio', capturing: true, applicationName: 'Conch', target })).toBeNull();
      }
    }
  });

  it('refuses to write a v5 share command the helper must refuse', () => {
    const app = command(SCHEMA_V5, 4, { kind: 'set_share_audio', capturing: true, applicationName: 'Conch', target: { kind: 'app', name: 'Firefox' } }) as unknown as Record<string, unknown>;
    const system = command(SCHEMA_V5, 5, { kind: 'set_share_audio', capturing: true, applicationName: 'Conch', target: { kind: 'system' } }) as unknown as Record<string, unknown>;
    const refused = [
      { ...app, window: 'Firefox' },
      { ...app, app: '' },
      { ...app, app: ' Firefox' },
      { ...app, app: 'Fire\u202efox' },
      { ...app, app: 'x'.repeat(65) },
      { ...app, application_name: undefined },
      { ...system, app: 'Firefox' },
      { ...system, window: 'Firefox' },
      { ...app, window: 'x'.repeat(513), app: undefined },
      { ...app, capturing: false },
    ];
    for (const c of refused) expect(() => encodeCommand(c as unknown as Command), JSON.stringify(c)).toThrow();
    expect(() => encodeCommand(app as unknown as Command)).not.toThrow();
    expect(() => encodeCommand(system as unknown as Command)).not.toThrow();
  });

  it('a share-sound owner offers v5 first and takes it from a v5 helper, v3 from an older one', () => {
    const hello = readFixture<VoiceControlHelloV1>(`${dir}/event-hello-v1-to-v5.json`);
    expect(negotiate(hello, OWNER_VERSIONS_SHARE_AUDIO)).toBe(SCHEMA_V5);
    expect(negotiate({ ...hello, versions: hello.versions.filter((v) => v !== SCHEMA_V5) }, OWNER_VERSIONS_SHARE_AUDIO)).toBe(SCHEMA_V3);
  });

  it('offers v5 for the native microphone SID and v2 for the fallback owner', () => {
    const hello = readFixture<VoiceControlHelloV1>(`${dir}/event-hello-v1-to-v5.json`);
    expect(negotiate(hello, OWNER_VERSIONS_PRESENCE)).toBe(SCHEMA_V5);
    expect(negotiate(hello, OWNER_VERSIONS)).toBe(SCHEMA_V2);
  });
});

describe('v5 events', () => {
  const states = readdirSync(fixture(dir)).filter((f) => f.startsWith('event-state-'));

  it('finds them', () => {
    expect(states).toHaveLength(8);
  });

  it('passes on the helper’s participant SID even with share audio off', () => {
    const golden = readFixture<Record<string, unknown>>(`${dir}/event-state-share-audio-off.json`);
    expect(parseEventV3(line({ ...golden, participant_sid: 'PA_mic' }), SCHEMA_V5)).toMatchObject({
      ok: true, event: { kind: 'state', participantSid: 'PA_mic' },
    });
  });

  it.each(states)('reads %s with its selection', (file) => {
    const golden = readFixture<Record<string, unknown>>(`${dir}/${file}`);
    const parsed = parseEventV3(line(golden), SCHEMA_V5);
    expect(parsed.ok, file).toBe(true);
    if (!parsed.ok || parsed.event.kind !== 'state') throw new Error('not a state');
    const selection = 'selection' in parsed.event ? parsed.event.selection : undefined;
    if (golden['share_audio'] !== 'on') {
      expect(selection).toBeUndefined();
      return;
    }
    expect(selection).toEqual({
      selection: golden['share_audio_selection'],
      ...(golden['share_audio_app'] === undefined ? {} : { app: golden['share_audio_app'] }),
      apps: golden['share_audio_apps'],
    });
  });

  const cases = readFixture<{ cases: Case[] }>(`${dir}/cases.json`).cases.filter((c) => c.direction === 'event');

  it.each(cases.map((c) => [c.name, c] as const))('%s: Go’s verdict', (_name, c) => {
    const parsed = parseEventV3(Buffer.from(c.line), SCHEMA_V5);
    if (c.want.result === 'accept') {
      expect(parsed.ok).toBe(true);
    } else {
      expect(parsed.ok).toBe(false);
      if (!parsed.ok) expect(parsed.code).toBe(c.want.code);
    }
  });

  it('a v4 session never reads a selection', () => {
    const golden = readFixture<Record<string, unknown>>(`${dir}/event-state-share-audio-app.json`);
    const parsed = parseEventV3(line({ ...golden, schema: SCHEMA_V4 }), SCHEMA_V4);
    expect(parsed.ok && parsed.event.kind === 'state' && 'selection' in parsed.event ? parsed.event.selection : undefined).toBeUndefined();
  });
});
