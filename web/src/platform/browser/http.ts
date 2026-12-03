// The browser's HttpTransport: fetch against the page's own origin. The
// fetch arguments are built from the operation table; http.test.ts pins them.
import { operations, pathOf, previewHeader, withFileNameHeader, type Call } from '../operations';
import type { HttpTransport } from '../types';

const json = 'application/json';

// plain refuses a call that asks for a preview: only a GET carries the header,
// so a write can never answer as someone else (the server refuses it too).
function plain(call: Call): Call {
  if (call.previewAs !== undefined) throw new Error(`operation ${call.op} cannot be previewed`);
  return call;
}

export const http: HttpTransport = {
  get(call, token, signal) {
    if (call.previewAs !== undefined && operations[call.op].previewable !== true) throw new Error(`operation ${call.op} cannot be previewed`);
    const path = pathOf(call);
    const init: RequestInit = {
      headers: {
        Authorization: `Bearer ${token}`,
        Accept: json,
        ...(call.previewAs === undefined ? {} : { [previewHeader]: String(call.previewAs) }),
      },
      cache: 'no-store',
      credentials: 'omit',
      ...(signal === undefined ? {} : { signal }),
    };
    return fetch(path, init);
  },

  send(call, token, { body, keepalive, signal }) {
    return fetch(pathOf(plain(call)), {
      method: operations[call.op].method,
      headers: {
        Authorization: `Bearer ${token}`,
        Accept: json,
        ...(body === undefined ? {} : { 'Content-Type': json }),
      },
      body: body === undefined ? undefined : JSON.stringify(body),
      cache: 'no-store',
      credentials: 'omit',
      keepalive,
      ...(signal === undefined ? {} : { signal }),
    });
  },

  open(call, body) {
    return fetch(pathOf(plain(call)), {
      method: body === undefined ? 'GET' : 'POST',
      headers: body === undefined ? { Accept: json } : { Accept: json, 'Content-Type': json },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      ...(call.op === 'redeemRecoveryCode' ? { redirect: 'error' } : {}),
      cache: 'no-store',
      credentials: 'omit',
    });
  },

  health(call) {
    return fetch(pathOf(call), { headers: { Accept: json }, cache: 'no-store', credentials: 'omit' });
  },

  upload(call, token, mediaType, bytes, signal) {
    // The file's name travels in a header, not the query string, so a proxy's
    // access log does not record it.
    const sent = withFileNameHeader(plain(call));
    return fetch(pathOf(sent.call), {
      method: 'POST',
      headers: {
        Authorization: `Bearer ${token}`,
        Accept: json,
        ...sent.headers,
        ...(mediaType === '' ? {} : { 'Content-Type': mediaType }),
      },
      body: bytes,
      cache: 'no-store',
      credentials: 'omit',
      signal,
    });
  },

  download(call, token, signal) {
    return fetch(pathOf(plain(call)), {
      headers: { Authorization: `Bearer ${token}` },
      cache: 'no-store',
      credentials: 'omit',
      ...(signal === undefined ? {} : { signal }),
    });
  },
};
