import { useCallback, useContext, useEffect, useRef, useState } from 'react';
import { lostAnswer, writeRefusalLine } from './admin/permissions';
import * as api from './api';
import { PrivateMark } from './Icons';
import { leaveLine } from './leaveChannel';
import { OperatorJoinConfirm } from './OperatorJoinConfirm';
import { ShowChat } from './phone';
import type { ChannelListingV1, ChannelV0 } from './schema/channel';

// The channel directory (issues #982, #991, design sections 2.6 and 5): every
// public channel and the person's own private ones, each marked joined,
// default, private and managed, with Join and Leave. It shows exactly what
// the server answered and no more: a row is a channel the server listed, no
// row carries a count of people (the server sends none to a member, and this
// reads none), and nothing here implies that a channel the server did not list
// exists. The words of every refusal are the page's own, by the server's code;
// the server's message is never shown.

const gone = 'That channel is gone, or you can no longer see it.';

function joinLine(result: api.InviteRefusal, name: string): string {
  if (lostAnswer(result)) return writeRefusalLine(result, '', `you joined #${name}`);
  switch (result.code) {
    case 'channel_not_joinable':
      return 'You cannot join this channel.';
    case api.channelNotFound:
      return gone;
    default:
      return 'The server could not add you to the channel. Try again.';
  }
}

type Line = { readonly text: string; readonly refused: boolean };

