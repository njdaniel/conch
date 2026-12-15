// The desktop strip's screen companion (issue #1582, D4-05 of #772): the one
// VoiceClient the page builds on the desktop, for sharing the screen and
// previewing or watching others' shares (#1581, #2556). The helper carries
// the person's voice. The companion is created only where native voice has
// a companion bridge, and it joins when the person shares or watches. Its
// share quality is the desktop's (Q-D4-3), kept like the browser's own choice.
import { useEffect, useRef, useSyncExternalStore } from 'react';
import * as api from '../../api';
import type { NativeVoice } from '../../platform/types';
import { VoiceClient, initialVoice, type VoiceState } from '../connection';
import { newLiveKitRoom } from '../sdk';
import type { PreviewClient } from '../StreamPreview';
import { companionEnv } from './companionEnv';

// What the share control and the stream tiles need of the companion; a fake
// satisfies it in a test.
export type CompanionClient = PreviewClient & Pick<
  VoiceClient,
  'subscribe' | 'snapshot' | 'startCompanionShare' | 'watchCompanionStream' | 'stopShare' | 'restartShare' | 'watchStream' | 'focusShare' | 'setShareQuality' | 'presence' | 'attachStream' | 'readShareStats' | 'diagnosticsSources' | 'outOfVoice' | 'attachShareSelf' | 'shareSurface'
>;

const realClock = {
  setTimeout: (run: () => void, ms: number) => window.setTimeout(run, ms),
  clearTimeout: (handle: unknown) => {
    window.clearTimeout(handle as number);
  },
};

const never = (): (() => void) => () => undefined;

export interface Companion {
  readonly client: CompanionClient;
  readonly state: VoiceState;
}

// useCompanion is the companion client of this source and its state, or null
// where the bridge has no companion (then the strip offers no share).
export function useCompanion(source: NativeVoice | undefined): Companion | null {
  const ref = useRef<VoiceClient | null>(null);
  const env = companionEnv(source);
  if (ref.current === null && env !== undefined) {
    ref.current = new VoiceClient({
      clock: realClock,
      random: Math.random,
      createSession: api.createVoiceSession,
      companion: env,
      report: api.reportVoiceTransmit,
      newRoom: newLiveKitRoom,
      claimShare: api.claimVoiceShare,
      stopShare: api.stopVoiceShare,
      keepShareQuality: api.writeShareQuality,
      shareQuality: api.keptShareQuality() ?? undefined,
    });
  }
  const client = ref.current;
  const state = useSyncExternalStore(client?.subscribe ?? never, client?.snapshot ?? (() => initialVoice));
  useEffect(
    () => () => {
      client?.dispose();
    },
    [client],
  );
  return client === null ? null : { client, state };
}
