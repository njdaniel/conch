// The account-wide frames of the events socket, in the order in which they
// arrived: messages, edits and read marks of every channel, for the hooks that
// keep the notifications and the unread badges.
//
// Several frames can be handled before the page draws once, and the server
// sends the read marks of a busy moment back to back, one per channel. State
// that held the newest frame alone lost the others (issues #1824 and #3422),
// and a synchronous render for each frame takes the page down in a burst
// (issue #3105): React counts it as an update nested in the last one as soon
// as an effect sets state, and throws after 50. So each render gets every
// frame since the one before it.
import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import type { MessageV2 } from './schema/message';
import type { ReadStateV1 } from './schema/readstate';

export type Frame =
  | { readonly kind: 'message'; readonly message: MessageV2 }
  // Edited or removed: the message's copy now, never a new message.
  | { readonly kind: 'edited'; readonly message: MessageV2 }
  | { readonly kind: 'readState'; readonly state: ReadStateV1 };

export const noFrames: readonly Frame[] = [];

export function useFrames(): {
  // What arrived since the last batch, oldest first. It stays until the next
  // frame, so a hook acts on each batch once, by its identity.
  readonly frames: readonly Frame[];
  readonly push: (frame: Frame) => void;
  readonly clear: () => void;
} {
  const [frames, setFrames] = useState(noFrames);
  // The batch on the page. Its effects run before the next render, so a frame
  // that comes after it begins a new batch; until then frames add up.
  const drawn = useRef(frames);
  useLayoutEffect(() => {
    drawn.current = frames;
  }, [frames]);
  // Never push inside a transition: React would run this updater again after
  // the batch it read had ended, and frames would be lost or repeated.
  const push = useCallback((frame: Frame) => {
    setFrames((waiting) => waiting === drawn.current ? [frame] : [...waiting, frame]);
  }, []);
  const clear = useCallback(() => {
    setFrames(noFrames);
  }, []);
  return { frames, push, clear };
}
