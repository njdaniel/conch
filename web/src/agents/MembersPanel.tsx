// The right panel: who is here (People, online then offline) and what is
// running (Agents and Runs, folded to one line when there are none), from
// the members list joined with the latest roster frame. The open approvals
// and loaded chat history also show activity for an agent without a session.
// Every name, task, runtime and model is another person's or agent's text
// and is rendered as a text node.
import { useContext, useEffect, useMemo, useRef, useState } from 'react';
import { LeaveDrawer } from '../pageModal';
import { MemberRow, Members, type MemberControlsProps } from '../Members';
import { Avatar } from '../Icons';
import { IdentityMarks } from '../Identity';
import { ProfileCard } from '../ProfileCard';
import type { ApprovalV1 } from '../schema/approval';
import type { MessageV2 } from '../schema/message';
import type { RunV1 } from '../schema/run';
import type { SessionV1 } from '../schema/session';
import { timeOf } from '../time';
import { ago } from './format';
import { joinMembers, type Entry } from './join';
import { RunsList } from './RunsList';
import * as api from '../api';
import { PreviewAgentButton } from '../preview/PreviewAgentButton';
import type { Agents } from './useAgents';

function SessionRow({ session, runs, now, onOpen }: {
  readonly session: SessionV1;
  readonly runs: readonly RunV1[];
  readonly now: number;
  readonly onOpen: (runId: number, sessionId: number, known: RunV1 | null) => void;
}) {
  const runtime = [session.runtime, session.model].filter((x): x is string => x !== undefined && x !== '').join('/');
  const current = session.current_run;
  return (
    <li className="ag-session">
      <span>#{session.id}</span> <span className="ag-status">{session.status}</span> <span>client: {session.client}</span>
      {runtime === '' ? null : <span> · {runtime}</span>}
      {session.outcome_unknown ? <span> · outcome unknown</span> : null}
      {session.task === undefined ? null : <span> · task: {session.task}</span>}
      <span> · {ago(now, session.last_seen_at)}</span>
      {current === undefined ? null : (
        <>
          {' '}
          <button
            type="button"
            onClick={() => {
              onOpen(current, session.id, runs.find((r) => r.id === current) ?? null);
            }}
          >
            Open run #{current}
          </button>
        </>
      )}
      {runs.length === 0 ? null : (
        <ul className="ag-runs" aria-label={`Recent runs of session ${String(session.id)}`}>
          {runs.map((run) => (
            <li key={run.id}>
              <button
                type="button"
                onClick={() => {
                  onOpen(run.id, session.id, run);
                }}
              >
                Run #{run.id} · {run.state}
              </button>{' '}
              <span>task: {run.task}</span> <span>· {ago(now, run.started_at)}</span>
            </li>
          ))}
        </ul>
      )}
    </li>
  );
}

// AgentPreviewEntry is "Preview as this agent" on the agent's row. Previewing
// an AI administrator is the owner's alone (#3252), so for anyone else the
// button waits for the agent's manifest and is drawn only when it holds no
// administrator grant: AIAdminCard's test (a grant is a non-empty
// permissions list). No manifest (404) holds none. The server decides again.
export function AgentPreviewEntry({ id, name, owner }: { readonly id: number; readonly name: string; readonly owner: boolean }) {
  const [admin, setAdmin] = useState<boolean | null>(owner ? false : null);
  useEffect(() => {
    if (owner) {
      setAdmin(false);
      return;
    }
    let current = true;
    setAdmin(null);
    void api.agentManifest(id).then((result) => {
      if (!current) return;
      if (result.ok) setAdmin((result.value.permissions ?? []).length > 0);
      else setAdmin(result.failure !== 'unauthorized' && result.status === 404 ? false : null);
    });
    return () => {
      current = false;
    };
  }, [id, owner]);
  return admin === false ? <PreviewAgentButton agent={{ id, name }} /> : null;
}

