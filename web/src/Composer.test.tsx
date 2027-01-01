import { createEvent, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { useReducer, useState } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Composer, ComposerAttachmentProvider, heldOverText, heldText, pausedText } from './Composer';
import { attachmentDraftsReducer, attachmentsFor, initialAttachmentDrafts } from './state/attachments';
import { SPOILER_FILE_PREFIX } from './schema/file';
import type { Audience } from './schema/message';

const target = { net: null, whisper: null, refusal: null, note: null };

function png(width = 1, height = 1): Uint8Array<ArrayBuffer> {
  return Uint8Array.from([
    0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
    0, 0, 0, 13, 0x49, 0x48, 0x44, 0x52,
    (width >>> 24) & 255, (width >>> 16) & 255, (width >>> 8) & 255, width & 255,
    (height >>> 24) & 255, (height >>> 16) & 255, (height >>> 8) & 255, height & 255,
    8, 6, 0, 0, 0, 0, 0, 0, 0,
  ]);
}

function image(name: string, type = 'image/png'): File {
  return new File([png()], name, { type });
}

type Folk = ReadonlyMap<number, { readonly name: string; readonly kind: 'human' | 'agent' }>;

function Harness({ onSend, onEditLast, enabled = true, paused = false, people = new Map([[2, { name: 'ada', kind: 'human' as const }]]) }: { readonly onSend: (body: string, audience: Audience | undefined, attachments?: readonly unknown[]) => void; readonly enabled?: boolean; readonly paused?: boolean; readonly people?: Folk; readonly onEditLast?: (composer: HTMLTextAreaElement) => boolean }) {
  const [draft, setDraft] = useState('');
  const [attachments, dispatch] = useReducer(attachmentDraftsReducer, initialAttachmentDrafts);
  return (
    <ComposerAttachmentProvider value={{
      attachments: attachmentsFor(attachments, 'general'),
      add: (files) => { dispatch({ type: 'add', channel: 'general', files }); },
      remove: (clientId) => { dispatch({ type: 'remove', channel: 'general', clientId }); },
      spoiler: (clientId, spoiler) => { dispatch({ type: 'spoiler', channel: 'general', clientId, spoiler }); },
      cancel: () => undefined,
      retry: () => undefined,
      editing: () => undefined,
    }}>
      <Composer
        channel="general"
        target={target}
        nets={new Map()}
        monitored={new Set()}
        people={people}
        viewer={2}
        draft={draft}
        enabled={enabled}
        paused={paused}
        onDraft={setDraft}
        onTarget={() => undefined}
        onSend={onSend}
        {...(onEditLast === undefined ? {} : { onEditLast })}
        atBottom={() => undefined}
      />
    </ComposerAttachmentProvider>
  );
}

const createObjectURL = vi.fn<(blob: Blob) => string>();
const revokeObjectURL = vi.fn<(url: string) => void>();
const decode = vi.fn<() => Promise<{ width: number; height: number; close: () => void }>>();

beforeEach(() => {
  let next = 1;
  createObjectURL.mockImplementation(() => `blob:draft-${String(next++)}`);
  decode.mockImplementation(() => Promise.resolve({ width: 1, height: 1, close: vi.fn() }));
  vi.stubGlobal('URL', { createObjectURL, revokeObjectURL });
  vi.stubGlobal('createImageBitmap', decode);
});

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  vi.unstubAllGlobals();
});

