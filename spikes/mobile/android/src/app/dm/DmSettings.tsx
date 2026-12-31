// The person's own settings for direct messages (#3336): who can message them,
// and the way to the people they blocked. The value and its saving are
// logic/dmSettings.ts's; here they are drawn.
import { useEffect, useSyncExternalStore } from 'react';
import { ActivityIndicator, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import { contactExplanation, contactPolicies } from '../../logic/dmSettings';
import { dms } from '../services';
import { Button, Note, Screen, colours, styles } from '../ui/common';

export function DmSettings(props: { onBlocks: () => void; onBack: () => void }) {
  const { accept, loading, saving, problem } = useSyncExternalStore(dms.subscribe, () => dms.contact.state);
  useEffect(() => dms.contact.shown(), []);
  return (
    <Screen title="Message settings">
      <ScrollView style={styles.grow}>
        <Text accessibilityRole="header" style={[styles.heading, own.first]}>
          Who can message you
        </Text>
        {accept === null ? (
          loading ? (
            <View style={own.loading} accessible accessibilityLabel="Loading who can message you">
              <ActivityIndicator color={colours.text} />
            </View>
          ) : (
            <Button label="Try again" onPress={() => void dms.contact.load()} />
          )
        ) : (
          <View accessibilityRole="radiogroup" accessibilityLabel="Who can message you">
            {contactPolicies.map(({ value, label }) => (
              <Pressable
                key={value}
                accessibilityRole="radio"
                accessibilityLabel={saving === value ? `${label}, saving` : label}
                accessibilityState={{ checked: accept === value, disabled: saving !== null, busy: saving === value }}
                disabled={saving !== null}
                onPress={() => void dms.contact.save(value)}
                style={({ pressed }) => [own.choice, pressed && styles.pressed]}
              >
                <View style={[own.ring, accept === value && own.ringOn]}>{accept === value ? <View style={own.dot} /> : null}</View>
                <Text style={[styles.buttonText, own.label]}>{label}</Text>
                {saving === value ? <ActivityIndicator size="small" color={colours.text} /> : null}
              </Pressable>
            ))}
          </View>
        )}
        <Note text={problem} kind="warn" />
        <Text style={[styles.noteText, own.hint]}>{contactExplanation}</Text>
        <Text accessibilityRole="header" style={styles.heading}>
          Blocking
        </Text>
        <Button label="Blocked people" onPress={props.onBlocks} />
      </ScrollView>
      <Button label="Back" onPress={props.onBack} />
    </Screen>
  );
}

const own = StyleSheet.create({
  first: { marginTop: 8 },
  loading: { minHeight: 144, justifyContent: 'center' },
  choice: { flexDirection: 'row', alignItems: 'center', gap: 12, minHeight: 48, paddingVertical: 8 },
  label: { flex: 1, textAlign: 'left' },
  ring: { width: 22, height: 22, borderRadius: 11, borderWidth: 2, borderColor: colours.borderStrong, alignItems: 'center', justifyContent: 'center' },
  ringOn: { borderColor: colours.accent },
  dot: { width: 10, height: 10, borderRadius: 5, backgroundColor: colours.accent },
  hint: { marginTop: 12, color: colours.muted },
});
