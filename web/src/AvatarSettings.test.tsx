import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import { AvatarSettings } from './AvatarSettings';
import { AVATAR_MEDIA_TYPE, MAX_AVATAR_UPLOAD_BYTES, type PrincipalAvatarV1 } from './schema/principal';
import * as avatarPictures from './useAvatar';
import { held, pressTwice } from './pressTwice.testing';

const saved: PrincipalAvatarV1 = {
  principal_id: 4, sha256: 'a'.repeat(64), media_type: AVATAR_MEDIA_TYPE, width: 256, height: 256, size: 20, created_at: '2026-12-07T12:00:00Z',
};
const draft = new Blob(['cropped picture'], { type: AVATAR_MEDIA_TYPE });
const closeRaw = vi.fn();
const closeOriented = vi.fn();
const drawImage = vi.fn();
const decode = vi.fn();
const encode = vi.fn<(callback: BlobCallback, type?: string) => void>((callback) => { callback(draft); });

// An EXIF orientation 6 tag and a 640×480 frame. The mock decoder supplies
// pixels, and the real validator reads the header and two oriented sizes.
function jpeg(): File {
  const bytes = new Uint8Array([
    0xff, 0xd8, 0xff, 0xe1, 0, 34,
    69, 120, 105, 102, 0, 0, 77, 77, 0, 42, 0, 0, 0, 8,
    0, 1, 1, 18, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0, 0, 0, 0, 0,
    0xff, 0xc0, 0, 11, 8, 1, 224, 2, 128, 1, 1, 0x11, 0,
    0xff, 0xd9,
  ]);
  return new File([bytes], 'photo.jpg', { type: 'image/jpeg' });
}

function choose(file: File) {
  fireEvent.change(screen.getByLabelText('Choose picture...'), { target: { files: [file] } });
}

function settings(avatar?: string) {
  const changed = vi.fn();
  const unauthorized = vi.fn();
  render(<AvatarSettings id={4} avatar={avatar} onChanged={changed} onUnauthorized={unauthorized} />);
  return { changed, unauthorized };
}

