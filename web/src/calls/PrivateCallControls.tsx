import { createContext, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ComponentType, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { Glyph } from '../Icons';
import type { PrivateCallV1 } from '../schema/generated';
import { dateTimeOf } from '../time';
import { alertIncomingCall, type CallAlert } from './alerts';
import type { CallScope, NativePrivateCallMedia, PrivateCallMediaHandle, PrivateCallAPI, PrivateCallMedia } from './api';
import { CallLineNote, CallSpeech } from './BrowserCallControls';
import { incoming, PrivateCalls, type CallNotice } from './controller';

export interface PrivateCallOptions {
  readonly api: PrivateCallAPI;
  readonly media?: PrivateCallMedia | NativePrivateCallMedia;
  readonly MediaControls?: ComponentType<{ readonly call: string; readonly handle?: PrivateCallMediaHandle }>;
  readonly alert?: CallAlert;
}

export interface ChannelVoice {
  readonly isBusy: () => boolean;
  readonly leave: () => Promise<void>;
}

interface CallContext {
  readonly calls: PrivateCalls;
  readonly view: ReturnType<PrivateCalls['snapshot']>;
  readonly mediaAvailable: boolean;
  readonly MediaControls?: PrivateCallOptions['MediaControls'];
  readonly channelVoice: ChannelVoice;
  readonly onConfirmation?: (opener: HTMLButtonElement | null) => void;
}

const Calls = createContext<CallContext | null>(null);

export function usePrivateCalls() {
  return useContext(Calls)?.calls;
}

const subscribeIdle = () => () => undefined;
const idle = () => null;

export function PrivateCallProvider({ scope, options, channelVoice, onConfirmation, children }: {
  readonly scope: CallScope;
  readonly options?: PrivateCallOptions;
  readonly channelVoice: ChannelVoice;
  readonly onConfirmation?: (opener: HTMLButtonElement | null) => void;
  readonly children: ReactNode;
}) {
  const { origin, account } = scope;
  const { api, media, MediaControls, alert = alertIncomingCall } = options ?? {};
  const calls = useMemo(() => api === undefined ? null : new PrivateCalls({ origin, account }, api, media, alert), [origin, account, api, media, alert]);
  const view = useSyncExternalStore(calls?.subscribe ?? subscribeIdle, calls?.snapshot ?? idle);
  useLayoutEffect(() => calls?.start(), [calls]);

  return (
    <Calls.Provider value={calls === null || view === null ? null : {
      calls, view, mediaAvailable: media !== undefined && ('arm' in media || api?.session !== undefined), MediaControls, channelVoice, onConfirmation,
    }}>
      {children}
    </Calls.Provider>
  );
}

const outcome: Record<PrivateCallV1['state'], string> = {
  ringing: 'Calling…',
  accepted: 'Call accepted',
  active: 'Call in progress',
  unavailable: 'Call unavailable',
  declined: 'Call declined',
  cancelled: 'Call cancelled',
  missed: 'Missed call',
  ended: 'Call ended',
  failed: 'Call failed',
};

function describeOutcome(call: CallNotice): string {
  if (call.state === 'unknown') return outcome.ended;
  // One side was away for longer than the server waits: whose line it was is
  // not said, as both sides read this.
  if (call.state === 'ended' && call.reason === 'gone') return 'Call ended: the connection was lost';
  return call.state === 'missed' && call.role === 'caller' ? 'Call went unanswered' : outcome[call.state];
}

// The DM route supplies its durable conversation id. Incoming invitations
// stay in the app banner so there is only one Answer prompt per window.
export function DMCallControls({ conversationId, peer, enabled = true, renderHeader }: {
  readonly conversationId: number;
  readonly peer?: string;
  // Direct messages are on: the switch that turns them off refuses a new call
  // too (dms_off). It says nothing of a call already there.
  readonly enabled?: boolean;
  readonly renderHeader?: (invite: ReactNode) => ReactNode;
}) {
  const context = useContext(Calls);
  const calls = context?.calls;
  useEffect(() => calls?.watchHistory(conversationId), [calls, conversationId]);
  if (context === null || !context.view.available) return renderHeader === undefined ? null : (
    <section className="dm-call-controls">{renderHeader(null)}</section>
  );
  const { view } = context;
  const current = view.current?.conversation_id === conversationId ? view.current : null;
  const finished = view.finished.filter((call) => call.conversation_id === conversationId)
    .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at));
  const notice = view.notices.get(conversationId);
  const lastFinished = finished[0];
  const latest = notice !== undefined && (lastFinished === undefined || Date.parse(notice.created_at) >= Date.parse(lastFinished.created_at))
    ? notice : lastFinished;
  const problem = view.problems.get(conversationId) ?? (latest === undefined ? undefined : view.problems.get(latest.id));
  const missed = finished.filter((call) => call.role === 'callee' && call.state === 'missed');
  const status = view.unavailableFor.has(conversationId) ? outcome.unavailable
    : latest === undefined || (latest.state === 'missed' && latest.role === 'callee') ? '' : describeOutcome(latest);
  const label = peer === undefined ? 'Call' : `Call ${peer}`;
  const invite = current !== null || (renderHeader !== undefined && peer === undefined) ? null : (
    <button type="button" className="primary dm-call" title={label}
      disabled={!enabled || view.pending.has(conversationId) || view.stream !== 'live' || view.current !== null}
      onClick={() => { void context.calls.invite(conversationId); }}>
      <Glyph name="call" />
      <span>{label}</span>
    </button>
  );
  return (
    <section className="dm-call-controls" aria-label="Private call controls">
      {renderHeader?.(invite)}
      <div className="dm-call-details">
        {renderHeader === undefined ? invite : null}
        {current === null ? (
          <>
            <p role="status" className={status === '' ? 'vh' : undefined}>{status}</p>
            {problem === undefined ? null : <p role="alert">{problem}</p>}
          </>
        ) : incoming(current) ? null : (
          <AttemptControls key={current.id} context={context} call={current} />
        )}
        {missed.length === 0 ? null : (
          <ul aria-label="Missed calls">
            {missed.map((call) => {
              const at = call.ended_at ?? call.created_at;
              return <li key={call.id}>Missed call <time dateTime={at}>{dateTimeOf(at)}</time></li>;
            })}
          </ul>
        )}
      </div>
    </section>
  );
}

