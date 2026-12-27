// Account notices (issue #2042, decision B on #2013): what the server tells a
// member about their own account the next time they sign in with a sign-in of
// their own. One kind says their password was set, or reset,
// through a link another principal made (an operator with act-as makes
// enrolment and reset links, and whoever opens one chooses the password).
// The audit log records it too; this is the member's side of it.
//
// A notice is shown to the member and no one else: the server lists a
// member's own notices only to a sign-in the member made themselves, and
// answers an empty list to any other, so nothing is shown on an operator's
// credential or link. Dismissing is the member's own, and is a request to the
// server; the notice stays until it succeeds. It carries the name of whoever
// made the link and nothing about anyone else. The text is the page's own,
// the name is shown as text (never as markup).
// Recovery requests also leave an account notice for eligible operators, and
// a membership of a private channel written on operator standing leaves one
// for the channel's managers (issue #3158).
import { useCallback, useEffect, useId, useState } from 'react';
import * as api from './api';
import { dateTimeOf } from './time';
import type { AccountNoticeV1 } from './schema/signin';

// noticeText is the sentence for a notice. A kind this page does not know gets
// a generic sentence; the code is never shown.
export function noticeText(notice: AccountNoticeV1): string {
  if (notice.kind === 'password_set_by_link') {
    const by = notice.by_name === '' ? 'another person' : notice.by_name;
    return `Your password was set through a link made by ${by}, at ${dateTimeOf(notice.at)}. If that was not expected, tell the server's operator, and change your password.`;
  }
  if (notice.kind === 'operator_sign_in_kept') {
    const device = notice.device_name ?? 'a desktop device';
    return `A kept sign-in was created on ${device} at ${dateTimeOf(notice.at)}. You can end it in Your sign-ins.`;
  }
  if (notice.kind === 'password_reset_with_recovery_code') {
    return `Your password was reset with a recovery code at ${dateTimeOf(notice.at)}.`;
  }
  if (notice.kind === 'two_factor_enrolled') {
    return `Two-factor was turned on for your account at ${dateTimeOf(notice.at)}. Your other sign-ins ended. If that was not you, tell the server's operator, and change your password.`;
  }
  if (notice.kind === 'passkey_added') {
    const key = notice.device_name === undefined || notice.device_name === '' ? 'A passkey' : `A passkey, ${notice.device_name},`;
    const from = notice.by_name === '' ? '' : ` from ${notice.by_name}`;
    return `${key} was added to your account${from} at ${dateTimeOf(notice.at)}. If that was not you, change your password in Settings and tell the server's operator, who can remove the passkey.`;
  }
  if (notice.kind === 'passkey_removed') {
    const key = notice.device_name === undefined || notice.device_name === '' ? 'A passkey' : `Your passkey ${notice.device_name}`;
    const by = notice.by_name === '' ? '' : ` by ${notice.by_name}`;
    return `${key} was removed${by} at ${dateTimeOf(notice.at)}, and the sign-ins it made ended. If that was not expected, tell the server's operator.`;
  }
  if (notice.kind === 'two_factor_removed') {
    return `Two-factor was turned off for your account at ${dateTimeOf(notice.at)}. Your other sign-ins ended. If that was not you, tell the server's operator, and change your password.`;
  }
  if (notice.kind === 'operator_joined_by_standing' || notice.kind === 'operator_granted_manages_by_standing') return standingNoticeText(notice);
  if (notice.kind === 'recovery_requested') return 'A member requested password help. Open Recovery requests in server administration.';
  if (notice.kind === 'agent_paused_sponsor_lost') {
    return `${agentOf(notice)} was paused because its sponsor was disabled, removed or demoted. Open Permissions to give it a new sponsor, or retire it.`;
  }
  if (notice.kind === 'agent_grants_over_ceiling') {
    return `Some of the access given to ${agentOf(notice)} is above its sponsor's own access, so those grants are suspended. Its other access keeps working. Open Permissions to see which.`;
  }
  if (notice.kind === 'agent_sponsor_reassigned') {
    return `${agentOf(notice)} was given a new sponsor, an owner, because its access was above its old sponsor's own access. Nothing was suspended. Open Permissions to review it.`;
  }
  // A kind this page does not know yet: a plain sentence, never the bare code.
  return 'There is a notice for you. Open Settings to see it.';
}

// agentOf names the agent a notice is about, or says "An agent" when the
// server sent no name.
function agentOf(notice: AccountNoticeV1): string {
  return notice.agent_name === undefined || notice.agent_name === '' ? 'An agent' : notice.agent_name;
}

