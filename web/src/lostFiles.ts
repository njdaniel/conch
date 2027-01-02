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

// What the person can do about it here: Retry has the file, or they choose it
// again, or nothing, where they may not write now.
export type LostNext = 'retry' | 'choose' | 'none';

// lostFilesLine names the files that are gone and says what to do. A name this
// page does not know is undefined: names are never stored, so a reload can
// forget one.
export function lostFilesLine(names: readonly (string | undefined)[], next: LostNext): string {
  const one = names.length === 1;
  const it = one ? 'it' : 'them';
  const line = `${whichFiles(names)} ${one ? 'is' : 'are'} no longer on the server.`;
  return next === 'none' ? line : `${line} ${next === 'retry' ? `Retry uploads ${it} again.` : `Choose ${it} again.`}`;
}

function whichFiles(names: readonly (string | undefined)[]): string {
  const known = names.filter((name) => name !== undefined);
  if (known.length === names.length) return inWords(known);
  return names.length === 1 ? 'A file of this message' : 'Some files of this message';
}

// notSentLine is the same line on a message that is still waiting to be sent.
export function notSentLine(names: readonly (string | undefined)[], next: LostNext): string {
  return `Not sent: ${lostFilesLine(names, next)}`;
}

// tabLostLine is for a channel message whose files this tab does not have. A
// copy of the tab may have uploaded them again and sent the message, so it
// does not say that the message was not sent.
export function tabLostLine(names: readonly (string | undefined)[], canWrite: boolean): string {
  const one = names.length === 1;
  const named = whichFiles(names);
  const files = names.includes(undefined) ? named.charAt(0).toLowerCase() + named.slice(1) : named;
  const line = `This tab no longer has ${files}, and the server no longer has ${one ? 'its upload' : 'their uploads'}.`;
  return canWrite ? `${line} If the message is not in the conversation, choose the ${one ? 'file' : 'files'} again in a new message.` : line;
}

// lostNames is what the lost files of a channel send are called, as far as the
// page knows: from the files it still has, or the server's own answers. Not
// from the message's text, which may be a caption. When this tab has only some
// of them, it is the ones it does not have.
export function lostNames(send: PendingSend): readonly (string | undefined)[] {
  const files = (send.lost ?? []).map((id) => ({ id, here: send.attachments.find((file) => file.fileId === id) }));
  const missing = files.filter(({ here }) => here === undefined);
  return (missing.length === 0 ? files : missing).map(({ id, here }) => {
    const stored = knownFileName(id);
    return here?.filename ?? (stored === undefined ? undefined : shownName(stored));
  });
}

// canRead says whether the browser can still read a chosen file. It cannot once
// the file was changed or deleted on the disk, and then an upload of it fails
// the same way as one that never reached the server. Chromium fails to read a
// changed file, and reads nothing from the start of a deleted one.
export function canRead(file: Blob): Promise<boolean> {
  const start = file.slice(0, 1);
  return start.arrayBuffer().then((bytes) => bytes.byteLength === start.size, () => false);
}

export function unreadableLine(name: string): string {
  return `${name} can’t be read any more. It may have been changed or deleted. Choose it again.`;
}
