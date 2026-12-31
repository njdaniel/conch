// What the sign-in screen says (#3005). The words are the browser app's
// (web/src/App.tsx passwordRefusal, SignInLink.tsx, Invite.tsx) and, for the
// server's address, the desktop app's (web/src/platform/desktop/ui/text.ts).
// Only words are decided here: what is sent, checked or kept is client.ts's
// and services.ts's.

export const serverExample = 'https://chat.example.org';

export const signInWords = {
  server_missing: `First type your server’s address, for example ${serverExample}`,
  server_malformed: `That is not a web address. Write it like ${serverExample}`,
  // The release and spike builds send nothing over plain http.
  server_http: 'Use a secure (https) address.',
  network: 'Cannot reach the server. Check the address and your connection, then try again.',
  not_conch: 'That address answered, but not as a Conch server.',
  unexpected: 'The server gave an unexpected reply. Try again.',
  wrong_password: 'The name or password is not right.',
  link_dead: 'This sign-in link no longer works. Each link works once, for a short time. Ask an operator for a new one. If you did not use it, tell an operator.',
  link_other_server: 'That link is for a different server than the one typed above. Check the address, or ask for a new link.',
  link_malformed: 'That link is not written correctly. Paste it again, or paste just its code.',
  rate_limited: 'Too many tries. Try again in a few minutes.',
  https_required: 'The server takes passwords only over HTTPS, and it does not see this connection as HTTPS. Ask the operator to serve Conch over HTTPS.',
  no_accounts: 'This server runs without sign-in, so it has no accounts.',
  nobody: 'Signed in, but the server did not say who you are.',
} as const;

// serverProblem says what is wrong with a typed address, or null for one that
// can be tried: an http or https address with something after the scheme. It
// only spares the person a try that could not work.
export function serverProblem(typed: string): string | null {
  const t = typed.trim();
  if (t === '') return signInWords.server_missing;
  return /^https?:\/*[^\s/]/i.test(t) && !/\s/.test(t) ? null : signInWords.server_malformed;
}

export interface Refusal {
  readonly failure: string;
  readonly code?: string;
  readonly status?: number;
}

// refusalWords turns a failed try into a line. cleartext says whether this
// build may use plain http at all (the debug build only).
export function refusalWords(way: 'password' | 'link', r: Refusal, server: string, cleartext: boolean): string {
  if (r.failure === 'network') return !cleartext && /^\s*http:/i.test(server) ? signInWords.server_http : signInWords.network;
  switch (r.code) {
    case 'auth_failed':
      return signInWords.wrong_password;
    case 'invalid_request':
      return way === 'password' ? signInWords.wrong_password : signInWords.link_dead;
    case 'sign_in_link_invalid':
      return signInWords.link_dead;
    case 'link_other_server':
      return signInWords.link_other_server;
    case 'link_malformed':
      return signInWords.link_malformed;
    case 'rate_limited':
      return signInWords.rate_limited;
    case 'https_required':
      return signInWords.https_required;
    case 'accounts_require_auth':
      return signInWords.no_accounts;
    case undefined:
      // Every refusal of conchd's carries a code. A page without one is some
      // other site, or a proxy whose server is down.
      return r.status !== undefined && r.status >= 500 ? signInWords.unexpected : signInWords.not_conch;
    default:
      return signInWords.unexpected;
  }
}

// secondStepWords: the password was right and the server asks for more. This
// app has no such step yet, so it says so. Only operators have one, and an
// operator gets no sign-in link, so the browser is what works.
export function secondStepWords(name: string): string {
  return `The password for ${name} was right, but this account also needs a code from an authenticator app, and this app cannot take one yet. You are not signed in. Sign in with your browser instead.`;
}
