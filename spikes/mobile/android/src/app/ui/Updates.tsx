// Input: the app's update notice store and the person's taps. Output: a
// dismissible release banner and an update setting. Owns their accessible labels,
// layout, and browser-open feedback.
import { useState, useSyncExternalStore, type ComponentProps } from 'react';
import { Switch, Text, View } from 'react-native';
import { updateNotice } from '../services';
import { Button, Note, Screen, styles } from './common';

export function ScreenWithUpdates({ children, ...props }: ComponentProps<typeof Screen>) {
  return (
    <Screen {...props}>
      <UpdateBanner />
      {children}
    </Screen>
  );
}

function UpdateBanner() {
  const { tag } = useSyncExternalStore(updateNotice.subscribe, updateNotice.get);
  const [failed, setFailed] = useState<string | null>(null);
  if (tag === null) return null;

  return (
    <View style={styles.note}>
      <Text accessibilityLiveRegion="polite" style={styles.noteText}>
        Conch {tag} is available
      </Text>
      <View style={styles.row}>
        <View style={styles.grow}>
          <Button
            label="Open release page"
            onPress={() => {
              setFailed(null);
              void updateNotice.open(tag).catch(() => setFailed(tag));
            }}
          />
        </View>
        <View style={styles.grow}>
          <Button label="Dismiss" onPress={() => updateNotice.dismiss(tag)} />
        </View>
      </View>
      <Note text={failed === tag ? 'Could not open the release page.' : null} kind="warn" />
    </View>
  );
}

export function UpdateSetting() {
  const { enabled, supported } = useSyncExternalStore(updateNotice.subscribe, updateNotice.get);
  if (!supported) return null;
  return (
    <View style={[styles.row, { alignItems: 'center', minHeight: 48 }]}>
      <Text style={[styles.noteText, styles.grow]}>Check for updates automatically</Text>
      <Switch accessibilityLabel="Check for updates automatically" value={enabled} onValueChange={(on) => updateNotice.setEnabled(on)} />
    </View>
  );
}
