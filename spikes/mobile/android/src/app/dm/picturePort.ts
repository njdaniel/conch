// The phone's side of the pictures in direct messages (#3334): the system
// picker, the reading of the picture chosen and the small copies, by
// ConchPickerModule.kt. The bytes stay in React Native's memory for blobs
// (BlobModule), from the picker to the upload and from the download to the
// small copy; no file is written on either way.
import { NativeModules } from 'react-native';
import { maxPicture, type Preview } from '../../logic/dm';
import type { Picked, PicturePort } from './pictures';

interface PickerModule {
  // null: the person chose nothing, or the choice was given up.
  pick(maxBytes: number): Promise<{ status: 'picked'; blobId: string; size: number; name?: string; type: string } | { status: 'too_large' | 'unreadable' | 'no_picker' } | null>;
  cancel(): void;
  preview(blobId: string, offset: number, size: number, maxEdge: number): Promise<Preview | null>;
}

// Where React Native keeps a blob's bytes. Its own types leave it out.
interface NativeBlob {
  readonly data: { readonly blobId: string; readonly offset: number; readonly size: number };
  close(): void;
}

// blobOf is the blob for bytes the module has put there. React Native makes its
// own the same way (Libraries/Blob/BlobManager.js) but exports no function for
// it. Nothing collects this one: it lives until release.
const blobOf = (blobId: string, size: number, type: string): Blob => Object.assign(Object.create(Blob.prototype) as Blob, { data: { blobId, offset: 0, size, type } });

const raw = NativeModules.ConchPicker as PickerModule;

// The longest side of a small copy, in pixels: sharp across a phone's screen.
const previewEdge = 1280;

export const picturePort: PicturePort = {
  async pick(): Promise<Picked> {
    try {
      const chosen = await raw.pick(maxPicture);
      if (chosen === null) return { status: 'none' };
      if (chosen.status !== 'picked') return chosen;
      return { status: 'picked', name: chosen.name ?? 'picture', type: chosen.type, bytes: blobOf(chosen.blobId, chosen.size, chosen.type) };
    } catch {
      return { status: 'unreadable' };
    }
  },

  cancel(): void {
    raw.cancel();
  },

  async preview(bytes: Blob): Promise<Preview | null> {
    try {
      const { blobId, offset, size } = (bytes as unknown as NativeBlob).data;
      return await raw.preview(blobId, offset, size, previewEdge);
    } catch {
      return null;
    }
  },

  release(bytes: Blob): void {
    (bytes as unknown as NativeBlob).close();
  },
};
