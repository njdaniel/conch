// What a person is told when the server no longer has a file of a message that
// was not sent (issue #3943), in a channel and in a direct message alike.
//
// The server drops an upload that no message carries after a day, and refuses
// a post that names it with the same answer as one whose files a stored
// message carries already. So nothing here is said before the conversation was
// read and the message is not in it.
import { knownFileName, shownName } from './spoilerFiles';
import type { PendingSend } from './state/messages';

// inWords joins names as a sentence does: "a", "a and b", "a, b and c".
function inWords(names: readonly string[]): string {
  return names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} and ${names.at(-1) ?? ''}`;
}

// lostFilesLine names the files that are gone and says what to do. A name this
// page does not know is undefined: names are never stored, so a reload can
// forget one. retry is whether the page still has the files themselves.
export function lostFilesLine(names: readonly (string | undefined)[], retry: boolean): string {
  const known = names.filter((name) => name !== undefined);
  const one = names.length === 1;
  const who = known.length === names.length ? inWords(known) : one ? 'A file of this message' : 'Some files of this message';
  const next = retry ? `Retry uploads ${one ? 'it' : 'them'} again.` : `Choose ${one ? 'it' : 'them'} again.`;
  return `${who} ${one ? 'is' : 'are'} no longer on the server. ${next}`;
}

// notSentLine is the same line on a message that is still waiting to be sent.
export function notSentLine(names: readonly (string | undefined)[], retry: boolean): string {
  return `Not sent: ${lostFilesLine(names, retry)}`;
}

// lostNames is what the lost files of a channel send are called, as far as the
// page knows: from the files it still has, or the server's own answers. Not
// from the message's text, which may be a caption.
export function lostNames(send: PendingSend): readonly (string | undefined)[] {
  return (send.lost ?? []).map((id) => {
    const stored = knownFileName(id);
    return send.attachments.find((file) => file.fileId === id)?.filename ?? (stored === undefined ? undefined : shownName(stored));
  });
}
