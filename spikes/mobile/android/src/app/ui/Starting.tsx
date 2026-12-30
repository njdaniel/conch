// What shows while the app starts (#3005): the browser app's loading screen
// (web/index.html, boot.css). A kept sign-in is checked with its server first,
// which takes as long as the server does; without this the window was empty
// all that time.
import { ActivityIndicator, StyleSheet, Text, View } from 'react-native';
import { Brand, colours, styles } from './common';

export function Starting() {
  return (
    <View style={[styles.screen, page.middle]}>
      <Brand />
      <View style={page.line} accessibilityLiveRegion="polite">
        <ActivityIndicator color={colours.accent} />
        <Text style={page.text}>Loading Conch…</Text>
      </View>
    </View>
  );
}

const page = StyleSheet.create({
  middle: { alignItems: 'center', justifyContent: 'center', gap: 24 },
  line: { flexDirection: 'row', alignItems: 'center', gap: 12 },
  text: { fontSize: 16, color: colours.muted },
});
