// The console's Temporary voice rooms section (Permissions V2 B7b, issue
// #3258; docs/design/permissions-v2/03-design.md §6.2, §7): the feature
// switch and the grace period (GET and PUT /v1/temporary-rooms/settings), the
// four limits that bound the rooms (limits of the permissions document, with
// that page's limit editor and dry run), the lobbies rooms start from, and
// how many rooms are open now.
//
// The console shows it only to a holder of change_server_settings, and only
// on a server that has temporary rooms (temporaryRooms.ts): one that cannot
// make a room yet gets no switch that would do nothing.
//
// Switching the feature off closes every open room, so it is asked first,
// with the number read afresh at that moment. The server decides every
// request again: nothing here is enforcement.
import { useCallback, useContext, useEffect, useId, useMemo, useRef, useState, type SyntheticEvent } from 'react';
import * as api from '../api';
import { isArchived } from '../archived';
import { SettingsOpen } from '../joiningSettings';
import { usePhone } from '../phone';
import type { ChannelListingV1 } from '../schema/channel';
import {
  MAX_TEMPORARY_ROOM_GRACE_SECONDS,
  MIN_TEMPORARY_ROOM_GRACE_SECONDS,
  type PermissionLimitChangeV1,
  type PermissionsDryRunResponseV1,
  type PermissionsResponseV1,
  type PutPermissionsRequestV1,
  type PutTemporaryRoomSettingsRequestV1,
} from '../schema/permission';
import type { WhoAmIResponseV1 } from '../schema/principal';
import { canDo, consequenceLines, lostAnswer, readRefusalLine, writeRefusalLine } from './permissions';
import { LimitsList, profileName } from './PermissionsSection';
import { isRoomLimit, roomsOpenLine, temporaryRoomsDisclosure, type TemporaryRooms } from './temporaryRooms';

type Line = { readonly text: string; readonly refused: boolean } | null;

export interface TemporaryRoomsSectionProps {
  readonly who: WhoAmIResponseV1;
  readonly rooms: TemporaryRooms;
  // Counts the times the server said the permissions changed.
  readonly refresh: number;
  // Counts the server's words that the directory changed.
  readonly directoryTick: number;
  // Opens the permissions page at the "Start temporary voice rooms" row.
  readonly onOpenRoles: () => void;
  // Opens the Channels section at a channel's row, where its settings are.
  readonly onOpenChannel: (name: string) => void;
  readonly onUnauthorized: () => void;
}

export function TemporaryRoomsSection({ who, rooms, refresh, directoryTick, onOpenRoles, onOpenChannel, onUnauthorized }: TemporaryRoomsSectionProps) {
  const phone = usePhone();
  if (!canDo(who, 'change_server_settings') || rooms.available !== true || rooms.settings === null) return null;
  const open = rooms.settings.rooms_open ?? 0;
  return (
    <section className="roles-section rooms-section" aria-label="Temporary voice rooms">
      {phone ? null : <h4>Temporary voice rooms</h4>}
      <p>
        A temporary room is a voice room with a chat that someone in this community starts from a lobby. It closes once it has been empty for a while. {temporaryRoomsDisclosure}
      </p>
      {open === 0 ? null : (
        <ul className="join-warnings" aria-label="Warnings about temporary voice rooms">
          <li>{roomsOpenLine(open)}</li>
        </ul>
      )}
      <SettingsForm rooms={rooms} onUnauthorized={onUnauthorized} />
      <p className="hint">Rooms can start once this is on, a lobby is marked, and someone holds the permission “Start temporary voice rooms”.</p>
      <div className="actions">
        <button type="button" onClick={onOpenRoles}>
          Change who can start rooms
        </button>
      </div>
      <Lobbies who={who} refresh={refresh} directoryTick={directoryTick} onOpenChannel={onOpenChannel} onUnauthorized={onUnauthorized} />
      <RoomLimits refresh={refresh} onUnauthorized={onUnauthorized} />
    </section>
  );
}

// Whether switching the feature off is being asked, and how many rooms it
// would close; null when the server did not say.
type Asking = { readonly state: 'counting' } | { readonly state: 'asked'; readonly open: number | null; readonly request: PutTemporaryRoomSettingsRequestV1 } | null;

function closesLine(open: number | null): string {
  const now = open === null ? 'How many are open now could not be read.' : open === 0 ? 'None is open now.' : roomsOpenLine(open);
  return `Turning temporary voice rooms off closes every open room at once and takes everyone in them out of voice. ${now}`;
}

