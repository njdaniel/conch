// The per-person events stream's frames (issue #2040, ADR-017): what arrives
// on GET /v1/events/person/ws, which is scoped to the signed-in person and
// carries no channel. This reads one text frame into a typed frame. The
// browser and desktop share the reader and open the socket through api.ts.
//
// Every frame is checked by its generated validator, leniently as every
// server document is (a field a later server adds is ignored). A frame whose
// schema this client does not know, one that fails its validator, and anything
// that is not JSON, is null so future frames can be skipped.
import {
  blocksChangedV1,
  blocksChangedV1Schema,
  dmSettingsChangedV1,
  dmSettingsChangedV1Schema,
  dmChangedV1,
  dmChangedV1Schema,
  dmMessageEditedV1,
  dmMessageEditedV1Schema,
  dmMessageRemovedV1,
  dmMessageRemovedV1Schema,
  dmMessageV1,
  dmMessageV1Schema,
  dmSnapshotV1,
  dmSnapshotV1Schema,
  personStreamHelloV1,
  personStreamHelloV1Schema,
  privateCallRingingV1,
  privateCallRingingV1Schema,
  privateCallSnapshotV1,
  privateCallSnapshotV1Schema,
  privateCallStateV1,
  privateCallStateV1Schema,
  privateCallStopRingingV1,
  privateCallStopRingingV1Schema,
  translationReadyV1,
  translationReadyV1Schema,
  translationResetV1,
  translationResetV1Schema,
  type DMChangedV1,
  type DMMessageEditedV1,
  type DMMessageRemovedV1,
  type DMMessageV1,
  type DMSnapshotV1,
  type PersonStreamHelloV1,
  type PrivateCallRingingV1,
  type PrivateCallSnapshotV1,
  type PrivateCallStateV1,
  type PrivateCallStopRingingV1,
  type TranslationReadyV1,
  type TranslationResetV1,
} from '../schema/generated';
import { fromServer, type Validator } from '../schema/validate';

export type PrivateCallFrame = PrivateCallRingingV1 | PrivateCallSnapshotV1 | PrivateCallStateV1 | PrivateCallStopRingingV1;

export type PersonFrame =
  // The first frame of a connection carries its instance id.
  | { readonly kind: 'hello'; readonly hello: PersonStreamHelloV1 }
  // The second: the reconnect snapshot. It replaces what the client holds;
  // a frame for a conversation at or below that conversation's revision in it is a duplicate to ignore.
  | { readonly kind: 'snapshot'; readonly snapshot: DMSnapshotV1 }
  | { readonly kind: 'dm_message'; readonly message: DMMessageV1 }
  | { readonly kind: 'dm_message_edited'; readonly edited: DMMessageEditedV1 }
  | { readonly kind: 'dm_message_removed'; readonly removed: DMMessageRemovedV1 }
  | { readonly kind: 'dm_changed'; readonly changed: DMChangedV1 }
  | { readonly kind: 'call'; readonly frame: PrivateCallFrame }
  // The person's own block list changed (#3710). It has no content: who is
  // blocked is read from GET /v1/blocks and nowhere else (blocks.tsx).
  | { readonly kind: 'blocks_changed' }
  // Direct messages were turned on or off for this person or for the server
  // (#3782). It has no content: dms_enabled is read from the DM snapshot.
  | { readonly kind: 'dm_settings_changed' }
  // Chat translation (issue #2837, design §4.5): a completion for one of this
  // person's requests, and the reset that drops translations in a scope.
  | { readonly kind: 'translation_ready'; readonly ready: TranslationReadyV1 }
  | { readonly kind: 'translation_reset'; readonly reset: TranslationResetV1 };

const callChecks: Readonly<Record<PrivateCallFrame['schema'], Validator<PrivateCallFrame>>> = {
  [privateCallRingingV1Schema]: privateCallRingingV1,
  [privateCallSnapshotV1Schema]: privateCallSnapshotV1,
  [privateCallStateV1Schema]: privateCallStateV1,
  [privateCallStopRingingV1Schema]: privateCallStopRingingV1,
};

// checked is body as T once the generated validator accepts it, else null.
function checked<T>(check: Validator<T>, body: object): T | null {
  return fromServer(check)(body).length === 0 ? (body as T) : null;
}

// parsePersonFrame is the one reader of the stream's frames.
export function parsePersonFrame(data: unknown): PersonFrame | null {
  if (typeof data !== 'string') return null;
  let body: unknown;
  try {
    body = JSON.parse(data);
  } catch {
    return null;
  }
  if (typeof body !== 'object' || body === null) return null;
  const schema: unknown = (body as { schema?: unknown }).schema;
  switch (schema) {
    case personStreamHelloV1Schema: {
      const hello = checked(personStreamHelloV1, body);
      return hello === null ? null : { kind: 'hello', hello };
    }
    case dmSnapshotV1Schema: {
      const snapshot = checked(dmSnapshotV1, body);
      return snapshot === null ? null : { kind: 'snapshot', snapshot };
    }
    case dmMessageV1Schema: {
      const message = checked(dmMessageV1, body);
      return message === null ? null : { kind: 'dm_message', message };
    }
    case dmMessageEditedV1Schema: {
      const edited = checked(dmMessageEditedV1, body);
      return edited === null ? null : { kind: 'dm_message_edited', edited };
    }
    case dmMessageRemovedV1Schema: {
      const removed = checked(dmMessageRemovedV1, body);
      return removed === null ? null : { kind: 'dm_message_removed', removed };
    }
    case dmChangedV1Schema: {
      const changed = checked(dmChangedV1, body);
      return changed === null ? null : { kind: 'dm_changed', changed };
    }
    case blocksChangedV1Schema:
      return checked(blocksChangedV1, body) === null ? null : { kind: 'blocks_changed' };
    case dmSettingsChangedV1Schema:
      return checked(dmSettingsChangedV1, body) === null ? null : { kind: 'dm_settings_changed' };
    case privateCallRingingV1Schema:
    case privateCallSnapshotV1Schema:
    case privateCallStateV1Schema:
    case privateCallStopRingingV1Schema: {
      const frame = checked(callChecks[schema], body);
      // An unavailable invite is private to the REST caller and never streamed.
      if (frame === null || ('call' in frame && frame.call?.state === 'unavailable')) return null;
      return { kind: 'call', frame };
    }
    case translationReadyV1Schema: {
      const ready = checked<TranslationReadyV1>(translationReadyV1, body);
      return ready === null ? null : { kind: 'translation_ready', ready };
    }
    case translationResetV1Schema: {
      const reset = checked<TranslationResetV1>(translationResetV1, body);
      return reset === null ? null : { kind: 'translation_reset', reset };
    }
    default: return null;
  }
}