export function PrivateCallBanner({ conversationId, nameOf, restoreFocus }: {
  readonly conversationId?: number;
  readonly nameOf?: (principal: number) => string | undefined;
  readonly restoreFocus?: (opener: HTMLElement | null) => void;
}) {
  const context = useContext(Calls);
  const [dismissed, setDismissed] = useState<CallNotice | null>(null);
  if (context === null || !context.view.available) return null;

  const { current, bannerNotice: notice } = context.view;
  const isIncoming = incoming(current);
  const show = current !== null && (isIncoming ||
    (current.selected_here && current.conversation_id !== conversationId));
  const showNotice = current === null && notice !== null && notice !== dismissed && notice.conversation_id !== conversationId &&
    (notice.state !== 'missed' || notice.role === 'caller');
  const noticeProblem = notice === null ? undefined : context.view.problems.get(notice.id);
  const peer = isIncoming && current !== null ? nameOf?.(current.caller_id) : undefined;
  const invitation = isIncoming ? (peer === undefined ? 'Incoming private call' : `Incoming call from ${peer}`) : undefined;

  return (
    <>
      {/* Keep the live region mounted before a ring and across DM navigation. */}
      <CallSpeech text={show && invitation !== undefined ? invitation : showNotice ? describeOutcome(notice) : ''}
        checking={context.view.checking !== null} handle={context.calls.mediaHandle()} />
      {show ? (
        <CallBanner key={`${current.id}/${current.state === 'ringing' ? 'ringing' : 'connected'}`} restoreFocus={restoreFocus}>
          <AttemptControls context={context} call={current} invitation={invitation} />
        </CallBanner>
      ) : null}
      {showNotice ? (
        <CallBanner restoreFocus={restoreFocus}>
          <p>{describeOutcome(notice)}</p>
          {noticeProblem === undefined ? null : <p role="alert">{noticeProblem}</p>}
          <button type="button" onClick={() => { setDismissed(notice); }}>Dismiss</button>
        </CallBanner>
      ) : null}
    </>
  );
}

function CallBanner({ children, restoreFocus }: {
  readonly children: ReactNode;
  readonly restoreFocus?: (opener: HTMLElement | null) => void;
}) {
  const section = useRef<HTMLElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  useLayoutEffect(() => {
    const banner = section.current;
    return () => {
      if (banner === null || !(document.activeElement instanceof HTMLButtonElement) || !banner.contains(document.activeElement)) return;
      const previous = opener.current;
      // Wait for the removal and let any new view take focus first.
      queueMicrotask(() => {
        if (!banner.isConnected && document.activeElement === document.body) restoreFocus?.(previous);
      });
    };
  }, [restoreFocus]);
  return (
    <section ref={section} className="banner" aria-label="Private call" onFocus={(event) => {
      if (!event.currentTarget.contains(event.target) || event.currentTarget.contains(event.relatedTarget)) return;
      opener.current = event.relatedTarget instanceof HTMLElement ? event.relatedTarget : null;
    }}>
      {children}
    </section>
  );
}