describe('composer image drafts', () => {
  it.each(['drop', 'picker'])('says when an early file from the %s cannot be attached', (source) => {
    const { container } = render(<Harness onSend={vi.fn()} enabled={false} />);
    const files = [image('early.png')];
    if (source === 'drop') {
      const form = container.querySelector('form') as HTMLFormElement;
      const dataTransfer = { files, types: ['Files'] };
      expect(fireEvent.dragOver(form, { dataTransfer })).toBe(false);
      expect(fireEvent.drop(form, { dataTransfer })).toBe(false);
    } else {
      fireEvent.change(screen.getByLabelText('Choose files'), { target: { files } });
    }
    expect(screen.getByRole('alert').textContent).toBe('Wait for the server to connect, then add the file again.');
    expect(screen.queryByText('early.png')).toBeNull();
  });

  it('feeds paste, drop and picker through one preview flow without sending', async () => {
    const onSend = vi.fn();
    const { container } = render(<Harness onSend={onSend} />);
    const box = screen.getByLabelText('Message #general');
    fireEvent.paste(box, { clipboardData: { files: [image('paste.png')] } });
    await screen.findByText('paste.png');
    fireEvent.drop(container.querySelector('form') as HTMLFormElement, { dataTransfer: { files: [image('drop.png')], types: ['Files'] } });
    await screen.findByText('drop.png');
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files: [image('picker.png', 'image/jpeg')] } });
    await screen.findByText('picker.png');

    expect(screen.getAllByRole('listitem')).toHaveLength(3);
    expect(onSend).not.toHaveBeenCalled();
    // The name shows at commit; the preview's object URL is made in a passive
    // effect that can land a tick later under load, so wait on the call.
    await waitFor(() => { expect(createObjectURL).toHaveBeenCalledTimes(3); });
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(false);
  });

  it('leaves text-only paste and IME Enter alone', () => {
    const onSend = vi.fn();
    render(<Harness onSend={onSend} />);
    const box = screen.getByLabelText('Message #general');
    const allowed = fireEvent.paste(box, { clipboardData: { files: [], items: [{ kind: 'string' }] } });
    expect(allowed).toBe(true);
    expect(screen.queryByRole('list', { name: 'Files to send' })).toBeNull();

    fireEvent.change(box, { target: { value: 'かな' } });
    const composing = createEvent.keyDown(box, { key: 'Enter' });
    Object.defineProperty(composing, 'isComposing', { value: true });
    fireEvent(box, composing);
    expect(onSend).not.toHaveBeenCalled();
    fireEvent.keyDown(box, { key: 'Enter' });
    expect(onSend).toHaveBeenCalledWith('かな', undefined, []);
  });

  it('uses filenames for an image-only body and keeps a caption when present', async () => {
    const onSend = vi.fn();
    render(<Harness onSend={onSend} />);
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files: [image('shot.png')] } });
    await screen.findByText('shot.png');
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect(onSend).toHaveBeenLastCalledWith('shot.png', undefined, [expect.objectContaining({ filename: 'shot.png' })]);

    cleanup();
    render(<Harness onSend={onSend} />);
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files: [image('captioned.png')] } });
    await screen.findByText('captioned.png');
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'look at this' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect(onSend).toHaveBeenLastCalledWith('look at this', undefined, [expect.objectContaining({ filename: 'captioned.png' })]);
  });

  it('removes previews and revokes their object URLs on removal and unmount', async () => {
    const view = render(<Harness onSend={vi.fn()} />);
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files: [image('one.png'), image('two.png')] } });
    await screen.findByText('two.png');
    fireEvent.click(screen.getByRole('button', { name: 'Remove one.png' }));
    expect(screen.queryByText('one.png')).toBeNull();
    await waitFor(() => { expect(revokeObjectURL).toHaveBeenCalledWith('blob:draft-1'); });
    view.unmount();
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:draft-2');
  });

  it('sends an image that fails the check, and any other file, as a file chip with no preview', async () => {
    render(<Harness onSend={vi.fn()} />);
    const picker = screen.getByLabelText('Choose files');
    fireEvent.change(picker, { target: { files: [new File(['<svg/>'], 'fake.png', { type: 'image/png' })] } });
    await screen.findByText('fake.png');
    expect(screen.queryByRole('alert')).toBeNull();
    expect(createObjectURL).not.toHaveBeenCalled();

    decode.mockRejectedValueOnce(new Error('broken raster'));
    fireEvent.change(picker, { target: { files: [image('corrupt.png')] } });
    await screen.findByText('corrupt.png');

    fireEvent.change(picker, { target: { files: [new File([png(8193, 1)], 'huge.png', { type: 'image/png' })] } });
    await screen.findByText('huge.png');

    fireEvent.change(picker, { target: { files: [new File(['%PDF-1.4'], 'notes.pdf', { type: 'application/pdf' }), new File(['PK'], 'a.zip', { type: '' })] } });
    await screen.findByText('notes.pdf');
    await screen.findByText('a.zip');
    expect(screen.getByText('8 B')).toBeDefined();
    expect(screen.getAllByRole('listitem')).toHaveLength(5);
    expect(document.querySelectorAll('li.draft-attachment img')).toHaveLength(0);
    expect(createObjectURL).not.toHaveBeenCalled();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('names its button Attach and puts no type filter on the picker', () => {
    render(<Harness onSend={vi.fn()} />);
    expect(screen.getByRole('button', { name: 'Attach' })).toBeDefined();
    expect(screen.getByLabelText('Choose files').hasAttribute('accept')).toBe(false);
  });

  it('takes a pasted or dropped file of any type', async () => {
    const { container } = render(<Harness onSend={vi.fn()} />);
    fireEvent.paste(screen.getByLabelText('Message #general'), { clipboardData: { files: [new File(['x'], 'pasted.txt', { type: 'text/plain' })] } });
    await screen.findByText('pasted.txt');
    fireEvent.drop(container.querySelector('form') as HTMLFormElement, { dataTransfer: { files: [new File(['y'], 'dropped.zip', { type: 'application/zip' })], types: ['Files'] } });
    await screen.findByText('dropped.zip');
  });

  it('accepts only the remaining count and explains the limit', async () => {
    render(<Harness onSend={vi.fn()} />);
    const files = Array.from({ length: 11 }, (_, index) => image(`${String(index)}.png`));
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files } });
    await screen.findByText('9.png');
    expect(screen.getAllByRole('listitem')).toHaveLength(10);
    expect(screen.queryByText('10.png')).toBeNull();
    expect(screen.getByRole('alert').textContent).toContain('Only 10 files');
  });
});