function SettingsForm({ rooms, onUnauthorized }: { readonly rooms: TemporaryRooms; readonly onUnauthorized: () => void }) {
  const id = useId();
  // What is chosen here and not yet saved; null follows the server.
  const [enabledEdit, setEnabledEdit] = useState<boolean | null>(null);
  const [graceEdit, setGraceEdit] = useState<string | null>(null);
  const [badGrace, setBadGrace] = useState(false);
  const [asking, setAsking] = useState<Asking>(null);
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<Line>(null);
  const saveButton = useRef<HTMLButtonElement>(null);
  const question = useRef<HTMLDivElement>(null);
  const asked = asking?.state === 'asked';
  // The question takes focus when it opens, so it is read out and its
  // answers are the next stops.
  useEffect(() => {
    if (asked) question.current?.focus();
  }, [asked]);

  const now = rooms.settings;
  if (now === null) return null;
  const enabled = enabledEdit ?? now.enabled;
  const grace = graceEdit ?? String(now.grace_seconds);
  const waiting = busy || asking !== null;

  function send(request: PutTemporaryRoomSettingsRequestV1) {
    setBusy(true);
    setLine(null);
    void api.putTemporaryRoomSettings(request).then((result) => {
      setBusy(false);
      setAsking(null);
      saveButton.current?.focus();
      if (result.ok) {
        rooms.take(result.value);
        setEnabledEdit(null);
        setGraceEdit(null);
        setLine({ text: request.enabled === false ? 'Temporary voice rooms are off, and every room is closed.' : 'Saved.', refused: false });
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else {
        setLine({ text: writeRefusalLine(result, 'Nothing was changed.', 'the setting was saved'), refused: true });
        if (lostAnswer(result)) void rooms.read();
      }
    });
  }

  function save(event: SyntheticEvent) {
    event.preventDefault();
    if (now === null || waiting) return;
    setLine(null);
    const seconds = Number(grace);
    // Only a changed grace period is checked and sent.
    if (graceEdit !== null && (grace.trim() === '' || !Number.isInteger(seconds) || seconds < MIN_TEMPORARY_ROOM_GRACE_SECONDS || seconds > MAX_TEMPORARY_ROOM_GRACE_SECONDS)) {
      setBadGrace(true);
      return;
    }
    const request: PutTemporaryRoomSettingsRequestV1 = {
      ...(enabled === now.enabled ? {} : { enabled }),
      ...(graceEdit === null || seconds === now.grace_seconds ? {} : { grace_seconds: seconds }),
    };
    if (Object.keys(request).length === 0) {
      setLine({ text: 'Nothing has changed.', refused: false });
      return;
    }
    if (request.enabled !== false) {
      send(request);
      return;
    }
    setAsking({ state: 'counting' });
    void rooms.read().then((fresh) => {
      setAsking({ state: 'asked', open: fresh?.rooms_open ?? null, request });
    });
  }

  return (
    <form className="rooms-form" noValidate aria-label="Temporary voice room settings" onSubmit={save}>
      <label>
        <input
          type="checkbox"
          checked={enabled}
          disabled={waiting}
          onChange={(event) => {
            setEnabledEdit(event.target.checked);
            setLine(null);
          }}
        />{' '}
        Temporary voice rooms are on in this community
      </label>
      <div className="limit-form">
        <label htmlFor={`${id}-grace`}>Seconds an empty room stays open</label>
        <input
          id={`${id}-grace`}
          type="number"
          inputMode="numeric"
          min={MIN_TEMPORARY_ROOM_GRACE_SECONDS}
          max={MAX_TEMPORARY_ROOM_GRACE_SECONDS}
          value={grace}
          disabled={waiting}
          aria-invalid={badGrace ? true : undefined}
          aria-describedby={`${id}-grace-range`}
          onChange={(event) => {
            setGraceEdit(event.target.value);
            setBadGrace(false);
            setLine(null);
          }}
        />
        <span id={`${id}-grace-range`} role={badGrace ? 'alert' : undefined} className={badGrace ? 'notice' : 'hint'}>
          {badGrace ? 'Enter a whole number from' : 'From'} {MIN_TEMPORARY_ROOM_GRACE_SECONDS} to {MAX_TEMPORARY_ROOM_GRACE_SECONDS}.
        </span>
      </div>
      <div className="actions">
        <button ref={saveButton} type="submit" aria-busy={busy} aria-disabled={waiting ? true : undefined}>
          {busy ? 'Saving…' : 'Save settings'}
        </button>
      </div>
      {asking?.state === 'asked' ? (
        <div ref={question} tabIndex={-1} role="group" aria-label="Confirm turning temporary voice rooms off" className="signout-confirm">
          <p>{closesLine(asking.open)}</p>
          <div className="actions">
            <button
              type="button"
              className="danger"
              disabled={busy}
              onClick={() => {
                send(asking.request);
              }}
            >
              Turn off and close every room
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => {
                setAsking(null);
                saveButton.current?.focus();
              }}
            >
              Cancel
            </button>
          </div>
        </div>
      ) : null}
      <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
        {asking?.state === 'counting' ? 'Counting the open rooms…' : (line?.text ?? '')}
      </p>
    </form>
  );
}

