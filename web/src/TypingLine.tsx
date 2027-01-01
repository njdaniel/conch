// The typing indicators on the page (issue #1829; the logic is typing.ts).
// Input: the page's TypingBoard and the open channel's TypingSender, through
// TypingContext, so that a frame draws the one line it changes and not the
// page. Output: the line under the log and in a thread, and the setting.
// Without a provider nobody is shown and nothing is sent.
import { createContext, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import { useBlocksContext } from './blocks';
import { setTypingOff, typingClock, typingWords, useTypingOff, type TypingBoard, type TypingSender } from './typing';
import type { Person } from './useLiveChannel';

export interface Typing {
  readonly board: TypingBoard;
  readonly sender: TypingSender;
}

export const TypingContext = createContext<Typing | null>(null);

export function useTyping(): Typing | null {
  return useContext(TypingContext);
}

const nobody: readonly number[] = [];
const noSubscription = () => () => undefined;

// The least time between two lines read out.
export const typingQuiet = 15_000;

// useAnnounced is what a screen reader is told: the line, but at most one
// every typingQuiet, so people starting and stopping do not talk over the
// messages. It is never an old line: it is empty rather than untrue.
function useAnnounced(line: string): string {
  const [told, setTold] = useState('');
  const last = useRef(-Infinity);
  useEffect(() => {
    if (line === '') return;
    const say = () => {
      last.current = typingClock.now();
      setTold(line);
    };
    const wait = last.current + typingQuiet - typingClock.now();
    if (wait <= 0) {
      say();
      return;
    }
    const timer = typingClock.setTimeout(say, wait);
    return () => {
      typingClock.clearTimeout(timer);
    };
  }, [line]);
  return told === line ? told : '';
}

// TypingLine keeps its height when nobody is typing, so nothing moves when
// somebody is. The people this person blocks are left out, as their messages
// are collapsed (docs/design/blocks.md); so is the person themselves.
export function TypingLine({ channelId, thread = null, people, viewer }: {
  readonly channelId: number | undefined;
  readonly thread?: number | null;
  readonly people: ReadonlyMap<number, Person>;
  readonly viewer: number;
}) {
  const board = useTyping()?.board;
  const { blocked } = useBlocksContext();
  const ids = useSyncExternalStore(board?.subscribe ?? noSubscription, () => (board === undefined || channelId === undefined ? nobody : board.typing(channelId, thread)));
  const words = useMemo(
    () => typingWords(ids.filter((id) => id !== viewer && !blocked.has(id)).map((id) => people.get(id)?.name)),
    [ids, viewer, blocked, people],
  );
  const told = useAnnounced(words === null ? '' : words.who + words.tail);
  return (
    <div className="typing-line">
      <span className="vh" role="status">{told}</span>
      {words === null ? null : (
        <span className="typing-words" aria-hidden="true">
          <span className="typing-who">{words.who}</span>
          <span className="typing-tail">{words.tail}</span>
        </span>
      )}
    </div>
  );
}

// The setting. It is about sending alone: other people's lines still show.
export function TypingSetting() {
  const off = useTypingOff();
  return (
    <div className="typing-setting">
      <h3>Typing indicators</h3>
      <label>
        <input
          type="checkbox"
          checked={off}
          onChange={(event) => {
            setTypingOff(event.target.checked);
          }}
        />
        Don&apos;t send typing indicators
      </label>
      <p className="hint">People who can read your message see that you are typing it, but never the text. With this on, nobody sees that. You still see when others are typing.</p>
    </div>
  );
}
