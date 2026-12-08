import { useEffect, useRef } from 'react';
import { reportVoicePresenceState, type VoicePresenceStateAnswer } from '../api';

const revisionKey = 'conch.voice.presence-revision';

// Send a full replacement on each change, including clearing both controls.
// Send one request at a time and only retry the latest state. The server
// orders requests by revision if an earlier request outlives a timeout.
export function usePresenceState(channel: string | null, participantSid: string | undefined, muted: boolean, deafened: boolean, acrossReload = false): void {
  const last = useRef<{ sid: string; revision: number } | null>(null);
  const pending = useRef<Promise<VoicePresenceStateAnswer> | null>(null);
  useEffect(() => {
    if (channel === null || participantSid === undefined) return;
    let prior = last.current?.sid === participantSid ? last.current.revision : 0;
    // The desktop helper can keep the same connection across a renderer
    // reload. Keep one counter in tab storage so the new renderer can continue it.
    const prefix = participantSid + ':';
    if (acrossReload && last.current === null) {
      try {
        const stored = window.sessionStorage.getItem(revisionKey);
        if (stored?.startsWith(prefix) === true) {
          const saved = Number(stored.slice(prefix.length));
          if (Number.isSafeInteger(saved) && saved > 0) prior = saved;
        }
      } catch {
        // Restricted storage still permits the in-memory counter.
      }
    }
    const remember = (revision: number) => {
      last.current = { sid: participantSid, revision };
      if (acrossReload) {
        try {
          window.sessionStorage.setItem(revisionKey, prefix + String(revision));
        } catch {
          // The next update in this renderer still sees last.current.
        }
      }
    };
    let revision = prior + 1;
    remember(revision);
    let stopped = false;
    let rebased = false;
    let timer: number | undefined;
    let delay = 150;
    const state = { participant_sid: participantSid, ...(muted ? { muted } : {}), ...(deafened ? { deafened } : {}) };
    const send = async () => {
      if (pending.current !== null) {
        await pending.current;
        if (!stopped) void send();
        return;
      }
      const request = reportVoicePresenceState(channel, { ...state, revision });
      pending.current = request;
      const result = await request;
      pending.current = null;
      if (stopped) return;
      if (typeof result === 'object' && !rebased) {
        // A restarted renderer can lose the counter while the helper keeps
        // its connection. Use the server's revision once for this state.
        rebased = true;
        revision = result.currentRevision + 1;
        remember(revision);
        void send();
      } else if (result === 'retry') {
        timer = window.setTimeout(() => { void send(); }, delay);
        delay = Math.min(delay * 2, 8000);
      }
    };
    void send();
    return () => {
      stopped = true;
      window.clearTimeout(timer);
    };
  }, [channel, participantSid, muted, deafened, acrossReload]);
}
