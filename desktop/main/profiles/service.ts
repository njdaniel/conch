// The profiles in main (issue #945): what the bridge's profile family does.
// Input: the store, the vault, the switch sequence and a way to open an
// activation. Output: the view the page may see (display metadata and the
// storage status, never a credential) and the changes the person asks for.
//
// It owns: which profile is active; where a credential lives (the vault when
// storage is protected and the person kept the sign-in, main's memory when
// not); the binding of a profile to the account that first signed in; and the
// order of sign-out.
//
// "Keep me signed in on this computer" (issue #2077) is the person's choice
// for the activation in force, on by default with protected storage. It is never
// stored. Unchecked, a member's sign-in lasts until the app closes, and any
// older entry of that profile is deleted. An operator's is kept only with an
// explicit choice, protected storage and server confirmation (ADR-012), on a
// server that requires an operator's authenticator. Where /healthz says
// operators_as_members (issue #3128, ADR-012 amendment "Operators sign in
// like members"), an operator's sign-in that is not a kept one is a member's
// here in every way: the same choice, storage, restore and badge poll.
//
// A saved entry that is deleted or written over (issue #2993) is read once
// more first, in the profile's vault turn, and the credential in it is
// revoked at that profile's own server, unless it is the credential in force
// or one the same path ends itself. Main keeps no copy of it in between, only
// a one-way digest of what it last knew the entry to hold. One that cannot
// be read again, and is not known to hold only such a credential, is
// deleted or written over unsent, and the profile shows revocation-unsent
// (issue #3002), now or the next time it is in force.
//
// The compatibility gate of #946 applies at activation and on a restore
// retry: before the vault is read or the server is asked about a credential,
// /healthz must name a release on the allowlist (or the development flag must
// allow it). The same verdict decides whether a sign-in may happen at all.
//
// The sweep of issue #2217 runs once per start, in the background, after the
// list loads and whatever any server's health: every vault entry an older
// build sealed with Chromium's built-in key (v10, as good as plain text) is
// ended, each in its profile's own vault turn, so that a remove, a sign-out or
// a kept sign-in asked meanwhile waits for it. If its server answers /healthz
// in time with the health document, the entry is opened only to be handed to
// revokeStored, as sign-out does, then deleted; if not, it is deleted unopened.
// A file open to group or others, including a keyring-sealed file, is deleted
// unread. A later lookup that finds an exposed entry gets the same cleanup.
// An unsafe directory is reported and left alone.
// The profile shows a notice when a sign-in covered by this cleanup cannot
// be confirmed ended at the server. Each outcome is one fixed log line.
import { createHash } from 'node:crypto';

import type { MainLog } from '../diagnostics.ts';
import type { DocumentGate } from '../document.ts';
import { PROFILES_CHANGED, PROFILES_EVENTS } from '../../shared/bridge-names.ts';
import type { CompatView, ProfileAddResult, ProfileNotice, ProfileSignIn, ProfilesView, ProfileSwitchOptions, ProfileSwitchRefusal, ProfileView, ShareSoundChoice, SignOutOutcome, StorageStatus } from '../../../web/src/platform/desktop/bridge.ts';
import type { OperationId } from '../../../web/src/platform/operations.ts';
import { parseServerAddress } from '../api/origin.ts';
import type { KeyState } from '../keystate.ts';
import { judge, permits, REQUIRED_FAMILIES, type CompatPolicy, type HealthResult, type Verdict } from '../compat.ts';
import type { Classification, GetResult, PutResult, SessionOnlyReason, Vault } from '../vault/vault.ts';
import type { BadgePoll, BadgeView, CountsAnswer } from './badges.ts';
import type { TeardownHooks } from './hooks.ts';
import { MAX_PROFILES, type Principal, type Profile, type ProfileStore, type SignInKind } from './store.ts';
import { Switcher, type Account, type Activation, type OpenSpec, type RestoreTarget, type SwitchReport } from './switch.ts';

// The most gate whoami calls a run sends for a profile that is a badge
// target only by the member marker an earlier run left (#3077's review):
// without an answer that settles it, the profile then waits to be opened.
const MARKER_GATE_TRIES = 3;

// How long the vault may take to delete an entry, or the server to confirm a
// revocation, before the person is told and the work goes on without it.
export const VAULT_BOUND_MS = 5_000;
export const REVOKE_BOUND_MS = 6_000;
export const VERIFY_BOUND_MS = 10_000;

export const HEALTH_BOUND_MS = 8_000;

// How long main waits before each background try to restore a sign-in that was
// skipped because its server did not answer (issue #2724): 5 s, 15 s, 30 s,
// then every 60 s (the last repeats) while that profile stays active. Each try
// keeps the health and whoami bounds above. An unsupported release waits at
// the last step (issue #2992).
export const RESTORE_BACKOFF_MS: readonly number[] = [5_000, 15_000, 30_000, 60_000];

// What the sweep of #2217 did with one entry, or with the whole sweep: the
// closed vocabulary of its log lines. ended: revoked at the server and
// deleted; ended-not-deleted: revoked, but the file could not be deleted (a
// get deletes it unread later). deleted-*: deleted, and not shown ended at the
// server, because the server did not answer /healthz with the health document
// (unreachable), the revocation was not confirmed (unconfirmed), the file
// could not be opened (unopened), no saved server owns it (no-profile), or
// the file was open to group or others, so it was not read whatever its seal
// (loose-mode, issues #2217 and #2227).
// not-deleted: not ended at the server, and it could not be deleted.
// replaced: the file could no longer be safely processed in its turn. late: it did
// not finish within its bound. not-listed: the vault could not be searched (a
// get deletes such a file unread later, and says so). skipped: profiles.json
// could not be read, so no entry's server is known and nothing was done. Every
// outcome but ended and ended-not-deleted puts the profile's notice up.
export type LegacyOutcome =
  | 'ended'
  | 'ended-not-deleted'
  | 'deleted-unreachable'
  | 'deleted-unconfirmed'
  | 'deleted-unopened'
  | 'deleted-no-profile'
  | 'deleted-loose-mode'
  | 'not-deleted'
  | 'replaced'
  | 'late'
  | 'not-listed'
  | 'skipped';

// What an activation is opened with: the profile, the credential main found
// for it (null: signed out), and the way it reports an answer of a required
// family that was not the document this app was built for.
export interface ActivationSpec extends OpenSpec {
  readonly token: string | null;
  readonly onInvalid: (op: OperationId) => void;
  readonly onRevokeAll?: (principal: number) => Promise<void>;
}

export type ProbeResult = 'ok' | 'certificate' | 'unreachable' | 'not-conch';

// What a stored credential turned out to be when the server was asked (with no
// window yet): an account, a credential the server no longer accepts, or no
// answer at all.
export type StoredCheck = { readonly kind: 'account'; readonly account: Account } | { readonly kind: 'rejected' } | { readonly kind: 'unreachable' };

export interface ProfilesDeps {
  readonly store: ProfileStore;
  readonly vault: Vault;
  // Whether the key that opens what the vault sealed is on the disk yet
  // (keystate.ts, issue #3820). Absent where the key is kept before anything
  // is sealed with it (Linux, macOS).
  readonly keyState?: Pick<KeyState, 'onDisk' | 'check' | 'wait' | 'opened'>;
  readonly hooks: TeardownHooks;
  readonly createActivation: (spec: ActivationSpec) => Promise<Activation>;
  // The allowlist and the development flag (issue #946), this app's own
  // version, and a way to ask an origin what /healthz says (no credential).
  readonly compat: CompatPolicy;
  readonly desktopVersion: string;
  readonly readHealth: (origin: string) => Promise<HealthResult>;
  // The same question, strictly (issue #2217's review): answered only when the
  // reply is the health document. The sweep opens an older build's entry
  // only on such an answer.
  readonly readSweepHealth: (origin: string) => Promise<HealthResult>;
  // Asks an address whether it is a Conch server, with no credential.
  readonly probe: (origin: string) => Promise<ProbeResult>;
  // Tells a server that a credential main holds for a profile that is not
  // active is over (best effort, bounded by the caller).
  readonly revokeStored: (origin: string, token: string) => Promise<'ended' | 'unconfirmed' | 'unsent'>;
  // Asks the server who a stored credential is, before any window holds it.
  readonly verifyStored: (origin: string, token: string) => Promise<StoredCheck>;
  readonly platform: string;
  readonly now: () => number;
  // A fixed event and a profile id. Never a credential or a path.
  readonly log: MainLog;
  // Refreshes the native tray when sign-in status changes, even if the
  // renderer is hidden.
  readonly onNoticeChange?: () => void;
  // Told when the active server's verdict or version changes (a switch, a
  // recheck), so the update notice can say again which release matches it
  // (issue #2905). Nothing is fetched for it.
  readonly onCompatChange?: () => void;
  // Told when a remove() ends, whether it removed the profile or kept it
  // (issue #3444), so the window can ask for the view again: removing the
  // active server opens the server list before the removal ends. Told
  // nothing else; the page reads the view itself.
  readonly onProfilesChange?: () => void;
  // What call is live now (issue #2726), read-only: "#lounge", "a private
  // call" or "#lounge (sharing your screen)", or null when none is. Only a
  // display name: never a credential. Absent: no call is ever in force.
  readonly callInForce?: () => { readonly name: string; readonly sharing?: true } | null;
  // The badges of servers not in force (issue #2727, badges.ts): the reads
  // of one poll, with the credential this service hands it for that call
  // only; the poller's state for a profile, for the view; and the profile
  // that became the one in force, whose badge goes at once. Absent: no
  // badges. The signal, when given, aborts the reads of a poll no longer
  // wanted.
  readonly readCounts?: (origin: string, token: string, viewer: number, signal?: AbortSignal) => Promise<CountsAnswer>;
  readonly badgeOf?: (id: string) => BadgeView | null;
  readonly onActivated?: (id: string | null) => void;
  readonly stepBoundMs?: number;
  readonly vaultBoundMs?: number;
  readonly revokeBoundMs?: number;
  readonly verifyBoundMs?: number;
  readonly healthBoundMs?: number;
  readonly restoreBackoffMs?: readonly number[];
}

export const MISMATCH = 'profile_account_mismatch';
export type OperatorKeep = 'password' | 'requested' | 'unavailable';
type SignedInResult = boolean | { readonly keepFailure: SignOutOutcome };

// The help for staying signed in, by main's platform (issue #2077): the page
// shows it as a link beside the keep choice, and a click on it leaves through
// main's link rules (links.ts) like any other. None where the platform's guide
// does not cover it yet. The renderer's own source names no outside address.
export function keepHelpFor(platform: string): string | null {
  return platform === 'linux' ? 'https://github.com/njdaniel/conch/blob/main/docs/desktop/linux.md#staying-signed-in' : null;
}

function storageOf(c: Classification): StorageStatus {
  switch (c.kind) {
    case 'protected':
      return { kind: 'protected' };
    case 'sessionOnly':
      return { kind: 'session-only', reason: c.reason };
    case 'temporarilyUnavailable':
      return { kind: 'unavailable' };
  }
}

async function within<T>(promise: Promise<T>, ms: number): Promise<{ readonly done: true; readonly value: T } | { readonly done: false }> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<{ readonly done: false }>((resolve) => {
    timer = setTimeout(() => {
      resolve({ done: false });
    }, ms);
    timer.unref();
  });
  try {
    return await Promise.race([promise.then((value) => ({ done: true as const, value })), late]);
  } catch {
    return { done: false };
  } finally {
    clearTimeout(timer);
  }
}

// worseRevocation is the outcome to report for a sign-out that ended two
// credentials: one the server was not told of ('unsent') outranks one it may
// not have heard ('unconfirmed'), which outranks 'ended'.
function worseRevocation(a: 'ended' | 'unconfirmed' | 'unsent', b: 'ended' | 'unconfirmed' | 'unsent'): 'ended' | 'unconfirmed' | 'unsent' {
  if (a === 'unsent' || b === 'unsent') return 'unsent';
  if (a === 'unconfirmed' || b === 'unconfirmed') return 'unconfirmed';
  return 'ended';
}

// What endLeft ended as a switch tore a window down: the revocation of a
// window-only operator's or a guest's sign-in, and (a guest's) the profile
// its outcome is owed to.
interface LeftEnding {
  revoke: Promise<'ended' | 'unconfirmed' | 'unsent'> | null;
  kind: 'window-only operator' | 'guest';
  left: string | null;
}

function leftEnding(): LeftEnding {
  return { revoke: null, kind: 'window-only operator', left: null };
}

// owing is a removed profile's outcome, made no better than a revocation
// notice it still owed (issue #3109): the notice goes with the profile, so
// what it said is reported here instead.
function owing(outcome: 'none' | 'ended' | 'unconfirmed' | 'unsent', owed: 'revocation-unsent' | 'revocation-unconfirmed' | undefined | null): 'none' | 'ended' | 'unconfirmed' | 'unsent' {
  if (owed === 'revocation-unsent') return 'unsent';
  if (owed === 'revocation-unconfirmed' && outcome !== 'unsent') return 'unconfirmed';
  return outcome;
}

// What endSaved did with a profile's saved entry (issue #2993). none: nothing
// was saved, or it held a credential the caller ends itself or the one in
// force. own: it could not be read (or under a hold was not), but this run
// knows it held only such a credential, or nothing (issue #3002). sealed: it
// could not be read. barred: under a compatibility hold, so it was not read
// and nothing was sent. withheld: it was read, but its server was not
// confirmed compatible and on the allowlist, so nothing was sent (issue
// #3109). Otherwise the revocation's outcome.
type SavedEnd = 'none' | 'own' | 'sealed' | 'barred' | 'withheld' | 'ended' | 'unconfirmed' | 'unsent';

// What #put answers (issue #3096): the write's answer within the vault bound
// (failed when cut off), and landed, its own answer whenever it comes: true
// only if it stored.
type Written = PutResult & { readonly landed: Promise<boolean> };

// Why dropUnkept deletes an entry, for its log lines (issue #3096): keeping
// turned off (an explicit decline), a switch that overtook a Keep write, or a
// sign-in the storage default or a failed seal did not keep.
type DropCause = 'decline' | 'switch' | 'unkept';

// The digest main may keep of a credential (issue #3002): SHA-256, one way,
// to tell whether an entry it cannot read again holds one it knows. Never
// logged, and never the credential itself.
function digestOf(token: string): string {
  return createHash('sha256').update(token).digest('hex');
}

