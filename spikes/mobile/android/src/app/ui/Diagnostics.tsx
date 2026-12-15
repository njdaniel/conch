// The diagnostics screen and its redacted export: a bounded ring of what the app
// and the SDK said, scrubbed of sign-in details, addresses, device IDs and
// voice room and participant identifiers
// (logic/diagnostics.ts). Sharing hands the text to Android's share sheet.
import { useState } from 'react';
import { ScrollView, Share, Text } from 'react-native';
import { developmentNotice } from '../../logic/development';
import { client, controller, diagnostics } from '../services';
import { useVoiceState } from './useVoiceState';
import { Button, styles } from './common';
import { ScreenWithUpdates } from './Updates';

export function Diagnostics(props: { onBack: () => void }) {
  const [text, setText] = useState(() => diagnostics.export());
  const voice = useVoiceState(controller);
  const status = [
    `phase ${voice.phase}`,
    `mode ${voice.mode}`,
    `muted ${voice.muted}`,
    `deafened ${voice.deafened}`,
    `gate ${voice.gateOpen ? 'open' : 'shut'}`,
    `blocked ${voice.blocked.length === 0 ? 'no' : voice.blocked.join('+')}`,
    developmentNotice(client.server, 'diagnostics'),
  ]
    .filter((line) => line !== null)
    .join('\n');
  return (
    <ScreenWithUpdates title="Diagnostics">
      <Text style={styles.small}>Sign-in details, addresses, device IDs, room names and IDs, and participant IDs are redacted.</Text>
      <ScrollView style={{ flex: 1, marginTop: 8 }}>
        <Text selectable style={styles.mono}>
          {status + '\n\n' + (text === '' ? '(nothing yet)' : text)}
        </Text>
      </ScrollView>
      <Button label="Refresh" onPress={() => setText(diagnostics.export())} />
      <Button
        label="Share export"
        onPress={() => {
          void Share.share({ message: diagnostics.export() });
        }}
      />
      <Button label="Back" onPress={props.onBack} />
    </ScreenWithUpdates>
  );
}
