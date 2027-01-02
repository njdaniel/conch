// Settings → Your servers (issue #3038): adding, removing, copying and
// pasting a list, kept in this origin's storage, and never a request: the
// section has no reason to call any server, its own included.
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import { platform } from './platform';
import { serversKey } from './servers';
import { YourServers } from './YourServers';

const self = 'https://here.example';

describe('YourServers', () => {
  let fetchSpy: Mock<() => Promise<Response>>;

  beforeEach(() => {
    localStorage.clear();
    fetchSpy = vi.fn(() => Promise.reject(new Error('no request expected')));
    vi.stubGlobal('fetch', fetchSpy);
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    localStorage.clear();
  });

  const list = () => screen.getByRole('list', { name: 'Your servers' });
  const add = (text: string) => {
    fireEvent.change(screen.getByLabelText('Add a server'), { target: { value: text } });
    fireEvent.click(screen.getByRole('button', { name: 'Add' }));
  };
  const addField = () => screen.getByLabelText<HTMLInputElement>('Add a server');

  it('shows this server with its unread count, and nothing else at first', () => {
    render(<YourServers self={self} unread={3} />);
    const rows = within(list()).getAllByRole('listitem');
    expect(rows).toHaveLength(1);
    expect(rows[0]?.textContent).toContain('here.example');
    expect(rows[0]?.textContent).toContain('3 unread in channels');
    expect(within(list()).queryByRole('link')).toBeNull();
  });

  it('adds a server as a link to its own client, keeps it, and removes it', () => {
    const { unmount } = render(<YourServers self={self} unread={0} />);
    add('https://there.example/app/#/c/general');
    const link = within(list()).getByRole('link', { name: 'there.example' });
    expect(link.getAttribute('href')).toBe('https://there.example/app/');
    expect(link.getAttribute('rel')).toBe('noopener noreferrer');
    expect(screen.getByRole('status').textContent).toBe('Added 1 server.');
    expect(addField().value).toBe('');
    expect(localStorage.getItem(serversKey)).toBe('https://there.example');

    unmount();
    render(<YourServers self={self} unread={0} />);
    fireEvent.click(within(list()).getByRole('button', { name: 'Remove there.example' }));
    expect(within(list()).queryByRole('link')).toBeNull();
    expect(localStorage.getItem(serversKey)).toBe('');
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('refuses an address that is not a server and keeps what was typed', () => {
    render(<YourServers self={self} unread={0} />);
    add('http://plain.example');
    expect(screen.getByRole('alert').textContent).toContain('Not a server address: http://plain.example');
    expect(addField().value).toBe('http://plain.example');
    expect(localStorage.getItem(serversKey)).toBe('');
  });

  it('copies this server and the list, and adds a pasted list', async () => {
    const copied: string[] = [];
    vi.spyOn(platform.services, 'copyText').mockImplementation((text) => {
      copied.push(text);
      return Promise.resolve();
    });
    render(<YourServers self={self} unread={0} />);
    add('a.example');
    fireEvent.click(screen.getByRole('button', { name: 'Copy or paste a list' }));
    fireEvent.click(screen.getByRole('button', { name: 'Copy list' }));
    expect(await screen.findByText(/^Copied\./)).toBeTruthy();
    expect(copied).toEqual(['https://here.example\nhttps://a.example']);

    fireEvent.change(screen.getByLabelText('Paste a list from another server'), { target: { value: 'https://b.example\nhttps://here.example\na.example\n' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add these' }));
    expect(within(list()).getAllByRole('link').map((link) => link.textContent)).toEqual(['a.example', 'b.example']);
    expect(localStorage.getItem(serversKey)).toBe('https://a.example\nhttps://b.example');

    fireEvent.click(screen.getByRole('button', { name: 'Forget the list' }));
    expect(within(list()).queryByRole('link')).toBeNull();
    expect(localStorage.getItem(serversKey)).toBe('');
    expect(fetchSpy).not.toHaveBeenCalled();
  });

  it('says so when the browser refuses copying', async () => {
    vi.spyOn(platform.services, 'copyText').mockImplementation(() => Promise.reject(new Error('denied')));
    render(<YourServers self={self} unread={0} />);
    fireEvent.click(screen.getByRole('button', { name: 'Copy or paste a list' }));
    fireEvent.click(screen.getByRole('button', { name: 'Copy list' }));
    expect(await screen.findByText('This browser did not allow copying.')).toBeTruthy();
  });

  it('follows a change another tab made', () => {
    render(<YourServers self={self} unread={0} />);
    localStorage.setItem(serversKey, 'https://c.example');
    fireEvent(window, new StorageEvent('storage', { key: serversKey, storageArea: localStorage }));
    expect(within(list()).getByRole('link', { name: 'c.example' })).toBeTruthy();
  });
});

describe('an address that names no host (issue #3934)', () => {
  afterEach(() => {
    cleanup();
    localStorage.clear();
  });

  it.each(['not a server', 'not!a!server'])('refuses %j in words, beside the field', (typed) => {
    render(<YourServers self={self} unread={0} />);
    const field = screen.getByLabelText<HTMLInputElement>('Add a server');
    fireEvent.change(field, { target: { value: typed } });
    fireEvent.click(screen.getByRole('button', { name: 'Add' }));
    expect(screen.getByRole('alert').textContent).toBe(`Not a server address: ${typed}. Use an address such as chat.example.org.`);
    expect(field.getAttribute('aria-invalid')).toBe('true');
    expect(field.getAttribute('aria-describedby')?.split(' ')).toContain(screen.getByRole('alert').id);
    expect(field.value).toBe(typed);
    expect(localStorage.getItem(serversKey)).toBe('');
    fireEvent.input(field, { target: { value: 'a.example' } });
    expect(screen.queryByRole('alert')).toBeNull();
  });
});
