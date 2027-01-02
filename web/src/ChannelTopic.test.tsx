import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ChannelTopic } from './ChannelTopic';

const text = 'Questions, plans and progress';
let height: number;
let onResize: () => void;

beforeEach(() => {
  height = 40;
  onResize = () => undefined;
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(40);
  vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockImplementation(() => height);
  vi.stubGlobal('ResizeObserver', class {
    constructor(measure: () => void) { onResize = measure; }
    observe() { /* The test supplies the measured size. */ }
    disconnect() { onResize = () => undefined; }
  });
});

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('ChannelTopic', () => {
  it('offers the toggle only when the closed topic is cut', () => {
    render(<ChannelTopic channel={1} topic={text} />);
    expect(screen.queryByRole('button')).toBeNull();

    height = 60;
    act(onResize);
    const show = screen.getByRole('button', { name: 'Show topic' });
    expect(show.getAttribute('aria-expanded')).toBe('false');
    expect(show.getAttribute('aria-controls')).toBe(screen.getByText(text).id);

    show.focus();
    fireEvent.click(show);
    height = 40;
    act(onResize);
    const hide = screen.getByRole('button', { name: 'Hide topic' });
    expect(hide.getAttribute('aria-expanded')).toBe('true');
    expect(document.activeElement).toBe(hide);
    expect(screen.getAllByText(text)).toHaveLength(1);

    height = 60;
    fireEvent.click(hide);
    expect(screen.getByRole('button', { name: 'Show topic' })).toBe(hide);
    height = 40;
    act(onResize);
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('starts closed when the channel or topic changes', () => {
    height = 60;
    const { rerender } = render(<ChannelTopic channel={1} topic={text} />);
    fireEvent.click(screen.getByRole('button', { name: 'Show topic' }));
    rerender(<ChannelTopic channel={2} topic={text} />);
    expect(screen.getByRole('button', { name: 'Show topic' }).getAttribute('aria-expanded')).toBe('false');
    fireEvent.click(screen.getByRole('button', { name: 'Show topic' }));
    rerender(<ChannelTopic channel={2} topic="An updated topic" />);
    expect(screen.getByRole('button', { name: 'Show topic' }).getAttribute('aria-expanded')).toBe('false');
  });
});