// Lobbies lists the channels marked as a lobby, each with the way to its
// settings. A holder of manage_channels is shown every one; anyone else sees
// the public ones, which every lobby is.
function Lobbies({ who, refresh, directoryTick, onOpenChannel, onUnauthorized }: { readonly who: WhoAmIResponseV1; readonly refresh: number; readonly directoryTick: number; readonly onOpenChannel: (name: string) => void; readonly onUnauthorized: () => void }) {
  const shown = useContext(SettingsOpen);
  const id = useId();
  const manages = canDo(who, 'manage_channels');
  const [channels, setChannels] = useState<readonly ChannelListingV1[] | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    if (!shown) return;
    let current = true;
    void (manages ? api.channelDirectoryAll() : api.channelDirectory()).then((result) => {
      if (!current) return;
      if (result.ok) setChannels(result.value);
      else if (result.failure === 'unauthorized') onUnauthorized();
      setFailed(!result.ok);
    });
    return () => {
      current = false;
    };
  }, [shown, manages, refresh, directoryTick, onUnauthorized]);

  const lobbies = channels?.filter((c) => c.temporary_room_lobby === true && !isArchived(c)) ?? null;
  return (
    <section className="rooms-lobbies" aria-labelledby={`${id}-lobbies`}>
      <h5 id={`${id}-lobbies`}>Lobbies</h5>
      {failed ? (
        <p role="alert" className="notice">
          Could not read the channels.
        </p>
      ) : null}
      {lobbies === null ? (
        failed ? null : <p className="hint">Reading the channels…</p>
      ) : lobbies.length === 0 ? (
        <p className="hint">
          No channel is a lobby yet. A holder of “Manage channels” marks a public channel as one with <code>conch admin channel settings &lt;channel&gt; --lobby on</code>.
        </p>
      ) : (
        <ul aria-label="Lobbies in this community">
          {lobbies.map((c) => (
            <li key={c.id}>
              <strong>{c.name}</strong>
              {manages ? (
                <button
                  type="button"
                  aria-label={`Channel settings for ${c.name}`}
                  onClick={() => {
                    onOpenChannel(c.name);
                  }}
                >
                  Channel settings
                </button>
              ) : null}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

// The dry run on the page: the body it was sent and the server's answer.
interface Preview {
  readonly key: string;
  readonly request: PutPermissionsRequestV1;
  readonly result: PermissionsDryRunResponseV1;
}

// RoomLimits is the four room limits with the permissions page's editor. As
// there, a change is first sent as a dry run, and Save sends that very body
// once what it changes is on the page.
function RoomLimits({ refresh, onUnauthorized }: { readonly refresh: number; readonly onUnauthorized: () => void }) {
  const shown = useContext(SettingsOpen);
  const [doc, setDoc] = useState<PermissionsResponseV1 | null>(null);
  const [failed, setFailed] = useState(false);
  const [edits, setEdits] = useState<Readonly<Record<string, PermissionLimitChangeV1>>>({});
  const [preview, setPreview] = useState<Preview | null>(null);
  const [previewLine, setPreviewLine] = useState<string | null>(null);
  const [retry, setRetry] = useState(0);
  const [busy, setBusy] = useState(false);
  const [line, setLine] = useState<Line>(null);
  const reads = useRef(0);

  const read = useCallback(() => {
    const mine = ++reads.current;
    void api.permissions().then((result) => {
      if (mine !== reads.current) return;
      if (result.ok) setDoc(result.value);
      else if (result.failure === 'unauthorized') onUnauthorized();
      setFailed(!result.ok);
    });
  }, [onUnauthorized]);
  useEffect(() => {
    if (shown) read();
    return () => {
      reads.current++;
    };
  }, [shown, refresh, read]);

  const limits = useMemo(() => (doc?.limits ?? []).filter((l) => isRoomLimit(l.limit)), [doc]);
  // The changes the document does not hold already, in its order.
  const request = useMemo((): PutPermissionsRequestV1 | null => {
    if (doc === null) return null;
    const changes = limits.flatMap((l) => {
      const edit = edits[l.limit];
      return edit === undefined || (edit.clear === true ? l.value === undefined : edit.value === l.value) ? [] : [edit];
    });
    return changes.length === 0 ? null : { revision: doc.revision, limits: changes };
  }, [doc, limits, edits]);
  const key = request === null ? null : JSON.stringify(request);
  const latest = useRef(request);
  latest.current = request;

  useEffect(() => {
    const sent = latest.current;
    setPreviewLine(null);
    if (sent === null || key === null) return;
    let current = true;
    void api.dryRunPermissions(sent).then((result) => {
      if (!current) return;
      if (result.ok) setPreview({ key, request: sent, result: result.value });
      else if (result.failure === 'unauthorized') onUnauthorized();
      else {
        setPreviewLine(readRefusalLine(result, 'Nothing was saved.'));
        // Read again: the change is then checked against the new revision.
        if (result.code === 'permissions_stale') read();
      }
    });
    return () => {
      current = false;
    };
  }, [key, retry, read, onUnauthorized]);

  if (limits.length === 0) {
    return failed ? (
      <p role="alert" className="notice">
        Could not read the limits.
      </p>
    ) : null;
  }
  const ready = preview !== null && preview.key === key ? preview : null;
  const consequences = ready === null ? [] : consequenceLines(ready.result.consequences, profileName);
  const pending = Object.fromEntries((request?.limits ?? []).map((c) => [c.limit, c]));

  function edit(limit: string, change: PermissionLimitChangeV1 | null) {
    if (busy) return;
    const next = Object.fromEntries(Object.entries(edits).filter(([k]) => k !== limit));
    if (change !== null) next[limit] = change;
    setEdits(next);
    setLine(null);
  }

  function save() {
    if (ready === null || busy) return;
    setBusy(true);
    setLine(null);
    void api.putPermissions(ready.request).then((result) => {
      setBusy(false);
      if (result.ok) {
        // Anything read before this answer is older than it.
        reads.current++;
        setDoc(result.value);
        setEdits({});
        setPreview(null);
        setLine({ text: 'Saved.', refused: false });
      } else if (result.failure === 'unauthorized') onUnauthorized();
      else {
        const stale = result.code === 'permissions_stale';
        setLine({ text: writeRefusalLine(result, stale ? 'Nothing was saved. They are read again; check your changes and save again.' : 'Nothing was saved.', 'the limits were saved'), refused: true });
        if (stale || lostAnswer(result)) read();
      }
    });
  }

  return (
    <>
      <LimitsList
        limits={limits}
        label="Limits for temporary voice rooms"
        edit={{
          edits: pending,
          profile: null,
          locked: busy ? 'Saving…' : null,
          onSet: (limit, value) => {
            edit(limit, { limit, value });
          },
          onClear: (limit) => {
            edit(limit, { limit, clear: true });
          },
          onUndo: (limit) => {
            edit(limit, null);
          },
        }}
      />
      {request === null ? null : (
        <section className="consequences" aria-label="What these limits change" aria-live="polite">
          <h5>What this changes</h5>
          {previewLine !== null ? (
            <>
              <p className="notice">{previewLine}</p>
              <button
                type="button"
                onClick={() => {
                  setRetry((n) => n + 1);
                }}
              >
                Check again
              </button>
            </>
          ) : ready === null ? (
            <p className="hint">Checking what this changes…</p>
          ) : (
            <ul>
              {consequences.map((c) => (
                <li key={c}>{c}</li>
              ))}
              {consequences.length === 0 ? <li>The limits in force stay the same.</li> : null}
            </ul>
          )}
        </section>
      )}
      <div className="actions">
        <button type="button" disabled={ready === null || busy} title={request !== null && ready === null ? 'Save waits until what this changes is shown.' : undefined} aria-busy={busy} onClick={save}>
          {busy ? 'Saving…' : 'Save limits'}
        </button>
        <button
          type="button"
          disabled={request === null || busy}
          onClick={() => {
            setEdits({});
            setLine(null);
          }}
        >
          Discard changes
        </button>
      </div>
      <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
        {line?.text ?? ''}
      </p>
    </>
  );
}