describe('@mention completion', () => {
  // The viewer is 2 (owner): they are not offered to themselves.
  const channel: Folk = new Map([
    [1, { name: 'member-1', kind: 'human' }],
    [2, { name: 'owner', kind: 'human' }],
    [3, { name: 'member-2', kind: 'human' }],
    [4, { name: 'helper', kind: 'agent' }],
  ]);
  const box = () => screen.getByLabelText<HTMLTextAreaElement>('Message #general');
  const type = (text: string) => {
    fireEvent.change(box(), { target: { value: text, selectionStart: text.length, selectionEnd: text.length } });
  };
  const options = () => within(screen.getByRole('listbox')).getAllByRole('option').map((o) => o.textContent);

  it('offers channel members as a listbox, and only them', () => {
    render(<Harness onSend={vi.fn()} people={channel} />);
    type('hi @me');
    expect(screen.getByRole('listbox', { name: 'Mention suggestions' })).toBeTruthy();
    expect(options()).toEqual(['@member-1', '@member-2']);
    expect(box().getAttribute('aria-controls')).toBe('composer-mention-list');
    expect(box().getAttribute('aria-activedescendant')).toBe('composer-mention-option-0');
    type('hi @stranger');
    expect(screen.queryByRole('listbox')).toBeNull();
  });

  it('works by keyboard: arrows move, Enter and Tab insert, Escape closes', () => {
    const onSend = vi.fn();
    render(<Harness onSend={onSend} people={channel} />);
    type('@');
    expect(options()).toEqual(['@helper', '@member-1', '@member-2']);
    fireEvent.keyDown(box(), { key: 'ArrowDown' });
    expect(within(screen.getByRole('listbox')).getAllByRole('option')[1]?.getAttribute('aria-selected')).toBe('true');
    fireEvent.keyDown(box(), { key: 'ArrowUp' });
    fireEvent.keyDown(box(), { key: 'ArrowUp' });
    expect(within(screen.getByRole('listbox')).getAllByRole('option').at(-1)?.getAttribute('aria-selected')).toBe('true');
    fireEvent.keyDown(box(), { key: 'Escape' });
    expect(screen.queryByRole('listbox')).toBeNull();
    type('@member-2');
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(box().value).toBe('@member-2 ');
    expect(onSend).not.toHaveBeenCalled();
    type('x @hel');
    fireEvent.keyDown(box(), { key: 'Tab' });
    expect(box().value).toBe('x @helper ');
  });

  it('keeps one popup at a time: with the caret on a :short, the emoji list wins', async () => {
    const onSend = vi.fn();
    render(<Harness onSend={onSend} people={channel} />);
    // A mention token earlier in the text, the caret on `:fire`: both could match.
    type('@member-2 hi :fire');
    await screen.findByRole('listbox', { name: 'Emoji suggestions' });
    expect(screen.getAllByRole('listbox')).toHaveLength(1);
    expect(box().getAttribute('aria-controls')).toBe('composer-emoji-list');
    fireEvent.keyDown(box(), { key: 'Escape' });
    expect(screen.queryByRole('listbox')).toBeNull();
    expect(box().value).toBe('@member-2 hi :fire');
    type('@member-2 hi :fir');
    await screen.findByRole('listbox', { name: 'Emoji suggestions' });
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(box().value).not.toContain(':fir');
    expect(box().value.startsWith('@member-2 hi ')).toBe(true);
    expect(box().value).not.toContain('@member-2 @');
    expect(onSend).not.toHaveBeenCalled();
  });

  it('shows only the mention list with the caret on a mention and no :short', () => {
    const onSend = vi.fn();
    render(<Harness onSend={onSend} people={channel} />);
    type(':fire x @mem');
    expect(screen.getAllByRole('listbox')).toHaveLength(1);
    expect(screen.getByRole('listbox', { name: 'Mention suggestions' })).toBeTruthy();
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(box().value).toBe(':fire x @member-1 ');
    expect(onSend).not.toHaveBeenCalled();
  });
});

