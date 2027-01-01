// The pictures of direct messages (#3334): what the session needs from the
// phone, and the pictures of the open conversation. No React and no SDK is
// imported here; picturePort.ts has the phone's side.
//
// A picture's bytes are in memory only, on the way out and on the way in, and
// let go as soon as they are uploaded or drawn small. What stays, while the
// message is near the screen, is the small copy.
import { isPicture, maxPicture, type DmRefusal, type DmResult, type Picture, type Preview } from '../../logic/dm';
import type { DMFileV1 } from '../../logic/schema/generated';

export type Picked =
  | { readonly status: 'picked'; readonly name: string; readonly type: string; readonly bytes: Blob }
  // The person chose nothing; or it is larger than maxPicture, the most that
  // is read of it; or it could not be read, in time or at all, or is no
  // picture; or the phone has no app to choose with.
  | { readonly status: 'none' | 'too_large' | 'unreadable' | 'no_picker' };

// None of these rejects.
export interface PicturePort {
  pick(): Promise<Picked>;
  // cancel ends a pick that has not answered yet, with none.
  cancel(): void;
  // null: this phone cannot draw it.
  preview(bytes: Blob): Promise<Preview | null>;
  release(bytes: Blob): void;
}

// Small copies kept of pictures that have left the screen, so that scrolling
// back a little does not fetch them again.
export const keptPictures = 20;

export interface FileReads {
  dmFile(conversation: number, file: number): Promise<DmResult<DMFileV1>>;
  dmFileContent(conversation: number, file: number): Promise<DmResult<Blob>>;
}

interface ViewerPorts {
  readonly api: FileReads;
  readonly port: PicturePort;
  // A refusal; true when it ended the conversation.
  readonly refused: (refusal: DmRefusal) => boolean;
  readonly changed: () => void;
}

// PictureViewer has the pictures of one conversation: those on the screen, and
// the last few that left it. One is fetched at a time, so that a long
// transcript does not hold many whole files at once.
export class PictureViewer {
  private views: ReadonlyMap<number, Picture> = new Map();
  // How many rows show each file now.
  private readonly shownBy = new Map<number, number>();
  private readonly waiting: number[] = [];
  private busy = false;
  private closed = false;

  constructor(
    private readonly conversation: number,
    private readonly ports: ViewerPorts,
  ) {}

  get all(): ReadonlyMap<number, Picture> {
    return this.views;
  }

  // show says a row shows the file; what it returns, that the row is gone.
  show(file: number): () => void {
    if (this.closed) return () => undefined;
    this.shownBy.set(file, (this.shownBy.get(file) ?? 0) + 1);
    if (!this.views.has(file)) this.fetch(file);
    let gone = false;
    return () => {
      if (gone) return;
      gone = true;
      const left = (this.shownBy.get(file) ?? 1) - 1;
      if (left > 0) this.shownBy.set(file, left);
      else this.shownBy.delete(file);
      this.trim();
    };
  }

  // retry is the button under a picture that did not load.
  retry(file: number): void {
    if (!this.closed && this.views.get(file)?.status === 'failed') this.fetch(file);
  }

  // again: the app is back in front, or connected again.
  again(): void {
    for (const file of this.shownBy.keys()) this.retry(file);
  }

  // keep drops what no message names any more: a removed message has no files.
  keep(files: ReadonlySet<number>): void {
    if ([...this.views.keys()].every((file) => files.has(file))) return;
    this.views = new Map([...this.views].filter(([file]) => files.has(file)));
  }

  close(): void {
    this.closed = true;
    this.views = new Map();
    this.shownBy.clear();
    this.waiting.length = 0;
  }

  // trim lets go of the oldest pictures that are off the screen.
  private trim(): void {
    const off = [...this.views.keys()].filter((file) => !this.shownBy.has(file));
    if (off.length <= keptPictures) return;
    const next = new Map(this.views);
    for (const file of off.slice(0, off.length - keptPictures)) next.delete(file);
    this.views = next;
  }

  private set(file: number, view: Picture): void {
    this.views = new Map([...this.views].filter(([held]) => held !== file)).set(file, view);
    this.ports.changed();
  }

  private fetch(file: number): void {
    this.views = new Map(this.views).set(file, { status: 'loading' });
    this.waiting.push(file);
    void this.next();
    this.ports.changed();
  }

  private async next(): Promise<void> {
    if (this.busy) return;
    this.busy = true;
    try {
      for (let file = this.waiting.shift(); file !== undefined; file = this.waiting.shift()) {
        // Its row left the screen, or its message was removed, before its turn.
        if (this.views.get(file)?.status !== 'loading') continue;
        if (!this.shownBy.has(file)) {
          this.views = new Map([...this.views].filter(([held]) => held !== file));
          continue;
        }
        const view = await this.read(file);
        if (this.closed || view === null) return;
        if (this.views.has(file)) this.set(file, view);
      }
    } finally {
      this.busy = false;
    }
  }

  // read is one file, from its description to the small copy.
  private async read(file: number): Promise<Picture | null> {
    const { api, port } = this.ports;
    const about = await api.dmFile(this.conversation, file);
    if (this.closed) return null;
    if (!about.ok) return this.missing(about);
    const name = about.value.filename;
    if (!isPicture(about.value)) return { status: 'file', name };
    if (about.value.size > maxPicture) return { status: 'unshown', name };
    const content = await api.dmFileContent(this.conversation, file);
    if (this.closed) {
      if (content.ok) port.release(content.value);
      return null;
    }
    if (!content.ok) return this.missing(content);
    const preview = await port.preview(content.value);
    port.release(content.value);
    return preview === null ? { status: 'unshown', name } : { status: 'shown', name, preview };
  }

  private missing(refusal: DmRefusal): Picture | null {
    // The one answer for a file that is gone: its message was removed.
    if (refusal.failure === 'not_found') return { status: 'gone' };
    return this.ports.refused(refusal) ? null : { status: 'failed' };
  }
}
