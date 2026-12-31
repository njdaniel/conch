// What the direct message screens need beyond ui/common.tsx's styles.
import { StyleSheet } from 'react-native';
import { colours } from '../ui/common';

export const dmStyles = StyleSheet.create({
  row: { flexDirection: 'row', alignItems: 'center', gap: 12, minHeight: 56, paddingVertical: 8, borderBottomWidth: 1, borderBottomColor: colours.border },
  name: { fontSize: 17, color: colours.text },
  unreadName: { fontWeight: '700' },
  badge: { minWidth: 28, paddingHorizontal: 8, paddingVertical: 2, borderRadius: 14, backgroundColor: colours.accent, alignItems: 'center' },
  badgeText: { fontSize: 14, fontWeight: '700', color: colours.onAccent },
  empty: { marginTop: 16 },
  centre: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: 12 },
  message: { paddingVertical: 8 },
  head: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'baseline', columnGap: 8 },
  author: { fontSize: 15, fontWeight: '700', color: colours.text },
  body: { fontSize: 16, color: colours.text, marginTop: 2 },
  removed: { fontStyle: 'italic', color: colours.muted },
  failed: { fontSize: 14, color: colours.danger, marginTop: 4 },
  composer: { flexDirection: 'row', alignItems: 'flex-end', gap: 8, marginTop: 8 },
  composerInput: { flex: 1, marginTop: 8, maxHeight: 160, paddingVertical: 10 },
});
