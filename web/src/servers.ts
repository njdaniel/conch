// "Your servers" (issue #3038, docs/design/web-my-servers.md): the other Conch
// servers a person uses in this browser, as a list they keep themselves. A
// page can see no origin but its own, so nothing is recorded by itself: the
// person adds a server by its address, or pastes a list copied from another
// server. The list is kept in this origin's lasting storage, through the
// platform's preference store, one origin per line. It is never sent anywhere:
// no request carries it and it is never put in an address.
//
// Only an origin is kept (scheme, host and port): a path, query, fragment or
// user name in what was pasted is cut away. https is required except for this
// machine, as for every Conch password form.
import type { CredentialStore } from './platform/types';

export const serversKey = 'conch.web.servers';

// The most servers the list keeps, and the longest line it reads.
export const maxServers = 50;
const maxLine = 2048;

const secureScheme = 'https:';
const loopback = new Set(['localhost', '127.0.0.1', '[::1]']);

// serverOrigin is the origin a typed or pasted address names, or null when it
// names none a Conch server could be at. An address with no scheme is read as
// https.
export function serverOrigin(text: string): string | null {
  let address = text.trim();
  if (address === '' || address.length > maxLine) return null;
  // The scheme is a name of its own so that no address is written out here
  // (hygiene.test.ts: the page loads nothing from anywhere but its own
  // origin); this only reads what the person typed.
  if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(address)) address = `${secureScheme}//${address}`;
  // A browser may take a space in the host and write it %20: refuse it here.
  if (/\s/.test(address.replace(/^[^/]*\/\//, '').split(/[/?#]/)[0] ?? '')) return null;
  let url: URL;
  try {
    url = new URL(address);
  } catch {
    return null;
  }
  if (!isHost(url.hostname)) return null;
  if (url.protocol === secureScheme) return url.origin;
  if (url.protocol === 'http:' && loopback.has(url.hostname)) return url.origin;
  return null;
}

// isHost reports whether a parsed host name is one: a name or an address of
// dotted labels, or a bracketed IPv6 address. The parser has lower-cased it
// and written other alphabets as punycode.
function isHost(host: string): boolean {
  return /^\[[0-9a-f:.]+\]$/.test(host) || /^[a-z0-9_-]+(\.[a-z0-9_-]+)*\.?$/.test(host);
}

// serverName is how a kept origin is shown: without the https scheme, which
// almost every one has.
export function serverName(origin: string): string {
  return origin.replace(/^https:\/\//, '');
}

// serverLink is where a server's row leads: its own browser client.
export function serverLink(origin: string): string {
  return `${origin}/app/`;
}

export interface Added {
  // The list after adding.
  readonly servers: readonly string[];
  // How many were new.
  readonly added: number;
  // Lines that named no server, as typed.
  readonly refused: readonly string[];
  // Whether a server was left out because the list was full.
  readonly full: boolean;
}

// addServers adds every server text names, one per line, to servers. Blank
// lines and lines that start with # are skipped; self (this server) and
// servers already in the list are not added again.
export function addServers(servers: readonly string[], text: string, self: string): Added {
  const next = [...servers];
  const refused: string[] = [];
  let added = 0;
  let full = false;
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (line === '' || line.startsWith('#')) continue;
    const origin = serverOrigin(line);
    if (origin === null) {
      refused.push(line.length > 80 ? `${line.slice(0, 80)}…` : line);
      continue;
    }
    if (origin === self || next.includes(origin)) continue;
    if (next.length >= maxServers) {
      full = true;
      continue;
    }
    next.push(origin);
    added++;
  }
  return { servers: next, added, refused, full };
}

// readServers is the kept list: what storage holds, read again as if pasted,
// so a hand-edited or damaged value gives only servers.
export function readServers(store: Pick<CredentialStore, 'readPreference'>, self: string): readonly string[] {
  const kept = store.readPreference(serversKey);
  if (kept === null || kept === '') return [];
  return addServers([], kept, self).servers;
}

// writeServers keeps servers. An empty list leaves an empty value: no server
// is kept.
export function writeServers(store: Pick<CredentialStore, 'writePreference'>, servers: readonly string[]): void {
  store.writePreference(serversKey, servers.join('\n'));
}

// exportServers is the list as it is copied for another server: this server
// first, then the others, one per line, so pasting it there adds this one.
export function exportServers(self: string, servers: readonly string[]): string {
  return [self, ...servers.filter((origin) => origin !== self)].join('\n');
}
