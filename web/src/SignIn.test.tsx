import { cleanup, render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { SignIn } from './SignIn';

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('Get the app on the browser sign-in page', () => {
  it.each([
    ['advertised', { download_page: true }, '/get-conch'],
    ['disabled', { download_page: false }, null],
    ['missing on an older server', {}, null],
  ] as const)('when the download page is %s', async (_name, flag, href) => {
    const version = 'v1.2.3';
    vi.stubGlobal('fetch', (input: RequestInfo | URL) => Promise.resolve(input === '/healthz'
      ? Response.json({ status: 'ok', version, db: 'ok', voice: 'ok', ...flag })
      : Response.json({}, { status: 404 })));
    render(<SignIn origin="https://chat.example.org" notice={null} checking={false} onSubmit={vi.fn()} onPassword={vi.fn()} onForget={vi.fn()} onJoined={vi.fn()} />);

    await screen.findByText(version);
    const link = screen.queryByRole('link', { name: 'Get the app' });
    if (href === null) expect(link).toBeNull();
    else expect(link?.getAttribute('href')).toBe(href);
  });
});
