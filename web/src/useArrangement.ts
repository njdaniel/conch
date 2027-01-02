import { useEffect, useMemo, useRef } from 'react';
import * as api from './api';
import { emptyArrangement, parseArrangement, pruneArrangement, removeChannels, type Arrangement } from './arrangement';
import type { ChannelV0 } from './schema/channel';
import { useStoredPreference } from './state/settingsTabs';

const preference = {
  empty: emptyArrangement,
  key: api.arrangementKey,
  read: (origin: string, account: number) => parseArrangement(api.readArrangement(origin, account)),
  write: api.writeArrangement,
};

export interface ArrangementState {
  // What to draw: pruned to the channels held, once the list has been read.
  readonly arrangement: Arrangement;
  readonly edit: (change: (a: Arrangement) => Arrangement) => void;
}

// How the signed-in person arranges the channels on this server (issue #1493).
export function useArrangement(origin: string, account: number, channels: readonly ChannelV0[], loaded: boolean): ArrangementState {
  const [value, edit] = useStoredPreference(origin, account, preference);
  const shown = useMemo(() => loaded ? pruneArrangement(value, channels) : emptyArrangement, [loaded, value, channels]);
  const previous = useRef<{ origin: string; account: number; channels: readonly ChannelV0[] } | null>(null);

  useEffect(() => {
    const before = previous.current;
    previous.current = loaded ? { origin, account, channels } : null;
    if (!loaded || before === null || before.origin !== origin || before.account !== account) return;

    // Only a channel this tab saw disappear is known to be gone. Another
    // tab can arrange a channel before this tab has seen it in its list.
    const held = new Set(channels.map((channel) => channel.id));
    const lost = new Set(before.channels.filter((channel) => !held.has(channel.id)).map((channel) => channel.id));
    if (lost.size > 0) edit((latest) => removeChannels(latest, lost));
  }, [origin, account, channels, loaded, edit]);

  return { arrangement: shown, edit };
}