describe('Mark as spoiler on a draft (issue #1500)', () => {
  it('toggles per draft with aria-pressed, and sends the prefixed name as the image-only body', async () => {
    const onSend = vi.fn();
    render(<Harness onSend={onSend} />);
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files: [image('one.png'), image('two.png')] } });
    await screen.findByText('two.png');
    const one = screen.getByRole('button', { name: 'Mark one.png as spoiler' });
    const two = screen.getByRole('button', { name: 'Mark two.png as spoiler' });
    expect(one.getAttribute('aria-pressed')).toBe('false');
    fireEvent.click(two);
    expect(screen.getByRole('button', { name: 'Mark two.png as spoiler' }).getAttribute('aria-pressed')).toBe('true');
    expect(screen.getByRole('button', { name: 'Mark one.png as spoiler' }).getAttribute('aria-pressed')).toBe('false');
    // The draft preview keeps showing the file as chosen.
    expect(screen.getByText('two.png')).toBeDefined();
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect(onSend).toHaveBeenLastCalledWith(`one.png, ${SPOILER_FILE_PREFIX}two.png`, undefined, [
      expect.objectContaining({ filename: 'one.png', spoiler: false }),
      expect.objectContaining({ filename: 'two.png', spoiler: true }),
    ]);
  });

  it('disables the mark of a file whose name is too long, with the reason', async () => {
    render(<Harness onSend={vi.fn()} />);
    const name = `a.${'b'.repeat(250)}`;
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files: [image(name)] } });
    const toggle = await screen.findByRole('button', { name: `Mark ${name} as spoiler` });
    expect(toggle.hasAttribute('disabled')).toBe(true);
    expect(screen.getByText('This file name is too long to mark as a spoiler.')).toBeDefined();
    expect(toggle.getAttribute('aria-describedby')).not.toBeNull();
  });

  it('is a native button that a keyboard reaches', async () => {
    render(<Harness onSend={vi.fn()} />);
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files: [image('one.png')] } });
    const toggle = await screen.findByRole('button', { name: 'Mark one.png as spoiler' });
    expect(toggle.tagName).toBe('BUTTON');
    expect(toggle.getAttribute('type')).toBe('button');
  });
});

describe('the composer is one bar (issue #3364)', () => {
  it('holds Attach, the To: chip, the text, Aa, Add emoji and Send in one box, in that order', () => {
    const { container } = render(<Harness onSend={vi.fn()} />);
    const box = container.querySelector('.composer-box');
    expect(box).not.toBeNull();
    const order = Array.from(box?.querySelectorAll('button:not([role="toolbar"] button), select, textarea') ?? []).map((el) => el.getAttribute('aria-label') ?? el.id);
    expect(order).toEqual(['Attach', 'composer-to', 'composer-text', 'Formatting', 'Add emoji', '']);  // Send is named by its text
    expect(container.querySelector('.audience-row')).toBeNull();
    expect(box?.contains(screen.getByLabelText('To:'))).toBe(true);
    expect(box?.contains(screen.getByLabelText('Message #general'))).toBe(true);
  });

  it('keeps the accessible names, and the placeholder says where the message goes', () => {
    render(<Harness onSend={vi.fn()} />);
    const text = screen.getByLabelText('Message #general');
    expect(text.getAttribute('placeholder')).toBe('Message #general');
    expect(screen.getByLabelText('To:').tagName).toBe('SELECT');
  });

  it('closes the formatting toolbar with a second click on Aa', () => {
    render(<Harness onSend={vi.fn()} />);
    const toggle = screen.getByRole('button', { name: 'Formatting' });
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(toggle);
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
    fireEvent.click(toggle);
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
  });
});

