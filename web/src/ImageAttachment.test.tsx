import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fetchFileBytes, getFileMeta } from './api';
import { Conversation } from './Conversation';
import { ImageAttachment } from './ImageAttachment';
import { maxImageEncodedBytes, validateImage } from './image';
import { SPOILER_FILE_PREFIX, type FileV1 } from './schema/file';
import type { MessageV2, Payload } from './schema/message';
import type { ChannelChat } from './state/messages';

vi.mock('./api', async (importOriginal) => ({ ...await importOriginal<typeof import('./api')>(), fetchFileBytes: vi.fn(), getFileMeta: vi.fn(), readReactions: vi.fn().mockResolvedValue({ ok: true, value: { summaries: [] } }) }));
vi.mock('./image', async (importOriginal) => ({
  ...await importOriginal<typeof import('./image')>(),
  validateImage: vi.fn(),
}));

const metadata: FileV1 = {
  schema: 'conch.file.v1',
  id: 17,
  channel_id: 7,
  uploader_id: 2,
  filename: 'photo.png',
  media_type: 'image/png',
  size: 4,
  sha256: 'abc',
  created_at: '2026-10-25T10:00:00Z',
};
const bytes = new Blob(['raster'], { type: 'application/octet-stream' });
const valid = { ok: true, value: { format: 'png', width: 640, height: 480 } } as const;
const createObjectURL = vi.fn<(blob: Blob) => string>();
const revokeObjectURL = vi.fn<(url: string) => void>();
const mockedMeta = vi.mocked(getFileMeta);
const mockedBytes = vi.mocked(fetchFileBytes);
const mockedValidation = vi.mocked(validateImage);

function message(id: number, body: string, payload?: Payload): MessageV2 {
  return {
    schema: 'conch.message.v2',
    id,
    channel_id: 7,
    author_id: 2,
    created_at: '2026-10-25T10:00:00Z',
    body,
    ...(payload === undefined ? {} : { payload }),
  };
}

function conversation(messages: readonly MessageV2[], onUnauthorized?: () => void) {
  const chat: ChannelChat = {
    byId: new Map(messages.map((item) => [item.id, item])),
    pending: [],
    sentIds: new Set(),
    history: 'ready',
    older: 'idle',
    exhausted: true,
    trimmed: false,
    dropped: 0,
    nextLocalId: 1,
    edits: new Map(),
    final: new Set(),
  };
  return render(
    <Conversation
      channel="general"
      chat={chat}
      live="open"
      people={new Map([[2, { name: 'ada', kind: 'human' }]])}
      nets={new Map()}
      viewer={2}
      draft=""
      target={{ net: null, whisper: null, refusal: null, note: null }}
      monitored={new Set()}
      onDraft={() => {}}
      onTarget={() => {}}
      onSend={() => {}}
      onReplySend={() => {}}
      onRetrySend={() => {}}
      onDismissSend={() => {}}
      onLoadOlder={() => {}}
      onReload={() => {}}
      onBottom={() => {}}
      onUnauthorized={onUnauthorized}
    />,
  );
}

