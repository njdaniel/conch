// The kept list of "Your servers" (issue #3038): what an address is read as,
// what is kept and what is refused, and that a damaged stored value gives
// only servers.
import { describe, expect, it } from 'vitest';
import { addServers, exportServers, maxServers, readServers, serverName, serverOrigin, serversKey, writeServers } from './servers';

const self = 'https://here.example';

function memoryStore(initial: string | null = null) {
  const kept = new Map<string, string>();
  if (initial !== null) kept.set(serversKey, initial);
  return {
    kept,
    readPreference: (key: string) => kept.get(key) ?? null,
    writePreference: (key: string, value: string | null) => {
      if (value === null) kept.delete(key);
      else kept.set(key, value);
      return true;
    },
  };
}

describe('serverOrigin', () => {
  it.each([
    ['chat.example.org', 'https://chat.example.org'],
    ['  chat.example.org  ', 'https://chat.example.org'],
    ['https://chat.example.org', 'https://chat.example.org'],
    ['https://Chat.Example.org:8443/app/#/c/general', 'https://chat.example.org:8443'],
    ['https://someone:secret@chat.example.org/app/?x=1', 'https://chat.example.org'],
    ['chat.example.org/app/', 'https://chat.example.org'],
    ['localhost:8080', 'https://localhost:8080'],
    ['http://localhost:8080', 'http://localhost:8080'],
    ['http://127.0.0.1:8080/app/', 'http://127.0.0.1:8080'],
    ['http://[::1]:8080', 'http://[::1]:8080'],
    ['https://chat.example.org:443', 'https://chat.example.org'],
  ])('reads %j as %j', (text, origin) => {
    expect(serverOrigin(text)).toBe(origin);
  });

  it.each([
    [''],
    ['   '],
    ['http://chat.example.org'],
    ['ftp://chat.example.org'],
    ['javascript://alert(1)'],
    ['data://text/plain,hi'],
    ['file:///etc/hosts'],
    ['not a server'],
    ['https://'],
    [`https://${'a'.repeat(2050)}.example`],
  ])('refuses %j', (text) => {
    expect(serverOrigin(text)).toBeNull();
  });

  // A browser may take these where this test's parser does not (issue #3934).
  it.each(['not a server', 'not!a!server', 'a%41!b', 'https://two words/app/'])('refuses %j, which names no host', (text) => {
    expect(serverOrigin(text)).toBeNull();
  });

  it.each([
    ['CHAT.Example.ORG:8443/app/', 'https://chat.example.org:8443'],
    ['my_host.lan', 'https://my_host.lan'],
    ['[::1]:8080', 'https://[::1]:8080'],
    ['chat.example.org/a path', 'https://chat.example.org'],
  ])('still takes %j', (text, origin) => {
    expect(serverOrigin(text)).toBe(origin);
  });
});

describe('addServers', () => {
  it('adds each new server once and never this one', () => {
    const result = addServers(['https://a.example'], ['b.example', 'https://a.example/app/', self, '# a note', '', 'b.example'].join('\n'), self);
    expect(result).toEqual({ servers: ['https://a.example', 'https://b.example'], added: 1, refused: [], full: false });
  });

  it('says which lines named no server, cut short', () => {
    const long = `nope ${'x'.repeat(100)}`;
    const result = addServers([], `http://plain.example\r\nc.example\r\n${long}`, self);
    expect(result.servers).toEqual(['https://c.example']);
    expect(result.refused).toEqual(['http://plain.example', `${long.slice(0, 80)}…`]);
  });

  it(`keeps at most ${String(maxServers)}`, () => {
    const many = Array.from({ length: maxServers + 3 }, (_, i) => `s${String(i)}.example`).join('\n');
    const result = addServers([], many, self);
    expect(result.servers).toHaveLength(maxServers);
    expect(result.added).toBe(maxServers);
    expect(result.full).toBe(true);
  });
});

describe('storage', () => {
  it('round-trips through the preference store, one origin per line', () => {
    const store = memoryStore();
    writeServers(store, ['https://a.example', 'http://localhost:8080']);
    expect(store.kept.get(serversKey)).toBe('https://a.example\nhttp://localhost:8080');
    expect(readServers(store, self)).toEqual(['https://a.example', 'http://localhost:8080']);
  });

  it('reads nothing from nothing, an empty value, or a damaged one', () => {
    expect(readServers(memoryStore(), self)).toEqual([]);
    expect(readServers(memoryStore(''), self)).toEqual([]);
    expect(readServers(memoryStore('{"not":"a list"}\njavascript:alert(1)\nhttps://ok.example/path\nhttps://ok.example\nhttps://here.example'), self)).toEqual(['https://ok.example']);
  });

  it('reads nothing when storage is refused', () => {
    expect(readServers({ readPreference: () => null }, self)).toEqual([]);
  });
});

describe('export', () => {
  it('puts this server first so pasting it elsewhere adds it there', () => {
    const text = exportServers(self, ['https://a.example', self]);
    expect(text).toBe('https://here.example\nhttps://a.example');
    expect(addServers([], text, 'https://a.example').servers).toEqual([self]);
  });

  it('names a server without https://', () => {
    expect(serverName('https://a.example:8443')).toBe('a.example:8443');
    expect(serverName('http://localhost:8080')).toBe('http://localhost:8080');
  });
});
