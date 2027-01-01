import type { ReactNode } from 'react';
import { ActivityIndicator, Image, Pressable, StyleSheet, Text, View } from 'react-native';
import { palette } from '../../logic/theme';

export const colours = palette;

// Every control is at least 44 dp (M-A2). spoken is what a screen reader says
// instead of the label, where the label alone does not say about whom.
export function Button(props: { label: string; onPress: () => void; disabled?: boolean; busy?: boolean; kind?: 'primary' | 'plain' | 'danger'; hint?: string; spoken?: string; onPressIn?: () => void }) {
  const kind = props.kind ?? 'plain';
  // A disabled primary button drops its fill, as the browser app's does: the
  // opacity alone would leave a green button that looks live. A busy one is
  // at work, not unavailable, so it keeps its look and shows a spinner.
  const off = props.disabled === true && props.busy !== true;
  const filled = kind === 'primary' && !off;
  return (
    <Pressable
      accessibilityRole="button"
      accessibilityLabel={props.spoken ?? props.label}
      accessibilityHint={props.hint}
      accessibilityState={{ disabled: props.disabled === true, busy: props.busy === true }}
      disabled={props.disabled}
      onPressIn={props.onPressIn}
      onPress={props.onPress}
      style={({ pressed }) => [
        styles.button,
        filled && styles.primary,
        kind === 'danger' && styles.danger,
        off && styles.disabled,
        pressed && styles.pressed,
      ]}
    >
      {props.busy === true ? <ActivityIndicator size="small" color={filled ? colours.onAccent : colours.text} /> : null}
      <Text style={[styles.buttonText, filled && styles.primaryText, kind === 'danger' && styles.dangerText]}>{props.label}</Text>
    </Pressable>
  );
}

export function Screen(props: { title: string; children: ReactNode; right?: ReactNode }) {
  return (
    <View style={styles.screen}>
      <View style={styles.header}>
        <Text accessibilityRole="header" style={styles.title}>
          {props.title}
        </Text>
        {props.right}
      </View>
      {props.children}
    </View>
  );
}

// The Conch tile and name, at the top of the screens before sign-in. The tile
// is made by gen-icons.sh from the browser app's icon.
export function Brand() {
  return (
    <View style={styles.brand}>
      <Image source={require('../assets/conch.png')} style={styles.brandTile} accessible={false} />
      <Text accessibilityRole="header" style={styles.brandName}>
        Conch
      </Text>
    </View>
  );
}

export function Note(props: { text: string | null; kind?: 'warn' | 'plain' }) {
  if (props.text === null || props.text === '') return null;
  return (
    <View style={[styles.note, props.kind === 'warn' && styles.noteWarn]} accessibilityLiveRegion="polite">
      <Text style={styles.noteText}>{props.text}</Text>
    </View>
  );
}

// The screens keep 16 dp to the window's edge; MainActivity keeps the window's
// content clear of the bars and the keyboard.
export const styles = StyleSheet.create({
  screen: { flex: 1, backgroundColor: colours.bg, padding: 16 },
  header: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', marginBottom: 12 },
  title: { fontSize: 22, fontWeight: '600', color: colours.text },
  brand: { flexDirection: 'row', alignItems: 'center', gap: 12 },
  brandTile: { width: 44, height: 44 },
  brandName: { fontSize: 26, fontWeight: '700', color: colours.text },
  heading: { fontSize: 18, fontWeight: '700', color: colours.text, marginTop: 24 },
  label: { fontSize: 15, color: colours.text, marginTop: 12, marginBottom: 6 },
  input: {
    backgroundColor: colours.raised,
    borderWidth: 1,
    borderColor: colours.borderStrong,
    borderRadius: 6,
    paddingHorizontal: 12,
    minHeight: 48,
    fontSize: 16,
    color: colours.text,
  },
  inputFocused: { borderColor: colours.focus },
  button: {
    flexDirection: 'row',
    gap: 8,
    minHeight: 48,
    minWidth: 48,
    paddingHorizontal: 16,
    paddingVertical: 8,
    borderRadius: 6,
    borderWidth: 1,
    borderColor: colours.borderStrong,
    backgroundColor: colours.raised,
    alignItems: 'center',
    justifyContent: 'center',
    marginTop: 8,
  },
  primary: { backgroundColor: colours.accent, borderColor: colours.accent },
  danger: { backgroundColor: colours.dangerBg, borderColor: colours.danger },
  disabled: { opacity: 0.55 },
  pressed: { opacity: 0.8 },
  buttonText: { fontSize: 16, color: colours.text, textAlign: 'center' },
  primaryText: { color: colours.onAccent, fontWeight: '600' },
  dangerText: { color: colours.danger },
  note: { backgroundColor: colours.surface, borderRadius: 6, borderWidth: 1, borderColor: colours.border, padding: 12, marginTop: 12 },
  noteWarn: { borderColor: colours.warn },
  noteText: { fontSize: 15, color: colours.text },
  problem: { fontSize: 15, color: colours.danger, marginTop: 8 },
  row: { flexDirection: 'row', gap: 8 },
  grow: { flex: 1 },
  small: { fontSize: 13, color: colours.muted },
  mono: { fontFamily: 'monospace', fontSize: 12, color: colours.text },
});