beforeEach(() => {
  closeRaw.mockClear();
  closeOriented.mockClear();
  drawImage.mockClear();
  encode.mockClear();
  decode.mockReset().mockImplementation((_file: Blob, options: ImageBitmapOptions) => Promise.resolve(
    options.imageOrientation === 'from-image'
      ? { width: 480, height: 640, close: closeOriented }
      : { width: 640, height: 480, close: closeRaw },
  ));
  vi.stubGlobal('createImageBitmap', decode);
  const context = { clearRect: vi.fn(), drawImage } as unknown as CanvasRenderingContext2D;
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(context);
  vi.spyOn(HTMLCanvasElement.prototype, 'toBlob').mockImplementation(encode);
  vi.spyOn(avatarPictures, 'useAvatar').mockReturnValue(null);
  vi.spyOn(api, 'putAvatar').mockResolvedValue({ ok: true, value: saved });
  vi.spyOn(api, 'deleteAvatar').mockResolvedValue({ ok: true, value: null });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('uses Escape to dismiss only the picture question and return to Remove picture', () => {
  const escape = vi.fn();
  render(<div onKeyDown={escape}><AvatarSettings id={4} avatar={saved.sha256} onChanged={vi.fn()} onUnauthorized={vi.fn()} /></div>);
  fireEvent.click(screen.getByRole('button', { name: 'Remove picture' }));
  const cancel = screen.getByRole('button', { name: 'Cancel' });
  fireEvent.keyDown(cancel, { key: 'Escape', isComposing: true });
  expect(screen.getByRole('button', { name: 'Cancel' })).toBe(cancel);
  escape.mockClear();
  fireEvent.keyDown(cancel, { key: 'Escape' });
  expect(escape).not.toHaveBeenCalled();
  expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Remove picture' }));
});

describe('AvatarSettings', () => {
  it('shows a labelled picker beside the current profile picture and keeps the hidden input focusable', () => {
    vi.mocked(avatarPictures.useAvatar).mockReturnValue('blob:current-picture');
    settings(saved.sha256);

    const input = screen.getByLabelText<HTMLInputElement>('Choose picture...');
    const label = screen.getByText('Choose picture...', { selector: 'label' });
    expect(input.type).toBe('file');
    expect(input.classList.contains('vh')).toBe(true);
    expect(Array.from(input.labels ?? [])).toEqual([label]);
    expect(input.tabIndex).toBe(0);
    input.focus();
    expect(document.activeElement).toBe(input);

    const avatar = screen.getByRole('img', { name: 'Current profile picture' });
    expect(avatar.querySelector('img')?.getAttribute('src')).toBe('blob:current-picture');
    expect(avatar.parentElement).toBe(label.parentElement);
  });

  it.each([
    { label: 'non-image bytes with a PNG MIME type', file: () => new File(['<svg/>'], 'picture.png', { type: 'image/png' }), message: 'This picture could not be read. Choose a PNG or JPEG.' },
    { label: 'an oversized file', file: () => new File([new Uint8Array(MAX_AVATAR_UPLOAD_BYTES + 1)], 'large.png'), message: 'Choose a picture no larger than 2 MiB.' },
    { label: 'a corrupt JPEG', file: () => jpeg(), message: 'This picture could not be read. Choose a PNG or JPEG.' },
  ])('refuses $label before any write', async ({ label, file, message }) => {
    if (label === 'a corrupt JPEG') decode.mockRejectedValue(new Error('corrupt pixels'));
    settings();
    choose(file());
    await screen.findByText(message);
    expect(screen.queryByRole('button', { name: 'Save picture' })).toBeNull();
    expect(api.putAvatar).not.toHaveBeenCalled();
    expect(api.deleteAvatar).not.toHaveBeenCalled();
  });

  it('previews oriented pixels and saves exactly the movable 512×512 PNG crop', async () => {
    const { changed } = settings();
    const file = jpeg();
    choose(file);
    const preview = await screen.findByRole<HTMLCanvasElement>('img', { name: 'Picture crop preview' });
    expect([preview.width, preview.height]).toEqual([512, 512]);
    const clean = decode.mock.calls[0]?.[0] as Blob;
    expect(clean.size).toBe(file.size - 36);
    expect(decode.mock.calls).toEqual([[clean, { imageOrientation: 'none' }], [file, { imageOrientation: 'from-image' }]]);
    const oriented = { width: 480, height: 640, close: closeOriented };
    expect(drawImage).toHaveBeenLastCalledWith(oriented, 0, 80, 480, 480, 0, 0, 512, 512);
    fireEvent.change(screen.getByRole('slider', { name: 'Zoom' }), { target: { value: '2' } });
    fireEvent.change(screen.getByRole('slider', { name: 'Horizontal position' }), { target: { value: '0' } });
    fireEvent.change(screen.getByRole('slider', { name: 'Vertical position' }), { target: { value: '100' } });
    expect(drawImage).toHaveBeenLastCalledWith(oriented, 0, 400, 240, 240, 0, 0, 512, 512);
    expect(api.putAvatar).not.toHaveBeenCalled();
    const save = screen.getByRole('button', { name: 'Save picture' });
    save.focus();
    fireEvent.click(save);
    const status = await screen.findByText('Profile picture saved.');
    expect(document.activeElement).toBe(status);
    expect(encode).toHaveBeenCalledExactlyOnceWith(expect.any(Function), 'image/png');
    expect(api.putAvatar).toHaveBeenCalledExactlyOnceWith(4, draft, expect.any(AbortSignal));
    expect(changed).toHaveBeenCalledExactlyOnceWith(saved.sha256);
    expect(closeRaw).toHaveBeenCalledOnce();
    expect(closeOriented).toHaveBeenCalledOnce();
  });

  it('refuses a JPEG with EXIF past the first 64 KiB even when its frame dimensions appear early', async () => {
    const picture = jpeg();
    const padding = new Uint8Array(32 * 1024);
    padding.set([0xff, 0xe2, 0x7f, 0xfe]);
    const lateExif = new File([
      picture.slice(0, 2), picture.slice(38, -2), padding, padding, picture.slice(2, 38), picture.slice(-2),
    ], 'late-exif.jpg', { type: picture.type });
    settings();
    choose(lateExif);
    await screen.findByText('This picture could not be read. Choose a PNG or JPEG.');
    expect(decode).not.toHaveBeenCalled();
    expect(screen.queryByRole('button', { name: 'Save picture' })).toBeNull();
  });

  it.each([
    ['file_too_large', 'Choose a picture no larger than 2 MiB.'],
    ['avatar_invalid', 'This picture could not be read. Choose a PNG or JPEG.'],
    ['avatar_busy', 'The server is busy processing pictures. Try again shortly.'],
    ['rate_limited', 'You changed or tried to change your picture too often. Try again later.'],
  ])('shows the refusal for %s and keeps the preview', async (code, line) => {
    vi.mocked(api.putAvatar).mockResolvedValue({ ok: false, outcome: 'refused', code, reason: 'Server refusal' });
    const { changed } = settings();
    choose(jpeg());
    fireEvent.click(await screen.findByRole('button', { name: 'Save picture' }));
    await screen.findByText(line);
    expect(screen.getByRole('img', { name: 'Picture crop preview' })).toBeDefined();
    expect(changed).not.toHaveBeenCalled();
  });

  it('focuses Cancel in the confirmation, restores focus on cancel and focuses the removal status', async () => {
    const { changed } = settings(saved.sha256);
    fireEvent.click(screen.getByRole('button', { name: 'Remove picture' }));
    expect(screen.getAllByRole('group', { name: 'Remove your profile picture?' })).toHaveLength(1);
    expect(api.deleteAvatar).not.toHaveBeenCalled();
    const cancel = screen.getByRole('button', { name: 'Cancel' });
    expect(document.activeElement).toBe(cancel);
    fireEvent.click(cancel);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Remove picture' }));
    expect(api.deleteAvatar).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Remove picture' }));
    const confirm = screen.getByRole('button', { name: 'Yes, remove picture' });
    confirm.focus();
    fireEvent.click(confirm);
    const status = await screen.findByText('Profile picture removed.');
    expect(document.activeElement).toBe(status);
    expect(api.deleteAvatar).toHaveBeenCalledExactlyOnceWith(4, expect.any(AbortSignal));
    expect(changed).toHaveBeenCalledExactlyOnceWith(null);
  });

  it('dismisses removal confirmation and restores the picker when another session removes the picture', () => {
    const changed = vi.fn();
    const unauthorized = vi.fn();
    const { rerender } = render(<AvatarSettings id={4} avatar={saved.sha256} onChanged={changed} onUnauthorized={unauthorized} />);
    const picker = screen.getByLabelText<HTMLInputElement>('Choose picture...');
    fireEvent.click(screen.getByRole('button', { name: 'Remove picture' }));
    expect(picker.disabled).toBe(true);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Cancel' }));

    rerender(<AvatarSettings id={4} onChanged={changed} onUnauthorized={unauthorized} />);
    expect(screen.queryByRole('group', { name: 'Remove your profile picture?' })).toBeNull();
    expect(picker.disabled).toBe(false);
    expect(document.activeElement).toBe(picker);

    rerender(<AvatarSettings id={4} avatar={saved.sha256} onChanged={changed} onUnauthorized={unauthorized} />);
    expect(screen.getByRole('button', { name: 'Remove picture' })).toBeDefined();
    expect(api.deleteAvatar).not.toHaveBeenCalled();
  });

  it.each([
    ['replaces', 'b'.repeat(64)],
    ['removes', undefined],
  ])('preserves display-name focus when another session %s the picture', (_action, avatar) => {
    const changed = vi.fn();
    const unauthorized = vi.fn();
    const settingsWithName = (sha256?: string) => (
      <>
        <label>Display name<input /></label>
        <AvatarSettings id={4} avatar={sha256} onChanged={changed} onUnauthorized={unauthorized} />
      </>
    );
    const { rerender } = render(settingsWithName(saved.sha256));
    fireEvent.click(screen.getByRole('button', { name: 'Remove picture' }));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Cancel' }));
    const name = screen.getByRole('textbox', { name: 'Display name' });
    name.focus();

    rerender(settingsWithName(avatar));

    expect(document.activeElement).toBe(name);
  });

  it('reports an unauthorized write to the credential owner', async () => {
    vi.mocked(api.deleteAvatar).mockResolvedValue({ ok: false, outcome: 'unauthorized' });
    const { changed, unauthorized } = settings(saved.sha256);
    fireEvent.click(screen.getByRole('button', { name: 'Remove picture' }));
    fireEvent.click(screen.getByRole('button', { name: 'Yes, remove picture' }));
    await waitFor(() => { expect(unauthorized).toHaveBeenCalledOnce(); });
    expect(changed).not.toHaveBeenCalled();
  });
});

describe('while the picture is saved (#3777)', () => {
  it('keeps Save picture focusable, the sliders off, and sends one request for two presses', async () => {
    vi.mocked(api.putAvatar).mockReturnValue(held());
    settings();
    choose(jpeg());
    const save = await screen.findByRole('button', { name: 'Save picture' });
    await waitFor(() => {
      expect(save.hasAttribute('disabled')).toBe(false);
    });
    pressTwice(save);
    expect(screen.getByRole<HTMLInputElement>('slider', { name: 'Zoom' }).disabled).toBe(true);
    await waitFor(() => {
      expect(api.putAvatar).toHaveBeenCalledTimes(1);
    });
  });
});
