// The translation routes as the client sees them (issue #2837,
// docs/design/chat-translation.md §4.5): a port (TranslationApi) that tests
// replace, and translationApi, the one that talks to conchd through the shared
// transport and the operation table. Wire shapes come from web/src/schema only.
//
// Input: a place (a channel or a direct conversation), a request or a
// preference. Output: a TranslationResult,
// never a thrown error. Every route answers 404 translation_unavailable while
// the server has no provider (ADR-002): that is 'unavailable', after which the
// client draws nothing. 409 translation_disclosure_required is 'disclosure':
// the provider changed, or was never accepted.
import { dmRequest, dmTransport, type ApiResult } from '../api';
import {
  translateMessagesResponseV1,
  translationPreferencesV1,
  translationSettingsV1,
  type TranslateMessagesRequestV1,
  type TranslateMessagesResponseV1,
  type TranslationPreferencesV1,
  type TranslationSettingsV1,
} from '../schema/generated';
import { errorV0, type ErrorV0 } from '../schema/error';
import { fromServer, type Validator } from '../schema/validate';
import type { TranslationPlace } from './client';

export type TranslationFailure =
  | 'unavailable' // 404 translation_unavailable: no provider, nothing is drawn
  | 'disclosure' // 409 translation_disclosure_required
  | 'unauthorized' // 401: the page signs out
  | 'network' // no answer, or one that cannot be trusted
  | 'refused'; // any other refusal, with its code

export type TranslationResult<T> =
  | { readonly ok: true; readonly value: T }
  | { readonly ok: false; readonly failure: TranslationFailure; readonly code?: string; readonly retryAfterMs?: number };

export interface TranslationApi {
  settings: () => Promise<TranslationResult<TranslationSettingsV1>>;
  preferences: () => Promise<TranslationResult<TranslationPreferencesV1>>;
  putPreferences: (prefs: TranslationPreferencesV1) => Promise<TranslationResult<TranslationPreferencesV1>>;
  translate: (place: TranslationPlace, request: TranslateMessagesRequestV1) => Promise<TranslationResult<TranslateMessagesResponseV1>>;
}

// The longest a request may wait for an answer before it counts as none.
const deadlineMs = 15_000;

function signal(): AbortSignal {
  return AbortSignal.timeout(deadlineMs);
}

function fromRead<T>(result: ApiResult<T>): TranslationResult<T> {
  if (result.ok) return result;
  if (result.failure === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (result.failure === 'network') return { ok: false, failure: 'network' };
  if (result.status === 404 && result.code === 'translation_unavailable') return { ok: false, failure: 'unavailable' };
  if (result.status === 409 && result.code === 'translation_disclosure_required') return { ok: false, failure: 'disclosure' };
  if (result.status !== undefined && result.status >= 500) return { ok: false, failure: 'network' };
  return { ok: false, failure: 'refused', ...(result.code === undefined ? {} : { code: result.code }) };
}

async function write<T>(request: ReturnType<typeof dmRequest.call>, body: unknown, check: Validator<T>): Promise<TranslationResult<T>> {
  const reply = await dmTransport.write(request, body, signal());
  if (reply.kind === 'unauthorized') return { ok: false, failure: 'unauthorized' };
  if (reply.kind !== 'reply') return { ok: false, failure: 'network' };
  const res = reply.res;
  if (res.status >= 500) return { ok: false, failure: 'network' };
  if (!res.ok) {
    let doc: ErrorV0 | undefined;
    try {
      const parsed: unknown = await res.json();
      if (fromServer(errorV0)(parsed).length === 0) doc = parsed as ErrorV0;
    } catch {
      // No document, or not one.
    }
    if (res.status === 404 && doc?.code === 'translation_unavailable') return { ok: false, failure: 'unavailable' };
    if (res.status === 409 && doc?.code === 'translation_disclosure_required') return { ok: false, failure: 'disclosure' };
    const retry = doc?.retry_after_seconds;
    return {
      ok: false,
      failure: 'refused',
      ...(doc === undefined ? {} : { code: doc.code }),
      ...(retry === undefined ? {} : { retryAfterMs: retry * 1000 }),
    };
  }
  try {
    const parsed: unknown = await res.json();
    if (fromServer(check)(parsed).length === 0) return { ok: true, value: parsed as T };
  } catch {
    // Fall through: the body was cut off.
  }
  return { ok: false, failure: 'network' };
}

export const translationApi: TranslationApi = {
  settings: async () => fromRead(await dmTransport.read(dmRequest.call('translationSettings'), translationSettingsV1, signal())),
  preferences: async () => fromRead(await dmTransport.read(dmRequest.call('translationPreferences'), translationPreferencesV1, signal())),
  putPreferences: (prefs) => write(dmRequest.call('putTranslationPreferences'), prefs, translationPreferencesV1),
  translate: (place, request) => write(
    place.kind === 'channel'
      ? dmRequest.call('translateChannelMessages', { channel: place.channel })
      : dmRequest.call('translateDmMessages', { conversation: place.conversationId }),
    request,
    translateMessagesResponseV1,
  ),
};