beforeEach(() => {
  let next = 1;
  createObjectURL.mockImplementation(() => `blob:preview-${String(next++)}`);
  vi.stubGlobal('URL', { createObjectURL, revokeObjectURL });
  mockedMeta.mockResolvedValue({ ok: true, value: metadata });
  mockedBytes.mockResolvedValue({ ok: true, value: bytes });
  mockedValidation.mockResolvedValue(valid);
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// F26: an image sent with no text has its filename as the body; the filename
// shows once. The post is unchanged.
describe('a message whose text is only its attachment’s filename', () => {
  const attachment: Payload = { schema: 'conch.file_attachment.v1', data: { file_ids: [17] } };

  it('shows the name once, in the attachment', async () => {
    conversation([message(1, 'photo.png', attachment)]);
    await screen.findByRole('button', { name: 'Enlarge photo.png' });
    await waitFor(() => {
      expect(screen.getAllByText('photo.png')).toHaveLength(1);
    });
    expect(screen.getByText('photo.png').tagName).toBe('FIGCAPTION');
  });

  it('keeps a caption that is more than the name, and a name on a message with no attachment', async () => {
    conversation([message(1, 'photo.png from the trip', attachment), message(2, 'photo.png')]);
    await screen.findByRole('button', { name: 'Enlarge photo.png' });
    expect(screen.getByText('photo.png from the trip')).toBeDefined();
    expect(screen.getAllByText('photo.png').filter((el) => el.tagName !== 'FIGCAPTION')).toHaveLength(1);
  });
});

describe('received attachment payloads', () => {
  it('renders only a valid conch.file_attachment.v1 payload', async () => {
    conversation([
      message(1, 'caption', { schema: 'conch.file_attachment.v1', data: { file_ids: [17] } }),
      message(2, 'other schema', { schema: 'example.file_attachment.v1', data: { file_ids: [18] } }),
      message(3, 'bad attachment', { schema: 'conch.file_attachment.v1', data: { file_ids: ['19'] } }),
    ]);

    expect(await screen.findByRole('button', { name: 'Enlarge photo.png' })).toBeDefined();
    expect(screen.getByText('caption')).toBeDefined();
    expect(screen.getByText('other schema')).toBeDefined();
    expect(screen.getByText('bad attachment')).toBeDefined();
    expect(mockedMeta).toHaveBeenCalledOnce();
    expect(mockedMeta).toHaveBeenCalledWith(17);
    expect(mockedBytes).toHaveBeenCalledOnce();
    expect(mockedBytes).toHaveBeenCalledWith(17);
  });

  it('validates authenticated bytes before creating an object URL', async () => {
    mockedValidation.mockImplementation((blob) => {
      expect(blob).toBe(bytes);
      expect(createObjectURL).not.toHaveBeenCalled();
      return Promise.resolve(valid);
    });
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    expect(await screen.findByRole('button', { name: 'Enlarge photo.png' })).toBeDefined();
    expect(mockedMeta).toHaveBeenCalledBefore(mockedBytes);
    expect(mockedBytes).toHaveBeenCalledBefore(mockedValidation);
    expect(mockedValidation).toHaveBeenCalledBefore(createObjectURL);
    expect(screen.getByRole('button', { name: 'Enlarge photo.png' }).querySelector('img')?.getAttribute('src')).toBe('blob:preview-1');
  });
});

describe('preview fallbacks', () => {
  it.each([
    { name: 'a spoofed unsupported format', failure: 'unsupported' },
    { name: 'corrupt raster bytes', failure: 'invalid' },
  ] as const)('keeps the filename and Download for $name without creating a preview URL', async ({ failure }) => {
    mockedValidation.mockResolvedValue({ ok: false, failure });
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    expect(await screen.findByText('photo.png')).toBeDefined();
    expect(screen.getByRole('button', { name: 'Download' })).toBeDefined();
    expect(screen.queryByRole('img')).toBeNull();
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it('shows a PDF as a file chip with name, size and Download, without fetching it to preview', async () => {
    mockedMeta.mockResolvedValue({ ok: true, value: { ...metadata, filename: 'notes.pdf', media_type: 'application/pdf', size: 3400 } });
    const { container } = render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    expect(await screen.findByText('notes.pdf')).toBeDefined();
    expect(screen.getByText('3.4 KB')).toBeDefined();
    expect(screen.getByRole('button', { name: 'Download' })).toBeDefined();
    expect(container.querySelector('figure.attachment-file')).not.toBeNull();
    expect(container.textContent).not.toContain('not supported');
    expect(mockedBytes).not.toHaveBeenCalled();
    expect(mockedValidation).not.toHaveBeenCalled();
  });

  it('shows an octet-stream file that fails the sniff as a chip, not as unsupported', async () => {
    mockedMeta.mockResolvedValue({ ok: true, value: { ...metadata, filename: 'bundle.zip', media_type: 'application/octet-stream', size: 12 } });
    mockedValidation.mockResolvedValue({ ok: false, failure: 'unsupported' });
    const { container } = render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    expect(await screen.findByText('12 B')).toBeDefined();
    expect(screen.getByText('bundle.zip')).toBeDefined();
    expect(container.textContent).not.toContain('not supported');
    expect(container.querySelector('figure.attachment-file')).not.toBeNull();
  });

  it('renders a hostile filename as text', async () => {
    mockedMeta.mockResolvedValue({ ok: true, value: { ...metadata, filename: '<img src=x onerror=alert(1)>.pdf', media_type: 'application/pdf' } });
    const { container } = render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    expect(await screen.findByText('<img src=x onerror=alert(1)>.pdf')).toBeDefined();
    expect(container.querySelector('img')).toBeNull();
  });

  it('keeps oversized metadata from fetching preview bytes and keeps explicit download cleanup', async () => {
    mockedMeta.mockResolvedValue({ ok: true, value: { ...metadata, size: maxImageEncodedBytes + 1 } });
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    expect(await screen.findByText('21 MB')).toBeDefined();
    expect(screen.getByText('photo.png')).toBeDefined();
    expect(mockedBytes).not.toHaveBeenCalled();
    expect(mockedValidation).not.toHaveBeenCalled();
    expect(createObjectURL).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Download' }));
    await waitFor(() => {
      expect(click).toHaveBeenCalledOnce();
    });
    expect(mockedBytes).toHaveBeenCalledOnce();
    expect(createObjectURL).toHaveBeenCalledWith(bytes);
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-1');
  });

  it('keeps the metadata filename when bytes are denied', async () => {
    mockedBytes.mockResolvedValue({ ok: false, failure: 'unavailable' });
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    expect(await screen.findByText('photo.png')).toBeDefined();
    expect(screen.getByText('Attachment unavailable. Try downloading it again.')).toBeDefined();
    expect(screen.getByRole('button', { name: 'Download' })).toBeDefined();
    expect(screen.queryByRole('button', { name: 'Retry photo.png' })).toBeNull();
    expect(mockedValidation).not.toHaveBeenCalled();
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it('retries a preview request in place', async () => {
    mockedBytes.mockResolvedValueOnce({ ok: false, failure: 'network' });
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    const retry = await screen.findByRole('button', { name: 'Retry photo.png' });
    retry.focus();
    fireEvent.click(retry);
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Download' }));
    const thumbnail = await screen.findByRole('button', { name: 'Enlarge photo.png' });
    await waitFor(() => { expect(document.activeElement).toBe(thumbnail); });
    expect(mockedBytes).toHaveBeenCalledTimes(2);
    expect(mockedMeta).toHaveBeenCalledOnce();
  });

  it.each([true, false])('asks for the preview once after a successful download (preview succeeds: %s)', async (succeeds) => {
    mockedBytes.mockResolvedValueOnce({ ok: false, failure: 'network' });
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);
    await screen.findByText('Attachment unavailable. Try downloading it again.');
    expect(mockedBytes).toHaveBeenCalledOnce();

    mockedBytes.mockResolvedValueOnce({ ok: false, failure: 'network' });
    fireEvent.click(screen.getByRole('button', { name: 'Download' }));
    await screen.findByRole('alert');
    expect(mockedBytes).toHaveBeenCalledTimes(2);

    mockedBytes
      .mockResolvedValueOnce({ ok: true, value: bytes })
      .mockResolvedValue(succeeds ? { ok: true, value: bytes } : { ok: false, failure: 'network' });
    fireEvent.click(screen.getByRole('button', { name: 'Download' }));
    await waitFor(() => {
      expect(mockedBytes).toHaveBeenCalledTimes(4);
    });
    if (succeeds) await screen.findByRole('button', { name: 'Enlarge photo.png' });
    else await screen.findByRole('button', { name: 'Retry photo.png' });
    expect(click).toHaveBeenCalledOnce();
    expect(mockedBytes).toHaveBeenCalledTimes(4);
  });

  it('offers an identified download fallback when metadata is denied', async () => {
    mockedMeta.mockResolvedValue({ ok: false, failure: 'unavailable' });
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);

    expect(await screen.findByText('File 17')).toBeDefined();
    expect(screen.getByRole('button', { name: 'Download' })).toBeDefined();
    expect(mockedBytes).not.toHaveBeenCalled();
    expect(mockedValidation).not.toHaveBeenCalled();
  });

  it('reports an unauthorized metadata response', async () => {
    const onUnauthorized = vi.fn();
    mockedMeta.mockResolvedValue({ ok: false, failure: 'unauthorized' });
    render(<ImageAttachment fileId={17} channel="general" viewer={2} onUnauthorized={onUnauthorized} />);

    await waitFor(() => {
      expect(onUnauthorized).toHaveBeenCalledOnce();
    });
    expect(mockedBytes).not.toHaveBeenCalled();
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it('reports an unauthorized preview-byte response', async () => {
    const onUnauthorized = vi.fn();
    mockedBytes.mockResolvedValue({ ok: false, failure: 'unauthorized' });
    render(<ImageAttachment fileId={17} channel="general" viewer={2} onUnauthorized={onUnauthorized} />);

    await waitFor(() => {
      expect(onUnauthorized).toHaveBeenCalledOnce();
    });
    expect(mockedValidation).not.toHaveBeenCalled();
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it('downloads through the authenticated API and immediately cleans up its temporary URL', async () => {
    mockedValidation.mockResolvedValue({ ok: false, failure: 'unsupported' });
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Download' }));

    await waitFor(() => {
      expect(click).toHaveBeenCalledOnce();
    });
    expect(createObjectURL).toHaveBeenCalledWith(bytes);
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-1');
  });
});

describe('object URL lifecycle', () => {
  it('revokes on channel replacement and unmount', async () => {
    const view = render(<ImageAttachment fileId={17} channel="general" viewer={2} />);
    await screen.findByRole('button', { name: 'Enlarge photo.png' });

    view.rerender(<ImageAttachment fileId={17} channel="ops" viewer={2} />);
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-1');
    await screen.findByRole('button', { name: 'Enlarge photo.png' });
    view.unmount();
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-2');
    expect(revokeObjectURL).toHaveBeenCalledTimes(2);
  });

  it('reports and revokes a ready preview when a later download loses access', async () => {
    const onUnauthorized = vi.fn();
    render(<ImageAttachment fileId={17} channel="general" viewer={2} onUnauthorized={onUnauthorized} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Enlarge photo.png' }));
    mockedBytes.mockResolvedValue({ ok: false, failure: 'unauthorized' });
    fireEvent.click(screen.getByRole('button', { name: 'Download' }));

    await waitFor(() => {
      expect(onUnauthorized).toHaveBeenCalledOnce();
    });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-1');
    expect(screen.getByRole('button', { name: 'Download' })).toBeDefined();
    expect(screen.queryByRole('img')).toBeNull();
  });

  it('revokes every visible preview when a revoked session unmounts the conversation', async () => {
    const onUnauthorized = vi.fn(() => {
      rendered.unmount();
    });
    const rendered = conversation([message(1, 'caption', { schema: 'conch.file_attachment.v1', data: { file_ids: [17, 18] } })], onUnauthorized);
    const previews = await screen.findAllByRole('button', { name: 'Enlarge photo.png' });
    expect(previews).toHaveLength(2);
    const preview = previews[0];
    if (preview === undefined) throw new Error('missing preview');
    fireEvent.click(preview);
    mockedBytes.mockResolvedValue({ ok: false, failure: 'unauthorized' });
    fireEvent.click(screen.getByRole('button', { name: 'Download' }));

    await waitFor(() => {
      expect(onUnauthorized).toHaveBeenCalledOnce();
    });
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-1');
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-2');
    expect(revokeObjectURL).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole('img')).toBeNull();
  });
});

describe('enlarged image dialog', () => {
  it('closes on a backdrop click and returns focus to its thumbnail', async () => {
    const { container } = render(<ImageAttachment fileId={17} channel="general" viewer={2} />);
    const thumbnail = await screen.findByRole('button', { name: 'Enlarge photo.png' });
    fireEvent.click(thumbnail);
    const backdrop = container.querySelector('.attachment-dialog-backdrop');
    if (backdrop === null) throw new Error('missing backdrop');

    fireEvent.pointerDown(backdrop, { button: 0 });
    fireEvent.pointerUp(backdrop, { button: 0 });
    fireEvent.click(backdrop);
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(thumbnail);
  });

  it('announces a failed viewer download only inside the dialog', async () => {
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Enlarge photo.png' }));
    const viewer = screen.getByRole('dialog');
    mockedBytes.mockResolvedValueOnce({ ok: false, failure: 'network' });
    fireEvent.click(within(viewer).getByRole('button', { name: 'Download' }));

    const error = await screen.findByText('Download unavailable. Try again.');
    expect(within(viewer).getByRole('alert')).toBe(error);
    expect(screen.getAllByRole('alert')).toEqual([error]);
    fireEvent.click(within(viewer).getByRole('button', { name: 'Close' }));
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('contains Tab, closes on Escape, and returns focus to the thumbnail', async () => {
    render(<ImageAttachment fileId={17} channel="general" viewer={2} />);
    const thumbnail = await screen.findByRole('button', { name: 'Enlarge photo.png' });
    thumbnail.focus();
    fireEvent.click(thumbnail);

    const enlarged = screen.getByRole('dialog', { name: 'photo.png' });
    const download = screen.getByRole('button', { name: 'Download' });
    const close = screen.getByRole('button', { name: 'Close' });
    expect(screen.getByRole('img', { name: 'photo.png' })).toBeDefined();
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(enlarged, { key: 'Tab' });
    expect(document.activeElement).toBe(download);
    fireEvent.keyDown(enlarged, { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(enlarged, { key: 'Escape' });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(thumbnail);

    fireEvent.keyDown(thumbnail, { key: 'Enter' });
    fireEvent.click(thumbnail);
    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(thumbnail);
  });
});

// A spoiler attachment (issue #1500): only the metadata is read until Reveal.
describe('a spoiler attachment', () => {
  const stored = `${SPOILER_FILE_PREFIX}photo.png`;
  const spoilerMeta: FileV1 = { ...metadata, filename: stored };
  const unauthorized = { ok: false, failure: 'unauthorized' } as const;

  beforeEach(() => {
    mockedMeta.mockResolvedValue({ ok: true, value: spoilerMeta });
  });

  function show(onUnauthorized?: () => void) {
    return render(<ImageAttachment fileId={17} channel="general" viewer={2} onUnauthorized={onUnauthorized} />);
  }

  it('is hidden by default: a card with the shown name, type and size, and no bytes, image or blob URL', async () => {
    const { container } = show();
    const reveal = await screen.findByRole('button', { name: 'Reveal photo.png' });
    expect(reveal.getAttribute('aria-expanded')).toBe('false');
    expect(container.textContent).toContain('Spoiler: photo.png, image/png, 4 B');
    expect(container.textContent).not.toContain(SPOILER_FILE_PREFIX);
    expect(container.querySelector('img')).toBeNull();
    expect(screen.queryByRole('button', { name: /Enlarge/ })).toBeNull();
    expect(mockedMeta).toHaveBeenCalledWith(17);
    expect(mockedBytes).not.toHaveBeenCalled();
    expect(mockedValidation).not.toHaveBeenCalled();
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it('is not revealed by a re-render, a new callback or a new message prop', async () => {
    const view = show(() => {});
    await screen.findByRole('button', { name: 'Reveal photo.png' });
    view.rerender(<ImageAttachment fileId={17} channel="general" viewer={2} onUnauthorized={() => {}} />);
    await Promise.resolve();
    expect(screen.getByRole('button', { name: 'Reveal photo.png' })).toBeDefined();
    expect(mockedBytes).not.toHaveBeenCalled();
  });

  it('reveals, validates and shows the image, then Hide revokes the blob URL', async () => {
    const { container } = show();
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal photo.png' }));
    expect(await screen.findByRole('button', { name: 'Enlarge photo.png' })).toBeDefined();
    expect(mockedBytes).toHaveBeenCalledExactlyOnceWith(17);
    expect(mockedValidation).toHaveBeenCalledOnce();
    expect(container.querySelector('img')?.getAttribute('src')).toBe('blob:preview-1');
    const hide = screen.getByRole('button', { name: 'Hide photo.png' });
    expect(hide.getAttribute('aria-expanded')).toBe('true');
    expect(hide.getAttribute('aria-controls')).toBe(container.querySelector('.spoiler-content')?.id);
    fireEvent.click(hide);
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-1');
    expect(container.querySelector('img')).toBeNull();
    expect(screen.getByRole('button', { name: 'Reveal photo.png' }).getAttribute('aria-expanded')).toBe('false');
  });

  it('keeps focus on the toggle through Reveal and Hide', async () => {
    show();
    const reveal = await screen.findByRole('button', { name: 'Reveal photo.png' });
    reveal.focus();
    fireEvent.click(reveal);
    await screen.findByRole('button', { name: 'Enlarge photo.png' });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Hide photo.png' }));
  });

  it.each([
    ['an invalid image', () => { mockedValidation.mockResolvedValue({ ok: false, reason: 'format' } as never); }],
    ['an oversize file', () => { mockedMeta.mockResolvedValue({ ok: true, value: { ...spoilerMeta, size: maxImageEncodedBytes + 1 } }); }],
    ['a declared type that is not an image', () => { mockedMeta.mockResolvedValue({ ok: true, value: { ...spoilerMeta, media_type: 'text/html' } }); }],
  ])('shows %s as the file chip after Reveal', async (_label, arrange) => {
    arrange();
    const { container } = show();
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal photo.png' }));
    await waitFor(() => {
      expect(container.querySelector('.attachment-file')).not.toBeNull();
    });
    expect(container.querySelector('img')).toBeNull();
    expect(container.querySelector('.attachment-size')).not.toBeNull();
    expect(screen.getByRole('button', { name: 'Download' })).toBeDefined();
    expect(createObjectURL).not.toHaveBeenCalled();
  });

  it('says the attachment is unavailable when the fetch fails, and reports a 401', async () => {
    mockedBytes.mockResolvedValue(unauthorized);
    const onUnauthorized = vi.fn();
    show(onUnauthorized);
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal photo.png' }));
    expect(await screen.findByText('Attachment unavailable. Try downloading it again.')).toBeDefined();
    expect(onUnauthorized).toHaveBeenCalledOnce();
    expect(screen.getByRole('button', { name: 'Hide photo.png' })).toBeDefined();
  });

  it('starts hidden again on a remount', async () => {
    const first = show();
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal photo.png' }));
    await screen.findByRole('button', { name: 'Enlarge photo.png' });
    first.unmount();
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:preview-1');
    mockedBytes.mockClear();
    const { container } = show();
    await screen.findByRole('button', { name: 'Reveal photo.png' });
    expect(container.querySelector('img')).toBeNull();
    expect(mockedBytes).not.toHaveBeenCalled();
  });

  it('offers Download while hidden, saves the stored name, and does not reveal', async () => {
    const anchors: string[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function click(this: HTMLAnchorElement) { anchors.push(this.download); });
    const { container } = show();
    fireEvent.click(await screen.findByRole('button', { name: 'Download' }));
    await waitFor(() => {
      expect(anchors).toEqual([stored]);
    });
    expect(container.querySelector('img')).toBeNull();
    expect(screen.getByRole('button', { name: 'Reveal photo.png' }).getAttribute('aria-expanded')).toBe('false');
  });

  it('offers Download after Reveal too', async () => {
    show();
    fireEvent.click(await screen.findByRole('button', { name: 'Reveal photo.png' }));
    await screen.findByRole('button', { name: 'Enlarge photo.png' });
    expect(screen.getByRole('button', { name: 'Download' })).toBeDefined();
  });

  it('does not treat a lower-case or inner prefix as a spoiler', async () => {
    mockedMeta.mockResolvedValue({ ok: true, value: { ...metadata, filename: `${SPOILER_FILE_PREFIX.toLowerCase()}photo.png` } });
    show();
    expect(await screen.findByRole('button', { name: /Enlarge/ })).toBeDefined();
    expect(screen.queryByRole('button', { name: /^Reveal/ })).toBeNull();
  });

  it('shows the names of several image-only spoilers once each, without the prefix, and never the joined stored body', async () => {
    const other = `${SPOILER_FILE_PREFIX}second.png`;
    mockedMeta.mockImplementation((id: number) => Promise.resolve({ ok: true, value: id === 17 ? spoilerMeta : { ...spoilerMeta, id: 18, filename: other } }));
    const { container } = conversation([message(1, `${stored}, ${other}`, { schema: 'conch.file_attachment.v1', data: { file_ids: [17, 18] } })]);
    await screen.findByRole('button', { name: 'Reveal second.png' });
    expect(container.textContent).not.toContain(SPOILER_FILE_PREFIX);
    expect(screen.getAllByText(/photo\.png/)).toHaveLength(1);
    expect(mockedBytes).not.toHaveBeenCalled();
  });

  it('shows an image-only spoiler’s name once, without the prefix', async () => {
    conversation([message(1, stored, { schema: 'conch.file_attachment.v1', data: { file_ids: [17] } })]);
    await screen.findByRole('button', { name: 'Reveal photo.png' });
    expect(screen.queryAllByText(new RegExp(SPOILER_FILE_PREFIX)).length).toBe(0);
    expect(mockedBytes).not.toHaveBeenCalled();
  });
});
