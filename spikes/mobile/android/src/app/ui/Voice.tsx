// The voice screen: presence, the hand-off warning, Join and Leave, hold to
// talk, mute, deafen, the open microphone and listen-only. The minimum the
// matrix needs (#1109: production UI is M2's).
import { useSyncExternalStore, useEffect, useLayoutEffect, useState } from 'react';
import { DeviceEventEmitter, Text, View } from 'react-native';
import { useTrackVolume } from '@livekit/react-native';
import type { LocalAudioTrack } from 'livekit-client';
import { developmentNotice } from '../../logic/development';
import { noSamplesLine } from '../../logic/openMicrophone';
import { closedShort, markOf, mutedShort, personWords, sayLine, serverMuted, type MuteSays, type VoicePerson } from '../../logic/serverMute';
import { guardTime, joinButton, TalkPress, TapGuard } from '../joinButton';
import { client, controller, micStore, principal } from '../services';
import { useVoiceState } from './useVoiceState';
import { Button, Note, Screen, colours, styles } from './common';
import { MuteMark } from './Marks';
import { CameraControl, CameraGrid } from '../camera/Grid';

const noNames: ReadonlyMap<number, string> = new Map();

// Voice presence reports principal IDs. Resolve them against this channel's
// members and refresh while the screen is open for people who join or rename.
function useMemberNames(channel: string): ReadonlyMap<number, string> {
  const [result, setResult] = useState<{ channel: string; names: ReadonlyMap<number, string> }>();
  useEffect(() => {
    let closed = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const read = async (): Promise<void> => {
      const reply = await client.members(channel);
      if (closed) return;
      if (reply.ok) {
        const names = new Map<number, string>();
        for (const { principal_id, name, guest } of reply.value.members) {
          const label = guest === undefined ? name : guest.label ? `Guest: ${guest.label} · ${guest.tag}` : guest.handle;
          if (label) names.set(principal_id, label);
        }
        setResult({ channel, names });
      }
      timer = setTimeout(() => void read(), 15_000);
    };
    void read();
    return () => {
      closed = true;
      clearTimeout(timer);
    };
  }, [channel]);
  return result?.channel === channel ? result.names : noNames;
}

// Reads the microphone's level for the open microphone. Rendered only in the
// open mode while connected. The hook starts the SDK's level meter, the only one
// in the app, and renders again only when the level changes. The meter's event
// comes with every sample, so that a silent microphone differs from a dead one.
function LevelProbe(props: { track: LocalAudioTrack }) {
  useTrackVolume(props.track);
  useEffect(() => {
    const meter = DeviceEventEmitter.addListener('LK_VOLUME_PROCESSED', (e: { volume?: unknown }) => {
      if (typeof e.volume === 'number') controller.level(e.volume);
    });
    return () => {
      meter.remove();
    };
  }, []);
  return null;
}

// shut is what stands on the control while the microphone is closed: it says so
// in place of an invitation to talk, and never "Talking". settled: the control is
// no longer so new that a touch may be meant for what was there before.
function HoldToTalk(props: { enabled: boolean; open: boolean; shut: string | null; settled: boolean }) {
  const { enabled, settled } = props;
  const [press] = useState(() => new TalkPress());
  const [waiting, setWaiting] = useState(false);
  useEffect(() => {
    if (!settled) return;
    if (press.settle(enabled)) controller.press();
    setWaiting(false);
    // Only the end of the guard time: a press never starts because the
    // microphone was opened again under the finger.
  }, [settled]);
  const shut = props.shut ?? (waiting && enabled ? 'Keep holding' : null);
  const lit = enabled && shut === null;
  return (
    <View
      accessible
      accessibilityRole="button"
      accessibilityLabel={shut === null ? 'Hold to talk' : 'Hold to talk. ' + shut}
      accessibilityHint={shut === null ? 'Press and hold to talk. Release to stop.' : undefined}
      accessibilityState={{ disabled: !props.enabled, busy: props.open }}
      onTouchStart={() => {
        const hold = press.touch(settled, enabled);
        setWaiting(hold === 'waiting');
        if (hold === 'talk') controller.press();
      }}
      onTouchEnd={() => {
        press.lift();
        setWaiting(false);
        controller.release();
      }}
      // The system took the touch (a gesture, the shade, a call banner): the
      // gate shuts at once, with no tail (M-F5).
      onTouchCancel={() => {
        press.lift();
        setWaiting(false);
        controller.cancel();
      }}
      style={{
        minHeight: 120,
        borderRadius: 12,
        marginTop: 16,
        alignItems: 'center',
        justifyContent: 'center',
        backgroundColor: !lit ? colours.raised : props.open ? colours.danger : colours.accent,
      }}
    >
      <Text style={{ color: lit ? colours.onAccent : shut === null ? colours.muted : colours.text, fontSize: 20, fontWeight: '600' }}>{shut ?? (props.open ? 'Talking' : 'Hold to talk')}</Text>
    </View>
  );
}

