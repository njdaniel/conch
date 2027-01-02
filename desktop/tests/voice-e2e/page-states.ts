// What each page of a voice test said and when (issue #3915): a failure's page
// snapshot is taken at the end of the teardown, up to a minute after the
// failure, and has no times. recordStates runs in the page from the start;
// saveStates writes page-states.json beside the other artifacts.
import { writeFile } from 'node:fs/promises';
import { loadavg } from 'node:os';
import type { Page, TestInfo } from '@playwright/test';

export interface PageState {
  // Wall-clock time, as in LiveKit's, conchd's and the portal's logs.
  readonly at: string;
  readonly what: string;
  readonly state: string;
}

interface StatesWindow extends Window {
  voiceTestStates?: PageState[];
}

// The voice panel's line and the share's, the state of every WebRTC
// connection, and when the signal connection to LiveKit opened and closed. Its
// address is never kept: it carries the join token. Call it before the page
// connects; it is self-contained, as it runs in the page.
export function recordStates(): void {
  const w = window as StatesWindow;
  const kept = 400;
  const states = (w.voiceTestStates ??= []);
  const note = (what: string, state: string): void => {
    states.push({ at: new Date().toISOString(), what, state });
    if (states.length > kept) states.shift();
  };
  let peers = 0;
  const names = new WeakMap<RTCPeerConnection, string>();
  const Peer = window.RTCPeerConnection;
  window.RTCPeerConnection = class extends Peer {
    constructor(config?: RTCConfiguration) {
      super(config);
      const name = `peer ${String(++peers)}`;
      names.set(this, name);
      note(name, 'made');
      this.addEventListener('connectionstatechange', () => { note(name, this.connectionState); });
      this.addEventListener('iceconnectionstatechange', () => { note(`${name} ice`, this.iceConnectionState); });
    }
    override close(): void {
      // The browser fires no event for the page's own close.
      if (this.signalingState !== 'closed') note(names.get(this) ?? 'peer', 'closed by the page');
      super.close();
    }
  };
  let signals = 0;
  const Socket = window.WebSocket;
  window.WebSocket = class extends Socket {
    constructor(url: string | URL, protocols?: string | string[]) {
      super(url, protocols);
      if (!new URL(url, location.href).pathname.startsWith('/rtc')) return;
      const name = `signal ${String(++signals)}`;
      note(name, 'made');
      this.addEventListener('open', () => { note(name, 'open'); });
      this.addEventListener('close', (event) => { note(name, `closed ${String(event.code)}`); });
    }
  };
  const last = new Map<string, string>();
  setInterval(() => {
    for (const [what, selector] of [['voice', '.voice-phase'], ['share', '.sharing-note']] as const) {
      const text = document.querySelector(selector)?.textContent.trim() ?? '';
      if (text === (last.get(what) ?? '')) continue;
      last.set(what, text);
      note(what, text === '' ? '(gone)' : text);
    }
  }, 100);
}

export async function saveStates(info: TestInfo, pages: Readonly<Record<string, Page | undefined>>): Promise<void> {
  const saved: Record<string, readonly PageState[] | string> = {};
  for (const [name, page] of Object.entries(pages)) {
    if (page === undefined) saved[name] = 'never opened';
    else if (page.isClosed()) saved[name] = 'closed';
    else saved[name] = await page.evaluate(() => (window as StatesWindow).voiceTestStates ?? 'not recorded').catch(() => 'could not be read');
  }
  // The load says whether the machine itself stood still.
  await writeFile(info.outputPath('page-states.json'), JSON.stringify({ savedAt: new Date().toISOString(), load: loadavg(), pages: saved }, null, 2));
}