describe('Up to edit the last message', () => {
  const box = () => screen.getByLabelText('Message #general');
  it('calls the edit handler only for an empty draft and consumes only a successful edit', () => {
    const onEditLast = vi.fn(() => true);
    render(<Harness onSend={vi.fn()} onEditLast={onEditLast} />);
    expect(fireEvent.keyDown(box(), { key: 'ArrowUp' })).toBe(false);
    expect(onEditLast).toHaveBeenCalledWith(box());
    onEditLast.mockReturnValue(false);
    expect(fireEvent.keyDown(box(), { key: 'ArrowUp' })).toBe(true);
    onEditLast.mockClear();
    for (const text of ['text', ' ', '\n']) {
      fireEvent.change(box(), { target: { value: text } });
      expect(fireEvent.keyDown(box(), { key: 'ArrowUp' })).toBe(true);
    }
    expect(onEditLast).not.toHaveBeenCalled();
  });

  it.each(['shiftKey', 'ctrlKey', 'altKey', 'metaKey', 'isComposing'])('ignores %s', (flag) => {
    const onEditLast = vi.fn(() => true);
    render(<Harness onSend={vi.fn()} onEditLast={onEditLast} />);
    expect(fireEvent.keyDown(box(), { key: 'ArrowUp', [flag]: true })).toBe(true);
    expect(onEditLast).not.toHaveBeenCalled();
  });

  it('ignores Up during an IME composition even without the keyboard event flag', () => {
    const onEditLast = vi.fn(() => true);
    render(<Harness onSend={vi.fn()} onEditLast={onEditLast} />);
    fireEvent.compositionStart(box());
    fireEvent.keyDown(box(), { key: 'ArrowUp' });
    expect(onEditLast).not.toHaveBeenCalled();
    fireEvent.compositionEnd(box());
    fireEvent.keyDown(box(), { key: 'ArrowUp' });
    expect(onEditLast).toHaveBeenCalledOnce();
  });

  it.each(['@', ':fir'])('keeps Up navigating the %s suggestion list', async (text) => {
    const onEditLast = vi.fn(() => true);
    render(<Harness onSend={vi.fn()} onEditLast={onEditLast} people={new Map([[3, { name: 'bea', kind: 'human' }]])} />);
    fireEvent.change(box(), { target: { value: text, selectionStart: text.length } });
    const list = await screen.findByRole('listbox');
    expect(fireEvent.keyDown(box(), { key: 'ArrowUp' })).toBe(false);
    expect(within(list).getAllByRole('option').at(-1)?.getAttribute('aria-selected')).toBe('true');
    expect(onEditLast).not.toHaveBeenCalled();
  });
});