export class ProfilesService {
  readonly #deps: ProfilesDeps;
  readonly #switcher: Switcher;
  // Credentials that could not be kept: in main's memory only, by profile.
  readonly #held = new Map<string, string>();
  // Profiles the person signed out of whose vault entry could not (yet) be
  // deleted. A stored credential of one of these is never turned back into a
  // session; removing it is tried again each time. A later kept sign-in clears it.
  readonly #signedOut = new Set<string>();
  // Profiles whose credential in memory the person chose not to keep: Retry
  // never puts one of these in the vault.
  readonly #unkept = new Set<string>();
  // The person's explicit keep choice for the activation in force, if any.
  // Otherwise a new sign-in defaults to keeping only with protected storage.
  #declined: Activation | null = null;
  #requestedKeep: Activation | null = null;
  #defaultKeep = false;
  #restoring: Activation | null = null;
  #activationGeneration = 0;
  #storage: Classification = { kind: 'temporarilyUnavailable' };
  #notice: ProfileNotice | null = null;
  // The profile whose last remove() kept it (the vault delete or the
  // profiles.json write failed), for the server list's line (issue #3444):
  // removing the active server opens the list before the removal ends, so
  // the page that asked is gone when it fails. The next remove() or switch
  // forgets it, as the next act or page forgot the line in the page that
  // asked.
  #unremoved: string | null = null;
  // The verdict on the active profile's server, and the first required family
  // that answered with something this app does not understand.
  #verdict: Verdict | null = null;
  #invalid: string | null = null;
  // The sweep of #2217: whether its search of the vault has finished, the
  // whole sweep, the profiles whose old entry it is still ending (never read
  // as a sign-in meanwhile), and those whose saved sign-in may still be
  // active on the server (the notice, while that profile is active).
  #listed: Promise<void> = Promise.resolve();
  #swept: Promise<void> = Promise.resolve();
  readonly #sweeping = new Map<string, Promise<void>>();
  readonly #unended = new Set<string>();
  // Profiles whose older build's sign-in the server confirmed ended this run:
  // a read that later deletes its file (one the sweep could not) needs no
  // notice.
  readonly #endedLegacy = new Set<string>();
  // Profiles main knows hold no kept sign-in this run (nothing in the vault
  // and nothing in memory): a window-only operator's, one signed out or
  // ended. An unreachable server's notice does not say "your sign-in is kept"
  // for these. A sign-in put in the vault or held takes the profile off.
  readonly #noneKept = new Set<string>();
  // Profiles whose vault entry this run could not read (issue #2990): the
  // keyring was not there (session-only, so Electron fell back to its
  // built-in key for the whole run), did not answer, or the vault directory
  // was refused. That entry was sealed by an earlier run and may hold a sign-in
  // that is still valid, so a sign-in here without keep (window-only or held
  // in memory) leaves it alone when not keeping was only the storage
  // default, and the next start with protected storage restores it. An
  // explicit decline (the keep choice turned off) still deletes it. A read
  // that reaches the entry, a write of this run (one that stored, or was cut
  // off at the bound and may still land, until its own answer says it stored
  // nothing: #parked, issue #3096) and a delete take the profile off: from
  // then on an entry this run did not choose to keep comes out, as ever.
  readonly #unread = new Set<string>();
  // Counts, by profile, the writes and deletes this run has issued. A read
  // marks its profile unread only if none was issued after it: an answer
  // that lands after a write is about an entry that write replaced.
  readonly #vaultEpoch = new Map<string, number>();
  // Counts, by profile, the writes alone this run has issued (#put). A keep
  // write overtaken by a switch leaves the entry to a later write, which
  // owns it; a later delete does not, so it is not counted (PR #3094).
  readonly #writesIssued = new Map<string, number>();
  // Profiles on #unread when a write of this run was issued, by that write's
  // epoch (issue #3096). A write cut off at the vault bound takes the profile
  // off #unread, as it may still land; if its own answer then says it stored
  // nothing, the entry is what it was, and the profile goes back on #unread,
  // while no other write or delete was issued since.
  readonly #parked = new Map<string, number>();
  // What this run last knew each profile's entry to hold (issue #3002): the
  // digest of the credential a read found there or a write of this run
  // stored, or null when a read found it empty or a delete removed it, with
  // the profile's epoch then. A write or delete issued since (another epoch)
  // makes it unknown. endSaved consults it only when the entry cannot be read
  // again.
  readonly #knownEntry = new Map<string, { readonly epoch: number; readonly digest: string | null }>();
  // The credentials each profile's entry may hold (issue #3019), by digest
  // as #knownEntry: one a read of this run found there, or one a write of
  // this run issued that has not answered (pending) or answered stored. A
  // read that found another or nothing, a later write that stored, or a
  // delete that removed the entry clears stored, while no other write or
  // delete was issued since. Quit never revokes one of these: it is kept.
  readonly #mayHold = new Map<string, Map<string, { pending: number; stored: boolean }>>();
  // Credentials (by digest, as #mayHold) not minted by a sign-in step of
  // this run: one that came in pasted, through keptCredential (Operators and
  // scripts), whose issuer still holds it (PR #3046's security review), and
  // one restored from the vault, which an earlier run made (issue #3033).
  // Neither quit nor a left operator window's end revokes one of these: only
  // the person's own sign-out or a confirmed switch does. Memory only, never
  // persisted.
  readonly #notMinted = new Set<string>();
  // Credentials (by digest) a sign-in step of this run minted: signedIn
  // with no expected credential (a pasted one passes the one whoami was
  // asked about). Read back from the vault later in the run, one of these is
  // still this run's, so #verified does not put it in #notMinted (PR #3070's
  // security review). Memory only, never persisted.
  readonly #minted = new Set<string>();
  // Set once close() begins (PR #3046's security review): no vault write is
  // issued after it, so nothing quit judges kept nowhere is kept after all.
  #closing = false;
  // A revocation notice owed to a profile that was not the one in force when
  // the outcome came (issue #3002): it shows while that profile is active and
  // no other notice is up, for the rest of the run, as legacy-not-ended does.
  // Removing the profile (once its entry is gone) drops it, and so does a
  // revoke-all of the profile's account, which the server confirmed
  // (issue #3033).
  readonly #owed = new Map<string, 'revocation-unsent' | 'revocation-unconfirmed'>();
  // The activation whose sign-in is an operator's for that window only
  // (ADR-012): a switch away from it needs the person's confirmation, and
  // then ends it at the server (issue #2724).
  #windowOnly: Activation | null = null;
  // The activation whose sign-in is a guest's that a sign-in step of this run
  // minted, with that credential's digest (issue #3047). A guest's sign-in is
  // never kept, so a switch away from it ends it at its own origin, as
  // sign-out and quit do. A pasted one (#notMinted) is never recorded here.
  #guest: { readonly activation: Activation; readonly digest: string } | null = null;
  // The profiles a remove() is running for, with how many (issue #3081): a
  // switch to one of them is refused, as it would put in force a window that
  // holds a credential the remove is ending.
  readonly #removing = new Map<string, number>();
  // The switch sequence of the latest switchTo(id) not yet settled, by
  // profile (issue #3081): a remove() that starts meanwhile waits for it, and
  // then ends that activation as it ends any active profile's.
  readonly #arriving = new Map<string, Promise<unknown>>();
  // The credential a switch ended in the window it left (a window-only
  // operator's, or a guest's), by digest, and the outcome of that window's own
  // sign-out (issue #3109): a remove() of that profile queued behind the
  // switch counts it as the window's own sign-out, and does not send it again
  // or report it unsent. Weakly held: gone with the activation.
  readonly #leftEnding = new WeakMap<Activation, { readonly digest: string; readonly outcome: Promise<'ended' | 'unconfirmed' | 'unsent'> }>();
  // The credential a window still held when a switch, sign-out or remove
  // tore it down without ending it (issue #3114): the requests step then
  // forgets it, unrevoked. A sign-in completed in that window whose account
  // arrives only afterwards (the microtask gap between api/service.ts's stale
  // check and signedIn) is ended from here, unless it is kept, held or was
  // not minted by this run. Memory only, never logged; weakly held, and
  // taken once.
  readonly #leftLive = new WeakMap<Activation, string>();
  // The activation generation whose kept or held sign-in was skipped because
  // its server (/healthz or whoami) did not answer in time.
  #unreachable: number | null = null;
  // The active window's background restore, waiting or in flight.
  #retrying: { readonly activation: Activation; readonly generation: number; attempt: number; timer: ReturnType<typeof setTimeout> | null } | null = null;
  // The server rail's "kept" (issue #2725): the last answer of vault.has for
  // each profile, which never decrypts, and the check in flight, if any.
  // checkedView refreshes it; a put that stored or a purge that removed sets
  // it at once. Display metadata only: nothing reads or keeps a sign-in by it.
  readonly #inVault = new Map<string, boolean>();
  #checking: Promise<void> | null = null;
  // Profiles whose sign-in this run sealed with a key that was not on the disk
  // yet (issue #3820): saved, but not kept until it is. #keyLate says that the
  // wait for it ended without it.
  readonly #settling = new Set<string>();
  #keyLate = false;
  // Counts the puts and purges that set #inVault themselves.
  #vaultMarks = 0;
  // The badge poll of issue #2727. members: the profiles whose sign-in main
  // has seen this run to be a member's of the account the profile is bound
  // to (whoami at a restore, or a member's sign-in in its window). Only these
  // may be polled: a kept operator's sign-in is never asked anything in the
  // background, not even whoami, which would renew its idle bound (ADR-012).
  // badgeChecked: those whose release passed the poll's own compatibility
  // check since they were last in force (whoami is asked at every poll).
  // badgeBarred: those the release check refused (not polled again until
  // they are in force once more).
  // badgeEnded: those whose server ended the sign-in at a poll (401): purged,
  // and the rail says Signed out. badgeEpoch counts each profile's
  // activations, so that a poll that began before one applies nothing.
  //
  // The member marker of issue #3041: profiles.json keeps, per profile, the
  // kind of the last sign-in main verified (store.signInKind), so that a
  // member's server is polled from app start, before it is opened. Once main
  // has learned anything of a profile's sign-in this run (roleKnown), the
  // marker read at start no longer counts and members alone decides. Every
  // change goes through markSignIn, which sets both at once, so a marker
  // write that is slow or fails never keeps a credential eligible.
  readonly #members = new Set<string>();
  readonly #roleKnown = new Set<string>();
  // badgeAsMembers: for the profiles whose release the badge poll checked,
  // whether that /healthz said operators sign in as members (issue #3128).
  // Cleared with badgeChecked, so it is asked again with it.
  readonly #badgeAsMembers = new Map<string, boolean>();
  // markerTries: the gate whoami calls this run that settled nothing (no
  // usable answer, or dropped) for a profile eligible only by its marker; at
  // MARKER_GATE_TRIES it waits to be opened.
  readonly #markerTries = new Map<string, number>();
  readonly #badgeChecked = new Set<string>();
  readonly #badgeBarred = new Set<string>();
  readonly #badgeEnded = new Set<string>();
  readonly #badgeEpoch = new Map<string, number>();

  constructor(deps: ProfilesDeps) {
    this.#deps = deps;
    this.#switcher = new Switcher({
      hooks: deps.hooks,
      now: deps.now,
      log: deps.log,
      ...(deps.stepBoundMs === undefined ? {} : { boundMs: deps.stepBoundMs }),
      open: async (spec) => {
        const { profile, generation } = spec;
        const token = await this.#tokenFor(profile, generation);
        // Fix the default when opening the window. A storage check elsewhere
        // in the window must not turn an unchecked sign-in choice on.
        this.#defaultKeep = token !== null || this.#storage.kind === 'protected';
        const activation = await deps.createActivation({
          ...spec,
          token,
          onInvalid: (op) => {
            this.#reportInvalid(op, spec.generation);
          },
          ...(profile === null ? {} : {
            onRevokeAll: (principal: number) => this.#purgeRevoked(profile.id, principal, generation),
          }),
        });
        // A kept or held sign-in skipped because the server did not answer
        // or reported an unsupported release is tried again in this window.
        const paused = profile !== null && this.#verdict?.state === 'unsupported' && this.#mayHaveKept(profile);
        if ((paused || this.#unreachable === generation) && this.#switcher.isCurrent(generation)) this.#startRestoreRetry(activation, generation);
        return activation;
      },
    });
  }

  get switcher(): Switcher {
    return this.#switcher;
  }

  get active(): Activation | null {
    return this.#switcher.current;
  }

  // swept settles when the sweep of #2217 this start began has finished (it
  // never rejects). Nothing waits for it but tests.
  get swept(): Promise<void> {
    return this.#swept;
  }