function Row({
  row,
  onJoin,
  onLeave,
  onOpen,
  onUnauthorized,
  reveal,
}: {
  readonly row: ChannelListingV1;
  readonly onJoin: (name: string, confirmed: boolean) => Promise<api.InviteResult<ChannelV0>>;
  readonly onLeave: (row: ChannelListingV1) => Promise<api.InviteResult<null>>;
  readonly onOpen: (name: string) => void;
  readonly onUnauthorized: () => void;
  // The quick switcher asked to see this row (issue #1492): focus its control.
  readonly reveal: number | undefined;
}) {
  const [busy, setBusy] = useState(false);
  const [asking, setAsking] = useState(false);
  // The server asked for the operator-join confirmation (issue #3220).
  const [confirming, setConfirming] = useState(false);
  const [line, setLine] = useState<Line | null>(null);
  const sending = useRef(false);
  const live = useRef(true);
  // The row's one control (Join or Leave), where focus returns after a request.
  const more = useRef<HTMLButtonElement>(null);
  const acted = useRef(false);
  const [settled, setSettled] = useState(0);
  useEffect(() => {
    if (reveal === undefined) return;
    more.current?.focus();
    if (typeof more.current?.scrollIntoView === 'function') more.current.scrollIntoView({ block: 'nearest' });
  }, [reveal]);
  const cancel = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  useEffect(() => {
    if (asking) cancel.current?.focus();
  }, [asking]);
  // The button that was pressed was disabled while the request ran, or is gone
  // (the confirmation): focus would fall to the page. It goes to the row's
  // control, now and again if the row swaps Join for Leave.
  useEffect(() => {
    if (!acted.current) return;
    const at = document.activeElement;
    if (at === null || at === document.body) more.current?.focus();
  }, [settled, row.joined]);
  // The channel stopped being one the person is in while "Leave #x?" was open:
  // the question goes, and sends nothing.
  useEffect(() => {
    if (!row.joined) setAsking(false);
  }, [row.joined]);

  const isPrivate = row.visibility === 'private';

  function settle<T>(result: api.InviteResult<T>, words: (result: api.InviteRefusal, name: string) => string, done: string): void {
    sending.current = false;
    if (!result.ok && result.failure === 'unauthorized') {
      onUnauthorized();
      return;
    }
    if (!live.current) return;
    setBusy(false);
    acted.current = true;
    setSettled((n) => n + 1);
    if (result.ok) setLine({ text: done, refused: false });
    else if (!lostAnswer(result)) setLine({ text: words(result, row.name), refused: true });
  }

  function join(confirmed: boolean) {
    if (sending.current) return;
    sending.current = true;
    setBusy(true);
    setLine(null);
    void onJoin(row.name, confirmed).then((result) => {
      if (live.current) setConfirming(false);
      if (!result.ok && result.failure === 'invalid' && result.code === api.operatorJoinNeedsConfirmation) {
        // Nothing was written: ask, and send again only on yes.
        sending.current = false;
        if (!live.current) return;
        setBusy(false);
        setConfirming(true);
        return;
      }
      settle(result, joinLine, `Joined #${row.name}`);
    });
  }

  function leave() {
    if (sending.current) return;
    sending.current = true;
    setAsking(false);
    setBusy(true);
    setLine(null);
    void onLeave(row).then((result) => {
      settle(result, leaveLine, `Left #${row.name}`);
    });
  }

  return (
    <li className="directory-row">
      {isPrivate ? <PrivateMark /> : null}
      <div className="directory-channel">
        {row.joined ? (
          <button
            type="button"
            className="quiet channel-name"
            onClick={() => {
              onOpen(row.name);
            }}
          >
            {row.name}
          </button>
        ) : (
          <span className="channel-name">{row.name}</span>
        )}
        {row.topic === undefined || row.topic === '' ? null : <p className="channel-topic">{row.topic}</p>}
      </div>
      {row.default === true ? <span className="ag-badge">Default</span> : null}
      {row.joined ? <span className="ag-badge">Joined</span> : null}
      {row.joined && row.manages === true ? <span className="channel-badge">Manager</span> : null}
      {row.joined ? (
        <button
          ref={more}
          type="button"
          disabled={busy}
          aria-label={`Leave ${row.name}`}
          onClick={() => {
            // A private channel cannot be found again once left, so it asks first.
            if (isPrivate) setAsking(true);
            else leave();
          }}
        >
          Leave
        </button>
      ) : (
        <button
          ref={more}
          type="button"
          disabled={busy}
          aria-label={`Join ${row.name}`}
          onClick={() => {
            join(false);
          }}
        >
          Join
        </button>
      )}
      {confirming && !row.joined ? (
        <OperatorJoinConfirm
          channel={row.name}
          busy={busy}
          madePublic
          onConfirm={() => {
            join(true);
          }}
          onCancel={() => {
            setConfirming(false);
            more.current?.focus();
          }}
        />
      ) : null}
      {asking ? (
        <div
          role="group"
          aria-label={`Leave ${row.name}?`}
          className="directory-ask"
          onKeyDown={(event) => {
            if (event.key !== 'Escape' || event.nativeEvent.isComposing) return;
            event.preventDefault();
            event.stopPropagation();
            setAsking(false);
            more.current?.focus();
          }}
        >
          <p>{`Leave #${row.name}? You will not find it again unless someone adds you back.`}</p>
          <div className="channel-settings-buttons">
            <button type="button" disabled={busy} onClick={leave}>
              Yes, leave
            </button>
            <button
              ref={cancel}
              type="button"
              onClick={() => {
                setAsking(false);
                more.current?.focus();
              }}
            >
              Cancel
            </button>
          </div>
        </div>
      ) : null}
      <p role="status" className={line?.refused === true ? 'notice' : 'hint'}>
        {line?.text ?? ''}
      </p>
    </li>
  );
}