// Issue #3811: a break pauses sending, never writing.
describe('while sending is paused', () => {
  const box = () => screen.getByRole<HTMLTextAreaElement>('textbox');
  const send = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Send' });

  it('keeps the box, its focus and its cursor, and takes text in the middle', () => {
    const { rerender } = render(<Harness onSend={vi.fn()} />);
    const before = box();
    before.focus();
    fireEvent.change(before, { target: { value: 'the fox' } });
    before.setSelectionRange(4, 4);
    rerender(<Harness onSend={vi.fn()} paused />);
    expect(box()).toBe(before);
    expect(document.activeElement).toBe(before);
    expect([before.disabled, before.readOnly, before.selectionStart]).toEqual([false, false, 4]);
    fireEvent.change(before, { target: { value: 'the quick fox' } });
    rerender(<Harness onSend={vi.fn()} />);
    expect(document.activeElement).toBe(before);
    expect(before.value).toBe('the quick fox');
  });

  it('leaves a word an input method is composing alone, and its Enter is no send', () => {
    const onSend = vi.fn();
    const { rerender } = render(<Harness onSend={onSend} />);
    const before = box();
    before.focus();
    fireEvent.compositionStart(before);
    fireEvent.change(before, { target: { value: 'か' } });
    rerender(<Harness onSend={onSend} paused />);
    expect(document.activeElement).toBe(before);
    fireEvent.change(before, { target: { value: 'かな' } });
    fireEvent.keyDown(before, { key: 'Enter', isComposing: true });
    expect(screen.queryByRole('alert')).toBeNull();
    fireEvent.compositionEnd(before);
    rerender(<Harness onSend={onSend} />);
    expect(before.value).toBe('かな');
    expect(onSend).not.toHaveBeenCalled();
  });

  it('says after every Enter that nothing was sent, once for a key held down', () => {
    const onSend = vi.fn();
    render(<Harness onSend={onSend} paused />);
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(screen.queryByRole('alert')).toBeNull();
    fireEvent.change(box(), { target: { value: 'hello' } });
    expect(box().getAttribute('aria-describedby')).toBe(screen.getByText(pausedText).id);
    fireEvent.keyDown(box(), { key: 'Enter' });
    const first = screen.getByRole('alert');
    expect(first.textContent).toBe(`${heldText} ${pausedText}`);
    expect(box().getAttribute('aria-describedby')).toBe(first.id);
    fireEvent.keyDown(box(), { key: 'Enter', repeat: true });
    expect(screen.getByRole('alert')).toBe(first);
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(screen.getByRole('alert')).not.toBe(first);
    expect(onSend).not.toHaveBeenCalled();
    expect(box().value).toBe('hello');
    // Writing on makes it an ordinary paused draft again.
    fireEvent.change(box(), { target: { value: 'hello there' } });
    expect(screen.queryByRole('alert')).toBeNull();
    fireEvent.change(box(), { target: { value: 'hello' } });
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('says once it is back that a held message has not gone, and nothing when none was held', () => {
    const onSend = vi.fn();
    const { rerender } = render(<Harness onSend={onSend} paused />);
    fireEvent.change(box(), { target: { value: 'hello' } });
    rerender(<Harness onSend={onSend} />);
    expect(screen.queryByRole('alert')).toBeNull();
    rerender(<Harness onSend={onSend} paused />);
    fireEvent.keyDown(box(), { key: 'Enter' });
    rerender(<Harness onSend={onSend} />);
    expect(screen.getByRole('alert').textContent).toBe(heldOverText);
    expect(onSend).not.toHaveBeenCalled();
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(onSend).toHaveBeenCalledExactlyOnceWith('hello', undefined, []);
    // The text is still in the box here, as while files are uploaded: it goes.
    expect(box().value).toBe('hello');
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('sends nothing for a key held down from the break into the time after it', () => {
    const onSend = vi.fn();
    const { rerender } = render(<Harness onSend={onSend} paused />);
    fireEvent.change(box(), { target: { value: 'hello' } });
    fireEvent.keyDown(box(), { key: 'Enter' });
    rerender(<Harness onSend={onSend} />);
    fireEvent.keyDown(box(), { key: 'Enter', repeat: true });
    expect(onSend).not.toHaveBeenCalled();
    expect(screen.getByRole('alert').textContent).toBe(heldOverText);
  });

  it('forgets a held message when a file is added to it', async () => {
    render(<Harness onSend={vi.fn()} paused />);
    fireEvent.change(box(), { target: { value: 'hello' } });
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(screen.getByRole('alert')).toBeTruthy();
    fireEvent.paste(box(), { clipboardData: { files: [image('late.png')] } });
    await screen.findByText('late.png');
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('takes a pasted, dropped and picked file into the draft, and sends none', async () => {
    const onSend = vi.fn();
    const { container, rerender } = render(<Harness onSend={onSend} paused />);
    fireEvent.paste(box(), { clipboardData: { files: [image('paste.png')] } });
    await screen.findByText('paste.png');
    fireEvent.drop(container.querySelector('form') as HTMLFormElement, { dataTransfer: { files: [image('drop.png')], types: ['Files'] } });
    await screen.findByText('drop.png');
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Attach' }).disabled).toBe(false);
    fireEvent.change(screen.getByLabelText('Choose files'), { target: { files: [image('picker.png')] } });
    await screen.findByText('picker.png');
    expect(send().disabled).toBe(true);
    fireEvent.keyDown(box(), { key: 'Enter' });
    expect(screen.getByRole('alert').textContent).toContain(heldText);
    expect(onSend).not.toHaveBeenCalled();
    rerender(<Harness onSend={onSend} />);
    expect(screen.getAllByRole('listitem')).toHaveLength(3);
    expect(send().disabled).toBe(false);
  });

  it('is off, paused or not, for somebody who may not write', () => {
    const { rerender } = render(<Harness onSend={vi.fn()} enabled={false} />);
    expect(box().disabled).toBe(true);
    rerender(<Harness onSend={vi.fn()} enabled={false} paused />);
    expect(box().disabled).toBe(true);
    expect(send().disabled).toBe(true);
  });
});
