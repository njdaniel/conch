// linkify splits a message body into text and http(s) links. The body is other
// people's text: the result is data for React elements (Linkified.tsx), never
// HTML, and only a URL that new URL() accepts with an http: or https: scheme
// becomes a link.
//
// Every step is linear in the body: one forward scan for a scheme, one pass
// over the non-space run that follows, and a trim that counts brackets once.
// A run longer than maxLink stays text rather than becoming a link.

export type Segment =
  | { readonly kind: 'text'; readonly text: string }
  | { readonly kind: 'link'; readonly text: string; readonly href: string };

export const maxLink = 2048;

const scheme = /https?:\/\//gi;
// A run ends at whitespace, an angle bracket, a quote, or the "](" of a masked
// link. Stopping there, in the scan itself, keeps every character read once:
// cutting the run afterwards would leave the next scan to read it again.
const word = /(?:[^\s<>"\]]|\](?!\())*/y;
const trailing = '.,;:!?\'*';
const pairs: Readonly<Record<string, string>> = { ')': '(', ']': '[', '}': '{' };

// A letter or digit before the scheme means it is the end of some other word.
function wordChar(ch: string | undefined): boolean {
  return ch !== undefined && /[\p{L}\p{N}_]/u.test(ch);
}

// maskedEnd is where the address of a masked link, "[title](address)", ends:
// at the first ')' that no '(' of the address opened, as in Markdown. All
// before it is the address, punctuation too (issue #3947). -1: never closed.
function maskedEnd(run: string): number {
  let open = 0;
  for (let i = 0; i < run.length; i += 1) {
    const ch = run.charAt(i);
    if (ch === '(') open += 1;
    else if (ch === ')') {
      if (open === 0) return i;
      open -= 1;
    }
  }
  return -1;
}

// trim drops trailing punctuation, and a closing bracket with no opener in
// the run, so a link in parentheses leaves the closing one outside.
function trim(run: string): string {
  const count: Record<string, number> = {};
  for (const ch of run) {
    if ('([{)]}'.includes(ch)) count[ch] = (count[ch] ?? 0) + 1;
  }
  let end = run.length;
  while (end > 0) {
    const ch = run.charAt(end - 1);
    const opener = pairs[ch];
    if (trailing.includes(ch)) {
      end -= 1;
    } else if (opener !== undefined && (count[ch] ?? 0) > (count[opener] ?? 0)) {
      count[ch] = (count[ch] ?? 0) - 1;
      end -= 1;
    } else {
      break;
    }
  }
  return run.slice(0, end);
}

// A run is never linked if it holds a control or format character (bidi
// overrides and isolates, zero-width and joiner characters, the soft hyphen,
// the byte order mark, and every other default-ignorable code point, such as
// combining grapheme joiners and variation selectors): they reorder or hide
// what the person reads.
const invisible = /[\p{Cc}\p{Cf}\p{Default_Ignorable_Code_Point}]/u;
const nonAscii = /[^\x00-\x7f]/;

// writtenAuthority is the host part as the sender wrote it: after the
// scheme and every slash or backslash that follows it (the URL parser skips
// extra ones), up to the next slash, backslash, question mark or hash.
export function writtenAuthority(text: string): string {
  let from = text.indexOf('//') + 2;
  while (from < text.length && (text[from] === '/' || text[from] === '\\')) from += 1;
  const rest = text.slice(from);
  const end = rest.search(/[/\\?#]/);
  return end < 0 ? rest : rest.slice(0, end);
}

export function safeHttpUrl(text: string): string | null {
  if (text.length > maxLink || invisible.test(text)) return null;
  // Only a plain ASCII host links. A host written in other scripts can be a
  // lookalike of another name, so it stays text, at the cost of real IDN
  // domains not linking. A percent sign in the host is refused for the same
  // reason: the parser would decode it into one.
  const authority = writtenAuthority(text);
  if (nonAscii.test(authority) || authority.includes('%')) return null;
  let url: URL;
  try {
    url = new URL(text);
  } catch {
    return null;
  }
  if ((url.protocol !== 'http:' && url.protocol !== 'https:') || url.hostname === '') return null;
  // A name before an at sign is what makes one site look like another.
  if (url.username !== '' || url.password !== '') return null;
  // Whatever way it was written, a host the parser turned into punycode was
  // not plain ASCII: the same refusal, checked on what the link would open.
  if (url.hostname.split('.').some((label) => label.startsWith('xn--'))) return null;
  return url.href;
}

export function linkify(body: string): Segment[] {
  const out: Segment[] = [];
  let at = 0;
  scheme.lastIndex = 0;
  for (;;) {
    const found = scheme.exec(body);
    if (found === null) break;
    const start = found.index;
    if (wordChar(body[start - 1])) continue;
    word.lastIndex = start;
    const run = word.exec(body)?.[0] ?? '';
    const close = body[start - 1] === '(' && body[start - 2] === ']' ? maskedEnd(run) : -1;
    const text = close < 0 ? trim(run) : run.slice(0, close);
    const target = safeHttpUrl(text);
    if (target === null) {
      // Resume after the run, so a hostile run is read once.
      scheme.lastIndex = start + run.length;
      continue;
    }
    if (start > at) out.push({ kind: 'text', text: body.slice(at, start) });
    out.push({ kind: 'link', text, href: target });
    at = start + text.length;
    scheme.lastIndex = at;
  }
  if (at < body.length) out.push({ kind: 'text', text: body.slice(at) });
  return out;
}
