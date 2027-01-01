// The receive grid and the camera button. The grid is rendered by the Voice
// view only, so a camera is never shown (or, with policy.ts, received) outside
// it (webcam-video.md §8; #1109 M-C8).
import { useSyncExternalStore } from 'react';
import { Text, View } from 'react-native';
import { VideoView } from '@livekit/react-native';
import type { RemoteVideoTrack } from 'livekit-client';
import { cameraNote } from '../../logic/camera';
import { mutedShort } from '../../logic/serverMute';
import { Button, Note, colours, styles } from '../ui/common';
import { MuteMark } from '../ui/Marks';
import { controller } from '../services';
import { cameraStore } from './store';
import { cameraTiles } from './tiles';
import { useVoiceState } from '../ui/useVoiceState';

// muted: a moderator muted the person for everyone (#3610).
function Tile(props: { name: string; track: RemoteVideoTrack; muted: boolean }) {
  return (
    <View accessible accessibilityLabel={props.name + ' camera' + (props.muted ? ', ' + mutedShort.toLowerCase() : '')} style={{ width: '48%', aspectRatio: 16 / 9, marginTop: 8, backgroundColor: colours.raised, borderRadius: 6, overflow: 'hidden' }}>
      <VideoView videoTrack={props.track} objectFit="cover" style={{ flex: 1 }} />
      <Text style={{ position: 'absolute', left: 6, bottom: 4, color: '#ffffff', fontSize: 12 }}>{props.name}</Text>
      {props.muted ? (
        <View style={{ position: 'absolute', right: 6, bottom: 4 }}>
          <MuteMark mark="moderator" colour="#ffffff" on={colours.bg} />
        </View>
      ) : null}
    </View>
  );
}

export function CameraGrid(props: { me: number; names: ReadonlyMap<number, string>; muted: ReadonlySet<number> }) {
  const tracks = useSyncExternalStore(cameraStore.subscribe, cameraStore.get);
  const tiles = cameraTiles(tracks, props.me, props.names).map(({ id, name, track }) => (
    <Tile key={id} name={name} track={track} muted={props.muted.has(id)} />
  ));
  if (tiles.length === 0) return null;
  return (
    <View>
      <Text style={styles.label}>Cameras</Text>
      <View style={{ flexDirection: 'row', flexWrap: 'wrap', justifyContent: 'space-between' }}>
        {tiles}
      </View>
    </View>
  );
}

// The button, its words and the state's. Shown while connected; a person in
// Listen only is told why it does nothing.
export function CameraControl() {
  const v = useVoiceState(controller);
  const on = v.cameraOn;
  const note = v.cameraExtra ?? cameraNote(v.camera);
  return (
    <View>
      <Button
        label={on ? 'Turn camera off' : 'Turn camera on'}
        kind={on ? 'danger' : 'plain'}
        disabled={v.phase !== 'connected' || v.camera.kind === 'stopping' || v.blocked.length > 0}
        hint="Sends your front camera to this voice room. It stops by itself if the app leaves the screen."
        onPress={() => void controller.cameraTap()}
      />
      <Text style={styles.small}>{v.camera.kind === 'sending' ? 'Your camera is being sent.' : 'Your camera is off.'}</Text>
      <Note text={note} kind={v.camera.kind === 'failed' ? 'warn' : 'plain'} />
    </View>
  );
}