function AgentRow({ entry, approval, lastPost, expanded, onToggle, sessionRuns, now, onOpen, controls, onProfileDisappear }: {
  readonly entry: Entry;
  readonly approval: number | undefined;
  readonly lastPost: string | undefined;
  readonly expanded: boolean;
  readonly onToggle: () => void;
  readonly sessionRuns: Agents['state']['sessionRuns'];
  readonly now: number;
  readonly onOpen: (runId: number, sessionId: number, known: RunV1 | null) => void;
  readonly controls: MemberControlsProps;
  readonly onProfileDisappear: () => void;
}) {
  const lead = entry.sessions.find((s) => s.status === entry.status);
  const member = controls.members.find((m) => m.principal_id === entry.id);
  const status = entry.sessions.length === 0 ? 'No session reported' : entry.status === 'offline' ? 'No live session' : entry.status;
  return (
    <MemberRow key={`${String(controls.channel.id)}:${String(entry.id)}`} {...controls} principalId={entry.id} className={`ag-agent state-${entry.state}`} showIdentity={false}
      after={
        expanded ? (
          <>
            {entry.sessions.length === 0 ? (
              <p className="hint">No sessions</p>
            ) : (
              <ul className="ag-sessions" aria-label={`Sessions of ${entry.name}`}>
                {entry.sessions.map((s) => (
                  <SessionRow key={s.id} session={s} runs={sessionRuns[s.id] ?? []} now={now} onOpen={onOpen} />
                ))}
              </ul>
            )}
            {/* Preview as this agent (issue #3255), where the page offers a preview. */}
            <AgentPreviewEntry id={entry.id} name={entry.name} owner={controls.viewer.owner === true} />
          </>
        ) : null
      }
    >
      <Avatar id={entry.id} name={entry.name} avatar={member?.avatar_sha256} agent />
      <button type="button" className="quiet agent-session-toggle" aria-label={`${expanded ? 'Hide' : 'Show'} sessions for ${entry.name}`} aria-expanded={expanded} onClick={onToggle}>
        <span aria-hidden="true">{expanded ? '▾' : '▸'}</span>
      </button>
      <ProfileCard key={controls.channel.id} id={entry.id} person={{ ...entry, role: member?.role, manages: member?.manages, can_decide: member?.can_decide, guest: member?.guest }} avatar={member?.avatar_sha256} viewer={controls.viewer.id} className="ag-name" onDisappear={onProfileDisappear} />{' '}
      <IdentityMarks kind={entry.kind} {...controls.members.find((member) => member.principal_id === entry.id)} />
      <span className="ag-status">{status}</span>
      {approval === undefined ? null : <span className="ag-status agent-waiting">waiting for approval #{approval}</span>}
      {entry.live === 0 && lastPost !== undefined ? <span>last posted {timeOf(lastPost)}</span> : null}
      {entry.sessions.length > 1 ? <span> ({entry.sessions.length} sessions)</span> : null}
      {lead?.outcome_unknown === true ? <span> · outcome unknown</span> : null}
      {lead?.task === undefined ? null : <span> · task: {lead.task}</span>}
    </MemberRow>
  );
}

const unavailable: Record<'ended' | 'unavailable', string> = {
  ended: 'Session ended; could not start a new one',
  unavailable: 'Could not start a session',
};

type PanelControls = Omit<MemberControlsProps, 'members' | 'refreshMembers'>;

export function MembersPanel({ agents, now, approvals, lastPosts, controls }: {
  readonly agents: Agents;
  readonly now: number;
  readonly approvals: readonly ApprovalV1[] | undefined;
  readonly lastPosts: ReadonlyMap<number, Pick<MessageV2, 'created_at'>> | undefined;
  readonly controls: PanelControls | null;
}) {
  // A run opens in the centre: a modal drawer closes first.
  const leaveDrawer = useContext(LeaveDrawer);
  const { state, session, members } = agents;
  const [expanded, setExpanded] = useState<ReadonlySet<number>>(new Set());
  const panel = useRef<HTMLDivElement>(null);
  const profileDisappear = () => {
    panel.current?.querySelector<HTMLElement>('h3')?.focus();
  };
  const joined = joinMembers(members, state.roster);
  const live = state.link === 'live';
  const memberControls: MemberControlsProps | null = controls === null ? null : { ...controls, members, refreshMembers: agents.refreshMembers };
  const shownChannel = controls?.channel.id;
  const pendingByAgent = useMemo(() => {
    const pending = new Map<number, number>();
    for (const approval of approvals ?? []) {
      if (approval.channel_id !== shownChannel) continue;
      const previous = pending.get(approval.requester_id);
      if (previous === undefined || approval.id < previous) pending.set(approval.requester_id, approval.id);
    }
    return pending;
  }, [approvals, shownChannel]);
  const hasActivityWithoutSession = joined.agents.some((a) => a.sessions.length === 0 && (pendingByAgent.has(a.id) || lastPosts?.has(a.id) === true));

  // The runs of every unfolded agent's sessions are read when the socket
  // comes back and when a session appears: nothing is replayed.
  const wanted = joined.agents
    .filter((a) => expanded.has(a.id))
    .flatMap((a) => a.sessions.map((s) => s.id))
    .join(',');
  const { loadRuns } = agents;
  useEffect(() => {
    if (!live || wanted === '') return;
    for (const id of wanted.split(',')) loadRuns(Number(id));
  }, [live, wanted, loadRuns]);

  // Another channel has other agents; none stays unfolded.
  const channelId = state.channelId;
  useEffect(() => {
    setExpanded(new Set());
  }, [channelId]);

  // Most channels have neither agents nor runs: one line instead of two empty
  // sections, once the runs are known to be none. While they load, or after a
  // failed read (which offers Try again), the sections show.
  const runs = state.runs;
  const folded = joined.agents.length === 0 && runs.loaded && !runs.loading && runs.note === null && runs.list.length === 0;

  if (session.phase === 'failed') {
    return (
      <div>
        <p role="status">Members unavailable</p>
        <p className="hint">{unavailable[session.why]}</p>
      </div>
    );
  }
  if (!live) {
    // Nothing is open, so nothing is being connected to (issue #1032). A
    // session that failed to start is said above, whatever is open.
    if (controls === null) return <p role="status">No channel open</p>;
    return state.settled ? (
      <p role="status">Members unavailable</p>
    ) : (
      <p role="status">Connecting…</p>
    );
  }
  if (memberControls === null) return <p role="status">Members unavailable</p>;
  return (
    <div ref={panel} className="ag-panel">
      <Members {...memberControls} people={joined.people} />
      {folded ? (
        <p className="empty">No agents or runs in this channel.</p>
      ) : (
        <>
          <h3 tabIndex={-1}>Agents</h3>
          {joined.agents.length === 0 ? (
            <p className="empty">No agents in this channel</p>
          ) : (
            <ul aria-label="Agents">
              {joined.agents.map((a) => (
                <AgentRow
                  key={a.id}
                  entry={a}
                  approval={pendingByAgent.get(a.id)}
                  lastPost={lastPosts?.get(a.id)?.created_at}
                  expanded={expanded.has(a.id)}
                  onToggle={() => {
                    setExpanded((held) => {
                      const next = new Set(held);
                      if (!next.delete(a.id)) next.add(a.id);
                      return next;
                    });
                  }}
                  sessionRuns={state.sessionRuns}
                  now={now}
                  onOpen={(run, session, known) => {
                    leaveDrawer();
                    agents.openRun(run, session, known);
                  }}
                  controls={memberControls}
                  onProfileDisappear={profileDisappear}
                />
              ))}
            </ul>
          )}
          <RunsList agents={agents} hasActivityWithoutSession={hasActivityWithoutSession} />
        </>
      )}
      {state.notice === null ? null : <p role="status">{state.notice}</p>}
    </div>
  );
}
