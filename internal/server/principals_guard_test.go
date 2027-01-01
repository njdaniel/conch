package server

import (
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestPrincipalReadsStayBehindTheMayKnowPredicate is the structural half of
// the "written once" rule for who a viewer may know (issue #988, design
// §13.2, ADR-014). Which principals a viewer may know is decided by one SQL
// fragment in store/directory.go (knowsCond, through knownPrincipalsSQL), and
// every read of the principals table that can show a member another
// principal goes through it. The test parses internal/server/store and finds
// every function holding a SQL string that selects from or joins principals;
// each must be listed in principalReads with how many such strings it holds
// and the reason it may. A new query over principals is not listed, so it
// fails until its author says which kind it is, which is the moment to ask
// whether it needs the predicate:
//
//   - readPredicate: the readers of the predicate itself. Each must name the
//     fragment (a function that stops naming it fails).
//   - readGated: rows that are a channel's own members, sessions or authors,
//     or a principal a channel write names, reached only behind the channel
//     gate (404 to a non-member) or the message visibility function. Everyone
//     on such a list shares that channel with the viewer, so the predicate is
//     satisfied by the gate.
//   - readOperatorOrMaker: reached only by operator routes (accessOperator or
//     a held permission), or by the maker of a link reading their own joiners
//     (O14b).
//   - readOwnOrInternal: the caller's own row, identity and credential
//     checks, and bookkeeping that is never served to a member.
//
// A listed entry that no longer matches the code fails too. The listing is
// the real guard: it makes every new query over principals say what it is.
// The tripwire for a second copy of the shared-channel clause outside the
// fragment is only a backstop: it keys on the fragment's aliases (m1, m2), so
// a copy written with other aliases is caught by the listing, not by it.
type principalReadKind int

const (
	readPredicate principalReadKind = iota + 1
	readGated
	readOperatorOrMaker
	readOwnOrInternal
)

type principalRead struct {
	file, fn string
	n        int
	kind     principalReadKind
}

var principalReads = []principalRead{
	// #2926: the bot read contract. A bot's own name and disabled state,
	// for the mention rule and its standing; whether a whisper's recipients
	// include another agent, which is never shown; and the authors of the
	// context a bot is answered, each the author of a message the bot and
	// the trigger's author can both see.
	{"store/bot_contract.go", "botStandingTx", 1, readOwnOrInternal},
	{"store/audience.go", "botInvokesTx", 1, readOwnOrInternal},
	{"store/audience.go", "botContextAuthorsTx", 1, readGated},
	// #3189: channel notices. A notice keeps the name its bot had when it
	// was written, a principal a channel write names, served only behind
	// the channel gate; and the reader's own disabled state.
	{"store/channel_notices.go", "insertBotNoticeTx", 1, readGated},
	{"store/channel_notices.go", "Store.ListChannelNotices", 1, readOwnOrInternal},
	// #1330: the admin door's target name, read only after the caller is
	// found to hold the catalog permission (an operator's, or an AI
	// administrator's grant), and at the run by the agent that asked.
	{"store/admin_actions.go", "adminTargetNameTx", 1, readOperatorOrMaker},
	{"store/approvals.go", "Store.castDecision", 2, readGated},
	{"store/approvals.go", "Store.countHoldersTx", 1, readGated},
	// #851: the ban list, behind the channel-manager class (an owner, an
	// operator holding manage_channels, or a manager of the channel), and a
	// manager's ban target, a member of the channel it manages.
	{"store/bans.go", "Store.ListChannelBans", 1, readOperatorOrMaker},
	// #3607: the list of voice mutes, behind the same class; besides them the
	// manager of a temporary room's lobby, who is told the name of nobody they
	// may not know.
	{"store/voice_mutes.go", "Store.ListVoiceMutes", 1, readOperatorOrMaker},
	// #2017, #2018: a DM's peer, only when the caller may know it by
	// knownPrincipalsSQL and it is not hidden or an ended guest; any other
	// id is the same ErrPrincipalNotFound as one never issued. For a pair
	// the caller cannot see, the same statement uses PutBlock's predicate
	// (listedPrincipalSQL), so an unlisted target is a 404 on both routes (#2099).
	{"store/dm.go", "openDMTx", 1, readPredicate},
	// #2018: the DM policy. Whether a viewer may know a target and whether a
	// conversation's peer is shown by name answer a yes or a no by the
	// directory's rule; the per-person switch is one bit; SetDMAllowed is
	// the operator's switch, behind manage_members, as SetVoiceAllowed.
	{"store/dm_policy.go", "dmMayKnowTx", 1, readPredicate},
	{"store/dm_visibility.go", "pendingMissedCallCandidates", 1, readPredicate},
	// dmPeerFormerTx: the former-member label of a pair's peer (Decision 11).
	// Gated by pair membership, not by the directory's rule: an enabled peer
	// is named whatever knownPrincipalsSQL says (p.disabled_at IS NULL OR
	// cond), so a pair member reads one bit about a peer they may no longer
	// know, as the design intends (#2096 review).
	{"store/dm_policy.go", "dmPeerFormerTx", 1, readGated},
	// dmFillPeerTx reads the name of a visible conversation's non-former
	// peer. Pair membership gates the read. Empty conversations also require
	// knownPrincipalsSQL, while a message preserves the name under Decision 11.
	{"store/dm_visibility.go", "dmFillPeerTx", 1, readGated},
	{"store/dm_policy.go", "dmPrincipalAllowedTx", 1, readOwnOrInternal},
	{"store/dm_policy.go", "Store.SetDMAllowed", 2, readOperatorOrMaker},
	// #1832: a block's target, only when the owner may know it by
	// knownPrincipalsSQL (the directory's rule) and it is not hidden; since
	// #2099 through listedPrincipalSQL, which a new-pair OpenDM shares.
	{"store/blocks.go", "Store.PutBlock", 1, readPredicate},
	{"store/bans.go", "managerBanTargetTx", 1, readOperatorOrMaker},
	{"store/audience.go", "listChannelAuthors", 1, readGated},
	// #2836: a translation waiter's own standing (enabled, not hidden, its
	// kind), re-checked before each provider call and delivery; never served.
	{"store/audience.go", "translationReaderStandsTx", 1, readOwnOrInternal},
	// #1828: recheck only the removing caller’s kind under the write lock.
	{"store/audience.go", "Store.removeMessage", 1, readOwnOrInternal},
	// #1282: the humans who hold a message of an author that ListChannelAuthors
	// would name it for, decided per reader by messageVisible; the ids go only
	// to the hide signal, never to a member.
	{"store/audience.go", "Store.AuthorReaders", 1, readGated},
	// #1713: the reader's own current name, to match "@name" in the feed.
	{"store/audience.go", "Store.ListPendingNotifications", 1, readOwnOrInternal},
	{"store/notifications.go", "Store.ListPendingNotificationsV2", 1, readOwnOrInternal},
	// The DM sender checks liveness and provenance and returns registration
	// targets to the push worker, with no principal metadata in the wake.
	{"store/dm_visibility.go", "Store.DMPushTargets", 1, readOwnOrInternal},
	// #2240: the missed-call wake reads the callee's own credential and
	// generation, and returns only registration targets.
	{"store/dm_visibility.go", "Store.MissedCallPushTargets", 1, readOwnOrInternal},
	// #2867: the ring and end-of-ringing wakes read the callee's own
	// credential, kind and generation, and return only registration targets.
	{"store/dm_visibility.go", "Store.RingingCallPushTargets", 1, readOwnOrInternal},
	// #1715: the push sender's target query reads each candidate's name (for
	// the mention rule), kind, disabled, hidden and generation, to decide whom
	// to wake. It serves nothing: a wake carries only a registration id.
	{"store/audience.go", "pushCandidatesSQL", 1, readOwnOrInternal},
	// #1715: the check before a retry: the registration's credential is live,
	// which reads its principal's generation. It returns a yes or a no.
	{"store/push_registrations.go", "Store.PushRegistrationLive", 1, readOwnOrInternal},
	// #2030: whether a credential's principal is a live, enabled human and not
	// a guest. It is asked of the caller's own credential and, for an invite,
	// of the callee's principal as one yes or no folded into "unavailable"
	// (ADR-017 Decision 10, after the contact policy has passed): it names
	// nobody and returns no row of principals.
	{"store/private_call.go", "privateCallCredentialLive", 1, readOwnOrInternal},
	// #1714: compares credentials' generations with their principal's, to end
	// the registrations of dead credentials; reads no name and serves no one.
	{"store/push_registrations.go", "endGenerationDeadPushTx", 1, readOwnOrInternal},
	// #1714: the liveness join of a registration's write, over the caller's
	// own credential and its principal's generation; names nothing.
	{"store/push_registrations.go", "Store.CreatePushRegistration", 1, readOwnOrInternal},
	{"store/push_registrations.go", "Store.ReplacePushTarget", 1, readOwnOrInternal},
	// #1713: the sweep compares a credential's generation with its principal's; never served.
	{"store/notifications.go", "sweepNotificationPreferencesTx", 1, readOwnOrInternal},
	// #1202: managers on the ?scope=all listing, for holders of manage_channels.
	{"store/channels_self.go", "Store.channelDirectoryAll", 1, readOperatorOrMaker},
	// #1150: the last-member count, never served to anyone.
	{"store/channels_self.go", "Store.LeaveChannel", 1, readOwnOrInternal},
	{"store/community.go", "isMemberTx", 1, readOwnOrInternal},
	// #3252: whether an id may be previewed, a person or an enabled agent;
	// reached only by the preview step, after the caller holds
	// manage_members and manage_channels.
	{"store/preview.go", "Store.IsPreviewTarget", 1, readOperatorOrMaker},
	{"store/community.go", "migrateToCommunity", 1, readOwnOrInternal},
	{"store/credentials.go", "Store.ListCredentials", 1, readOwnOrInternal},
	{"store/credentials.go", "Store.ListLiveCredentials", 1, readOwnOrInternal},
	{"store/credentials.go", "Store.RotateCredential", 2, readOwnOrInternal},
	{"store/credentials.go", "Store.RenewCredential", 2, readOwnOrInternal},
	{"store/credentials.go", "Store.createCredential", 1, readOwnOrInternal},
	{"store/credentials.go", "Store.revokeCredential", 1, readOwnOrInternal},
	{"store/credentials.go", "insertCredentialTx", 1, readOwnOrInternal},
	// #2596: whether a viewer may see a picture is the name's rule: the
	// directory's predicate, or the authors route's clause (an author of a
	// message the viewer may read, authoredReadableSQL in audience.go).
	{"store/avatars.go", "avatarVisibleTx", 1, readPredicate},
	// #2596: the caller's own hash, for whoami.
	{"store/avatars.go", "Store.AvatarHash", 1, readOwnOrInternal},
	// #3790: whether anyone shows a badge, never served; and who may know one
	// of those who do, for the signal.
	{"store/profile_badges.go", "badgeWatchTx", 2, readPredicate},
	// #3790: the badges of the member an add or a join has just answered with.
	{"store/profile_badges.go", "Store.WornBadges", 1, readGated},
	{"store/directory.go", "directoryKnowersTx", 1, readPredicate},
	{"store/directory.go", "Store.DirectoryMembershipAudience", 2, readPredicate},
	// Store.ListDirectory and Store.ListDirectoryForAgent (issue #3152)
	// both read through it.
	{"store/directory.go", "listDirectoryTx", 1, readPredicate},
	{"store/directory.go", "mayKnowTx", 1, readPredicate},
	{"store/disable.go", "liveOperatorCredentialsTx", 2, readOwnOrInternal},
	{"store/disable.go", "principalState", 1, readOperatorOrMaker},
	{"store/issued.go", "backfillIssuedBy", 2, readOwnOrInternal},
	{"store/issued.go", "issuedRowsTx", 2, readOperatorOrMaker},
	{"store/guests.go", "conversionPolicyTx", 1, readOwnOrInternal},
	{"store/guests.go", "liveGuestTx", 1, readOwnOrInternal},
	{"store/guests.go", "reservedGuestNamesTx", 1, readOwnOrInternal},
	{"store/hide.go", "Store.HideTargets", 2, readOperatorOrMaker},
	{"store/hide.go", "adminPrincipalsTx", 1, readOperatorOrMaker},
	{"store/hide.go", "reportReservedNames", 1, readOperatorOrMaker},
	{"store/hooks.go", "Store.CreateHookWithFormat", 1, readOwnOrInternal},
	{"store/hooks.go", "Store.ListHooks", 1, readOwnOrInternal},
	{"store/hooks.go", "Store.RevokeHook", 1, readOwnOrInternal},
	{"store/interventions.go", "Store.CreateIntervention", 1, readGated},
	{"store/invites.go", "Store.CloseInvite", 1, readOperatorOrMaker},
	{"store/invites.go", "Store.CreateInvite", 1, readOperatorOrMaker},
	{"store/invites.go", "Store.InviteJoiners", 1, readOperatorOrMaker},
	{"store/invites.go", "Store.Invitees", 1, readOperatorOrMaker},
	{"store/invites.go", "Store.ListInvites", 1, readOperatorOrMaker},
	{"store/invites.go", "setMayInviteTx", 2, readOperatorOrMaker},
	{"store/invites.go", "Store.invitedBy", 1, readOperatorOrMaker},
	{"store/invites.go", "usableInviteTx", 1, readOperatorOrMaker},
	{"store/invites_v2.go", "Store.CreateMemberLink", 1, readOperatorOrMaker},
	// The requester's own new link, read back after the claim (issue #2949).
	{"store/member_link_requests.go", "Store.ClaimMemberLinkRequest", 1, readOperatorOrMaker},
	// The FROM clause of every request read (MemberLinkRequestByApproval,
	// ListMemberLinkRequests, the claim): the requester's own requests, or a
	// holder of manage_members reading all; the braking operator is kept from
	// anyone else by the handlers (issue #2949).
	{"store/member_link_requests.go", "memberLinkRequestFromSQL", 1, readOperatorOrMaker},
	{"store/invites_v2.go", "Store.ListMemberLinks", 1, readOperatorOrMaker},
	{"store/invites_v2.go", "inviteJoinersTx", 1, readOperatorOrMaker},
	{"store/manifests.go", "Store.CountAgentsWithoutManifest", 1, readOperatorOrMaker},
	// #2307: the deciders named when a manifest write is refused, shown only
	// to the writer of a manifest (an operator, or the host).
	{"store/manifests.go", "decidersHoldManageMembersTx", 1, readOperatorOrMaker},
	// The kind of the agent a manifest is written for (moved here from
	// PutAgentManifestRevoking by issue #3151, which runs it for the write
	// and again for a scope request's own transaction).
	{"store/manifests.go", "prepareManifestWriteTx", 1, readOwnOrInternal},
	// The FROM clause of every agent scope request read (issue #3151): the
	// agent's and the writer's names, shown to the writer of their own
	// requests, or to a holder of manage_members reading all.
	{"store/agent_scope_requests.go", "agentScopeRequestFromSQL", 1, readOperatorOrMaker},
	// #2925: the kind of the agent a bot profile is written for, behind
	// manage_members, as the manifest's.
	{"store/bot_profiles.go", "Store.PutBotProfile", 1, readOperatorOrMaker},
	// #2286: the subset rule reads a target's kind and an issuer's owner mark
	// to decide a refusal; neither is returned to anyone.
	{"store/act_as_subset.go", "agentGrantTx", 1, readOwnOrInternal},
	{"store/act_as_subset.go", "ownerMarkTx", 1, readOwnOrInternal},
	{"store/members.go", "Store.AddChannelMemberIfAbsent", 1, readGated},
	{"store/members.go", "Store.CanDecideApprovals", 1, readGated},
	{"store/members.go", "Store.listChannelMembers", 1, readGated},
	{"store/members.go", "Store.ManagesChannel", 1, readGated},
	{"store/members.go", "Store.RemoveChannelMember", 1, readGated},
	{"store/members.go", "channelMemberTx", 1, readGated},
	{"store/mode.go", "operatorsWithoutAuthenticatorTx", 1, readOwnOrInternal},
	{"store/mode.go", "endPasswordOnlyTx", 1, readOwnOrInternal},
	{"store/operator_auth.go", "Store.CompleteTOTPLogin", 1, readOwnOrInternal},
	{"store/operator_auth.go", "Store.PendingLoginOf", 1, readOwnOrInternal},
	{"store/operator_auth.go", "Store.RedeemSetupToken", 1, readOwnOrInternal},
	{"store/operator_auth.go", "issueSetupTokenTx", 1, readOwnOrInternal},
	// #2042: the name of the principal who made a link, written into the
	// notice of the member whose password it set, in the transaction that
	// sets it; the member reads their own notice, which carries only that
	// name, and no list of principals.
	{"store/account_notices.go", "noticePasswordSetByLinkTx", 1, readOwnOrInternal},
	// #3158: the names a standing join notice carries (who added, who was
	// added, the issuer of the credential used), written into notices for
	// the channel's managers or, with none, the owners: each already sees
	// the channel and the write that names them. The recipients query
	// returns ids for the write and is served to nobody. The writer is
	// writeStandingNoticeOnTx (behind writeStandingNoticeTx), shared by adds,
	// landings (#3208) and self-joins on standing (#3220).
	{"store/account_notices.go", "writeStandingNoticeOnTx", 1, readGated},
	{"store/account_notices.go", "standingNoticeRecipientsTx", 2, readOwnOrInternal},
	{"store/passwords.go", "loginCandidate", 1, readOwnOrInternal},
	// #1361: migration 44 asks only whether any principal exists.
	{"store/camera_default.go", "pinCameraOff", 1, readOwnOrInternal},
	// #2674: migration 69 likewise asks only whether any principal exists.
	{"store/setup_choice_migration.go", "freezePermissions", 1, readOwnOrInternal},
	// #3147: whether a membership's actor is an ordinary manager of the
	// channel, for the via a write records; and migration 80's backfill,
	// which reads each principal's creation time and invite. Neither is
	// served to anyone: via is shown only through the member list's gate.
	{"store/membership_via.go", "ordinaryManagerTx", 1, readOwnOrInternal},
	{"store/membership_via.go", "backfillMembershipVia", 1, readOwnOrInternal},
	// #3157: the lifetime channel cap's migration likewise asks only
	// whether any principal exists.
	{"store/channel_cap_migration.go", "recordChannelCapNoCap", 1, readOwnOrInternal},
	// #3159: the member profile's labelling likewise asks only whether any
	// principal exists.
	{"store/profile_migration.go", "labelMemberProfile", 1, readOwnOrInternal},
	{"store/passwords.go", "Store.PasswordSubject", 1, readOwnOrInternal},
	{"store/passwords.go", "bumpAuthGenerationTx", 1, readOwnOrInternal},
	{"store/passwords.go", "callerCredentialTx", 1, readOwnOrInternal},
	{"store/passwords.go", "recentAuthTx", 1, readOwnOrInternal},
	// Passkeys (issue #3084): the registrant's own row and handle, and the
	// host's start-up and restore list of operators left with nothing.
	{"store/passkeys.go", "passkeyRegistrantTx", 1, readOwnOrInternal},
	{"store/passkeys.go", "userHandleTx", 1, readOwnOrInternal},
	{"store/passkeys.go", "setupUnfinishedTx", 1, readOwnOrInternal},
	{"store/passkeys.go", "operatorFactorRequiredTx", 1, readOwnOrInternal},
	{"store/passwords.go", "recheckLoginTx", 1, readOwnOrInternal},
	{"store/passwords.go", "recoveryUnfinishedTx", 1, readOwnOrInternal},
	{"store/permissions.go", "auditLinkSuspensionsTx", 1, readOwnOrInternal},
	{"store/permissions.go", "initializePermissions", 1, readOwnOrInternal},
	{"store/queries.go", "ownerProtectedTx", 1, readOwnOrInternal},
	{"store/queries.go", "principalByExternalRefTx", 1, readOperatorOrMaker},
	{"store/queries.go", "queryPrincipal", 1, readOwnOrInternal},
	{"store/reactions.go", "reactionReaderTx", 1, readGated},
	{"store/rename.go", "Store.serverNameHoldersTx", 1, readOwnOrInternal},
	{"store/rename.go", "fillNameKeys", 1, readOwnOrInternal},
	{"store/recovery_requests.go", "Store.ListRecoveryRequests", 1, readGated},
	{"store/recovery_requests.go", "noticeRecoveryRequestTx", 1, readOwnOrInternal},
	{"store/reports.go", "Store.ProblemReportRedaction", 1, readOperatorOrMaker},
	{"store/kept_sign_in.go", "Store.renewKeptOperatorSignIn", 1, readOwnOrInternal},
	{"store/resolve.go", "credentialLiveTx", 1, readOwnOrInternal},
	{"store/resolve.go", "Store.resolveCredential", 1, readOwnOrInternal},
	{"store/restore.go", "Store.InvalidateRestored", 1, readOwnOrInternal},
	{"store/roles.go", "Store.BootstrapOperatorWith", 1, readOwnOrInternal},
	{"store/roles.go", "reportPromotedOwners", 1, readOperatorOrMaker},
	// #3148: agent sponsors. Eligibility and the owner fallback decide a
	// sponsor and serve no row; the backfill is the migration's; the pause
	// lists a lost sponsor's agents and the owners to tell, from the
	// owner-only and operator routes that change a principal.
	{"store/sponsors.go", "sponsorEligibleTx", 1, readOwnOrInternal},
	{"store/sponsors.go", "lowestEligibleOwnerTx", 1, readOwnOrInternal},
	{"store/sponsors.go", "agentSponsorEligibleTx", 1, readOwnOrInternal},
	{"store/sponsors.go", "backfillAgentSponsors", 1, readOwnOrInternal},
	{"store/sponsors.go", "pauseAgentsOfLostSponsorTx", 2, readOperatorOrMaker},
	{"store/sponsors.go", "agentMayActTx", 1, readOwnOrInternal},
	// #3150: the grant ceiling. The agent's sponsor and whether it is an
	// eligible owner, for the at-use and at-write checks; the agent's name
	// on the notice to the owners and the sponsor, who may each read it,
	// never served to the change's actor; and the upgrade's moves, written
	// by the migration.
	{"store/sponsor_ceiling.go", "agentCeilingSponsorTx", 2, readOwnOrInternal},
	{"store/sponsor_ceiling.go", "reconcileAgentCeilingTx", 2, readOwnOrInternal},
	{"store/sponsor_ceiling.go", "reassignOverCeilingAgents", 2, readOwnOrInternal},
	{"store/runs.go", "principalUsableInChannelTx", 1, readGated},
	{"store/sessions.go", "Store.CreateSession", 1, readOwnOrInternal},
	{"store/sessions.go", "Store.ListChannelSessions", 1, readGated},
	{"store/sessions.go", "Store.OnlinePrincipals", 1, readGated},
	{"store/sessions.go", "Store.OwnedSession", 1, readOwnOrInternal},
	{"store/sessions.go", "sessionByIDTx", 1, readOwnOrInternal},
	{"store/sign_in_links.go", "Store.CloseSignInLink", 1, readOwnOrInternal},
	{"store/sign_in_links.go", "Store.CreateConversionPermit", 1, readOwnOrInternal},
	{"store/sign_in_links.go", "Store.CreateDeviceLink", 1, readOwnOrInternal},
	{"store/sign_in_links.go", "createSignInLinkTx", 1, readOwnOrInternal},
	{"store/sign_in_links.go", "liveSignInLinkTx", 1, readOwnOrInternal},
	{"store/sign_in_links.go", "signInLinkCredentialLifetimeTx", 1, readOwnOrInternal},
	{"store/voice.go", "Store.invalidVoiceRooms", 1, readOperatorOrMaker},
	// #3243: which of a room's holders, and of the ids LiveKit or a socket
	// named, are agents. Ids alone, for the enforcement; nobody is served
	// them.
	{"store/agent_voice_holders.go", "invalidAgentHoldersTx", 1, readOwnOrInternal},
	{"store/agent_voice_holders.go", "Store.AgentsAmong", 1, readOwnOrInternal},
	{"store/voice_permission.go", "setVoiceAllowedTx", 2, readOperatorOrMaker},
	// #3236: whether anyone but an agent joined a temporary room since it was
	// seen empty, or is connected to it: kinds by id, never served.
	{"store/temporary_room_lifecycle.go", "Store.CloseEmptyTemporaryRoom", 1, readOwnOrInternal},
	{"store/temporary_room_lifecycle.go", "Store.HoldsTemporaryRoomOpen", 1, readOwnOrInternal},
	// #3250: a permission write's dry run. The snapshot reads every
	// person's holdings and the links' makers, by id, never served; the
	// names it may give go through the caller's may-know view.
	{"store/permissions_dry_run.go", "Store.dryRunSnapshotTx", 2, readOwnOrInternal},
	{"store/permissions_dry_run.go", "dryRunViewTx", 1, readPredicate},
	// #3235: how many members of a temporary room hold a place, which leaves
	// the disabled ones out. A count for the capacity check, never served.
	{"store/temporary_room_access.go", "roomHasPlaceTx", 1, readOwnOrInternal},
	// #3662: whether the member an add names is an agent, in the write itself;
	// nothing of the row is answered.
	{"store/temporary_room_access.go", "addSelfJoinedAgentTx", 1, readOwnOrInternal},
}

// predicateNames are the identifiers a readPredicate function must use.
var predicateNames = map[string][]string{
	"listDirectoryTx":                   {"knownPrincipalsSQL"},
	"avatarVisibleTx":                   {"knownPrincipalsSQL", "authoredReadableSQL"},
	"mayKnowTx":                         {"knownPrincipalsSQL"},
	"directoryKnowersTx":                {"knowsCond"},
	"badgeWatchTx":                      {"knowsCond"},
	"Store.DirectoryMembershipAudience": {"knowsCondExcept"},
	"Store.PutBlock":                    {"listedPrincipalSQL"},
	"openDMTx":                          {"knownPrincipalsSQL", "listedPrincipalSQL"},
	"dmMayKnowTx":                       {"knownPrincipalsSQL"},
	"pendingMissedCallCandidates":       {"knownPrincipalsSQL"},
	"dmPeerFormerTx":                    {"knownPrincipalsSQL"},
	"dmFillPeerTx":                      {"knownPrincipalsSQL"},
	"dryRunViewTx":                      {"knownPrincipalsSQL"},
}

var selectsPrincipals = regexp.MustCompile(`(?i)\b(from|join)\s+principals\b`)

func TestPrincipalReadsStayBehindTheMayKnowPredicate(t *testing.T) {
	type key struct{ file, fn string }
	found := map[key]int{}
	uses := map[key]map[string]bool{}
	authoritySources(t, func(_ *token.FileSet, rel string, file *ast.File) {
		if !strings.HasPrefix(rel, "store/") {
			return
		}
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			k := key{rel, funcName(fd)}
			ast.Inspect(fd, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.BasicLit:
					if x.Kind != token.STRING {
						return true
					}
					if selectsPrincipals.MatchString(x.Value) {
						found[k]++
					}
					// The shared-channel clause is written once, in
					// store/directory.go.
					if rel != "store/directory.go" && strings.Contains(x.Value, "m1.principal_id") && strings.Contains(x.Value, "m2.principal_id") {
						t.Errorf("%s: %s repeats the shared-channel clause of the may-know predicate; use knownPrincipalsSQL", rel, k.fn)
					}
				case *ast.Ident:
					if uses[k] == nil {
						uses[k] = map[string]bool{}
					}
					uses[k][x.Name] = true
				}
				return true
			})
		}
	})
	if len(found) < 40 {
		t.Fatalf("only %d functions read principals; the scan is not finding the store", len(found))
	}
	listed := map[key]principalRead{}
	for _, e := range principalReads {
		k := key{e.file, e.fn}
		if _, dup := listed[k]; dup {
			t.Errorf("principalReads lists %s %s twice", e.file, e.fn)
		}
		listed[k] = e
	}
	for k, n := range found {
		e, ok := listed[k]
		switch {
		case !ok:
			t.Errorf("%s: %s reads the principals table (%d statement(s)) and is not in principalReads. If a member can be shown another principal by it, it goes through knownPrincipalsSQL; otherwise list it with the kind of read it is.", k.file, k.fn, n)
		case e.n != n:
			t.Errorf("%s: %s holds %d principals statement(s), principalReads says %d: look at the new one, then correct the entry", k.file, k.fn, n, e.n)
		}
	}
	var stale []string
	for k, e := range listed {
		if _, ok := found[k]; !ok {
			stale = append(stale, e.file+" "+e.fn)
		}
	}
	slices.Sort(stale)
	for _, s := range stale {
		t.Errorf("principalReads entry no longer matches the code: %s. Remove or correct it.", s)
	}
	for _, e := range principalReads {
		if e.kind != readPredicate {
			continue
		}
		want, ok := predicateNames[e.fn]
		if !ok {
			t.Errorf("%s is listed readPredicate but predicateNames does not say which fragment it must use", e.fn)
			continue
		}
		for _, name := range want {
			if !uses[key{e.file, e.fn}][name] {
				t.Errorf("%s is a reader of the may-know predicate and no longer uses %s", e.fn, name)
			}
		}
	}
	listedUses := uses[key{"store/blocks.go", "listedPrincipalSQL"}]
	for _, name := range []string{"knownPrincipalsSQL", "knowsCond"} {
		if !listedUses[name] {
			t.Errorf("store/blocks.go: listedPrincipalSQL no longer uses %s", name)
		}
	}
}

// TestPrincipalReadScanCatchesAnUnlistedQuery proves the scan sees a statement
// the way the guard needs: from, join, any case, any spacing, in a string.
func TestPrincipalReadScanCatchesAnUnlistedQuery(t *testing.T) {
	for _, sql := range []string{
		"SELECT name FROM principals WHERE id = ?",
		"select p.name from  principals p",
		"SELECT c.id FROM channel_members c JOIN principals p ON p.id = c.principal_id",
		"SELECT x FROM\n\tprincipals",
	} {
		if !selectsPrincipals.MatchString(sql) {
			t.Errorf("the scan misses %q", sql)
		}
	}
	for _, sql := range []string{
		"SELECT name FROM principals_archive",
		"UPDATE principals SET name = ?",
		"INSERT INTO principals (name) VALUES (?)",
		"SELECT id FROM channel_members",
	} {
		if selectsPrincipals.MatchString(sql) {
			t.Errorf("the scan flags %q, which does not read the table", sql)
		}
	}
}