function shutWords(says: MuteSays): string | null {
  return says === 'muted' ? mutedShort : says === 'closed' ? closedShort : null;
}

// One person in the room: the name, a mark if they are muted, and the words.
function Person(props: { label: string; person: VoicePerson }) {
  const words = personWords(props.person);
  return (
    <View accessible accessibilityLabel={props.label + (words === '' ? '' : ', ' + words)} style={{ flexDirection: 'row', alignItems: 'center', gap: 8, minHeight: 26 }}>
      <Text style={{ fontSize: 16, color: colours.text, flexShrink: 1 }}>{props.label}</Text>
      <MuteMark mark={markOf(props.person)} />
      {words === '' ? null : <Text style={{ fontSize: 14, color: colours.muted }}>{words}</Text>}
    </View>
  );
}

export function Voice(props: { channel: string; onBack: () => void }) {
  const v = useVoiceState(controller);
  const mic = useSyncExternalStore(micStore.subscribe, micStore.get);
  const inVoice = v.phase === 'connected' || v.phase === 'reconnecting';
  const mine = v.channel === props.channel;
  const shown = mine || v.phase === 'idle';
  const me = principal();
  const names = useMemberNames(props.channel);
  // Without a microphone from the start, as a session may say. One that a
  // moderator closed comes back, so the person's own settings stay theirs.
  const listener = v.listenOnly && v.server === null;
  const shut = shutWords(v.server);
  const line = sayLine(v.server, v);

  useEffect(() => {
    controller.watch(props.channel);
    return () => {
      controller.watch(null);
    };
  }, [props.channel]);

  // Cameras are received only while this view is open (M-C8).
  useEffect(() => {
    controller.setViewing(true);
    return () => {
      controller.setViewing(false);
    };
  }, []);

  // The button is always the first thing under the title, and nothing above it
  // comes or goes, so it doesn't move while joining.
  const button = joinButton(v.phase, mine);
  const [guard] = useState(() => new TapGuard(Date.now));
  useLayoutEffect(() => {
    guard.shows(button?.action ?? null);
  });
  const tapped = (): void => {
    switch (guard.tap()) {
      case 'join':
        return void controller.join(props.channel);
      case 'cancel':
        return controller.cancelJoin();
      case 'leave':
        return void controller.leave();
      case null:
    }
  };

  // The controls of a call appear under a finger that may just have tapped
  // twice, so they take no touch in their first moment. Hold to talk takes it,
  // and waits for the end of that moment (TalkPress).
  const here = inVoice && mine;
  const [settled, setSettled] = useState(false);
  useEffect(() => {
    if (!here) return undefined;
    const timer = setTimeout(() => setSettled(true), guardTime);
    return () => {
      clearTimeout(timer);
      setSettled(false);
    };
  }, [here]);

  const busy = v.phase === 'checking' || v.phase === 'joining';
  const status = !mine
    ? 'Not in voice'
    : v.phase === 'connected'
      ? listener
        ? 'In voice, listening only'
        : 'In voice'
      : v.phase === 'reconnecting'
        ? 'Reconnecting'
        : v.phase === 'confirm'
          ? 'Waiting for you to confirm'
          : busy
            ? 'Joining'
            : 'Not in voice';

  return (
    <Screen title={'# ' + props.channel} right={<Button label="Back" onPress={props.onBack} />}>
      {button === null ? null : (
        <Button
          label={button.label}
          kind={button.action === 'join' ? 'primary' : button.action === 'leave' ? 'danger' : 'plain'}
          disabled={!button.enabled}
          onPressIn={() => {
            guard.touch();
          }}
          onPress={tapped}
        />
      )}
      <Text accessibilityLiveRegion="polite" style={{ fontSize: 17, color: colours.text, marginTop: 12 }}>
        {status}
      </Text>
      {mine && v.phase === 'confirm' ? (
        <View>
          <Note text={v.warning} kind="warn" />
          <Button label="Join here" kind="primary" onPress={() => void controller.confirmJoin()} />
        </View>
      ) : null}
      {mine ? <Note text={v.why} kind="warn" /> : null}
      {mine ? <Note text={v.note} kind="warn" /> : null}
      {mine && v.blocked.length > 0 ? <Note text={'The microphone is held shut: ' + v.blocked.join(', ') + '.'} /> : null}

      {here ? (
        <View>
          <View style={styles.row} pointerEvents={settled ? 'auto' : 'none'}>
            <View style={styles.grow}>
              <Button label={v.muted ? 'Unmute' : 'Mute'} disabled={listener} onPress={() => controller.setMuted(!v.muted)} />
            </View>
            <View style={styles.grow}>
              <Button label={v.deafened ? 'Undeafen' : 'Deafen'} onPress={() => controller.setDeafened(!v.deafened)} />
            </View>
          </View>
          <View style={styles.row} pointerEvents={settled ? 'auto' : 'none'}>
            <View style={styles.grow}>
              <Button label={v.mode === 'ptt' ? 'Use open microphone' : 'Use push to talk'} disabled={listener} onPress={() => controller.setMode(v.mode === 'ptt' ? 'open' : 'ptt')} />
            </View>
          </View>
          {v.mode === 'ptt' ? (
            <HoldToTalk enabled={v.phase === 'connected' && !v.muted && !v.deafened && !v.listenOnly && shut === null && v.blocked.length === 0} open={v.gateOpen} shut={shut} settled={settled} />
          ) : shut !== null ? null : v.openDead ? (
            <Note text={noSamplesLine} kind="warn" />
          ) : (
            <Note text={v.gateOpen ? 'Open microphone: sending' : 'Open microphone: waiting for you to speak'} />
          )}
          {v.mode === 'open' && mic !== null ? <LevelProbe track={mic} /> : null}
          {/* Under the control, so that it doesn't move under a finger. */}
          {line === null ? <Text style={styles.small}>{v.transmitting ? 'Audio is being sent.' : 'Nothing is being sent.'}</Text> : <Note text={line} kind={v.server === 'lifted' ? 'plain' : 'warn'} />}
          <View pointerEvents={settled ? 'auto' : 'none'}>
            <CameraControl />
            <CameraGrid me={me.id} names={names} muted={new Set(v.participants.filter(serverMuted).map((p) => p.principal_id))} />
          </View>
        </View>
      ) : null}

      {/* Presence follows the joined channel (controller.watch): while in voice
          elsewhere, this view does not show that room's people as this one's. */}
      {!mine && v.phase !== 'idle' ? <Text style={styles.small}>{'You are in voice in # ' + String(v.channel) + '.'}</Text> : null}
      <Text style={styles.label}>In this voice room</Text>
      {shown && v.participants.length === 0 ? <Text style={styles.small}>Nobody.</Text> : null}
      {shown ? v.participants.map((p) => {
        const name = names.get(p.principal_id);
        const label = p.principal_id === me.id ? `${name ?? me.name} (you)` : name ?? 'Unknown person';
        return (
          <Person key={p.principal_id} label={label} person={p} />
        );
      }) : null}
      {v.route !== '' ? <Text style={styles.small}>{'Audio devices: ' + v.route}</Text> : null}
      {/* Last, so on a small screen it can't push the controls out of reach. */}
      <Note text={developmentNotice(client.server, 'voice')} kind="warn" />
    </Screen>
  );
}