function AttemptControls({ context, call, invitation }: {
  readonly context: CallContext;
  readonly call: PrivateCallV1;
  readonly invitation?: string;
}) {
  const { calls, view, channelVoice, mediaAvailable, MediaControls, onConfirmation } = context;
  const pending = view.pending.has(call.id);
  const problem = view.problems.get(call.id);
  const [confirm, setConfirm] = useState<{ action: 'accept' | 'join'; revision: number } | null>(null);
  const answer = useRef<HTMLButtonElement>(null);
  const confirming = confirm?.revision === call.revision ? confirm.action : null;
  const restoreFocus = useRef(false);
  useLayoutEffect(() => {
    if (confirming === null && restoreFocus.current && onConfirmation === undefined) answer.current?.focus();
    restoreFocus.current = false;
  }, [confirming, onConfirmation]);
  const proceed = (action: 'accept' | 'join', leave?: () => Promise<void>) => {
    setConfirm(null);
    if (action === 'accept') void calls.act(call, 'accept', leave);
    else void calls.join(call, channelVoice.isBusy, leave);
  };
  const ask = (action: 'accept' | 'join') => {
    if (channelVoice.isBusy()) setConfirm({ action, revision: call.revision });
    else proceed(action);
  };
  const keep = () => {
    restoreFocus.current = true;
    setConfirm(null);
  };

  return (
    <>
      {invitation === undefined ? <p role="status">{outcome[call.state]}</p> : <p aria-hidden="true">{invitation}</p>}
      <CallLineNote checking={view.checking === call.id} reconnecting={view.reconnecting} handle={calls.mediaHandle()} />
      <div className="actions private-call-actions" hidden={confirming !== null}>
        {call.state === 'ringing' ? (
          call.role === 'callee' ? (
            <>
              <button ref={answer} type="button" disabled={pending} onClick={() => { ask('accept'); }}>Answer</button>
              <button type="button" disabled={pending} onClick={() => { void calls.act(call, 'decline'); }}>Decline</button>
            </>
          ) : (
            <button type="button" disabled={pending} onClick={() => { void calls.act(call, 'cancel'); }}>Cancel</button>
          )
        ) : (
          <>
            {call.selected_here && mediaAvailable && view.media !== 'joined' && view.checking !== call.id ? (
              <button ref={answer} type="button" disabled={pending || view.media === 'joining'} onClick={() => { ask('join'); }}>
                {view.media === 'joining' ? 'Joining…' : 'Join call'}
              </button>
            ) : null}
            <button type="button" disabled={pending} onClick={() => { void calls.act(call, 'hangup'); }}>Hang up</button>
            {view.media === 'joined' && MediaControls !== undefined ? <MediaControls call={call.id} handle={calls.mediaHandle()} /> : null}
          </>
        )}
      </div>
      {confirming === null ? null : (
        <LeaveVoiceConfirmation
          action={confirming}
          report={onConfirmation}
          opener={answer}
          onKeep={keep}
          onLeave={() => { proceed(confirming, channelVoice.leave); }}
        />
      )}
      {call.selected_here && call.state === 'accepted' && !mediaAvailable ? <p>Call audio is unavailable.</p> : null}
      {problem === undefined ? null : <p role="alert">{problem}</p>}
    </>
  );
}

function LeaveVoiceConfirmation({ action, report, opener, onKeep, onLeave }: {
  readonly action: 'accept' | 'join';
  readonly report: CallContext['onConfirmation'];
  readonly opener: { readonly current: HTMLButtonElement | null };
  readonly onKeep: () => void;
  readonly onLeave: () => void;
}) {
  const question = useId();
  const keep = useRef<HTMLButtonElement>(null);
  const leave = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    report?.(opener.current);
    keep.current?.focus();
    return () => { report?.(null); };
  }, [report, opener]);

  return createPortal(
    <div className="reauth-layer">
      <div className="backdrop" />
      <section className="reauth" role="dialog" aria-modal="true" aria-labelledby={question} onKeyDown={(event) => {
        if (event.key === 'Tab') {
          const from = event.shiftKey ? keep : leave;
          const to = event.shiftKey ? leave : keep;
          if (document.activeElement === from.current) {
            event.preventDefault();
            to.current?.focus();
          }
          return;
        }
        if (event.key !== 'Escape' || event.nativeEvent.isComposing) return;
        event.preventDefault();
        event.stopPropagation();
        onKeep();
      }}>
        <h2 id={question}>Leave channel voice to {action === 'accept' ? 'answer' : 'join'} this call?</h2>
        <div className="actions">
          <button ref={keep} type="button" onClick={onKeep}>Keep channel voice</button>
          <button ref={leave} type="button" onClick={onLeave}>{action === 'accept' ? 'Leave and answer' : 'Leave and join'}</button>
        </div>
      </section>
    </div>,
    document.body,
  );
}