  // sweep starts the one sweep of this start, in the background (see the head
  // of this file). It never throws and never holds up start.
  #sweep(): void {
    let listed = (): void => undefined;
    this.#listed = new Promise<void>((resolve) => {
      listed = () => {
        resolve();
      };
    });
    this.#swept = this.#runSweep(listed).catch(() => undefined).finally(listed);
  }

  async #runSweep(listed: () => void): Promise<void> {
    const { store, vault } = this.#deps;
    if (store.corrupt) {
      // No entry's server is known: nothing is opened or deleted.
      this.#legacyLog('skipped');
      return;
    }
    const found = await within(vault.findLegacy().catch(() => null), this.#deps.vaultBoundMs ?? VAULT_BOUND_MS);
    if (!found.done || found.value === null) {
      this.#legacyLog('not-listed');
      return;
    }
    if (found.value === 'unsafe-directory') {
      // We cannot tell which entries exist. Warn for profiles with an account
      // binding because they may have a saved sign-in there.
      for (const profile of store.list()) {
        if (profile.principal !== null) this.#refusedDirectory(profile.id);
      }
      return;
    }
    const ends = found.value.map((id) => {
      const end = (async () => {
        try {
          await this.#endLegacy(id);
        } finally {
          this.#sweeping.delete(id);
        }
      })();
      // Set before anything can ask: the end above has not finished yet.
      this.#sweeping.set(id, end);
      return end;
    });
    listed();
    await Promise.all(ends);
  }

  // The longest one entry's end may take: its turn behind earlier work, the
  // health question, the decrypt, the revocation and the delete.
  #legacyBound(): number {
    const vault = this.#deps.vaultBoundMs ?? VAULT_BOUND_MS;
    return 2 * vault + (this.#deps.healthBoundMs ?? HEALTH_BOUND_MS) + (this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
  }

  // endLegacy processes one listed entry, bounded. Everything
  // happens in the profile's vault turn: the health question (bounded, so a
  // server that hangs holds the turn no longer than the health bound), then
  // the revocation or not. The credential exists only inside the use handed
  // to the vault: it goes to revokeStored and nowhere else.
  async #endLegacy(id: string): Promise<void> {
    const profile = this.#deps.store.get(id);
    // Set by decide, in the turn.
    const asked = { answered: false };
    const revokeBound = this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS;
    const decide = async (): Promise<((token: string) => Promise<'ended' | 'unconfirmed' | 'unsent'>) | null> => {
      // No saved server owns it, so there is no one to tell or ask.
      if (profile === undefined) return null;
      const health = await within(
        this.#deps.readSweepHealth(profile.origin).catch((): HealthResult => ({ kind: 'unreachable' })),
        this.#deps.healthBoundMs ?? HEALTH_BOUND_MS,
      );
      asked.answered = health.done && health.value.kind === 'answered';
      if (!asked.answered) return null;
      return async (token) => {
        const r = await within(this.#deps.revokeStored(profile.origin, token), revokeBound);
        return r.done ? r.value : 'unconfirmed';
      };
    };
    const r = await within(this.#deps.vault.endLegacy(id, decide), this.#legacyBound());
    const ended = r.done ? r.value : null;
    if (ended?.kind === 'unsafe-directory') {
      this.#refusedDirectory(id);
      return;
    }
    const exposed = ended?.kind === 'loose-mode';
    let outcome: LegacyOutcome;
    if (ended !== null && ended.kind === 'ended' && ended.opened && ended.used === 'ended') {
      this.#endedLegacy.add(id);
      outcome = ended.removed ? 'ended' : 'ended-not-deleted';
    } else {
      // A copy may still work at the server regardless of local deletion.
      this.#markUnended(id);
      if (ended === null) outcome = 'late';
      else if (ended.kind === 'not-legacy') outcome = 'replaced';
      else if (!ended.removed) outcome = 'not-deleted';
      else if (ended.kind === 'loose-mode') outcome = 'deleted-loose-mode';
      else if (profile === undefined) outcome = 'deleted-no-profile';
      else if (!asked.answered) outcome = 'deleted-unreachable';
      else outcome = ended.opened ? 'deleted-unconfirmed' : 'deleted-unopened';
    }
    this.#legacyLog(outcome, exposed);
  }

  // One fixed line per outcome, from the closed LegacyOutcome vocabulary.
  #legacyLog(outcome: LegacyOutcome, exposed = false): void {
    if (exposed) this.#deps.log(`conch-desktop: a saved sign-in open to group or others: ${outcome}`, { ring: true });
    else this.#deps.log(`conch-desktop: a sign-in saved by an older build (v10): ${outcome}`, { ring: true });
  }

  #refusedDirectory(id: string): void {
    this.#markUnended(id);
    this.#deps.log('conch-desktop: saved sign-in cleanup refused an unsafe vault directory', { ring: true });
  }

  #markUnended(id: string): void {
    if (this.#unended.has(id)) return;
    this.#unended.add(id);
    if (this.#switcher.current?.profileId === id) this.#deps.onNoticeChange?.();
  }

  // start loads the list, starts the sweep of #2217 without waiting for it,
  // asks the vault what storage is, and activates the profile that was active
  // last time (or the server list).
  async start(): Promise<void> {
    const { store } = this.#deps;
    await store.load();
    this.#sweep();
    this.#storage = await this.#classify();
    const last = store.corrupt || store.active === null ? undefined : store.get(store.active);
    await this.#switcher.switchTo(last ?? null, { reason: 'switch' });
  }

  // tokenFor is the credential a profile starts with: main's memory first (a
  // session-only credential of this run), then the vault. If restore fails,
  // the notice says what happened. Check again can retry a skipped read.
  // When the process has no keyring, the notice offers a restart.
  async #tokenFor(profile: Profile | null, generation: number): Promise<string | null> {
    // Whatever was said of the last server is not said of this one.
    this.#activationGeneration = generation;
    this.#declined = null;
    this.#requestedKeep = null;
    this.#setVerdict(null);
    this.#invalid = null;
    this.#unreachable = null;
    // Its badge goes at once and its live client takes over; whatever a poll
    // learned of it is asked again once it is left (issue #2727).
    if (profile !== null) this.#forgetBadge(profile.id);
    this.#deps.onActivated?.(profile?.id ?? null);
    if (profile === null) return null;
    // The server's release first. A server that is not on the allowlist (or
    // did not say) gets no automatic sign-in: its stored credential is not
    // read, not sent to it, and not removed; a credential held in memory is
    // not handed over either.
    const verdict = await this.#compatible(profile);
    if (!this.#switcher.isCurrent(generation)) return null;
    this.#setVerdict(verdict);
    if (!permits(verdict.state)) {
      // A kept sign-in waits if the server is unreachable or unsupported.
      // The unreachable case has its own notice (issue #2724).
      if (verdict.state === 'unreachable') this.#noteUnreachable(profile);
      return null;
    }
    const kept = this.#held.get(profile.id);
    if (kept !== undefined) return kept;
    if (this.#signedOut.has(profile.id)) {
      // Signed out: it starts signed out, without asking the vault anything
      // (a delete that hangs would hold a read behind it). Deleting is tried
      // again in the background.
      void this.#purge(profile.id);
      return null;
    }
    return this.#readSaved(profile, () => this.#switcher.isCurrent(generation));
  }

  // Shared by activation and Check again after the compatibility gate. A
  // retry also fences on the current signed-out identity inside that window.
  async #readSaved(profile: Profile, stillCurrent: () => boolean): Promise<string | null> {
    // The sweep of #2217 began before this activation and its search is local;
    // an entry it is ending is never a sign-in, and is not read here (its turn
    // in the vault may be waiting on the server).
    await within(this.#listed, this.#deps.vaultBoundMs ?? VAULT_BOUND_MS);
    if (!stillCurrent()) return null;
    if (this.#sweeping.has(profile.id)) {
      this.#deps.log('conch-desktop: a saved sign-in is being removed, so it was not used', { ring: true });
      return null;
    }
    const epoch = this.#epochOf(profile.id);
    const read = await within(
      this.#deps.vault.get(profile.id).then((got) => {
        // Whether this run could read the entry: like cleanup below, this
        // belongs to the profile, whatever the activation did meanwhile.
        this.#noteRead(profile.id, got, epoch);
        this.#noteKnown(profile.id, got, epoch);
        // Sealed by an earlier run, opened by this one: the key is the one on
        // the disk (issue #3820). An entry this run wrote proves nothing.
        if (got.kind === 'found' && !this.#writesIssued.has(profile.id)) this.#deps.keyState?.opened();
        // Cleanup can finish after this activation has timed out or moved on.
        // Its outcome still belongs to the profile whose entry was handled.
        if (got.kind === 'legacyRemoved') {
          if (!this.#endedLegacy.has(profile.id)) this.#markUnended(profile.id);
          this.#deps.log('conch-desktop: a sign-in saved by an older build was deleted unread; sign in again', { ring: true });
        } else if (got.kind === 'exposed') {
          this.#markUnended(profile.id);
          this.#legacyLog(got.removed ? 'deleted-loose-mode' : 'not-deleted', true);
        } else if (got.kind === 'unsafe-directory') {
          this.#refusedDirectory(profile.id);
        }
        return got;
      }).catch(() => ({ kind: 'unusable' as const })),
      this.#deps.vaultBoundMs ?? VAULT_BOUND_MS,
    );
    // The identity this was asked for has been left: it gets nothing.
    if (!stillCurrent()) return null;
    if (!read.done) {
      // Still unanswered: not read. An answer that lands later settles it.
      if (this.#epochOf(profile.id) === epoch) this.#unread.add(profile.id);
      this.#storage = { kind: 'temporarilyUnavailable' };
      this.#setNotice('could-not-verify');
      this.#deps.log('conch-desktop: the keyring did not answer in time, so no saved sign-in was read', { ring: true });
      return null;
    }
    const got = read.value;
    switch (got.kind) {
      case 'found':
        this.#storage = { kind: 'protected' };
        return this.#verified(profile, got.secret, stillCurrent);
      case 'absent':
        if (this.#held.get(profile.id) === undefined) this.#noneKept.add(profile.id);
        // A sign-out's notice about a revocation it could not send stays.
        if (this.#notice !== 'revocation-unsent' && this.#notice !== 'revocation-unconfirmed') this.#setNotice(null);
        this.#deps.log('conch-desktop: no saved sign-in for this server', { ring: true });
        return null;
      case 'legacyRemoved':
        if (this.#endedLegacy.has(profile.id)) this.#setNotice('sign-in-again');
        return null;
      case 'exposed':
        return null;
      case 'unsafe-directory':
        this.#storage = { kind: 'sessionOnly', reason: 'unsafe-root' };
        this.#setNotice('could-not-verify');
        return null;
      case 'unusable':
        this.#setNotice('sign-in-again');
        this.#deps.log('conch-desktop: a saved sign-in could not be read; sign in again', { ring: true });
        return null;
      case 'sessionOnly':
        this.#storage = got;
        // On Linux, Electron chooses its safeStorage backend once per
        // process. A fallback to the built-in key leaves the saved sign-in
        // sealed until a new process can use the keyring.
        this.#setNotice(got.reason === 'no-keyring' ? 'restart-for-keyring' : 'could-not-verify');
        this.#deps.log(`conch-desktop: saved sign-ins are not available here (${got.reason})`, { ring: true });
        return null;
      case 'temporarilyUnavailable':
        this.#storage = got;
        this.#setNotice('could-not-verify');
        this.#deps.log('conch-desktop: the keyring did not answer, so no saved sign-in was read', { ring: true });
        return null;
    }
  }

  // noteRead records whether a get reached a profile's entry (#unread). The
  // kinds that leave it sealed (no keyring, no answer, a refused directory)
  // mark it unread, unless a write or delete was issued after the get
  // (epoch is the profile's count when it was issued); any other answer read
  // it, or found nothing there.
  #noteRead(id: string, got: GetResult, epoch: number): void {
    if (got.kind === 'sessionOnly' || got.kind === 'temporarilyUnavailable' || got.kind === 'unsafe-directory') {
      if (this.#epochOf(id) === epoch) this.#unread.add(id);
    } else {
      this.#unread.delete(id);
    }
  }

  // noteKnown records what a read issued at epoch found, while no write or
  // delete has been issued since: the digest of the credential, or null for
  // nothing. Anything else tells nothing about the entry.
  #noteKnown(id: string, got: GetResult, epoch: number): void {
    if (got.kind === 'found') this.#noteHolds(id, digestOf(got.secret), epoch);
    else if (got.kind === 'absent') this.#noteHolds(id, null, epoch);
    if (this.#epochOf(id) !== epoch) return;
    if (got.kind === 'found') this.#knownEntry.set(id, { epoch, digest: digestOf(got.secret) });
    else if (got.kind === 'absent') this.#knownEntry.set(id, { epoch, digest: null });
  }

  // noteHolds records an answer of epoch that the entry holds the credential
  // of digest (null: nothing) for #mayHold (issue #3019). Others are cleared
  // only while no write or delete has been issued since.
  #noteHolds(id: string, digest: string | null, epoch: number): void {
    const marks = this.#mayHold.get(id) ?? new Map<string, { pending: number; stored: boolean }>();
    this.#mayHold.set(id, marks);
    if (digest !== null) {
      const mark = marks.get(digest) ?? { pending: 0, stored: false };
      mark.stored = true;
      marks.set(digest, mark);
    }
    if (this.#epochOf(id) !== epoch) return;
    for (const [other, mark] of marks) {
      if (other === digest) continue;
      mark.stored = false;
      if (mark.pending === 0) marks.delete(other);
    }
  }

  // mayHoldNow says whether a profile's entry may hold a credential: if so, it
  // is kept (issue #3019).
  #mayHoldNow(id: string, token: string): boolean {
    const mark = this.#mayHold.get(id)?.get(digestOf(token));
    return mark !== undefined && (mark.pending > 0 || mark.stored);
  }

  // owe shows a revocation notice on a profile: at once if it is the one in
  // force (and no switch is under way), otherwise the next time it is, while
  // no other notice is up. unsent is never downgraded to unconfirmed.
  #owe(id: string, notice: 'revocation-unsent' | 'revocation-unconfirmed'): void {
    const current = this.#switcher.current;
    if (current?.profileId === id && this.#switcher.isCurrent(this.#activationGeneration)) {
      if (this.#notice !== 'revocation-unsent' || notice === 'revocation-unsent') this.#setNotice(notice);
      return;
    }
    if (this.#deps.store.get(id) === undefined || this.#owed.get(id) === 'revocation-unsent') return;
    this.#owed.set(id, notice);
  }

  #epochOf(id: string): number {
    return this.#vaultEpoch.get(id) ?? 0;
  }

  #bumpEpoch(id: string): void {
    this.#vaultEpoch.set(id, this.#epochOf(id) + 1);
  }

  // dropUnkept deletes the entry of a profile whose sign-in the person did not
  // keep, and keeps the profile from starting from it until it is gone. An
  // entry this run could not read (#unread) is not that sign-in's: when not
  // keeping was only the storage default (declined false), it is left in the
  // vault and the profile is not marked signed out, so the next start with
  // protected storage restores it (issue #2990), and nothing is revoked. An
  // explicit decline, or a profile already signed out whose delete has not
  // landed, deletes it.
  // Whatever is deleted is read once more first (the keyring may answer now)
  // and its credential revoked at its own origin, unless it is the one in
  // force (endSaved, issues #2993 and #2996). On an explicit decline of an
  // entry this run could not read, that is waited for and reported: one that
  // still cannot be read is deleted unsent, and the person is told, on this
  // profile even if another was made active meanwhile (issue #3002).
  // Otherwise it never holds up the sign-in or the choice: an entry that
  // cannot be read again and is not known to hold only this run's own
  // credential is reported unsent when the read answers (issue #3002), and
  // one revoked but not confirmed ended is reported unconfirmed (issue
  // #3096). Resolves true when the entry is gone or was left alone. cause
  // says why (DropCause); only 'decline' is an explicit decline.
  async #dropUnkept(id: string, cause: DropCause): Promise<boolean> {
    const declined = cause === 'decline';
    if (!declined && this.#unread.has(id) && !this.#signedOut.has(id)) {
      this.#deps.log('conch-desktop: a saved sign-in this run could not read was left for the next start', { ring: true });
      return true;
    }
    const unread = this.#unread.has(id) && !this.#signedOut.has(id);
    const profile = this.#deps.store.get(id);
    // Issued before the purge below takes the profile's vault turn, so the
    // read sees the entry.
    const saved = profile === undefined ? null : this.#endSaved(profile, this.#permitFor(profile), []);
    this.#signedOut.add(id);
    const purged = this.#purge(id);
    if (saved === null) return purged;
    const reported = saved.then((end) => this.#reportSaved(end, unread, cause));
    if (!declined || !unread) {
      // Not ended, whatever the cause: the person is told, as for a
      // write-over (issue #3096, as #3033 did for #reportReplaced). owe never
      // downgrades unsent.
      void reported.then((result) => {
        if (result !== 'ended') this.#owe(id, result === 'unsent' ? 'revocation-unsent' : 'revocation-unconfirmed');
      });
      return purged;
    }
    const r = await within(reported, this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
    const result = r.done ? r.value : 'unconfirmed';
    if (result !== 'ended') this.#owe(id, result === 'unsent' ? 'revocation-unsent' : 'revocation-unconfirmed');
    return purged;
  }

  // permitFor: whether a profile's saved credential may be sent to its
  // server (ADR-012's rule). The active profile's server has its verdict
  // already; another profile's is asked /healthz first, after the read and
  // only when there is something to send.
  #permitFor(profile: Profile): boolean | (() => Promise<boolean>) {
    if (this.#switcher.current?.profileId === profile.id) return this.#verdict !== null && permits(this.#verdict.state);
    return () => this.#compatible(profile).then((v) => permits(v.state));
  }

  // endSaved ends, at the server, the credential in a profile's saved entry
  // that is about to be deleted or written over (issue #2993). The read is
  // issued before this returns, so the caller can queue its delete or write
  // right after and the read still sees the entry. The credential goes to
  // revokeStored at the profile's own origin and nowhere else, and is never
  // logged or kept. It is not sent when it is the credential in force, the
  // one held in memory for the profile, or one in skip (the caller ends it
  // itself, or is writing it), nor when permit
  // says no: false decrypts nothing; a function is asked only once there is
  // something to send (a write passes one that waits for it to store).
  // An entry it cannot read (or, under a hold, does not) is 'own' when this
  // run knew, at the epoch the read was issued in, that it held nothing or
  // one of those credentials (by digest, issue #3002); 'sealed' or 'barred'
  // when it may hold another. Bounded throughout.
  #endSaved(profile: Profile, permit: boolean | (() => Promise<boolean>), skip: readonly (string | null)[]): Promise<SavedEnd> {
    const id = profile.id;
    const epoch = this.#epochOf(id);
    const known = this.#knownEntry.get(id);
    const knew = known !== undefined && known.epoch === epoch ? known.digest : undefined;
    // Judged when the read answers, not when it was asked: a sign-in may
    // have been put in force, or held in memory, meanwhile (a keep turned
    // off while its write was on its way holds the credential it wrote).
    const ours = (): (string | null | undefined)[] => [...skip, this.#switcher.current?.token(), this.#held.get(id)];
    const ownOnly = (): boolean => knew === null || (knew !== undefined && ours().some((t) => typeof t === 'string' && digestOf(t) === knew));
    if (permit === false) return Promise.resolve(ownOnly() ? 'own' : 'barred');
    const reading = within(this.#deps.vault.get(id).catch((): GetResult => ({ kind: 'unusable' })), this.#deps.vaultBoundMs ?? VAULT_BOUND_MS);
    return reading.then(async (r): Promise<SavedEnd> => {
      const got: GetResult = r.done ? r.value : { kind: 'unusable' };
      this.#noteKnown(id, got, epoch);
      if (got.kind === 'absent') return 'none';
      if (got.kind !== 'found') return ownOnly() ? 'own' : 'sealed';
      if (ours().includes(got.secret)) return 'none';
      if (typeof permit === 'function' && !(await permit().catch(() => false))) return 'withheld';
      const sent = await within(this.#deps.revokeStored(profile.origin, got.secret).catch(() => 'unsent' as const), this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
      return sent.done ? sent.value : 'unconfirmed';
    });
  }

  // reportSaved turns what endSaved did into a revocation outcome, with
  // fixed log lines (never the credential) for what was not ended. An entry
  // that is still sealed, barred or withheld is 'unsent': an earlier run's sign-in, or
  // one this run read but no longer holds (issue #3002), may be live, and the
  // person is told. unread (this run never read it) only picks the log line.
  // An entry known to hold only what the caller ends ('own') is 'ended',
  // with a log line, so a sign-out of the window's own kept sign-in is not
  // reported unsent for it. when names the cause in the log line (issue
  // #3096): a switch that overtook a Keep write, or a sign-in not kept, is
  // not "keeping was turned off".
  #reportSaved(end: SavedEnd, unread: boolean, when: DropCause | 'sign-out' | 'remove'): 'ended' | 'unconfirmed' | 'unsent' {
    if (end === 'none' || end === 'ended') return 'ended';
    if (end === 'unconfirmed' || end === 'unsent') {
      if (end === 'unsent') this.#deps.log('conch-desktop: a replaced saved sign-in could not be revoked at its server', { ring: true });
      else this.#deps.log('conch-desktop: a replaced saved sign-in was not confirmed ended at its server', { ring: true });
      return end;
    }
    if (end === 'own') {
      this.#deps.log('conch-desktop: a saved sign-in was deleted without being read again', { ring: true });
      return 'ended';
    }
    const why = {
      decline: 'when keeping was turned off,',
      switch: 'when the window was switched before keeping it finished,',
      unkept: 'as the sign-in was not kept,',
      'sign-out': 'at sign-out',
      remove: 'with its profile',
    }[when];
    // Read, then not sent (issue #3109): never "could not be read again".
    if (end === 'withheld') {
      this.#deps.log(`conch-desktop: a saved sign-in was deleted ${why} without telling the server, as its server was not confirmed on the allowlist`, { ring: true });
      return 'unsent';
    }
    if (!unread) {
      this.#deps.log(`conch-desktop: a saved sign-in that could not be read again was deleted ${why} without telling the server`, { ring: true });
      return 'unsent';
    }
    this.#deps.log(`conch-desktop: a saved sign-in this run could not read was deleted ${why} without telling the server`, { ring: true });
    return 'unsent';
  }

  // Whether the profile may have a kept or held sign-in: one held in memory,
  // or a bound account whose saved sign-in main has not seen end this run.
  #mayHaveKept(profile: Profile): boolean {
    if (this.#held.has(profile.id)) return true;
    return profile.principal !== null && !this.#signedOut.has(profile.id) && !this.#noneKept.has(profile.id);
  }

  // noteUnreachable: /healthz did not answer for a profile that may have a
  // kept sign-in. Nothing is read or sent; the notice says the sign-in is
  // kept, and the background restore asks again.
  #noteUnreachable(profile: Profile): void {
    if (!this.#mayHaveKept(profile)) return;
    this.#unreachable = this.#activationGeneration;
    this.#setNotice('server-unreachable');
    this.#deps.log('conch-desktop: the server did not answer, so a kept sign-in waits for it', { ring: true });
  }

  // startRestoreRetry tries the skipped restore again in the background,
  // in the window it was skipped for (issue #2724): after 5 s, 15 s, 30 s,
  // then every 60 s, each try with the usual health and whoami bounds. An
  // unsupported release is polled every 60 s. It stops when the restore
  // lands, when a definitive result ends the attempt (a refused or ended
  // sign-in, nothing saved), and on a switch, sign-out, removal or quit. A
  // try that finishes after the window was left applies nothing: the
  // generation fence and the restore target's own fence both hold.
  #startRestoreRetry(activation: Activation, generation: number): void {
    this.#stopRestoreRetry();
    const run = { activation, generation, attempt: 0, timer: null as ReturnType<typeof setTimeout> | null };
    this.#retrying = run;
    const delays = this.#deps.restoreBackoffMs ?? RESTORE_BACKOFF_MS;
    const schedule = (): void => {
      if (this.#retrying !== run) return;
      const step = this.#verdict?.state === 'unsupported' ? delays.length - 1 : Math.min(run.attempt, delays.length - 1);
      const ms = delays[step] ?? 60_000;
      run.attempt++;
      run.timer = setTimeout(() => {
        run.timer = null;
        void this.#restoreAgain(activation, generation).then((again) => {
          if (this.#retrying !== run) return;
          if (again) {
            schedule();
            return;
          }
          this.#retrying = null;
          this.#retryEnded(activation);
        }, () => {
          if (this.#retrying !== run) return;
          this.#retrying = null;
          this.#retryEnded(activation);
        });
      }, ms);
      run.timer.unref();
    };
    schedule();
  }

  #stopRestoreRetry(): void {
    const run = this.#retrying;
    this.#retrying = null;
    if (run?.timer != null) clearTimeout(run.timer);
  }

  // One background try. true: the sign-in is still waiting for the server
  // to answer with a supported version or to confirm the credential.
  //
  // Silence and unsupported releases keep it going. A try that applied
  // nothing because the window's document was between loads (a restore with
  // no credential reloads it) is inconclusive too.
  async #restoreAgain(activation: Activation, generation: number): Promise<boolean> {
    if (!this.#stillWaiting(activation, generation)) return false;
    // A Check again is running: it does this try; ask again later.
    if (this.#restoring === activation) return true;
    const restore = activation.beginRestore?.() ?? null;
    // Signed in meanwhile, or the window is gone.
    if (restore === null) return false;
    // The document is reloading: try at the next step.
    if (!restore.stillSignedOut()) return true;
    await this.#retryRestore(activation, generation, restore);
    return this.#stillWaiting(activation, generation);
  }

  // Whether the window is still the one in force, still signed out, and its
  // sign-in is still waiting on the server.
  #stillWaiting(activation: Activation, generation: number): boolean {
    return this.#switcher.current === activation && this.#switcher.isCurrent(generation) && activation.token() === null
      && (this.#notice === 'server-unreachable' || this.#verdict?.state === 'unsupported');
  }

  // The background restore ended without a definite answer about the server
  // (the window was signed in or destroyed): the notice stops promising it.
  #retryEnded(activation: Activation): void {
    if (this.#switcher.current === activation && this.#notice === 'server-unreachable') this.#setNotice(null);
  }

  // Whether a background restore is waiting or running (tests).
  get restoreRetrying(): boolean {
    return this.#retrying !== null;
  }

  async #compatible(profile: Profile): Promise<Verdict> {
    const asked = await within(
      this.#deps.readHealth(profile.origin).catch((): HealthResult => ({ kind: 'unreachable' })),
      this.#deps.healthBoundMs ?? HEALTH_BOUND_MS,
    );
    return judge(this.#deps.compat, asked.done ? asked.value : { kind: 'unreachable' });
  }

  // reportInvalid records the first answer of a required family that was not
  // the document this app was built for, from the activation now current.
  #reportInvalid(op: OperationId, generation: number): void {
    const family = REQUIRED_FAMILIES[op];
    if (family === undefined || this.#invalid !== null || !this.#switcher.isCurrent(generation)) return;
    this.#invalid = family;
    this.#deps.log(`conch-desktop: a ${family} answer was not what this app version understands`);
  }

  // signInPermitted: whether a sign-in may happen in the active window, which
  // is only when its server is on the allowlist (or the flag lets it through).
  signInPermitted(): boolean {
    return this.#verdict !== null && permits(this.#verdict.state);
  }

  // operatorsAsMembers: whether the active window's server said, at its
  // latest /healthz, that operators sign in and stay signed in as members do
  // (issue #3128). False with no answer and from a server older than the
  // field: today's operator rules then apply.
  operatorsAsMembers(): boolean {
    return this.#verdict?.operatorsAsMembers === true;
  }

  // classed is the account main treats a sign-in as (issue #3128; the web's
  // asMemberSession, issue #3161): an operator's credential is a member's
  // (lasting, no operator mark), kept, restored and polled exactly as a
  // member's is, only when both hold: it has a member's sign-in's shape
  // (memberShaped, which a sign-in step other than the operator's own
  // password sign-in never carries) and the server's /healthz said
  // operators_as_members. Either missing, an unreachable /healthz included,
  // the account is unchanged and today's operator rules apply. A kept
  // operator sign-in, made under the old rules before an upgrade, has an idle
  // bound, so it stays what it is and restores until it expires.
  #classed(account: Account, asMembers: boolean): Account {
    if (!asMembers || account.guest || account.operator === undefined || account.memberShaped !== true) return account;
    return { id: account.id, name: account.name, lasting: true, guest: false };
  }

  // operatorsAsMembersNow asks the active window's server /healthz again, at
  // an operator's own password sign-in (issue #3128): what it says now, with
  // the window's verdict, decides whether the sign-in may reach the keyring.
  // No answer, an answer without the field or a window left meanwhile is no.
  async operatorsAsMembersNow(): Promise<boolean> {
    const current = this.#switcher.current;
    const id = current?.profileId;
    if (current === null || id == null) return false;
    const profile = this.#deps.store.get(id);
    if (profile === undefined) return false;
    const asked = await within(
      this.#deps.readHealth(profile.origin).catch((): HealthResult => ({ kind: 'unreachable' })),
      this.#deps.healthBoundMs ?? HEALTH_BOUND_MS,
    );
    if (this.#switcher.current !== current || !asked.done) return false;
    return judge(this.#deps.compat, asked.value).operatorsAsMembers;
  }

  async operatorKeepAvailable(): Promise<boolean> {
    const current = this.#switcher.current;
    if (current?.profileId == null || this.#storage.kind !== 'protected') return false;
    const storage = await this.#classify();
    if (this.#switcher.current !== current) return false;
    this.#storage = storage;
    return storage.kind === 'protected';
  }

  #compatView(): CompatView {
    return {
      state: this.#verdict?.state ?? 'none',
      server: this.#verdict?.server ?? null,
      desktop: this.#deps.desktopVersion,
      override: this.#deps.compat.override,
      invalid: this.#invalid,
    };
  }

  // verified checks, before any window holds a stored credential, that the
  // server still says it is the account the profile is bound to and that it is
  // a member's or an operator's kept credential. Anything else is refused and
  // forgotten; a sign-in as another account is also revoked. A server that
  // cannot be asked is not trusted with it: it is not adopted, and not deleted.
  async #verified(profile: Profile, token: string, stillCurrent: () => boolean): Promise<string | null> {
    const checked = await within(this.#deps.verifyStored(profile.origin, token), this.#deps.verifyBoundMs ?? VERIFY_BOUND_MS);
    if (!stillCurrent()) return null;
    if (!checked.done || checked.value.kind === 'unreachable') {
      // Not used, not deleted: the server is asked again in the background
      // while this profile stays active (issue #2724).
      this.#unreachable = this.#activationGeneration;
      this.#setNotice('server-unreachable');
      this.#deps.log('conch-desktop: a saved sign-in could not be checked with the server, so it was not used yet', { ring: true });
      return null;
    }
    // The window's own verdict: every caller asked /healthz for this
    // activation before the vault was read.
    const account = checked.value.kind === 'account' ? this.#classed(checked.value.account, this.operatorsAsMembers()) : null;
    const bound = profile.principal;
    const matches = bound !== null && account?.id === bound.id;
    if (account === null) {
      // Signed out elsewhere, revoked or expired: the server's answer is the
      // last word, and the person is told so in plain words.
      this.#setNotice('sign-in-ended');
      this.#deps.log('conch-desktop: the server ended a saved sign-in; it was deleted', { ring: true });
      void this.#markSignIn(profile.id, null);
      this.#noneKept.add(profile.id);
      this.#signedOut.add(profile.id);
      void this.#purge(profile.id);
      return null;
    }
    if (matches && account.operator !== undefined && account.operator !== 'kept') {
      // A promoted member's bearer can still work at the server. End it
      // before treating this profile as signed out.
      void this.#markSignIn(profile.id, 'operator');
      this.#noneKept.add(profile.id);
      this.#signedOut.add(profile.id);
      void this.#purge(profile.id);
      const revoked = await within(this.#deps.revokeStored(profile.origin, token), this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
      if (stillCurrent()) {
        this.#setNotice(!revoked.done || revoked.value === 'unconfirmed' ? 'revocation-unconfirmed'
          : revoked.value === 'unsent' ? 'revocation-unsent' : 'sign-in-ended');
      }
      return null;
    }
    if (matches && !account.guest && (account.lasting || account.operator === 'kept')) {
      void this.#markSignIn(profile.id, account.lasting ? 'member' : 'operator');
      // A revocation notice stays, as on an empty read.
      if (this.#notice !== 'revocation-unsent' && this.#notice !== 'revocation-unconfirmed') this.#setNotice(null);
      this.#deps.log('conch-desktop: a saved sign-in was restored', { ring: true });
      // An earlier run made it: quit never revokes it (issue #3033). One a
      // sign-in of this run minted stays this run's.
      const digest = digestOf(token);
      if (!this.#minted.has(digest)) this.#notMinted.add(digest);
      return token;
    }
    this.#deps.log('conch-desktop: a stored sign-in did not match the account it is bound to; refused', { ring: true });
    this.#deps.log(`conch-desktop: the stored sign-in of profile ${profile.id} is not the account it is bound to; refused`);
    this.#setNotice('account-mismatch');
    void this.#markSignIn(profile.id, null);
    this.#noneKept.add(profile.id);
    this.#signedOut.add(profile.id);
    void within(this.#deps.revokeStored(profile.origin, token), this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
    void this.#purge(profile.id);
    return null;
  }

  async #classify(): Promise<Classification> {
    const r = await within(this.#deps.vault.classify(), this.#deps.vaultBoundMs ?? VAULT_BOUND_MS);
    return r.done ? r.value : { kind: 'temporarilyUnavailable' };
  }

  // purge deletes a profile's vault entry, bounded. It is the only thing that
  // takes a profile off the signed-out list.
  async #purge(id: string): Promise<boolean> {
    this.#bumpEpoch(id);
    const epoch = this.#epochOf(id);
    const r = await within(this.#deps.vault.remove(id), this.#deps.vaultBoundMs ?? VAULT_BOUND_MS);
    if (r.done && r.value.kind === 'removed') {
      if (this.#epochOf(id) === epoch) this.#knownEntry.set(id, { epoch, digest: null });
      this.#noteHolds(id, null, epoch);
      this.#signedOut.delete(id);
      this.#unread.delete(id);
      this.#vaultMarks++;
      this.#inVault.set(id, false);
      return true;
    }
    this.#deps.log('conch-desktop: could not delete a profile vault entry', { ring: true });
    this.#deps.log(`conch-desktop: could not delete the vault entry of profile ${id}`);
    return false;
  }

  // Revoke-all also serves operator actions on other accounts. Remove the
  // local copies only when the active profile's account was revoked. The
  // server has then confirmed that every sign-in of that account is over,
  // the one a revocation notice is about included (the profile is bound to
  // that account): the notice, shown or owed, goes (issue #3033).
  async #purgeRevoked(id: string, principal: number, generation: number): Promise<void> {
    if (!this.#switcher.isCurrent(generation) || this.#deps.store.get(id)?.principal?.id !== principal) return;
    this.#owed.delete(id);
    if (this.#notice === 'revocation-unsent' || this.#notice === 'revocation-unconfirmed') this.#setNotice(null);
    void this.#markSignIn(id, null);
    this.#held.delete(id);
    this.#unkept.delete(id);
    this.#noneKept.add(id);
    this.#signedOut.add(id);
    await this.#purge(id);
  }

  #profileView(p: Profile, active: string | null): ProfileView {
    // An inactive server's badge (issue #2727): exactly { unread, decisions },
    // made here afresh, so nothing else a poll saw can ride along. The one in
    // force has none: its own client shows its counts.
    const counts = p.id === active ? null : (this.#deps.badgeOf?.(p.id)?.counts ?? null);
    return {
      id: p.id,
      label: p.label,
      host: new URL(p.origin).host,
      origin: p.origin,
      account: p.principal === null ? null : p.principal.name,
      active: p.id === active,
      signIn: this.#signInOf(p.id, active),
      ...(counts === null ? {} : { badges: { unread: counts.unread, decisions: Math.max(0, Math.trunc(counts.decisions)) } }),
    };
  }

  // signInOf is the rail's word for a profile's sign-in (issue #2725), from
  // what main already holds and the last vault.has answer: nothing is read,
  // decrypted or asked here. The compatibility verdict and an unanswered
  // server are known only for the window in force, so only the active
  // profile can be paused or unreachable. A held sign-in is this run's, even
  // with an entry in the vault (a keep that has not landed); an entry the
  // person signed out of, or one the sweep of #2217 is ending, is not kept.
  #signInOf(id: string, active: string | null): ProfileSignIn {
    const current = id === active ? this.#switcher.current : null;
    if (current !== null) {
      if (this.#verdict?.state === 'unsupported') return 'paused';
      if (this.#verdict?.state === 'unreachable') return 'unreachable';
      if (current.token() === null && this.#unreachable !== null && this.#unreachable === this.#activationGeneration) return 'unreachable';
      if (this.windowOnlyOperator()) return 'window-only';
    } else if (id !== active) {
      // What the badge poll found of a server not in force (issue #2727).
      if (this.#badgeEnded.has(id)) return 'ended';
      if (this.#deps.badgeOf?.(id)?.unreachable === true) return 'unreachable';
    }
    if (this.#held.has(id)) return 'this-run';
    if (this.#isSaved(id)) {
      if (!this.#settling.has(id)) return 'kept';
      return this.#keyLate ? 'this-run' : 'saving';
    }
    if (current !== null && current.token() !== null) return 'window-only';
    return 'signed-out';
  }

  // isSaved says that the vault has an entry for the profile, and that it is
  // not one signed out of or being ended.
  #isSaved(id: string): boolean {
    return this.#inVault.get(id) === true && !this.#signedOut.has(id) && !this.#sweeping.has(id) && !this.#unended.has(id);
  }

  // checkedView is view() after asking the vault, for each saved profile,
  // whether it has an entry a read could open (vault.has: the same path checks
  // as a read, and never a decrypt). The rail polls it (the profiles call).
  // One check at a time: a poll that comes while one runs waits for it. Each
  // answer is bounded; one that does not come in time leaves the last answer.
  // An entry the sweep of #2217 is ending is not asked about.
  async checkedView(): Promise<ProfilesView> {
    if (this.#checking === null) {
      const run: Promise<void> = this.#checkVault().finally(() => {
        if (this.#checking === run) this.#checking = null;
      });
      this.#checking = run;
    }
    await this.#checking;
    return this.view();
  }

  async #checkVault(): Promise<void> {
    const { store, vault } = this.#deps;
    if (store.corrupt) return;
    const bound = this.#deps.vaultBoundMs ?? VAULT_BOUND_MS;
    // A key that came after the wait for it ended (issue #3820).
    if (this.#keyLate && this.#deps.keyState !== undefined) {
      const key = await within(this.#deps.keyState.check(), bound);
      if (key.done && key.value) this.#settled(true);
    }
    // A put or purge that lands meanwhile knows better than a read that may
    // have come before it: its answer stands.
    const marks = this.#vaultMarks;
    await Promise.all(
      store.list().map(async ({ id }) => {
        if (this.#sweeping.has(id)) return;
        const r = await within(vault.has(id), bound);
        if (r.done && this.#vaultMarks === marks && store.get(id) !== undefined) this.#inVault.set(id, r.value);
      }),
    );
  }

  // badgeTargets is every profile the badge poll may ask about now (issue
  // #2727): not the one in force, bound to an account, with a member's
  // sign-in main has seen this run (kept in the vault or held for this run)
  // or, while this run has learned nothing of it, one profiles.json marks a
  // member's from an earlier run (issue #3041; its first poll still asks
  // whoami before any read), not signed out, not ended by a poll, not
  // refused by the poll's check, and not an entry the sweep of #2217 is
  // ending or could not confirm ended.
  // Operators, guests and window-only sign-ins are never members here.
  // Nothing is read or asked to answer it.
  badgeTargets(): readonly string[] {
    const { store } = this.#deps;
    if (store.corrupt || this.#deps.readCounts === undefined) return [];
    return store.list().filter((p) => this.#badgeEligible(p.id)).map((p) => p.id);
  }

  #badgeEligible(id: string): boolean {
    const profile = this.#deps.store.get(id);
    if (profile === undefined || profile.principal === null) return false;
    if (this.#switcher.current?.profileId === id) return false;
    const member = this.#members.has(id) ||
      (!this.#roleKnown.has(id) && profile.signInKind === 'member' && (this.#markerTries.get(id) ?? 0) < MARKER_GATE_TRIES);
    if (!member || this.#signedOut.has(id) || this.#noneKept.has(id)) return false;
    if (this.#badgeBarred.has(id) || this.#badgeEnded.has(id) || this.#sweeping.has(id) || this.#unended.has(id)) return false;
    return this.#held.has(id) || this.#inVault.get(id) !== false;
  }

  // markSignIn records what main has verified of a profile's sign-in this
  // run (issue #3041): a member's (the badge poll may use it, from this run
  // and from the next start), an operator's, or nothing known (a sign-in
  // ended). The set in memory changes at once; the marker in profiles.json
  // is written in the store's turn, and a failed write is logged and costs
  // only a badge at the next start: a marker that says member still goes
  // through the poll's whoami gate.
  #markSignIn(id: string, kind: SignInKind | null): Promise<void> {
    this.#roleKnown.add(id);
    if (kind === 'member') this.#members.add(id);
    else this.#members.delete(id);
    return this.#deps.store.setSignInKind(id, kind).then(
      () => undefined,
      () => {
        this.#deps.log('conch-desktop: could not record the kind of a saved sign-in', { ring: true });
      },
    );
  }

  // forgetBadge drops what the badge poll learned of a profile: it becomes
  // the one in force, or is removed. A poll still out applies nothing.
  #forgetBadge(id: string): void {
    this.#badgeChecked.delete(id);
    this.#badgeAsMembers.delete(id);
    this.#badgeBarred.delete(id);
    this.#badgeEnded.delete(id);
    this.#badgeEpoch.set(id, (this.#badgeEpoch.get(id) ?? 0) + 1);
  }

  // badgePoll is one poll of an inactive profile (issue #2727). Before its
  // first poll since it was last in force, the profile passes the same
  // release gate as an activation (/healthz, with no credential, the
  // allowlist of #946). Before every poll, whoami is asked with the stored
  // credential, which must be a member's (not a guest's or an operator's) of
  // the account the profile is bound to: a member promoted to operator
  // keeps their sessions at the server (#3040's review), so "never an
  // operator" is checked per poll, not once. The credential is the one held
  // for this run, or the vault's, read in the profile's turn; it goes to
  // verifyStored and readCounts at the profile's own origin and nowhere
  // else, and is never kept, logged or put in a view. A 401 (from whoami or
  // the reads) is the server ending the sign-in, as sign-in-ended at a
  // restore: the entry is purged and the profile is signed out. A poll that
  // a switch to the profile overtook applies nothing, and so does one whose
  // signal was aborted (the setting turned off, the poller stopped): it
  // stops before the vault read, before whoami and before the reads, the
  // reads themselves are aborted, and a 401 that lands after purges nothing.
  async badgePoll(id: string, signal?: AbortSignal): Promise<BadgePoll> {
    const read = this.#deps.readCounts;
    const profile = this.#deps.store.get(id);
    if (read === undefined || profile === undefined || profile.principal === null || signal?.aborted === true || !this.#badgeEligible(id)) return { kind: 'ineligible' };
    const viewer = profile.principal.id;
    const epoch = this.#badgeEpoch.get(id) ?? 0;
    const still = (): boolean => signal?.aborted !== true && (this.#badgeEpoch.get(id) ?? 0) === epoch && this.#badgeEligible(id);
    const checked = this.#badgeChecked.has(id);
    if (!checked) {
      const verdict = await this.#compatible(profile);
      if (!still()) return { kind: 'ineligible' };
      if (verdict.state === 'unreachable') return { kind: 'unreachable' };
      if (!permits(verdict.state)) {
        this.#badgeBarred.add(id);
        return { kind: 'ineligible' };
      }
      this.#badgeAsMembers.set(id, verdict.operatorsAsMembers);
    }
    const asMembers = this.#badgeAsMembers.get(id) === true;
    const token = await this.#badgeToken(profile, still);
    if (token === null || !still()) return { kind: 'ineligible' };
    // Whether only the marker from an earlier run makes this a target: such
    // a profile gets at most MARKER_GATE_TRIES whoami calls a run that settle
    // nothing (#3077's review), since an unanswered one can still renew a
    // credential at the server.
    const byMarker = !this.#members.has(id);
    const unsettled = (): void => {
      if (byMarker && !this.#members.has(id)) this.#markerTries.set(id, (this.#markerTries.get(id) ?? 0) + 1);
    };
    const who = await within(this.#deps.verifyStored(profile.origin, token), this.#deps.verifyBoundMs ?? VERIFY_BOUND_MS);
    const notMember = (a: Account): boolean => a.id !== viewer || a.guest || !a.lasting || a.operator !== undefined;
    const flip = (a: Account): BadgePoll => {
      // Not a member's sign-in of this account (any more): never polled.
      // What it is, is for its next activation to settle. The marker flips
      // at once (issue #3041): an operator's when whoami says this account
      // is one now, unknown otherwise.
      void this.#markSignIn(id, a.id === viewer && a.operator !== undefined ? 'operator' : null);
      this.#deps.log('conch-desktop: a saved sign-in is not a member\'s, so its server is not checked for new messages', { ring: true });
      return { kind: 'ineligible' };
    };
    if (!still()) {
      // A non-member's answer can only take eligibility away, so it is
      // recorded even when the poll was aborted meanwhile (#3077's review),
      // unless the profile has been put in force since: its activation
      // settles it then.
      const answered = who.done && who.value.kind === 'account' ? this.#classed(who.value.account, asMembers) : null;
      if (answered !== null && notMember(answered) && (this.#badgeEpoch.get(id) ?? 0) === epoch && this.#deps.store.get(id) !== undefined) flip(answered);
      else unsettled();
      return { kind: 'ineligible' };
    }
    if (!who.done || who.value.kind === 'unreachable') {
      unsettled();
      return { kind: 'unreachable' };
    }
    if (who.value.kind === 'rejected') return this.#badgeSignInEnded(id);
    const account = this.#classed(who.value.account, asMembers);
    if (notMember(account)) return flip(account);
    // A member's, of this account, at this profile's own origin: what the
    // marker records (issue #3041), and from now on known this run.
    void this.#markSignIn(id, 'member');
    this.#badgeChecked.add(id);
    if (!still()) return { kind: 'ineligible' };
    const answer = await read(profile.origin, token, viewer, signal).catch((): CountsAnswer => ({ kind: 'unreachable' }));
    if (!still()) return { kind: 'ineligible' };
    if (answer.kind === 'unauthorized') return this.#badgeSignInEnded(id);
    if (answer.kind === 'unreachable') return { kind: 'unreachable' };
    return { kind: 'counts', counts: { unread: answer.counts.unread, decisions: answer.counts.decisions } };
  }

  // The credential a poll may use: the one held for this run, else the
  // vault's, bounded, in the profile's turn (never an entry the sweep of
  // #2217 is ending). Anything but a found entry is null: nothing is polled.
  async #badgeToken(profile: Profile, still: () => boolean): Promise<string | null> {
    const held = this.#held.get(profile.id);
    if (held !== undefined) return held;
    await within(this.#listed, this.#deps.vaultBoundMs ?? VAULT_BOUND_MS);
    if (!still() || this.#sweeping.has(profile.id)) return null;
    const epoch = this.#epochOf(profile.id);
    const got = await within(this.#deps.vault.get(profile.id).catch((): GetResult => ({ kind: 'unusable' })), this.#deps.vaultBoundMs ?? VAULT_BOUND_MS);
    if (!got.done) return null;
    this.#noteRead(profile.id, got.value, epoch);
    if (got.value.kind === 'absent') {
      this.#vaultMarks++;
      this.#inVault.set(profile.id, false);
    }
    return got.value.kind === 'found' ? got.value.secret : null;
  }

  // The server no longer accepts the sign-in a poll used: as sign-in-ended
  // at a restore, it is forgotten and its entry deleted, the profile is
  // signed out and the rail says so. Nothing is shown in the window in force,
  // which is another server's.
  #badgeSignInEnded(id: string): BadgePoll {
    this.#deps.log('conch-desktop: the server ended a saved sign-in of a server not in force; it was deleted', { ring: true });
    this.#held.delete(id);
    this.#unkept.delete(id);
    void this.#markSignIn(id, null);
    this.#badgeChecked.delete(id);
    this.#badgeAsMembers.delete(id);
    this.#badgeEnded.add(id);
    this.#noneKept.add(id);
    this.#signedOut.add(id);
    void this.#purge(id);
    return { kind: 'ended' };
  }

  // findByOrigin is every saved profile for a canonical origin, in list order:
  // there can be several (another account on the same server is another
  // entry). Display metadata only; the invite router (../invites.ts) offers
  // them by name and account.
  findByOrigin(origin: string): readonly ProfileView[] {
    const active = this.#switcher.current?.profileId ?? null;
    return this.#deps.store
      .list()
      .filter((p) => p.origin === origin)
      .map((p) => this.#profileView(p, active));
  }

  // Whether the window in force is one whose sign-in is not to be kept: the
  // person turned the choice off in it, or earlier for its profile this run.
  #declinedNow(): boolean {
    const current = this.#switcher.current;
    if (current === null) return false;
    return this.#declined === current || (current.profileId !== null && this.#unkept.has(current.profileId));
  }

  #keepsSignIn(): boolean {
    const current = this.#switcher.current;
    return !this.#declinedNow() && (this.#defaultKeep || (current !== null && this.#requestedKeep === current));
  }

  #setVerdict(verdict: Verdict | null): void {
    const before = this.#verdict;
    this.#verdict = verdict;
    if (before?.state !== verdict?.state || before?.server !== verdict?.server || before?.operatorsAsMembers !== verdict?.operatorsAsMembers) this.#deps.onCompatChange?.();
  }

  #setNotice(notice: ProfileNotice | null): void {
    if (this.#notice === notice) return;
    this.#notice = notice;
    this.#deps.onNoticeChange?.();
  }

  #noticeFor(active: string | null): ProfileNotice | null {
    // The sweep's notice follows its own profile. If a timed-out read later
    // reports an exposed or legacy credential, show that specific outcome.
    if (active !== null && this.#unended.has(active) && (this.#notice === null || this.#notice === 'could-not-verify' || this.#notice === 'server-unreachable')) {
      return 'legacy-not-ended';
    }
    const owed = active === null ? undefined : this.#owed.get(active);
    if (owed !== undefined && this.#notice === null) return owed;
    return this.#notice;
  }

  // A short, fixed status for the tray menu. The window has the full notice.
  traySignInStatus(): string | null {
    const active = this.#switcher.current?.profileId ?? null;
    if (active === null) return null;
    if (this.#verdict?.state === 'unsupported') return 'Sign-in paused for this server version';
    if (this.#verdict?.state === 'unreachable') return 'Sign-in paused while the server is unreachable';
    switch (this.#noticeFor(active)) {
      case 'not-kept':
        return 'Sign-in could not be saved';
      case 'sign-in-again':
      case 'could-not-verify':
      case 'restart-for-keyring':
      case 'account-mismatch':
        return 'Saved sign-in could not be restored';
      case 'server-unreachable':
        return 'Server unreachable; sign-in kept';
      case 'sign-in-ended':
        return 'Saved sign-in ended';
      case 'legacy-not-ended':
        return 'Saved sign-in may still be active';
      default:
        return null;
    }
  }

  view(): ProfilesView {
    const { store, platform } = this.#deps;
    const active = this.#switcher.current?.profileId ?? null;
    return {
      profiles: store.list().map((p) => this.#profileView(p, active)),
      active,
      storage: storageOf(this.#storage),
      keep: this.#keepsSignIn(),
      declined: this.#declinedNow(),
      keepHelp: keepHelpFor(platform),
      operatorsAsMembers: this.operatorsAsMembers(),
      recovery: store.corrupt,
      notice: this.#noticeFor(active),
      compat: this.#compatView(),
      platform,
      // Only while that profile is still saved (issue #3444).
      ...(this.#unremoved !== null && store.get(this.#unremoved) !== undefined ? { unremoved: this.#unremoved } : {}),
    };
  }

  // The choice for the Linux screen share's sound, of the profile in force
  // (issue #1854): public, kept with the profile, the default when never set.
  // None when no profile is active: no choice is ever read from the page.
  shareSoundChoice(): ShareSoundChoice | null {
    const id = this.#switcher.current?.profileId ?? null;
    return id === null ? null : this.#deps.store.shareSound(id);
  }

  // The key of the application the profile in force last chose for a share's
  // sound (#2557), or null.
  shareSoundApp(): string | null {
    const id = this.#switcher.current?.profileId ?? null;
    return id === null ? null : this.#deps.store.shareSoundApp(id);
  }

  // Keeps that key for the profile in force, after the person's choice, as
  // setShareSoundChoice keeps a choice: a switch or sign-out that overtook it
  // writes nothing (false).
  async setShareSoundApp(key: string): Promise<boolean> {
    const activation = this.#switcher.current;
    const id = activation?.profileId ?? null;
    const generation = this.#switcher.generation;
    if (id === null) return false;
    try {
      return await this.#deps.store.setShareSoundApp(id, key, () => this.#switcher.current === activation && this.#switcher.generation === generation);
    } catch {
      this.#deps.log('conch-desktop: could not keep a profile share sound app', { ring: true });
      return false;
    }
  }

  // Forgets that key for the profile in force, after the person chose all
  // apps again (#3184); a switch or sign-out that overtook it writes nothing.
  async clearShareSoundApp(): Promise<boolean> {
    const activation = this.#switcher.current;
    const id = activation?.profileId ?? null;
    const generation = this.#switcher.generation;
    if (id === null) return false;
    try {
      return await this.#deps.store.clearShareSoundApp(id, () => this.#switcher.current === activation && this.#switcher.generation === generation);
    } catch {
      this.#deps.log('conch-desktop: could not clear a profile share sound app', { ring: true });
      return false;
    }
  }

  // Keeps a choice for the profile in force, after the person's act (the IPC
  // layer has checked the act). The profile and the switch generation are
  // those of this call, and are asked again when the write's turn comes: a
  // switch or sign-out that overtook it writes nothing and says false. A
  // choice the profile already has is true and writes nothing.
  async setShareSoundChoice(choice: ShareSoundChoice): Promise<boolean> {
    const activation = this.#switcher.current;
    const id = activation?.profileId ?? null;
    const generation = this.#switcher.generation;
    if (id === null) return false;
    try {
      return await this.#deps.store.setShareSound(id, choice, () => this.#switcher.current === activation && this.#switcher.generation === generation);
    } catch {
      this.#deps.log('conch-desktop: could not keep a profile share sound choice', { ring: true });
      this.#deps.log(`conch-desktop: could not keep the share sound choice of profile ${id}`);
      return false;
    }
  }

  async add(address: string): Promise<ProfileAddResult> {
    const { store } = this.#deps;
    if (store.corrupt) return { ok: false, refusal: 'unsupported' };
    if (store.list().length >= MAX_PROFILES) return { ok: false, refusal: 'full' };
    const parsed = parseServerAddress(address);
    if (!parsed.ok) return { ok: false, refusal: parsed.refusal };
    const probed = await this.#deps.probe(parsed.origin);
    if (probed === 'certificate') return { ok: false, refusal: 'certificate' };
    if (probed === 'not-conch') return { ok: false, refusal: 'not-conch' };
    if (probed === 'unreachable') return { ok: false, refusal: 'unreachable' };
    const profile = await store.add(parsed.origin).catch(() => null);
    return profile === null ? { ok: false, refusal: 'unsupported' } : { ok: true, id: profile.id };
  }

  async rename(id: string, label: string): Promise<boolean> {
    return this.#deps.store.rename(id, label).catch(() => false);
  }

  // remove deletes the profile: its credential is revoked at the server first
  // (best effort, bounded), the sign-in is ended if it is the active one, then
  // the vault entry goes (a failure there keeps the profile, so that it can be
  // tried again), then the profile and its directory. The profile's server is
  // asked /healthz once, before anything is sent to it through revokeStored:
  // neither the credential held in memory nor the saved one goes to a server
  // off the allowlist (ADR-012's rule, issue #3012). That holds for the
  // active profile too (issue #3055): the window's last verdict may be stale,
  // or forgotten by a switch, so it is not taken as the answer. Only the
  // window's own sign-out, of the session it holds, goes without asking; the
  // hold governs that. What happened is one fixed log line, never "ended"
  // when nothing was sent, and never better than a revocation notice the
  // profile still owed, which goes with it (issue #3109). A send whose
  // allowlisted answer comes after that line still goes, with a second line
  // (issue #3114).
  //
  // While it runs, a switch to the profile is refused (issue #3081), and a
  // sign-out of it opens the server list. A switch to it, or a sign-out of
  // it, that was already under way is waited for first, so that the window it
  // opened is the active profile's this ends: its credential went through
  // that window's own compatibility check, and the saved one is read and
  // gated as above (issue #3109 for the sign-out).
  //
  // A remove() that keeps the profile is remembered for the server list's
  // line (unremoved in the view), and either way the window is told that the
  // profiles changed (onProfilesChange) once it ends (issue #3444).
  async remove(id: string): Promise<boolean> {
    const profile = this.#deps.store.get(id);
    if (profile === undefined) return false;
    this.#unremoved = null;
    this.#removing.set(id, (this.#removing.get(id) ?? 0) + 1);
    let removed = false;
    try {
      const arriving = this.#arriving.get(id);
      if (arriving !== undefined) await arriving.catch(() => undefined);
      removed = await this.#remove(id, profile);
      return removed;
    } finally {
      const left = (this.#removing.get(id) ?? 1) - 1;
      if (left > 0) this.#removing.set(id, left);
      else this.#removing.delete(id);
      if (!removed && this.#deps.store.get(id) !== undefined) this.#unremoved = id;
      // Only a word to the window: a callback that throws must never replace
      // remove()'s result, or its own error.
      try {
        this.#deps.onProfilesChange?.();
      } catch {
        this.#deps.log('conch-desktop: the window could not be told that the profiles changed', { ring: true });
      }
    }
  }

  async #remove(id: string, profile: Profile): Promise<boolean> {
    const { store, vault } = this.#deps;
    let revoke: Promise<'ended' | 'unconfirmed' | 'unsent'> = Promise.resolve('unsent');
    // The activation this was asked of, if the profile is active now. The run
    // may wait behind another switch; it ends this activation only if it is
    // still the one it finds, and revokes the credential as an inactive
    // profile's otherwise.
    const target = this.#switcher.current?.profileId === id ? this.#switcher.current : null;
    const known = target?.token() ?? null;
    // Whether the window's server was a compatible, allowlisted one: the
    // verdict is forgotten by the switch below.
    const onHold = this.#verdict !== null && !permits(this.#verdict.state);
    // An older build's entry the sweep is ending is ended first (it holds the
    // profile's vault turn; the reads and the delete below would wait behind
    // it anyway, and might give up at their bound).
    const sweeping = this.#sweeping.get(id);
    if (sweeping !== undefined) await within(sweeping, this.#legacyBound());
    // One /healthz answer serves the held and the saved credential, asked
    // only when there is something to send. started: a credential was sent
    // to the server. Without it the outcome is never "ended": nothing was
    // left to end, or something may still be live there.
    // An allowlisted answer that comes once this remove has reported (its
    // revoke bound passed) still sends, so that the credential is ended
    // rather than left live until its idle bound, and a second fixed line
    // records what happened (issue #3114, which reverses #3109's drop). No
    // answer, or one off the allowlist, sends nothing, early or late.
    let asking: Promise<boolean> | null = null;
    const reported = { done: false };
    const allowed = (): Promise<boolean> => (asking ??= this.#compatible(profile).then((v) => permits(v.state), () => false));
    // One fixed line, from the closed revocation vocabulary.
    const lateLine = (revoked: 'ended' | 'unconfirmed' | 'unsent'): void => {
      this.#deps.log(`conch-desktop: the sign-in of a removed profile was sent once its server answered late: ${revoked}`, { ring: true });
    };
    const progress = { started: false };
    // own: the window's own sign-out, when it held a credential at teardown
    // (one may have landed after remove was asked). Its outcome counts
    // whatever is sent below.
    const run: { ended: boolean; own: Promise<'ended' | 'unconfirmed' | 'unsent'> | null } = { ended: false, own: null };
    // The outcome of a switch's sign-out of the credential this remove knew.
    let bySwitch: Promise<'ended' | 'unconfirmed' | 'unsent'> | null = null;
    // A revocation notice this profile still owes the person (issue #3109): one
    // shown now, for the active profile (cleared just below), or one owed
    // until it is next active, read again when the outcome is reported. A
    // switch's sign-out that this remove counts (below) owes its own outcome
    // meanwhile; that is reported as this remove's, so then only what was
    // owed before counts.
    const shown = target !== null && (this.#notice === 'revocation-unsent' || this.#notice === 'revocation-unconfirmed') ? this.#notice : null;
    const owedBefore = shown ?? this.#owed.get(id);
    let countsSwitch = false;
    if (target !== null) {
      this.#stopRestoreRetry();
      this.#setNotice(null);
      // The window this switch finds in force may be another profile's (a
      // switch queued ahead of it opened one): that is left as any switch
      // leaves a window (endLeft, issue #3116), and reported apart from this
      // remove's own outcome.
      const other = leftEnding();
      await this.#switcher.switchTo(null, {
        reason: 'switch',
        afterSockets: (old) => {
          if (old === target) {
            run.ended = true;
            const had = old.token() !== null;
            revoke = old.signOut();
            if (had) {
              progress.started = true;
              run.own = revoke;
            }
          } else this.#endLeft(old, other);
          this.#noteLeft(old);
        },
      });
      void this.#reportLeft(other);
      // A switch queued ahead of this one left the window and ended its
      // credential itself (a guest's or a window-only operator's, issue
      // #3109): that sign-out is the window's own, at its own origin, and
      // counts as this remove's. The one this remove knew is sent again only
      // if that sign-out did not end it; one that landed after this remove
      // was asked counts as the window's own sign-out does.
      const left = run.ended ? undefined : this.#leftEnding.get(target);
      if (left !== undefined && known !== null && digestOf(known) === left.digest) {
        countsSwitch = true;
        bySwitch = left.outcome;
        progress.started = true;
      } else if (left !== undefined && known === null) {
        countsSwitch = true;
        run.ended = true;
        revoke = left.outcome;
        progress.started = true;
        run.own = left.outcome;
      }
    }
    // A window that ended holding no credential (the keyring was locked at
    // launch, whoami could not be reached, or a compatibility hold kept the
    // saved sign-in sealed) leaves its entry in the vault, so that is read and
    // revoked here as for an inactive profile (#2279).
    const held = this.#held.get(id) ?? null;
    let sent: string | null = run.ended ? known : null;
    let readSaved = false;
    if (!run.ended || known === null) {
      const bound = this.#deps.vaultBoundMs ?? VAULT_BOUND_MS;
      const ending = revoke;
      let token = known ?? held;
      // A credential the window did not load is not sent to a server that is
      // not compatible and on the allowlist (ADR-012's rule at the top), so
      // under a hold the entry is not even decrypted. A remove that was
      // superseded (the window had moved on) is judged the same way.
      const barred = target !== null && onHold && known === null;
      if (barred) {
        token = null;
        // One held in memory and withheld here may still be live.
        if (held !== null) revoke = ending.then(() => 'unsent' as const, () => 'unsent' as const);
      } else if (token === null) {
        readSaved = true;
        const got = await within(vault.get(id).catch((): GetResult => ({ kind: 'unusable' })), bound);
        if (got.done && got.value.kind === 'found') token = got.value.secret;
        else {
          // Nothing to send: an empty entry leaves nothing live, while one
          // that could not be read may hold a live sign-in.
          const left = got.done && got.value.kind === 'absent' ? 'ended' : 'unsent';
          revoke = ending.then(() => left, () => left);
        }
      }
      if (token !== null) {
        const stored = token;
        sent = stored;
        // The server is asked first (issues #3012 and #3055), whether the
        // profile was inactive, active, or its remove was superseded.
        const send = async (): Promise<'ended' | 'unconfirmed' | 'unsent'> => {
          if (bySwitch !== null && (await bySwitch.catch(() => 'unconfirmed' as const)) === 'ended') return 'ended';
          if (!(await allowed())) {
            this.#deps.log('conch-desktop: the sign-in of a removed profile was not sent, as its server was not confirmed on the allowlist', { ring: true });
            return 'unsent';
          }
          progress.started = true;
          if (!reported.done) return this.#deps.revokeStored(profile.origin, stored).catch(() => 'unsent' as const);
          // Late: the outcome line is logged already; this one says what the
          // send did.
          const late = await within(this.#deps.revokeStored(profile.origin, stored).catch(() => 'unsent' as const), this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
          lateLine(late.done ? late.value : 'unconfirmed');
          return late.done ? late.value : 'unconfirmed';
        };
        revoke = ending.then(send, send);
      }
    }
    // The credential ended above was the window's or the one held in memory:
    // the entry the purge below deletes may hold another (issue #2993). It is
    // read once more and revoked at this profile's origin unless it is the
    // same one; under a hold on the window's server nothing is decrypted,
    // and otherwise the server is asked /healthz first, the active profile's
    // too (issue #3055).
    if (!readSaved) {
      let sentLate = false;
      const permit = target !== null && onHold ? false : (): Promise<boolean> => allowed().then((ok) => {
        if (ok) progress.started = true;
        if (ok && reported.done) sentLate = true;
        return ok;
      });
      const saved = this.#endSaved(profile, permit, [sent, known, held]).then((end) => {
        const r = this.#reportSaved(end, false, 'remove');
        if (sentLate) lateLine(r);
        return r;
      });
      const ending = revoke;
      revoke = Promise.all([ending.catch(() => 'unconfirmed' as const), saved]).then(([a, b]) => worseRevocation(a, b));
    }
    this.#held.delete(id);
    this.#unkept.delete(id);
    void this.#markSignIn(id, null);
    this.#forgetBadge(id);
    this.#badgeEpoch.delete(id);
    if (run.own !== null) {
      const own = run.own;
      const rest = revoke;
      revoke = Promise.all([own.catch(() => 'unconfirmed' as const), rest.catch(() => 'unconfirmed' as const)]).then(([a, b]) => worseRevocation(a, b));
    }
    const r = await within(revoke, this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
    reported.done = true;
    const result = r.done ? r.value : 'unconfirmed';
    const revoked = owing(progress.started ? result : result === 'ended' ? 'none' : 'unsent', countsSwitch ? owedBefore : shown ?? this.#owed.get(id));
    switch (revoked) {
      case 'none':
        this.#deps.log('conch-desktop: a removed profile held no sign-in to end', { ring: true });
        break;
      case 'ended':
        this.#deps.log('conch-desktop: the sign-in of a removed profile was ended at its server', { ring: true });
        break;
      case 'unconfirmed':
        this.#deps.log('conch-desktop: the sign-in of a removed profile was not confirmed ended at its server', { ring: true });
        break;
      case 'unsent':
        this.#deps.log('conch-desktop: the sign-in of a removed profile was not sent to its server, so it may still be active there', { ring: true });
        break;
    }
    this.#signedOut.add(id);
    // A removal whose delete fails keeps the profile, and with it the notices
    // it owes (issue #3033): they go only once the entry and the profile are
    // gone (a profiles.json write that fails keeps the profile too).
    if (!(await this.#purge(id))) return false;
    this.#signedOut.delete(id);
    this.#inVault.delete(id);
    const removed = await store.remove(id).catch(() => false);
    if (removed) {
      this.#unended.delete(id);
      this.#owed.delete(id);
    }
    return removed;
  }

  // callNow: where the live call is, as a display string for the person
  // ("#lounge on Camp Conch"), and whether it is only a share; null when no
  // call is live. The profile's saved label is the server's name; nothing
  // else leaves main with it.
  callNow(): { readonly where: string; readonly sharing?: true } | null {
    const live = this.#deps.callInForce?.() ?? null;
    if (live === null) return null;
    const activeId = this.#deps.store.active;
    const label = activeId === null ? undefined : this.#deps.store.get(activeId)?.label;
    return { where: label === undefined || label === '' ? live.name : `${live.name} on ${label}`, ...(live.sharing === true ? { sharing: true as const } : {}) };
  }

  // windowOnlyOperator: whether the sign-in in force is an operator's for this
  // window only (ADR-012), which a switch ends (as it ends a guest's).
  windowOnlyOperator(): boolean {
    const current = this.#switcher.current;
    return current !== null && this.#windowOnly === current && current.token() !== null;
  }

  // switchTo makes a profile (or the server list) the active one. A switch
  // away from an operator's window-only sign-in is refused unless the person
  // confirmed it (endOperatorSignIn, which the IPC layer accepts only with the
  // person's act): it ends that sign-in, and then main revokes it at the
  // server, after the sockets close and before the requests are aborted (as
  // sign-out does), best effort and bounded (issue #2724). It is not held
  // across the switch: that would change ADR-012.
  // A guest's sign-in this run minted is kept nowhere either: a switch away
  // ends it the same way, without asking, since no one can use it once its
  // window is gone (issue #3047). A member's or operator's kept sign-in, one
  // held in memory, and a pasted credential are never ended by a switch. A
  // revocation not confirmed is owed to the profile left, as sign-out's is.
  // A profile a remove() is running for is not switched to (false, and
  // nothing changes): that would put its window in force while its
  // credential is being ended (issue #3081).
  async switchTo(id: string | null, options: Partial<ProfileSwitchOptions> = {}): Promise<boolean | ProfileSwitchRefusal> {
    const { store } = this.#deps;
    if (store.corrupt) return false;
    const profile = id === null ? null : store.get(id);
    if (profile === undefined) return false;
    if (id !== null && this.#removing.has(id)) return false;
    const leaving = this.windowOnlyOperator() ? this.#switcher.current : null;
    // A live call is never ended silently (issue #2726): the media hooks end
    // it, so the person is asked first, whichever path asked for the switch.
    const now = options.leaveCall === true ? null : this.callNow();
    if (now !== null) return { refusal: 'in-call', ...now, ...(leaving !== null ? { endsOperatorSignIn: true as const } : {}) };
    if (leaving !== null && options.endOperatorSignIn !== true) return 'operator-window-only';
    this.#stopRestoreRetry();
    this.#setNotice(null);
    // The page is replaced: the line about a removal that kept its profile
    // goes with it (issue #3444).
    this.#unremoved = null;
    const ending = leftEnding();
    const sequence = this.#switcher.switchTo(profile, {
      reason: 'switch',
      afterSockets: (old: Activation) => {
        this.#endLeft(old, ending);
        // Whatever it still holds is forgotten next, unrevoked (issue #3114).
        this.#noteLeft(old);
      },
    });
    // Until the sequence settles, a remove() of this profile waits for it.
    if (id !== null) this.#arrive(id, sequence);
    const report = await sequence;
    this.#noteReport(report);
    await store.setActive(id).catch(() => undefined);
    await this.#reportLeft(ending);
    return true;
  }

  // endLeft applies a switch away's rules to the window it tears down
  // (issue #3047, #2724): an operator's window-only sign-in is ended, and so
  // is a guest's this run minted and keeps nowhere. A member's or operator's
  // kept sign-in, one held in memory, and a pasted credential are never
  // ended. Decided when the old window is torn down, not when the switch was
  // asked: an operator's sign-in recorded as window-only meanwhile (the
  // media hooks can take a while) is ended too, never left live at the
  // server. signOut forgets it at once and tells the server.
  // Every switch that tears down a window not its own runs it: switchTo's,
  // and that of a remove() or a superseded signOut() that finds another
  // profile's window in force when its turn comes (issue #3116). Called from
  // afterSockets; the outcome is reported by reportLeft.
  #endLeft(old: Activation, ending: LeftEnding): void {
    const operator = this.#windowOnly === old ? old.token() : null;
    if (operator !== null) {
      ending.revoke = old.signOut();
      this.#leftEnding.set(old, { digest: digestOf(operator), outcome: ending.revoke });
    }
    if (this.#windowOnly === old) this.#windowOnly = null;
    const guest = this.#guest;
    if (guest?.activation !== old) return;
    this.#guest = null;
    // Still that guest's credential, minted here and kept nowhere (a later
    // sign-in in the window would have cleared the record; these checks
    // hold anyway).
    const token = old.token();
    const id = old.profileId;
    if (ending.revoke !== null || token === null || id === null || digestOf(token) !== guest.digest) return;
    if (this.#notMinted.has(guest.digest) || this.#mayHoldNow(id, token) || this.#held.get(id) === token) return;
    ending.revoke = old.signOut();
    ending.kind = 'guest';
    ending.left = id;
    this.#leftEnding.set(old, { digest: guest.digest, outcome: ending.revoke });
  }

  // reportLeft waits, bounded, for what endLeft ended, and logs one fixed
  // line from the closed revocation vocabulary; a guest's revocation not
  // confirmed is owed to the profile left, as sign-out's is.
  async #reportLeft(ending: LeftEnding): Promise<void> {
    if (ending.revoke === null) return;
    const sent = await within(ending.revoke, this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
    const revoked: 'ended' | 'unconfirmed' | 'unsent' = sent.done ? sent.value : 'unconfirmed';
    if (ending.kind === 'guest') this.#deps.log(`conch-desktop: a guest sign-in was ended by a switch: ${revoked}`, { ring: true });
    else this.#deps.log(`conch-desktop: a window-only operator sign-in was ended by a switch: ${revoked}`, { ring: true });
    if (ending.left !== null && revoked !== 'ended') this.#owe(ending.left, revoked === 'unsent' ? 'revocation-unsent' : 'revocation-unconfirmed');
  }

  // arrive records a switch sequence that opens a profile's window, until it
  // settles (issue #3081): a remove() of that profile waits for it.
  #arrive(id: string, sequence: Promise<SwitchReport>): void {
    this.#arriving.set(id, sequence);
    void sequence.finally(() => {
      if (this.#arriving.get(id) === sequence) this.#arriving.delete(id);
    }).catch(() => undefined);
  }

  #noteReport(report: SwitchReport): void {
    if (report.hung.length > 0 && this.#notice === null) this.#setNotice('teardown-slow');
  }

  // signOut ends the active profile's sign-in: media first, then the sockets;
  // then the credential leaves memory and the vault entry is deleted whatever
  // storage is (bounded, and not waited for by the page); the server is told if
  // it can be; the same profile then starts again in a fresh partition (the
  // server list, if a remove() of it is running: issue #3109).
  async signOut(): Promise<'ended' | 'unconfirmed' | 'unsent'> {
    const { store } = this.#deps;
    const current = this.#switcher.current;
    if (current === null || current.profileId === null) return 'ended';
    const id = current.profileId;
    const profile = store.get(id) ?? null;
    this.#stopRestoreRetry();
    // The page is replaced, as by a switch: the line about a removal that
    // kept its profile goes with it (issue #3444).
    this.#unremoved = null;
    let revoke: Promise<'ended' | 'unconfirmed' | 'unsent'> = Promise.resolve('unsent');
    // An earlier sign-out's notice about a revocation it could not send stays
    // while another is running.
    if (this.#notice !== 'revocation-unsent' && this.#notice !== 'revocation-unconfirmed') this.#setNotice(null);
    // The activation this was asked of and its credential now: the run may
    // wait its turn behind another switch, and then the activation it finds
    // current is not this one.
    const token = current.token();
    const held = this.#held.get(id) ?? null;
    // Whether its server was compatible and allowlisted: the switch below
    // forgets the verdict.
    const onHold = this.#verdict !== null && !permits(this.#verdict.state);
    // The same profile starts again, fresh, unless a remove() of it is
    // running: then the server list opens instead (issue #3109), as a switch
    // to it is refused (issue #3081).
    const reopen = this.#removing.has(id) ? null : profile;
    // A window this sign-out was not asked of (it was superseded) is left as
    // any switch leaves a window (endLeft, issue #3116): it may be another
    // profile's.
    const other = leftEnding();
    // The superseded sign-out's send (issue #3116): whether its /healthz
    // question was asked and the credential sent, and whether this sign-out
    // has reported its outcome.
    const superseded = { asked: false, sent: false, reported: false };
    const sequence = this.#switcher.switchTo(reopen, {
      reason: 'sign-out',
      afterSockets: (old) => {
        if (old !== current) this.#endLeft(old, other);
        // The credential and the session go first; then the entry, whatever
        // the storage says. Neither is waited for here.
        // The credential in the window now: a sign-in may have landed since
        // the one read above, and then the window's own sign-out ends it.
        const loaded = old === current ? old.token() : token;
        if (old === current) revoke = old.signOut();
        else if (token !== null && profile !== null) {
          superseded.asked = true;
          revoke = this.#endSuperseded(profile, token, superseded);
        }
        // A window that held no credential may still have a saved sign-in
        // sealed in the vault (#2279). Its read is issued here, before the
        // purge below takes the profile's vault turn, so it sees the entry.
        if (token === null && loaded === null && profile !== null) {
          const ending = revoke;
          const unloaded = this.#revokeUnloaded(profile, id, held, !onHold);
          revoke = ending.then(() => unloaded, () => unloaded);
        }
        if (profile !== null && (token !== null || loaded !== null || held !== null)) {
          // A credential of this run's own (the window's, or one held in
          // main's memory) is ended above; the entry the purge below deletes
          // may hold another (an earlier run's sign-in this run could not
          // read, #2996, or one replaced without being deleted, #2993). It is
          // read once more and, unless it is a credential this sign-out ends
          // anyway, revoked at its own origin. For an entry this run could not
          // read, the outcome is combined with the one above and the worse is
          // reported: one that still cannot be read is deleted unsent and the
          // person is told, never reported as ended. Any other entry's does
          // not hold up the sign-out of this run's own credential: one that
          // cannot be read again and is not known to hold only this run's own
          // shows revocation-unsent when the read answers (issue #3002).
          const unread = this.#unread.has(id);
          const saved = this.#endSaved(profile, !onHold, [loaded, token, held]).then((end) => this.#reportSaved(end, unread, 'sign-out'));
          if (unread) {
            const ending = revoke.catch(() => 'unconfirmed' as const);
            revoke = Promise.all([ending, saved]).then(([window, other]) => worseRevocation(window, other));
          } else {
            void saved.then((other) => {
              if (other === 'unsent') this.#owe(id, 'revocation-unsent');
            });
          }
        }
        this.#held.delete(id);
        this.#unkept.delete(id);
        this.#unended.delete(id);
        void this.#markSignIn(id, null);
        this.#noneKept.add(id);
        // Until the entry is really gone, this profile does not start from it.
        this.#signedOut.add(id);
        void this.#purge(id);
        // A window this sign-out was not asked of (it was superseded) keeps
        // what it holds until the requests step forgets it (issue #3114).
        this.#noteLeft(old);
      },
    });
    // Until the sequence settles, a remove() of this profile waits for it and
    // then ends the window it opened, as it waits for a switch (issue #3109).
    if (reopen !== null) this.#arrive(id, sequence);
    const report = await sequence;
    this.#noteReport(report);
    void this.#reportLeft(other);
    const outcome = await within(revoke, this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
    superseded.reported = true;
    // A superseded sign-out whose credential was not sent by the bound (its
    // /healthz answer had not come) reports 'unsent', never 'unconfirmed':
    // nothing reached the server (issue #3116).
    const result = outcome.done ? outcome.value : superseded.asked && !superseded.sent ? 'unsent' : 'unconfirmed';
    // On this profile, even if another was made active meanwhile.
    if (result === 'unconfirmed') this.#owe(id, 'revocation-unconfirmed');
    else if (result === 'unsent') this.#owe(id, 'revocation-unsent');
    return result;
  }

  // endSuperseded ends the credential a superseded sign-out captured (its
  // window had been left by the time the sign-out's turn came). As for
  // remove (issue #3055), the window's last verdict is not taken as the
  // answer: the server is asked /healthz afresh, and the credential goes to
  // revokeStored at the profile's own origin only if that answer names a
  // release on the allowlist (issue #3114). Otherwise nothing is sent, one
  // fixed line says so, and the outcome is 'unsent'.
  // The /healthz question may outlast signOut's revoke bound (issue #3116):
  // signOut then reports 'unsent' (state.sent is set only as the credential
  // goes). An allowlisted answer that comes later still sends, as remove's
  // does (issue #3114), and a second fixed line says what the send did; one
  // off the allowlist sends nothing, early or late.
  async #endSuperseded(profile: Profile, token: string, state: { sent: boolean; readonly reported: boolean }): Promise<'ended' | 'unconfirmed' | 'unsent'> {
    const ok = await this.#compatible(profile).then((v) => permits(v.state), () => false);
    if (!ok) {
      this.#deps.log('conch-desktop: a signed-out sign-in was not sent, as its server was not confirmed on the allowlist', { ring: true });
      return 'unsent';
    }
    state.sent = true;
    if (!state.reported) return this.#deps.revokeStored(profile.origin, token).catch(() => 'unsent' as const);
    const late = await within(this.#deps.revokeStored(profile.origin, token).catch(() => 'unsent' as const), this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
    const revoked = late.done ? late.value : 'unconfirmed';
    // One fixed line, from the closed revocation vocabulary.
    this.#deps.log(`conch-desktop: a signed-out sign-in was sent once its server answered late: ${revoked}`, { ring: true });
    return revoked;
  }

  // revokeUnloaded ends, at the server, the sign-in of a window that held no
  // credential when it was ended, or the saved sign-in this run could not read
  // under a window that held its own (issue #2996). The saved one is read through the vault
  // (the same checks as a restore) and goes to revokeStored and nowhere else:
  // it is never logged. 'ended' when nothing was saved; 'unsent' when the
  // entry could not be read (keyring locked, unusable, removed unread), so the
  // person is told how to end it elsewhere. The read is issued before this
  // returns, so callers can start the purge right after.
  #revokeUnloaded(profile: Profile, id: string, held: string | null, permitted: boolean): Promise<'ended' | 'unconfirmed' | 'unsent'> {
    // Under a hold nothing is decrypted, let alone sent; the person is told
    // how to end the sign-in elsewhere.
    if (!permitted) return Promise.resolve('unsent');
    const reading = held !== null
      ? Promise.resolve<GetResult>({ kind: 'found', secret: held })
      : within(this.#deps.vault.get(id).catch((): GetResult => ({ kind: 'unusable' })), this.#deps.vaultBoundMs ?? VAULT_BOUND_MS).then(
          (r): GetResult => (r.done ? r.value : { kind: 'unusable' }),
        );
    return reading.then(async (got) => {
      if (got.kind === 'absent') return 'ended';
      if (got.kind !== 'found') return 'unsent';
      const r = await within(this.#deps.revokeStored(profile.origin, got.secret).catch(() => 'unsent' as const), this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
      return r.done ? r.value : 'unconfirmed';
    });
  }

  // signedIn is called after a sign-in the active window just completed. It
  // applies the binding rule and then keeps a member's credential: in the vault
  // when storage is protected, in memory otherwise. An operator's stays in the
  // window unless the person requested keeping and the server confirmed it,
  // with a notice explaining why it couldn't be saved. false when the profile belongs
  // to another account: the credential is then forgotten and revoked. A
  // failed operator seal also forgets and revokes its long-lived credential.
  //
  // expected is the credential that sign-in put in force, read before
  // anything was awaited (keptCredential passes the one it asked whoami
  // about); by default the one in force when this is called. Only that
  // credential is kept: if another is in force once the binding is written (a
  // second sign-in or a rotation overtook this one), this keeps nothing and
  // the later sign-in's own call decides.
  //
  // madeIn is the activation the sign-in was made in (issue #3109): ipc's
  // bound passes the one in force when the page asked, keptCredential the one
  // whose credential it asked whoami about. An account that arrives once
  // another window is in force belongs to none: it changes nothing here, not
  // the binding, the records of the window in force (#guest, #windowOnly,
  // #minted) or its notice (true, as for a window already left; the
  // credential's own identity has ended, and api/service.ts drops it).
  // Omitted, the window in force is taken (tests).
  //
  // A switch that lands in the few microtasks between api/service.ts's
  // stale check and this call has torn the window down and forgotten the
  // credential, unrevoked (issue #3114). That credential, minted by this
  // sign-in (expected omitted: a pasted one comes with it), is ended at the
  // origin of the window it was made in, as #endLeftOperator ends one;
  // never one kept, held or not minted by this run.
  //
  // minted, when given, is the credential the sign-in put in force, read
  // before main asked /healthz (ipc.ts bound): if another is in force now (a
  // pasted one put in during the wait), this answer is not about it, and
  // nothing changes (security review of #3128).
  async signedIn(signedInAs: Account, expected?: string | null, operatorKeep?: OperatorKeep, madeIn?: Activation | null, minted?: string | null): Promise<SignedInResult> {
    const { store } = this.#deps;
    const current = this.#switcher.current;
    const made = madeIn === undefined ? current : madeIn;
    if (expected === undefined && made !== null) this.#endLeftLive(made);
    if (madeIn !== undefined && madeIn !== current) return true;
    if (minted !== undefined && current?.token() !== minted) return true;
    // Read now, while the window it was made in is in force: on a server
    // that said operators_as_members, an operator's sign-in is a member's
    // (issue #3128), and the operator keep choice means nothing there. A
    // window left before the sign-in is recorded still ends an operator's
    // credential as before (#endLeftOperator is given what the server said).
    // A pasted credential (expected given) never counts as an operator's own
    // sign-in, whatever its shape (issue #3161).
    const account = expected === undefined ? this.#classed(signedInAs, this.operatorsAsMembers()) : signedInAs;
    if (current === null || current.profileId === null) return false;
    const id = current.profileId;
    const signedInWith = expected === undefined ? current.token() : expected;
    // A sign-in step of this run minted it (a pasted one comes with expected).
    if (expected === undefined && signedInWith !== null) this.#minted.add(digestOf(signedInWith));
    // A sign-in in this window replaces whatever was in force: what it is
    // decides below. A background restore has nothing left to do.
    if (this.#windowOnly === current) this.#windowOnly = null;
    if (this.#guest?.activation === current) this.#guest = null;
    if (this.#retrying?.activation === current) this.#stopRestoreRetry();
    // A guest is not an account of the server's people: nothing binds to it,
    // and nothing is kept. One this run minted, still in force, is ended by a
    // switch away (issue #3047); a pasted one is not.
    if (account.guest) {
      const digest = signedInWith === null ? null : digestOf(signedInWith);
      if (digest !== null && current.token() === signedInWith && !this.#notMinted.has(digest)) this.#guest = { activation: current, digest };
      return true;
    }
    const bound = await store.bind(id, { id: account.id, name: account.name } satisfies Principal).catch(() => null);
    if (bound === null || !bound.ok) {
      const reason = bound === null ? 'not saved' : bound.reason;
      this.#deps.log(`conch-desktop: a profile sign-in was refused: ${reason}`, { ring: true });
      this.#deps.log(`conch-desktop: a sign-in on profile ${id} was refused: ${reason}`);
      if (this.#switcher.current === current) {
        await current.signOut();
        // The client only sees a refusal it does not know; this says why.
        this.#setNotice('account-mismatch');
      }
      return false;
    }
    // A completed sign-in from a window already left must not change the
    // notice of the window now in force.
    if (this.#switcher.current !== current) {
      this.#endLeftOperator(signedInAs, current, signedInWith);
      return true;
    }
    const token = current.token();
    // The window may have moved on while the store was written, or another
    // credential been put in force in it.
    if (token === null || token !== signedInWith || this.#switcher.current !== current) {
      this.#endLeftOperator(signedInAs, current, signedInWith);
      return true;
    }
    if (!account.lasting) {
      const profile = store.get(id);
      return profile === undefined ? false : this.#saveOperator(current, profile, token, account, operatorKeep);
    }
    // A member's, of the account the profile is bound to: one the badge poll
    // may use once this profile is left (issue #2727), and from the next
    // start (issue #3041).
    void this.#markSignIn(id, 'member');
    this.#setNotice(null);
    // Session-only by choice or by the storage default. Remember that
    // decision for this sign-in, including a later password change.
    if (!this.#keepsSignIn()) {
      this.#keepInMemory(id, token, this.#declined === current);
      this.#deps.log('conch-desktop: a sign-in is kept until the app closes, as chosen', { ring: true });
      return true;
    }
    const put = await this.#put(id, token);
    if (this.#switcher.current !== current || current.token() !== token) return true;
    if (this.#declined === current) {
      // Declined while the write was on its way: what it wrote comes out.
      this.#keepInMemory(id, token, true);
      this.#deps.log('conch-desktop: a sign-in is kept until the app closes, as chosen', { ring: true });
      return true;
    }
    if (put.kind === 'stored') {
      this.#storage = { kind: 'protected' };
      this.#held.delete(id);
      this.#signedOut.delete(id);
      this.#noneKept.delete(id);
      this.#logKept(id);
    } else {
      // Not kept: this run only, in memory, and said so.
      this.#held.set(id, token);
      this.#noneKept.delete(id);
      if (put.kind === 'sessionOnly' || put.kind === 'temporarilyUnavailable') this.#storage = put;
      // The storage classification alone cannot report whether this
      // particular sign-in was saved, including when a write times out.
      this.#setNotice('not-kept');
      const why: SessionOnlyReason | 'failed' | 'temporarilyUnavailable' = put.kind === 'sessionOnly' ? put.reason : put.kind;
      this.#deps.log(`conch-desktop: a sign-in is kept until the app closes (${why})`, { ring: true });
    }
    return true;
  }

  // noteLeft records the credential a window still holds as it is torn
  // down without being ended (#leftLive, issue #3114): the requests step
  // that follows forgets it. Called at the end of every afterSockets.
  #noteLeft(old: Activation): void {
    const token = old.token();
    if (token !== null) this.#leftLive.set(old, token);
  }

  // endLeftLive ends, at that window's own profile's origin, the credential a
  // torn-down window was left holding (#leftLive), once: a sign-in made in
  // it whose account arrived only after the teardown (issue #3114). Never
  // one this run did not mint (pasted or restored), one the profile's entry
  // may hold, or one held in memory for it. Best effort and bounded; never
  // logged.
  #endLeftLive(made: Activation): void {
    const token = this.#leftLive.get(made);
    if (token === undefined) return;
    this.#leftLive.delete(made);
    const id = made.profileId;
    if (id === null || this.#notMinted.has(digestOf(token)) || this.#mayHoldNow(id, token) || this.#held.get(id) === token) return;
    const origin = this.#deps.store.get(id)?.origin;
    if (origin === undefined) return;
    void within(this.#deps.revokeStored(origin, token).catch(() => 'unsent' as const), this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
  }

  // endLeftOperator: an operator's sign-in whose window was left (or whose
  // credential was forgotten by a switch) before main could record it is
  // kept nowhere, so it is ended at the server rather than left live until
  // its idle bound (issue #2724). Best effort and bounded; never logged.
  // One this run did not mint (a pasted credential: quit may land while its
  // first binding is written) is left alone, as quit leaves it (issue #3033).
  #endLeftOperator(account: Account, current: Activation, token: string | null): void {
    if (account.lasting || account.guest || token === null || this.#notMinted.has(digestOf(token))) return;
    if (this.#switcher.current === current && current.token() !== null) return;
    const origin = current.profileId === null ? undefined : this.#deps.store.get(current.profileId)?.origin;
    if (origin === undefined) return;
    void within(this.#deps.revokeStored(origin, token).catch(() => 'unsent' as const), this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
  }

  async #saveOperator(current: Activation, profile: Profile, token: string, account: Account, keep: OperatorKeep | undefined): Promise<SignedInResult> {
    const { id, origin } = profile;
    // Never a member's from here (issue #3041). The marker is written before
    // an operator's credential is put in the vault, so a next start does not
    // find a member's marker beside an operator's credential; if that write
    // fails, nothing is kept (putOperator).
    const fence = { epoch: this.#epochOf(id), signedOut: this.#signedOut.has(id) };
    const marked = this.#markSignIn(id, 'operator');
    this.#held.delete(id);
    this.#unkept.delete(id);
    let notice: ProfileNotice = 'operator-window-only';
    let sealFailed = false;
    // The seal's own answer whenever it comes (#put, issue #3096); null when
    // no write was issued.
    let landed: Promise<boolean> | null = null;
    let writes = 0;
    if (keep === 'password' && account.operator === 'password') {
      notice = 'operator-keep-needs-totp';
    } else if (keep === 'unavailable') {
      notice = 'operator-keep-unavailable';
    } else if (keep === 'requested') {
      if (account.operator !== 'kept') {
        notice = 'operator-keep-disabled';
      } else {
        const put = this.#storage.kind === 'protected' ? await this.#putOperator(current, id, token, marked, fence) : this.#storage;
        if (put !== 'declined' && 'landed' in put) {
          landed = put.landed;
          // The count once this seal was issued, read by putOperator in the
          // turn it issued it (PR #3118's review): a write issued while the
          // seal was out, up to a vault bound before this line, is later.
          writes = put.issued;
        }
        if (put === 'declined') {
          // Keep was turned off while the marker was written: nothing is
          // kept, and the window keeps its own sign-in (the path below), as
          // when it is turned off after a put.
        } else if (put.kind === 'stored') {
          this.#noneKept.delete(id);
          if (this.#switcher.current === current && current.token() === token) {
            this.#signedOut.delete(id);
            // The entry this write replaced may already have raised a
            // revocation notice (issue #3002): it stays.
            if (this.#notice !== 'revocation-unsent' && this.#notice !== 'revocation-unconfirmed') this.#setNotice(null);
          }
          this.#logKept(id);
          return true;
        } else {
          if (this.#switcher.current === current && current.token() === token &&
              (put.kind === 'sessionOnly' || put.kind === 'temporarilyUnavailable')) this.#storage = put;
          sealFailed = true;
        }
      }
    }
    // A timed-out write can still finish. Delete in the vault's queue unless
    // a newer sign-in on this profile now owns the entry. Never hold an
    // operator credential for a later retry. An entry this run could not
    // read is an earlier sign-in's, not this one's: unless keeping was
    // turned off in this window, it stays (issue #2990), and so does whether
    // the profile may have one kept.
    // The delete waits for the seal's own answer (issue #3096): one cut off
    // at the bound that then stores nothing leaves an entry this run could
    // not read unread again, and it stays. A later write of this run (a newer
    // sign-in kept on the profile) owns the entry meanwhile: nothing is
    // deleted behind it.
    const active = this.#switcher.current;
    const activeToken = active?.token() ?? null;
    if (active?.profileId !== id || activeToken === null || activeToken === token) {
      const declined = this.#declined === current;
      const drop = (): void => {
        if (declined || !this.#unread.has(id)) this.#noneKept.add(id);
        void this.#dropUnkept(id, declined ? 'decline' : 'unkept');
      };
      if (landed === null) drop();
      else {
        void landed.then(() => {
          if ((this.#writesIssued.get(id) ?? 0) === writes) drop();
        });
      }
    }
    if (sealFailed) {
      const sameSignIn = active?.profileId === id && activeToken === token;
      const revoke = sameSignIn ? active.signOut() : this.#deps.revokeStored(origin, token);
      if (sameSignIn) this.#setNotice(null);
      const revoked = await within(revoke, this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS);
      return { keepFailure: revoked.done ? revoked.value : 'unconfirmed' };
    }
    if (active !== current || activeToken !== token) return true;
    // A switch away from this window asks first, then ends it (issue #2724).
    this.#windowOnly = current;
    this.#setNotice(notice);
    this.#deps.log('conch-desktop: an operator sign-in is kept for this window only', { ring: true });
    return true;
  }

  // putOperator keeps a kept operator's credential once its marker write
  // has answered (issue #3041). That write is a file write with an fsync: a
  // sign-out, a removal, another sign-in, or keep turned off can land while
  // it is on its way, and the write can fail (#3077's review). So the put is
  // issued only when, in the same turn as these checks, the same activation
  // is in force with the same credential, the profile is still saved, no
  // vault write or delete was issued for it and it was not signed out since
  // the sign-in reached main (fence), keep was not turned off, and
  // profiles.json no longer says member. Overtaken or unrecorded is failed
  // (the seal-failed path ends the credential); keep turned off is declined.
  // issued is the profile's count of writes (#writesIssued) once the seal
  // was issued, read in the same turn (#put counts it before its first
  // wait), or when it was refused unwritten: only a later write moves it
  // (issue #3096, PR #3118's review).
  async #putOperator(current: Activation, id: string, token: string, marked: Promise<void>, fence: { readonly epoch: number; readonly signedOut: boolean }): Promise<(Written & { readonly issued: number }) | 'declined'> {
    await marked;
    if (this.#declined === current && this.#switcher.current === current && current.token() === token) return 'declined';
    const overtaken = this.#switcher.current !== current || current.token() !== token || this.#deps.store.get(id) === undefined ||
      this.#epochOf(id) !== fence.epoch || (!fence.signedOut && this.#signedOut.has(id));
    // Nothing written: settled false at once.
    if (overtaken) return { kind: 'failed', landed: Promise.resolve(false), issued: this.#writesIssued.get(id) ?? 0 };
    if (this.#deps.store.signInKind(id) === 'member') {
      // An operator's credential is never kept beside a member's marker.
      this.#deps.log('conch-desktop: an operator sign-in was not kept, because its kind could not be recorded', { ring: true });
      return { kind: 'failed', landed: Promise.resolve(false), issued: this.#writesIssued.get(id) ?? 0 };
    }
    const writing = this.#put(id, token);
    const issued = this.#writesIssued.get(id) ?? 0;
    return { ...(await writing), issued };
  }

  // keepInMemory holds a member's credential for this run only, never to be
  // put by a later Retry or keep, and deletes the profile's entry, so that
  // the next start does not bring back what was not chosen. An entry this
  // run could not read is not this sign-in's and stays when not keeping was
  // only the storage default; declined (the person turned keeping off)
  // deletes it as well (issue #2990).
  #keepInMemory(id: string, token: string, declined: boolean): void {
    this.#held.set(id, token);
    this.#noneKept.delete(id);
    this.#unkept.add(id);
    void this.#dropUnkept(id, declined ? 'decline' : 'unkept');
  }

  // setKeep records the person's "Keep me signed in on this computer" choice
  // for the activation in force (the sign-in form shows it beside the
  // password). Turned back on after an unkept member sign-in, it puts that
  // sign-in in the vault. Turned off after a sign-in was kept (a click that
  // raced the sign-in), the entry is deleted and nothing is copied anywhere:
  // the window keeps its own sign-in, and the profile starts signed out next
  // time. Never moving the window's credential into main's memory here is
  // what keeps an operator's within its window (ADR-012). Nothing is kept
  // for no profile.
  async setKeep(keep: boolean): Promise<ProfilesView> {
    const current = this.#switcher.current;
    if (current === null || current.profileId === null) return this.view();
    const id = current.profileId;
    if (keep) {
      if (this.#declined === current) this.#declined = null;
      this.#requestedKeep = current;
      if (this.#unkept.has(id)) {
        this.#unkept.delete(id);
        const token = this.#held.get(id);
        if (token !== undefined && this.#switcher.current === current) {
          const writing = this.#put(id, token);
          // The profile's count of writes once this one is issued (#put
          // counts it before its first wait): only a later write moves it.
          const issued = this.#writesIssued.get(id) ?? 0;
          const put = await writing;
          // Quit came while the write was on its way, with keeping still on:
          // quit judged the credential kept (its write pending) and did not
          // revoke it, so what the write stored stays, and the next start
          // restores it. Deleting it would leave the sign-in neither kept
          // nor ended (issue #3033).
          if (this.#closing && this.#declined !== current) return this.view();
          if (this.#declined === current || this.#switcher.current !== current) {
            // Turned off again (or the window left) while the write was on
            // its way: not kept, and whatever it wrote comes out. The delete
            // is issued whatever the write said: one reported failed at the
            // bound may still land, and the vault runs this delete after it.
            // The credential stays "not kept" only while it is still the one
            // held: a sign-out in between ended it, and the next form starts
            // with the default.
            if (this.#declined === current) {
              // An explicit decline: turning keep off ran dropUnkept, which
              // read the entry after this write and ended or reported what
              // it held. This delete only follows the write.
              if (this.#held.get(id) === token) this.#unkept.add(id);
              this.#signedOut.add(id);
              await this.#purge(id);
              return this.view();
            }
            // Overtaken by a switch (issue #3023): not a decline (a switch
            // clears #declined, so a decline followed by a switch comes here
            // too). A later write of this run was issued meanwhile (a Check
            // again writing the same held sign-in, a kept sign-in on the
            // profile): the entry is that one's, and so is what the profile
            // keeps (PR #3094's review). It is left as it says. A later
            // delete does not own the entry: a decline's or a sign-out's may
            // have failed, so this branch still reads and deletes behind it.
            // A removal issues its delete only after its revoke wait, so it
            // usually comes after this branch, and reads and deletes again.
            if ((this.#writesIssued.get(id) ?? 0) !== issued) return this.view();
            if (this.#held.get(id) === token) this.#unkept.add(id);
            // Otherwise the entry is read again and its credential ended at
            // its own origin, or the person is told (dropUnkept, endSaved),
            // except an entry this run could not read, which stays while
            // the profile is still on #unread. That is decided by the
            // write's own answer (issue #3096): one cut off at the vault
            // bound answered failed and took the profile off #unread, as it
            // may still land, so the delete waits for it. Stored, the entry
            // is this run's and comes out; stored nothing (an outage, or the
            // vault's failed, which leaves the entry intact), the profile is
            // back on #unread and an entry it could not read stays.
            // A later write issued meanwhile owns the entry: nothing is
            // deleted behind it. Quit meanwhile ends the held sign-in, which
            // is marked unkept (close), so what the write stored comes out
            // even then. setKeep waits one vault bound for it, so a write
            // that never answers does not hold the choice up.
            const dropped = put.landed.then(async () => {
              if ((this.#writesIssued.get(id) ?? 0) !== issued) return;
              await this.#dropUnkept(id, 'switch');
            });
            await within(dropped, this.#deps.vaultBoundMs ?? VAULT_BOUND_MS);
            return this.view();
          }
          if (put.kind === 'stored' && this.#held.get(id) === token) {
            this.#held.delete(id);
            this.#signedOut.delete(id);
            this.#noneKept.delete(id);
            this.#storage = { kind: 'protected' };
            if (this.#notice === 'not-kept') this.#setNotice(null);
          } else if (this.#held.get(id) === token) {
            if (put.kind === 'sessionOnly' || put.kind === 'temporarilyUnavailable') this.#storage = put;
            this.#setNotice('not-kept');
          }
        }
      }
      return this.view();
    }
    this.#declined = current;
    if (this.#requestedKeep === current) this.#requestedKeep = null;
    // Already signed in and kept in the vault: the entry comes out. A
    // credential held in memory (session-only, a keep that failed, or already
    // unkept) stays held and is never put by Retry once unkept; its entry is
    // deleted too, because a write reported failed at the bound may still
    // land, and the vault runs this delete after it. This is an explicit
    // decline, so an entry this run could not read comes out too: the person
    // is told they will be asked to sign in next time (issue #2990).
    if (current.token() !== null && !this.#held.has(id)) {
      this.#noneKept.add(id);
      await this.#dropUnkept(id, 'decline');
    } else if (this.#held.has(id)) {
      this.#unkept.add(id);
      await this.#dropUnkept(id, 'decline');
    }
    return this.view();
  }

  // keptCredential is signedIn for a pasted credential that has just been put
  // in force: who it is has to be asked.
  async keptCredential(): Promise<boolean> {
    const current = this.#switcher.current;
    // The credential whoami is asked about is the one that may be kept.
    const asked = current?.token() ?? null;
    // A pasted credential: quit leaves it alone, whatever its role.
    if (asked !== null) this.#notMinted.add(digestOf(asked));
    const account = current === null ? null : await current.whoami();
    if (account !== null) return (await this.signedIn(account, asked, undefined, current)) === true;
    // Who it is could not be checked (a timeout, a 5xx): it is not left in
    // force unbound. As a refused sign-in, it is forgotten and revoked.
    if (current !== null && this.#switcher.current === current) await current.signOut();
    return false;
  }

  // put writes a credential to a profile's entry, bounded. Whatever the entry
  // held before is read first, in the same vault turn order, and if the write
  // stores, that credential was replaced: it is revoked at the profile's own
  // origin unless it is the one written, the one held for the profile or the
  // one in force (endSaved, issue #2993). That is not waited for.
  // Issue #3002: whether the write stored is its own answer, even one that
  // comes after the bound (a write reported failed may still land). The
  // credential read is kept for it only one more vault bound: a write that
  // lands later replaced a credential main no longer has, and one that could
  // not be read (and is not known to hold only this run's own) was never
  // had. Either way the replaced sign-in may still be live and cannot be
  // ended from here, so the profile shows revocation-unsent.
  // Its result carries landed, the write's own answer whenever it comes
  // (issue #3096): true only if it stored. A caller that would delete behind
  // a write that answered failed waits for it: until then the profile is off
  // #unread (the write may still land), and a write that stored nothing puts
  // an unread profile back on it.
  async #put(id: string, token: string): Promise<Written> {
    // The app is ending: nothing more is written (a Retry in flight would
    // otherwise keep a credential quit has revoked).
    if (this.#closing) return { kind: 'failed', landed: Promise.resolve(false) };
    const profile = this.#deps.store.get(id);
    const bound = this.#deps.vaultBoundMs ?? VAULT_BOUND_MS;
    let settle: (didStore: boolean) => void = () => undefined;
    const landed = new Promise<boolean>((resolve) => { settle = resolve; });
    if (profile !== undefined) {
      const permit = this.#permitFor(profile);
      // Asked only once the write has stored: a write that did not replace
      // the entry ends nothing.
      const gate = async (): Promise<boolean> => {
        const w = await within(landed, bound);
        return w.done && w.value && (permit === true || (permit !== false && (await permit())));
      };
      void this.#endSaved(profile, permit === false ? false : gate, [token, this.#held.get(id) ?? null]).then((end) => {
        this.#reportReplaced(id, end, landed);
      });
    }
    this.#bumpEpoch(id);
    this.#writesIssued.set(id, (this.#writesIssued.get(id) ?? 0) + 1);
    const epoch = this.#epochOf(id);
    const written = digestOf(token);
    if (this.#unread.has(id)) this.#parked.set(id, epoch);
    // Until its answer says otherwise, the entry may hold it (issue #3019).
    const marks = this.#mayHold.get(id) ?? new Map<string, { pending: number; stored: boolean }>();
    const mark = marks.get(written) ?? { pending: 0, stored: false };
    mark.pending++;
    marks.set(written, mark);
    this.#mayHold.set(id, marks);
    const writing = this.#deps.vault.put(id, token).catch((): { readonly kind: 'failed' } => ({ kind: 'failed' }));
    void writing.then((answer) => {
      const didStore = answer.kind === 'stored';
      if (didStore && this.#epochOf(id) === epoch) this.#knownEntry.set(id, { epoch, digest: written });
      // A write refused for want of protection wrote nothing: what the entry
      // was known to hold before it, it still holds (issue #3033), while no
      // other write or delete was issued since. Not after 'failed', which a
      // rejected or interrupted write also answers.
      const known = this.#knownEntry.get(id);
      if ((answer.kind === 'sessionOnly' || answer.kind === 'temporarilyUnavailable') && this.#epochOf(id) === epoch && known?.epoch === epoch - 1) {
        this.#knownEntry.set(id, { epoch, digest: known.digest });
      }
      mark.pending--;
      if (didStore) this.#noteHolds(id, written, epoch);
      else if (!mark.stored && mark.pending === 0 && this.#mayHold.get(id)?.get(written) === mark) this.#mayHold.get(id)?.delete(written);
      // Stored nothing (the vault's failed leaves the previous entry intact):
      // an entry this run could not read is still unread (issue #3096).
      if (this.#parked.get(id) === epoch) {
        this.#parked.delete(id);
        if (!didStore && this.#epochOf(id) === epoch) this.#unread.add(id);
      }
      settle(didStore);
    });
    const r = await within(writing, bound);
    if (r.done && r.value.kind === 'stored') {
      this.#vaultMarks++;
      this.#inVault.set(id, true);
      this.#settle(id);
    }
    const result: PutResult = r.done ? r.value : { kind: 'failed' };
    // Stored, or cut off at the bound and possibly still landing: the entry
    // may now be this run's, which an unkept choice deletes, until the
    // write's own answer says otherwise (above). A put that answered within
    // the bound without storing (refused for want of protection, or failed)
    // wrote nothing, so an unread entry stays unread.
    if (result.kind === 'stored' || !r.done) this.#unread.delete(id);
    return { ...result, landed };
  }

  // settle follows a write that stored: until the key is on the disk too, a
  // killed app could not open what was written, so the sign-in is not called
  // kept (issue #3820). Nobody waits for it; a clean quit writes the key.
  #settle(id: string): void {
    const key = this.#deps.keyState;
    if (key === undefined || key.onDisk) return;
    this.#settling.add(id);
    this.#keyLate = false;
    void key.wait().then((onDisk) => {
      this.#settled(onDisk);
    });
  }

  // settled ends that wait, or finds the key after it. A sign-in signed out of
  // or removed meanwhile is passed over, and a notice already shown stays.
  #settled(onDisk: boolean): void {
    if (this.#closing || this.#settling.size === 0 || (this.#keyLate && !onDisk)) return;
    const saved = [...this.#settling].filter((id) => this.#isSaved(id));
    const active = this.#switcher.current?.profileId ?? null;
    const here = active !== null && saved.includes(active) && !this.#held.has(active);
    if (onDisk) {
      const late = this.#keyLate;
      this.#settling.clear();
      this.#keyLate = false;
      if (here && late && this.#notice === 'not-kept') this.#setNotice(null);
      if (active !== null && here) this.#logKept(active);
    } else {
      this.#keyLate = true;
      if (here && this.#noticeFor(active) === null) this.#setNotice('not-kept');
      this.#deps.log('conch-desktop: the key that opens a saved sign-in did not reach the disk in time', { ring: true });
    }
    this.#deps.onProfilesChange?.();
  }

  #logKept(id: string): void {
    if (this.#settling.has(id)) this.#deps.log('conch-desktop: a sign-in was saved; the key that opens it is not on the disk yet', { ring: true });
    else this.#deps.log('conch-desktop: a sign-in was kept in the keyring', { ring: true });
  }

  // reportReplaced says what a write did to the sign-in it replaced, with
  // one fixed log line (never the credential). Revoked but not confirmed:
  // logged, and the profile shows revocation-unconfirmed (issue #3033; it is
  // sent only once the write stored). Not sent, not read, barred or withheld: once the
  // write's own answer says it stored, logged, and the profile shows
  // revocation-unsent (issue #3002).
  #reportReplaced(id: string, end: SavedEnd, landed: Promise<boolean>): void {
    if (end === 'unconfirmed' || end === 'unsent') {
      this.#deps.log('conch-desktop: a saved sign-in written over was not confirmed ended at its server', { ring: true });
      this.#oweReplaced(id, end === 'unsent' ? 'revocation-unsent' : 'revocation-unconfirmed');
      return;
    }
    if (end !== 'sealed' && end !== 'barred' && end !== 'withheld') return;
    void landed.then((didStore) => {
      if (!didStore) return;
      this.#deps.log('conch-desktop: a saved sign-in written over was not confirmed ended at its server', { ring: true });
      this.#oweReplaced(id, 'revocation-unsent');
    });
  }

  // oweReplaced shows a revocation notice for a replaced sign-in now, if its
  // profile is in force, and owes it to the profile as well (PR #3020's
  // review): whatever takes the one notice slot next in the same call (an
  // unreachable server, a sign-in the server ended) does not lose it. It
  // shows again whenever no other notice is up, for the rest of the run.
  // unsent is never downgraded to unconfirmed.
  #oweReplaced(id: string, notice: 'revocation-unsent' | 'revocation-unconfirmed'): void {
    this.#owe(id, notice);
    if (this.#deps.store.get(id) !== undefined && this.#owed.get(id) !== 'revocation-unsent') this.#owed.set(id, notice);
  }

  // retry asks the vault again. If storage is now protected, the credentials
  // held in memory are put (not trusted to a get). Each is written only if it
  // is still the credential held for that profile at the moment of its turn: a
  // profile signed out or removed while an earlier write was pending is not
  // written back. Retry also rechecks compatibility when sign-in is paused
  // and can restore a skipped sign-in in place or offer a restart.
  async retry(): Promise<ProfilesView> {
    const current = this.#switcher.current;
    const generation = this.#activationGeneration;
    const restore = current?.beginRestore?.() ?? null;
    this.#storage = await this.#classify();
    if (this.#storage.kind === 'protected') {
      for (const [id, token] of [...this.#held]) {
        if (this.#held.get(id) !== token || this.#signedOut.has(id) || this.#unkept.has(id) || this.#deps.store.get(id) === undefined) continue;
        const put = await this.#put(id, token);
        if (this.#held.get(id) !== token || this.#signedOut.has(id) || this.#unkept.has(id)) continue;
        const active = this.#switcher.current?.profileId === id;
        if (put.kind === 'stored') {
          // Only if nothing has changed it meanwhile; a sign-out in the
          // meantime has queued its delete behind this write.
          this.#held.delete(id);
          this.#noneKept.delete(id);
          if (active && this.#notice === 'not-kept') this.#setNotice(null);
        } else {
          if (put.kind === 'sessionOnly' || put.kind === 'temporarilyUnavailable') this.#storage = put;
          if (active) this.#setNotice('not-kept');
        }
      }
    }
    if (current !== null && restore !== null && this.#switcher.current === current && this.#switcher.isCurrent(generation)) {
      await this.#retryRestore(current, generation, restore);
    }
    return this.view();
  }

  // Recheck compatibility and retry the current profile's sign-in in place.
  // A manual sign-in, sign-out, or profile switch takes precedence.
  // An opt-out prevents reading or adopting a saved credential from the vault.
  // A session-only credential already held in memory can still resume.
  async #retryRestore(current: Activation, generation: number, restore: RestoreTarget): Promise<void> {
    if (this.#restoring === current || !restore.stillSignedOut()) return;
    const blocked = this.#verdict !== null && !permits(this.#verdict.state);
    const skipped = this.#notice === 'could-not-verify' || this.#notice === 'sign-in-again' || this.#notice === 'restart-for-keyring' || this.#notice === 'server-unreachable';
    const noKeyring = this.#storage.kind === 'sessionOnly' && this.#storage.reason === 'no-keyring';
    if (!blocked && (!skipped || (this.#storage.kind !== 'protected' && !noKeyring))) return;
    const id = current.profileId;
    if (id === null) return;
    const profile = this.#deps.store.get(id);
    if (profile === undefined) return;
    const stillCurrent = (): boolean => this.#switcher.isCurrent(generation) && restore.stillSignedOut();
    const canReadSaved = (): boolean => stillCurrent() && !this.#declinedNow();
    this.#restoring = current;
    try {
      const verdict = await this.#compatible(profile);
      if (!stillCurrent()) return;
      const stateChanged = this.#verdict?.state !== verdict.state;
      this.#setVerdict(verdict);
      if (stateChanged) this.#deps.onNoticeChange?.();
      if (!permits(verdict.state)) {
        // A revocation notice raised by this retry's own writes stays
        // (issue #3002): one under a hold replaced a sign-in unsent.
        if (this.#notice !== 'revocation-unsent' && this.#notice !== 'revocation-unconfirmed') this.#setNotice(null);
        // Still no answer: a kept sign-in stays kept, and is asked for again.
        if (verdict.state === 'unreachable') this.#noteUnreachable(profile);
        // Check again can discover an unsupported release while the retry is
        // idle or waiting on a faster step. A running retry schedules itself.
        if (verdict.state === 'unsupported' && this.#mayHaveKept(profile)
          && (this.#retrying === null || (stateChanged && this.#retrying.timer !== null))) {
          this.#startRestoreRetry(current, generation);
        }
        if (!blocked) restore.apply(null);
        return;
      }
      let token = this.#held.get(id) ?? null;
      if (token === null && !this.#signedOut.has(id) && canReadSaved()) {
        const saved = await this.#readSaved(profile, canReadSaved);
        if (canReadSaved()) token = saved;
      }
      if (stillCurrent() && (token !== null || blocked)) {
        this.#defaultKeep = token !== null || this.#storage.kind === 'protected';
        restore.apply(token);
      }
    } finally {
      if (this.#restoring === current) this.#restoring = null;
    }
  }

  async recover(): Promise<ProfilesView> {
    try {
      await this.#deps.store.recover();
    } catch {
      this.#deps.log('conch-desktop: could not set the damaged profiles.json aside; nothing was changed');
    }
    return this.view();
  }

  // close runs the teardown for the app's end. A sign-in this run holds that
  // is kept nowhere (an operator's for this window only, or a member's not
  // kept, by choice or because storage could not keep it) ends with the app:
  // minted in this run, its token never left main, so no client can use it
  // again, and it is revoked at its own profile's origin
  // (issue #3019). The one in force goes as sign-out's does, after the
  // sockets close and before the requests are aborted; one held in memory for
  // another profile, through revokeStored, once the window is gone. A
  // credential the profile's entry may hold (#mayHold) is kept, and never
  // revoked here; nor is one this run did not mint (#notMinted): one that
  // came in pasted, which another holds, or one restored from the vault.
  // From the start of close() no vault write is issued (#closing), so a
  // Retry in flight cannot keep what is revoked here; a write issued before
  // it still counts as pending, and its credential as kept (and setKeep
  // leaves what it stores in place, issue #3033), unless main has marked
  // that held sign-in unkept (issue #3096, below). Best effort, and the
  // wait is one revoke bound however many there are, so an unreachable or
  // unsupported server does not hold the quit. One fixed log line each,
  // never the credential.
  async close(): Promise<void> {
    this.#stopRestoreRetry();
    const ending: Promise<'ended' | 'unconfirmed' | 'unsent'>[] = [];
    const ended = new Set<string>();
    // A sign-in held in memory and marked unkept is one main chose not to
    // keep, and whose entry it has deleted or is deleting (dropUnkept), or
    // will delete once its write answers (issue #3096): it is ended even
    // while the entry may still hold it. Otherwise a delete that lands after
    // quit would leave it neither kept nor ended. One that the entry still
    // holds after all is then ended there too: the next start asks for a
    // sign-in.
    const unkept = (id: string, token: string): boolean => this.#unkept.has(id) && this.#held.get(id) === token;
    const end = (id: string, token: string, revoke: () => Promise<'ended' | 'unconfirmed' | 'unsent'>): void => {
      if (ended.has(token) || (this.#mayHoldNow(id, token) && !unkept(id, token)) || this.#notMinted.has(digestOf(token))) return;
      ended.add(token);
      ending.push(Promise.resolve().then(revoke).catch(() => 'unsent' as const));
    };
    this.#closing = true;
    await this.#switcher.close({
      reason: 'quit',
      afterSockets: (old) => {
        const token = old.token();
        if (old.profileId !== null && token !== null) end(old.profileId, token, () => old.signOut());
        if (this.#windowOnly === old) this.#windowOnly = null;
      },
    });
    // Judged after the window is gone: the one in force is in ended, and a
    // switch in flight at quit has left its profile's held sign-in here.
    for (const [id, token] of this.#held) {
      const origin = this.#deps.store.get(id)?.origin;
      if (origin !== undefined) end(id, token, () => this.#deps.revokeStored(origin, token));
    }
    this.#held.clear();
    const bound = this.#deps.revokeBoundMs ?? REVOKE_BOUND_MS;
    const outcomes = await Promise.all(ending.map(async (revoke) => {
      const r = await within(revoke, bound);
      return r.done ? r.value : 'unconfirmed' as const;
    }));
    // One fixed line each, from the closed revocation vocabulary.
    for (const revoked of outcomes) this.#deps.log(`conch-desktop: a sign-in not kept was ended at quit: ${revoked}`, { ring: true });
  }
}

export interface ProfilesChangedTarget {
  // The owned web contents' send, or null when there is no live window.
  readonly contents: () => { send(channel: string, message: typeof PROFILES_CHANGED): void } | null;
  readonly gate: () => DocumentGate;
}

// deliverProfilesChanged tells the owned page, once its current document has
// committed, that the saved profiles changed (issue #3444). The message holds
// nothing of them: the page asks profiles. A page that is not there yet reads
// the view when it mounts.
export function deliverProfilesChanged(target: ProfilesChangedTarget): void {
  const contents = target.contents();
  const gate = target.gate();
  if (contents === null || !gate.shows(gate.generation)) return;
  contents.send(PROFILES_EVENTS, PROFILES_CHANGED);
}
