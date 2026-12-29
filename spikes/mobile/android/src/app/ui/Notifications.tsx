// Notifications (#2866): turn alerts on or off for this phone, through ntfy or
// another UnifiedPush app, with no Google services. The permission is asked
// here, when the person turns them on (§6.4).
import { useCallback, useEffect, useState } from 'react';
import { ScrollView } from 'react-native';
import { pushWords, stateLine } from '../../logic/push';
import { askPermission, onPushEvent, push } from '../push';
import { turnOn } from '../notifications';
import { client } from '../services';
import { Button, Note } from './common';
import { ScreenWithUpdates } from './Updates';

export function Notifications(props: { onBack: () => void }) {
  const [state, setState] = useState<string>('off');
  const [line, setLine] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const read = useCallback(async () => {
    const s = await push.status();
    setState(s.state);
    setLine(s.state === 'off' ? null : stateLine(s.state, s.reason));
  }, []);

  useEffect(() => {
    void read();
    return onPushEvent((e) => {
      if (e.type === 'state') {
        setState(e.state === 'signed_out' || e.state === 'denied' ? 'off' : e.state);
        setLine(stateLine(e.state, e.reason));
      }
    });
  }, [read]);

  const on = async (): Promise<void> => {
    setBusy(true);
    const result = await turnOn(client, push, askPermission);
    setState(result.state);
    setLine(result.line);
    setBusy(false);
  };

  const off = async (): Promise<void> => {
    setBusy(true);
    await push.disable();
    setState('off');
    setLine(pushWords.off);
    setBusy(false);
  };

  // A failed attempt may still keep the sign-in: both buttons, so it can be
  // tried again or turned off (which deletes what is kept).
  const enabled = state === 'on' || state === 'pending';
  return (
    <ScreenWithUpdates title="Notifications">
      <ScrollView>
        <Note text={pushWords.explain} />
        <Note text={line} kind={state === 'failed' ? 'warn' : 'plain'} />
        {enabled ? null : (
          <Button label={state === 'failed' ? 'Try again' : 'Turn on notifications'} kind="primary" disabled={busy} onPress={() => void on()} />
        )}
        {state === 'off' ? null : <Button label="Turn off notifications" disabled={busy} onPress={() => void off()} />}
        <Button label="Back" onPress={props.onBack} />
      </ScrollView>
    </ScreenWithUpdates>
  );
}
