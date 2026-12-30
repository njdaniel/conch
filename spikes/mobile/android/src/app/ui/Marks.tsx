// The marks of a muted person, drawn from plain views (the app has no icon
// library). A moderator's mute is a filled shield with a microphone in it; the
// person's own is a ring with a crossed one. So they differ by shape, and the
// words beside them (logic/serverMute.ts personWords) say it too. TalkBack is
// told by those words, so the marks are hidden from it.
import { View } from 'react-native';
import type { Mark } from '../../logic/serverMute';
import { colours } from './common';

function Microphone(props: { colour: string }) {
  return (
    <View style={{ alignItems: 'center' }}>
      <View style={{ width: 5, height: 7, borderRadius: 2.5, backgroundColor: props.colour }} />
      <View style={{ width: 1.5, height: 2, backgroundColor: props.colour }} />
      <View style={{ width: 6, height: 1.5, backgroundColor: props.colour }} />
    </View>
  );
}

const box = { width: 20, height: 20, alignItems: 'center', justifyContent: 'center' } as const;

export function MuteMark(props: { mark: Mark; colour?: string; on?: string }) {
  const colour = props.colour ?? colours.ink;
  if (props.mark === null) return null;
  return (
    <View accessible={false} importantForAccessibility="no-hide-descendants">
      {props.mark === 'moderator' ? (
        <View style={[box, { backgroundColor: colour, borderTopLeftRadius: 3, borderTopRightRadius: 3, borderBottomLeftRadius: 12, borderBottomRightRadius: 12 }]}>
          <Microphone colour={props.on ?? colours.paper} />
        </View>
      ) : (
        <View style={[box, { borderWidth: 1.5, borderColor: colour, borderRadius: 10 }]}>
          <Microphone colour={colour} />
          <View style={{ position: 'absolute', width: 16, height: 1.5, backgroundColor: colour, transform: [{ rotate: '45deg' }] }} />
        </View>
      )}
    </View>
  );
}
