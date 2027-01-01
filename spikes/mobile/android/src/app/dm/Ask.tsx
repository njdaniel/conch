// A question over the screen: a title, what it is about, and the choices
// (#3336). Android's back button answers it with no.
import type { ReactNode } from 'react';
import { Modal, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native';
import { colours } from '../ui/common';

export function Ask(props: { title: string; onClose: () => void; children: ReactNode }) {
  return (
    <Modal transparent animationType="fade" onRequestClose={props.onClose}>
      <View style={own.back}>
        {/* Beside the question is no answer. TalkBack has the button for that. */}
        <Pressable style={StyleSheet.absoluteFill} onPress={props.onClose} accessible={false} importantForAccessibility="no" />
        <View style={own.box} accessibilityViewIsModal>
          <ScrollView>
            <Text accessibilityRole="header" style={own.title}>
              {props.title}
            </Text>
            {props.children}
          </ScrollView>
        </View>
      </View>
    </Modal>
  );
}

const own = StyleSheet.create({
  back: { flex: 1, justifyContent: 'center', padding: 24, backgroundColor: 'rgba(0, 0, 0, 0.6)' },
  box: { maxHeight: '90%', backgroundColor: colours.surface, borderWidth: 1, borderColor: colours.borderStrong, borderRadius: 6, padding: 16 },
  title: { fontSize: 18, fontWeight: '700', color: colours.text },
});