// standingNoticeText is the sentence for a membership of a private channel
// written on operator standing (issue #3158), or a manager grant on one of
// its members made so (operator_granted_manages_by_standing, issue #3208):
// who made it, whom it added or made a manager (the same person for a
// self-add or self-grant), the channel, and the issuer of the credential it
// was made with when someone else issued it. The reader is one of the
// channel's managers, or an owner when it has none.
function standingNoticeText(notice: AccountNoticeV1): string {
  const by = notice.by_name === '' ? 'Someone' : notice.by_name;
  const channel = notice.channel_name === undefined || notice.channel_name === '' ? 'a private channel' : `#${notice.channel_name}`;
  const member = notice.member_name ?? '';
  const self = member === '' || member === notice.by_name;
  let what: string;
  if (notice.kind === 'operator_granted_manages_by_standing') {
    what = self
      ? `${by} made themselves a manager of ${channel} using operator standing`
      : `${by} made ${member} a manager of ${channel} using operator standing`;
  } else {
    what = self
      ? `${by} joined ${channel} using operator standing`
      : `${by} added ${member} to ${channel} using operator standing`;
  }
  const issuer = notice.issuer_name === undefined || notice.issuer_name === ''
    ? ''
    : ` The request used a credential ${notice.issuer_name} issued.`;
  return `${what}, at ${dateTimeOf(notice.at)}.${issuer} You are told because you manage the channel, or because it has no other manager.`;
}

export interface AccountNoticesState {
  readonly notices: readonly AccountNoticeV1[];
  // A problem dismissing, in words, or null.
  readonly line: string | null;
  readonly dismiss: (id: number) => void;
}

// useAccountNotices reads the caller's own undismissed notices once, and
// dismisses one on request. It lives in the page that shows them in two
// places (the lobby's banner and Settings), so dismissing in one clears both.
// It reads only when enabled (a person signed in, not a guest or an agent).
// A failure to read shows nothing: a notice is a courtesy, and a server that
// predates them has none. An unauthorized answer hands over to the page's
// sign-out.
export function useAccountNotices(enabled: boolean, onUnauthorized: () => void): AccountNoticesState {
  const [notices, setNotices] = useState<readonly AccountNoticeV1[]>([]);
  const [line, setLine] = useState<string | null>(null);

  useEffect(() => {
    if (!enabled) return undefined;
    let live = true;
    void api.listAccountNotices().then((result) => {
      if (!live) return;
      if (result.ok) setNotices(result.value);
      else if (result.failure === 'unauthorized') onUnauthorized();
    });
    return () => {
      live = false;
    };
  }, [enabled, onUnauthorized]);

  const dismiss = useCallback(
    (id: number) => {
      void api.dismissAccountNotice(id).then((result) => {
        if (result.ok) {
          setNotices((all) => all.filter((n) => n.id !== id));
          setLine(null);
        } else if (result.failure === 'unauthorized') onUnauthorized();
        else setLine('Could not dismiss that notice. Try again.');
      });
    },
    [onUnauthorized],
  );
  return { notices, line, dismiss };
}

// A password notice in the phone conversation starts with a one-line summary.
// The same full text and Dismiss button are available in Details and in Settings.
function AccountNotice({ notice, dismiss }: { readonly notice: AccountNoticeV1; readonly dismiss: (id: number) => void }) {
  const detailsId = useId();
  const [expanded, setExpanded] = useState(false);
  const summary = notice.kind === 'password_set_by_link' ? 'Password set by link'
    : notice.kind === 'password_reset_with_recovery_code' ? 'Password reset'
    : null;
  return (
    <div role="status" className="banner destination account-notice">
      {summary === null ? null : (
        <div className="account-notice-summary">
          <p>{summary}</p>
          <button type="button" className="quiet" aria-expanded={expanded} aria-controls={detailsId} onClick={() => { setExpanded((open) => !open); }}>
            Details
          </button>
        </div>
      )}
      <div id={detailsId} className="account-notice-body">
        <p>{noticeText(notice)}</p>
        <button type="button" className="quiet" onClick={() => { dismiss(notice.id); }}>Dismiss</button>
      </div>
    </div>
  );
}

// AccountNotices lists the notices, each with a Dismiss button, and renders
// nothing when there are none.
export function AccountNotices({ state }: { readonly state: AccountNoticesState }) {
  if (state.notices.length === 0) return null;
  return (
    <>
      {state.notices.map((notice) => (
        <AccountNotice key={notice.id} notice={notice} dismiss={state.dismiss} />
      ))}
      {state.line === null ? null : (
        <p className="hint" role="status">
          {state.line}
        </p>
      )}
    </>
  );
}
