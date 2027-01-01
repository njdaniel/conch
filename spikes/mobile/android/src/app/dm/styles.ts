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
  // The message a search went to.
  target: { backgroundColor: colours.raised, borderRadius: 6, paddingHorizontal: 8 },
  // The search, over its conversation.
  over: { position: 'absolute', top: 0, right: 0, bottom: 0, left: 0 },
  found: { fontSize: 15, color: colours.text, marginTop: 16, marginBottom: 8 },
  hit: { minHeight: 56, paddingVertical: 8, borderBottomWidth: 1, borderBottomColor: colours.border },
  hitLink: { fontSize: 14, color: colours.accent, marginTop: 4 },
  head: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'baseline', columnGap: 8 },
  author: { fontSize: 15, fontWeight: '700', color: colours.text },
  body: { fontSize: 16, color: colours.text, marginTop: 2 },
  removed: { fontStyle: 'italic', color: colours.muted },
  failed: { fontSize: 14, color: colours.danger, marginTop: 4 },
  // A message, with the button for what can be done to one's own beside it.
  own: { flexDirection: 'row', alignItems: 'flex-start', gap: 4 },
  actions: { minWidth: 48, minHeight: 48, alignItems: 'center', justifyContent: 'center', borderRadius: 6 },
  actionsText: { fontSize: 22, color: colours.muted },
  fileLine: { fontSize: 14, color: colours.muted, marginTop: 4 },
  picture: { width: '100%', maxHeight: 320, marginTop: 6, borderRadius: 6, backgroundColor: colours.surface },
  // The dialog about one message. In the middle, so clear of the bars.
  veil: { flex: 1, justifyContent: 'center', padding: 24, backgroundColor: 'rgba(0, 0, 0, 0.6)' },
  dialog: { flexGrow: 0, backgroundColor: colours.surface, borderRadius: 6, borderWidth: 1, borderColor: colours.borderStrong },
  dialogInner: { padding: 16 },
  dialogTitle: { fontSize: 18, fontWeight: '700', color: colours.text },
  // The pictures of the message being written.
  attachments: { flexGrow: 0, maxHeight: 200, marginTop: 8 },
  attachment: { flexDirection: 'row', alignItems: 'center', gap: 12, marginBottom: 4 },
  thumb: { width: 56, height: 56, borderRadius: 6, backgroundColor: colours.raised },
  composer: { flexDirection: 'row', alignItems: 'flex-end', gap: 8, marginTop: 8 },
  add: { paddingHorizontal: 0 },
  // A text beside an edit: the message's newer one, or the edit itself when it
  // cannot be saved.
  newer: { flexGrow: 0, maxHeight: 120, marginBottom: 4 },
  composerInput: { flex: 1, marginTop: 8, maxHeight: 160, paddingVertical: 10 },
});
