// What dm_file_not_attachable means for one send (issue #3943). The server
// gives that one answer for an upload that expired and for one that a stored
// message has. It checks the nonce first, so a send it stored within the last
// day is answered as that message; an older one is refused like a file that
// is gone. So a send that may have gone out before is looked for by its nonce.
//
// Input: the API, a conversation and a send. Output: whether the send is in the
// conversation, and which of its files are gone. It owns no state.
import type { DMMessageV1 } from '../schema/generated';
import type { DmApi } from './api';
import { unnamedFile, type DmAttachment } from './drafts';

// The most pages one look reads, at 50 messages each.
const maxPages = 200;

// findByNonce reads the conversation from after on: the stored message, null
// when it is not there, or undefined when the reading was not complete.
export async function findByNonce(api: DmApi, conversation: number, nonce: string, after = 0): Promise<DMMessageV1 | null | undefined> {
  let from = after;
  for (let page = 0; page < maxPages; page++) {
    const result = await api.history(conversation, { order: 'asc', ...(from === 0 ? {} : { after: from }) });
    if (!result.ok) return undefined;
    const found = result.value.messages.find((message) => message.client_nonce === nonce);
    if (found !== undefined) return found;
    const next = result.value.next_after;
    if (next === undefined) return null;
    if (next <= from) return undefined;
    from = next;
  }
  return undefined;
}

// goneFiles is the ids of files that the server no longer has. An expired id
// can be given to the next upload, so a file with another name, size or
// uploader is not the one that was sent, and nor is an id that is there twice.
// One the server could not be asked about is not counted.
export async function goneFiles(api: DmApi, conversation: number, peer: number | undefined, files: readonly DmAttachment[]): Promise<readonly number[]> {
  const gone = await Promise.all(files.map(async (file, index) => {
    if (files.findIndex((other) => other.id === file.id) !== index) return true;
    const result = await api.fileMeta(conversation, file.id);
    if (!result.ok) return result.failure === 'not_found';
    const { filename, size, uploader_id: uploader } = result.value;
    return uploader === peer || (file.size !== undefined && file.size !== size) ||
      (file.filename !== undefined && file.filename !== unnamedFile && file.filename !== filename);
  }));
  return [...new Set(files.filter((_, index) => gone[index]).map((file) => file.id))];
}