// "Browse channels": the directory, drawn under the channel list when asked
// for, and read from the server each time it is opened and whenever the
// person's own list changes while it is open. Joining a channel adds it to the
// list and opens it, with its full history (the server bounds none: ADR-013
// O12); leaving takes it out.
export function ChannelDirectory({
  channels,
  onJoined,
  onLeft,
  onOpen,
  onUnauthorized,
  reveal,
}: {
  // The person's own list, which the directory reads again when it changes.
  readonly channels: readonly ChannelV0[];
  readonly onJoined: (channel: ChannelV0) => void;
  readonly onLeft: (name: string) => void;
  readonly onOpen: (name: string) => void;
  readonly onUnauthorized: () => void;
  // Open the directory and focus that channel's row (issue #1492); it joins
  // nothing. A new `n` asks again.
  readonly reveal?: { readonly n: number; readonly name: string };
}) {
  const showChat = useContext(ShowChat);
  const [open, setOpen] = useState(false);
  const [rows, setRows] = useState<readonly ChannelListingV1[] | null>(null);
  const [failed, setFailed] = useState(false);
  const [actionProblem, setActionProblem] = useState<string | null>(null);
  const seq = useRef(0);
  const [asked, setAsked] = useState(0);
  if (reveal !== undefined && reveal.n !== asked) {
    setAsked(reveal.n);
    setOpen(true);
  }
  const live = useRef(true);
  const isOpen = useRef(open);
  isOpen.current = open;
  const latest = useRef({ onJoined, onLeft, onUnauthorized });
  latest.current = { onJoined, onLeft, onUnauthorized };
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(() => {
    const mine = ++seq.current;
    setFailed(false);
    void api.channelDirectory().then((result) => {
      if (mine !== seq.current || !live.current) return;
      if (result.ok) {
        setRows(result.value);
        return;
      }
      if (result.failure === 'unauthorized') {
        latest.current.onUnauthorized();
        return;
      }
      setFailed(true);
    });
  }, []);

  useEffect(() => {
    if (open) {
      load();
      return;
    }
    // Closed, it holds nothing: what it was told is not kept to be shown again
    // later, when the person may no longer be in a private channel it listed.
    seq.current++;
    setRows(null);
    setFailed(false);
    setActionProblem(null);
  }, [open, channels, load]);

  async function join(name: string, confirmed: boolean): Promise<api.InviteResult<ChannelV0>> {
    setActionProblem(null);
    const result = confirmed ? await api.joinChannel(name, true) : await api.joinChannel(name);
    if (!result.ok) {
      // The directory may be out of date: read it again. A request for the
      // operator-join confirmation is not that: the row asks instead.
      if (live.current && isOpen.current) {
        if (lostAnswer(result)) setActionProblem(joinLine(result, name));
        if (lostAnswer(result) || (result.failure === 'invalid' && result.code !== api.operatorJoinNeedsConfirmation)) load();
      }
      return result;
    }
    latest.current.onJoined(result.value.channel);
    showChat();
    return { ok: true, value: result.value.channel };
  }

  async function leave(row: ChannelListingV1): Promise<api.InviteResult<null>> {
    setActionProblem(null);
    const result = await api.leaveChannel({ name: row.name, id: row.id });
    if (result.ok) latest.current.onLeft(row.name);
    else if (live.current && isOpen.current) {
      if (lostAnswer(result)) setActionProblem(leaveLine(result, row.name));
      if (lostAnswer(result) || result.failure === 'invalid') load();
    }
    return result;
  }

  return (
    <div className="channel-directory">
      <button
        type="button"
        aria-expanded={open}
        aria-controls="channel-directory-body"
        onClick={() => {
          setOpen(!open);
        }}
      >
        Browse channels
      </button>
      <section id="channel-directory-body" aria-label="Channel directory" hidden={!open}>
        {actionProblem === null ? null : <p role="status" className="notice">{actionProblem}</p>}
        {failed ? (
          <div className="problem">
            <p role="status">Cannot load the channels.</p>
            <button type="button" onClick={load}>
              Try again
            </button>
          </div>
        ) : rows === null ? (
          <p className="empty">Loading channels…</p>
        ) : rows.length === 0 ? (
          <p className="empty">No channels to show.</p>
        ) : (
          <ul aria-label="All channels">
            {rows.map((row) => (
              <Row
                key={row.id}
                row={row}
                onJoin={join}
                onLeave={leave}
                onOpen={(name) => {
                  onOpen(name);
                  showChat();
                }}
                onUnauthorized={onUnauthorized}
                reveal={reveal !== undefined && reveal.name === row.name ? reveal.n : undefined}
              />
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}
