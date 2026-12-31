// Mute for everyone, a moderator's button beside Remove from voice (issue
// #3609): in a person's menu in the channel list, and in their menu on the
// phone's call. There is no confirmation, because one press undoes it. The
// words and the state are serverMute.ts's; the member list has the same in its
// own menu (Members.tsx).
import { useEffect, type ReactNode } from 'react';
import type { ChannelRef } from '../channelTarget';
import { Glyph } from '../Icons';
import { muteDoneLine, muteForEveryoneWords, useMuteButton } from './serverMute';

// The button, then what comes after it in the menu (Remove from voice), then
// how the last press went: at the end, so that it moves neither button. Once
// done the button's own words say so on screen, and the line says it to a
// screen reader; a refusal is drawn. mayNot is for the viewer who could not
// lift their own mute, and is offered neither.
export function MuteForEveryone({ channel, id, name, mayNot = false, children }: {
  // null while the page does not know the channel's id: nothing is offered.
  readonly channel: ChannelRef | null;
  readonly id: number;
  readonly name: string;
  readonly mayNot?: boolean;
  readonly children: ReactNode;
}) {
  const button = useMuteButton(channel, id, name);
  const { read } = button;
  // Somebody else may have muted them since the list was read.
  useEffect(() => { if (!mayNot) read(); }, [mayNot, read]);
  return (
    <>
      {mayNot || !button.offered ? null : (
        <button type="button" className="voice-mute-everyone" aria-disabled={button.busy ? true : undefined} onClick={button.press}>
          <Glyph name="shieldMic" />
          {muteForEveryoneWords(button.muted)}
        </button>
      )}
      {children}
      <p role="status" className={button.failed === null ? 'vh' : 'hint voice-mute-failed'}>
        {button.failed ?? (button.done === null ? '' : muteDoneLine(name, button.done))}
      </p>
    </>
  );
}
