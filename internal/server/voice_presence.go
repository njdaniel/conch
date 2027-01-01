package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Voice presence and live enforcement (issue #127, docs/design/voice-control-plane.md
// §5, §6, §7).
//
// A LiveKit token cannot be revoked and an open connection outlives it, so
// conchd watches the rooms. For channel-wide rooms in use, the voicePoller
// asks LiveKit who is in the room, removes anyone who is not a current, enabled,
// human member of the channel, derives who is connected and transmitting, writes
// audit events, and tells presence subscribers when the picture changes. Its
// private media loop handles call rooms separately.
//
// From issue #135 the poller no longer writes a row for every transmission it
// sees. Clients report their presses (voice_transmit.go); each pass hands what
// it saw to the transmit rule (voice_transmit_rule.go), which says what, if
// anything, the audit log needs (docs/design/conch-voice.md §6).
//
// Nothing here puts a token, the API secret or a room name in a log line, an
// audit row, a client-facing error or a presence document. Rooms are named in
// logs by channel id.

const (
	// The pause between passes while any room is in use is drawn at random
	// for every pass (voicePassGap): voicePassGapMin, plus an exponentially
	// distributed time with mean voicePassGapMean, and never more than
	// voicePassGapMax. So the mean is about half a second, and:
	//
	//   - a pass a client has learnt of (presence changes the instant a pass
	//     changes anything) tells it only that the next is at least
	//     voicePassGapMin away, which is short;
	//   - beyond that, how long ago the last pass was says almost nothing
	//     about when the next will be: an exponential wait has no memory;
	//   - no microphone goes unlooked at for longer than voicePassGapMax.
	//
	// The rule the passes feed depends on a client not knowing when the next
	// one is (docs/design/conch-voice.md §6: "Passes are not evenly spaced").
	// With the evenly bounded gap this replaced (350 to 650 ms), 350 ms after
	// every known pass were certain to be unobserved.
	voicePassGapMin  = 100 * time.Millisecond
	voicePassGapMean = 400 * time.Millisecond
	voicePassGapMax  = 1500 * time.Millisecond
	// voiceSweepInterval is how often the room list is re-read to rebuild "in
	// use" (design note §6). With no channel room in use, the channel pass
	// makes no other requests to LiveKit.
	voiceSweepInterval = 30 * time.Second
	// voiceRetiredKeep is how long a retired room's row is kept after LiveKit
	// last listed the room (or after the rotation, if it never did again):
	// each sweep that still finds the room there moves the row's time
	// forward. LiveKit's own tokens for a room last ten minutes after the
	// last connection, so a day is a wide margin, not a tuned value (issue
	// #167).
	voiceRetiredKeep = 24 * time.Hour
	// voiceSessionRecent is how long after a session is issued its room counts
	// as in use: long enough for the token to be used (it is accepted for
	// about 75 seconds) and for the join to show up.
	voiceSessionRecent = 2 * time.Minute
	// voiceBackoffMin and voiceBackoffMax bound the wait between attempts
	// while LiveKit cannot be reached; it doubles from the first to the second.
	voiceBackoffMin = time.Second
	voiceBackoffMax = 30 * time.Second
	// voiceUnreadHold is how long a room that cannot be read, while LiveKit
	// answers, keeps its channel's presence from being available
	// (unreadLocked): several passes that wait for LiveKit's whole time limit,
	// and no longer, because a client offers no Join while it is not available.
	voiceUnreadHold = 15 * time.Second
	// voicePollConcurrency is how many rooms one pass polls at once.
	voicePollConcurrency = 8
	// voiceRemovalDedupe keeps one successful removal from being audited twice
	// when a pass lists the same connection again before LiveKit has dropped
	// it. A new connection by the same identity (a rejoin) is a new removal
	// and is audited: connections are told apart by their join time.
	voiceRemovalDedupe = 5 * time.Second
	// voiceSweepRetry is how soon a sweep is tried again when LiveKit
	// answered but the stored rooms could not be read.
	voiceSweepRetry = time.Second
	// voiceEvictTimeout bounds the immediate LiveKit work done inside an HTTP
	// request (rotating a room and deleting the old one, removing a
	// participant), so a LiveKit that does not answer cannot hold the
	// response for long. Passes and sweeps retry. It is also the bound on
	// each store read a removal hook makes to learn which rooms to call
	// LiveKit for (voicePoller.hookReadTimeout), so that the request answers
	// in a time this file states, whatever the store is doing.
	voiceEvictTimeout = 4 * time.Second
	// voiceRotateLate is what rotateInvalid has for its writes when the
	// caller's limit ran out while the holders were read.
	voiceRotateLate = time.Second
	// voiceMinDelay keeps the loop from spinning if a deadline is already due
	// but its call is being held back.
	voiceMinDelay = 25 * time.Millisecond
)

// Reasons recorded on voice_participant_removed. They name why someone was
// not entitled and never carry the identity LiveKit reported. A revoke-all
// removes nobody by name any more: the rooms its credentials held are rotated
// (issue #161), and voiceReasonCredsRevoked only tells the hook which kind of
// loss it is handling.
const (
	voiceReasonBadIdentity      = "bad_identity"
	voiceReasonUnknownPrincipal = "unknown_principal"
	voiceReasonDisabled         = "disabled"
	voiceReasonNotHuman         = "not_human"
	voiceReasonNotMember        = "not_member"
	voiceReasonMemberRemoved    = "member_removed"
	// voiceReasonModeratorKick: a moderator removed the person from voice only
	// (docs/design/moderation.md §4); their membership is unchanged.
	voiceReasonModeratorKick = "moderator_kick"
	voiceReasonPrincipalOff  = "principal_disabled"
	voiceReasonCredsRevoked  = "credentials_revoked"
	// voiceReasonShareUnclaimed: a participant published a screen share
	// without holding the room's share, and its sources could not be
	// withdrawn (voice_share.go).
	voiceReasonShareUnclaimed = "share_unclaimed"
	// voiceReasonShareNotWithdrawn: a share that ended (stopped, gone idle)
	// was still published and its sources could not be withdrawn.
	voiceReasonShareNotWithdrawn = "share_not_withdrawn"
	// voiceReasonCameraUnclaimed: a participant published a camera without
	// holding a camera claim, or a track whose kind and declared source
	// disagree, and it could not be withdrawn (voice_camera.go, ADR-015).
	voiceReasonCameraUnclaimed = "camera_unclaimed"
	// voiceReasonCameraNotWithdrawn: a camera claim that ended was still
	// published and its source could not be withdrawn.
	voiceReasonCameraNotWithdrawn = "camera_not_withdrawn"
	// voiceReasonVoiceOff: the principal no longer holds voice (issue #437's
	// voice_allowed).
	voiceReasonVoiceOff = "voice_not_allowed"
	// voiceReasonGuestEnded: a guest whose visit is past its deadline or
	// ended (issue #705), refused at the next pass without waiting for the
	// sweep.
	voiceReasonGuestEnded = "guest_ended"
	// voiceReasonIdentityMismatch: an agent's connection that LiveKit lists
	// without the marks conchd gives an agent's (agent_voice_marks.go). Never
	// a person's. Nothing was taken from the agent.
	voiceReasonIdentityMismatch = "identity_mismatch"
)

// voiceSeen is the poller's view of one connected principal and the controls
// the principal reported for that connection.
type voiceSeen struct {
	joinedAt time.Time
	// joinedKnown is whether joinedAt came from LiveKit rather than being
	// the time conchd first saw the participant.
	joinedKnown bool
	// reportedJoin is LiveKit's own time for the connection as the last pass
	// read it, zero when it gave none. It orders the people who may become a
	// temporary room's owner (temporary_room_owner.go), so conchd's clock is
	// never put in its place.
	reportedJoin time.Time
	transmitting bool
	// viaViewer says the person is in the room only as p<id>.view: there is
	// no p<id>, so no microphone to observe, and joinedAt is the viewer's.
	viaViewer bool
	// agent says the pass that found them found an agent, whose joins and
	// leaves have an account of their own (agent_voice_audit.go).
	agent bool
	// These control settings belong to this connection. The observed track
	// state above still feeds the transmit audit rule independently.
	participantSID, presenceOwner string
	presenceRevision              int64
	muted, deafened               bool
	presenceGrace                 int
	presenceGraceUsed             bool
}

// presenceTransmitting gives the SDK time to enact a reported silence. Two
// polls later the observed microphone wins even if the controls stay set.
func (s voiceSeen) presenceTransmitting() bool {
	return s.transmitting && (s.presenceGrace == 0 || !s.muted && !s.deafened)
}

// voiceCompanion is what the poller last saw of a person's suffixed
// participants in one room (issue #932): which are listed, and, for a
// p<id>.screen with no p<id> in the room, since which pass.
type voiceCompanion struct {
	screen, view bool
	// orphanSince is the first pass in an unbroken run of passes that listed
	// the companion with no p<id>; zero when the person is there.
	orphanSince time.Time
}

// voiceRoomState is the poller's memory of one stored voice room. All fields
// except the immutable id, name and channelID, and the two locks of its own, are
// guarded by voicePoller.mu.
type voiceRoomState struct {
	id        int64
	name      string
	channelID int64
	// publishes is voiceRoomPublishes: every participant may publish a
	// microphone, so one without it is given it unless muted (repairMutes).
	// False for a net's room, whose monitors only listen.
	publishes bool
	// order puts the room's transmit rows into the audit log in the order
	// the transmit rule produced them. Whoever changes transmit (a pass, a
	// report, a removal, the room being forgotten) holds order from before
	// the change until the rows it produced are written; the change itself
	// is made under voicePoller.mu, taken inside it. So a report's `started`
	// can never be written after the row that closes it, and no row is
	// derived from a report whose own row is not in the log yet. It is held
	// across the audit write and across nothing else: no LiveKit call, no
	// read.
	order sync.Mutex
	// reports is where transmit reports for the room wait their turn: a
	// report holds its one slot from before it is applied until its row is
	// written or it has been taken back (voicePoller.reportTransmit). It is
	// taken before order, and only by reports, so that however many reports
	// are waiting, only one of them at a time contends with a pass for order.
	reports chan struct{}
	// lastSession is when a session was last issued for the room, and
	// lastPerson when one was issued to a person.
	lastSession time.Time
	lastPerson  time.Time
	// marked means a sweep found the room in LiveKit: it is polled on the next
	// pass whatever else is true, and the mark is cleared once polled.
	marked       bool
	participants map[int64]voiceSeen
	// stale means participants is what was last seen, not what is known: a
	// LiveKit call for this room failed, or an outage passed, and it has not
	// been read since. Presence shows nobody in a stale room, and while it may
	// still be read soon it does not call the channel available either
	// (unreadLocked, issue #3857). Only hideLocked sets it, and always with
	// marked, so a stale room is on every pass until one has read it.
	stale bool
	// staleSince is when stale was set, or when LiveKit answered again if that
	// was later.
	staleSince time.Time
	// retired means the room was rotated away and its state dropped: a pass
	// that was already reading it must not report what it finds.
	retired bool
	// claimer is the principal whose share claim is running in the room
	// (claimShare, between taking the room's claims and letting them go),
	// 0 when none is: a first claim or a holder's claim again, whether or
	// not its share is pending. Under voicePoller.mu (issue #1061).
	claimer int64
	// claimDone is closed when the claim that set claimer returns, in the
	// same step that clears claimer and before the room's claims are let go;
	// nil when no claim is running. waitRunningClaims waits on it, never on
	// the claims lock, so a claim that queues after the wait began cannot
	// lengthen it (issue #1089). Under voicePoller.mu.
	claimDone chan struct{}
	// owedWithdraw is the principals whose grants a claim running in this
	// room must withdraw before it returns: retireRoom found the room's share,
	// or camera claims (issue #1241), held by them while a claim was running,
	// and the claim may have read the room's liveness before the rotation
	// committed (issue #1087). The claim pays it in its defer (claimRunning),
	// under the room's claims, before it clears claimer and closes claimDone.
	// Empty when none. Under voicePoller.mu.
	owedWithdraw []int64
	// withdrawDone is open from the moment forgetRoom ends a held share or a
	// started camera until the holders' grants are withdrawn (by retireRoom,
	// by a claim handed the debt, or by the claim whose own forget it was),
	// and the room is in retiring meanwhile (with the value 0, which is no
	// principal's id, once no claim is registered there). waitRunningClaims,
	// endSharesOf and endCamerasOf wait on it, so a hook answers only once
	// the withdrawal is made, whichever forget won the room's order. Separate from claimDone, which a claim on a retired room
	// sets and clears for itself (issue #1087). Under voicePoller.mu.
	withdrawDone chan struct{}
	// seq orders evictions and permission withdrawals in this room. evicted
	// records, per principal, the count at their last eviction. A pass notes
	// seq before it asks LiveKit and does not put back anyone evicted after
	// that: without it a pass in flight when a member is removed would show
	// them again, and audit a join that never happened.
	seq     uint64
	evicted map[int64]uint64
	// transmit is the transmit rule's memory of the room: what each
	// principal last reported and what the passes saw (voice_transmit_rule.go).
	// Like everything here it is in memory only and goes with the room,
	// after forgetRoom has closed what is open.
	transmit transmitLedger
	// shares is the room's screen shares by principal, one per person
	// (voice_share.go, issue #1483), at most voiceShareCap of them. Like
	// cameras it is changed only under order as well as voicePoller.mu.
	shares map[int64]*voiceShare
	// withdrawing holds principals whose screen-share sources are being
	// taken away: their share ended, a claim of theirs failed, or a pass
	// found them with sources they do not hold the share for. The value is 0
	// while the withdrawal is owed, and the eviction count (seq) at which
	// LiveKit confirmed it once it has (withdrawConfirmed). A pass that finds
	// one of them with a source withdraws it again; it audits a published
	// share only if the withdrawal was confirmed before the pass listed the
	// room, which makes it a new share. The entry goes once a pass finds
	// nothing left to withdraw.
	withdrawing map[voiceWithdrawKey]uint64
	// companions is the person's suffixed participants as the last pass listed
	// them, by principal (voice_presence.go, applyRoom). Guarded by
	// voicePoller.mu.
	companions map[int64]voiceCompanion
	// screenIssued is when a p<id>.screen token was last signed for the room,
	// by principal (issue #933): until a pass can have listed the companion it
	// counts as present, so two quick requests get one token. Guarded by
	// voicePoller.mu.
	screenIssued map[int64]time.Time
	// screenRemoved records the seq of a confirmed screen companion removal
	// by principal until a pass starts after it: a pass that began before it
	// does not record that screen in companions or withdraw from it. A
	// successful RemoveParticipant may still leave a closing connection
	// visible to a later pass, so permission writes also look up the
	// participant at write time. Guarded by voicePoller.mu.
	screenRemoved map[int64]uint64
	// cameras is the room's camera claims by principal (voice_camera.go,
	// ADR-015). Like share it is changed only under order as well as
	// voicePoller.mu, and a claim is made or ended only by someone who also
	// holds claims, except a pass, which ends one (idle, left, access_lost)
	// under order and leaves its withdrawal to be made under claims.
	cameras map[int64]*voiceCamera
	// camWithdrawing is withdrawing's twin for the camera source: the
	// participants whose camera is being taken away, 0 while it is owed and
	// the eviction count at which LiveKit confirmed it once it has.
	camWithdrawing map[voiceWithdrawKey]uint64
	// retiredCameras is who held a started camera claim in the room when a
	// rotation forgot it (forgetRoom): their grants are withdrawn after, by
	// retireRoom or a running claim, and a revocation of use_camera waits for
	// that withdrawal (endCamerasOf). Set once, under voicePoller.mu.
	retiredCameras []int64
	// retiredShares is retiredCameras' twin for the screen share (issue
	// #1265): who held a started share in the room when a rotation forgot
	// it. Their grants are withdrawn after, by retireRoom or a running
	// claim, and a revocation of share_screen waits for that withdrawal
	// (endSharesOf). Set once, under voicePoller.mu.
	retiredShares []int64
	// camTracks is what the passes have seen of the camera tracks nobody
	// claimed and of the tracks whose kind and source disagree, by track
	// (voiceCameraTrackKey): each is audited once, and one still listed
	// after its withdrawal was confirmed is removed with its publisher.
	camTracks map[string]*voiceCameraTrack
	// mutes is who a moderator muted for everyone, as conchd last read it for
	// this room (docs/design/moderation.md §12): what presence shows. The
	// database decides; LiveKit's permission is written from there, never from
	// this. Under voicePoller.mu.
	mutes map[int64]voiceMuteSeen
	// claims puts the room's share and camera claims, their stops and the
	// passes' withdrawals in one order, so that none takes away a grant
	// another has just made, and a share's grant and a camera's never
	// overwrite each other's permission. It is held across the LiveKit call
	// that grants or withdraws, and is taken before order.
	claims sync.Mutex
}

// inUse reports whether a pass polls the room. A room with something the
// transmit rule has yet to settle (a reported `started`, an open unreported
// transmission, a pass not yet judged) is in use until a pass settles it:
// that is what makes a report from a holder who is not in the room be looked
// at, and what guarantees every opening row its closing row
// (docs/design/conch-voice.md §6). So is a room with a screen share, or
// sources still to withdraw: only a pass ends a share that has gone idle.
func (r *voiceRoomState) inUse(now time.Time) bool {
	return r.marked || len(r.participants) > 0 || len(r.companions) > 0 || r.transmit.unsettled() ||
		len(r.shares) > 0 || len(r.withdrawing) > 0 || len(r.cameras) > 0 || len(r.camWithdrawing) > 0 ||
		(!r.lastSession.IsZero() && now.Sub(r.lastSession) < voiceSessionRecent)
}

// voiceEvent is one audit row to write.
type voiceEvent struct {
	actor     string
	action    string
	channelID int64
	detail    string
	// at is the time the row carries. Zero means the moment it is written,
	// which is what every row but the transmit rule's uses.
	at time.Time
	// agentID is the agent whose voice_joined or voice_left this is, which is
	// kept when it cannot be written (writeStay); 0 for every other row.
	agentID int64
	// sponsorID is who the agent's sponsor was when such a row could not be
	// written, 0 if that could not be read.
	sponsorID int64
}

// transmitEvents turns the transmit rule's rows for a room of channelID into
// audit rows: actor the principal, the subject and detail conventions of the
// poller's other rows, and the time the rule gave.
func transmitEvents(channelID int64, rows []transmitRow) []voiceEvent {
	events := make([]voiceEvent, 0, len(rows))
	for _, row := range rows {
		events = append(events, voiceEvent{
			actor: fmt.Sprintf("principal:%d", row.principalID), action: row.action, channelID: channelID,
			detail: fmt.Sprintf("channel=%d audience=channel %s", channelID, row.detail()),
			at:     row.at,
		})
	}
	return events
}

// voicePoller owns presence state, the poller that fills it, and the
// subscribers who watch it. It is built for every server so that presence
// (and the sockets that stream it) answers "not configured" without a
// special case. Its loops run only when voice is configured.
type voicePoller struct {
	s *Server
	// A bounded set of locks for private room creation and deletion, keyed by name.
	callRoomLocks [64]sync.Mutex
	// now is the clock. Tests replace it; nothing else may.
	now func() time.Time
	// entitle and storedRooms are the poller's two reads of the store:
	// Server.voiceEntitlement and Store.ListVoiceRooms. Tests replace them to
	// make the store fail; nothing else may.
	entitle     func(ctx context.Context, identity string, channelID int64) (int64, string, error)
	storedRooms func(ctx context.Context) ([]store.VoiceRoom, error)
	// agentsAmong is Store.AgentsAmong, by which a pass tells the agents it
	// was listed from the people. A test seam like the two above.
	agentsAmong func(ctx context.Context, ids []int64) ([]int64, error)
	// voiceMuted and mutedIn are Store.VoiceMuted, the read before every
	// permission written and token signed for a person, and
	// Store.VoiceMutedIn, a pass's. Test seams like the above.
	voiceMuted func(ctx context.Context, channelID, principalID int64) (bool, error)
	mutedIn    func(ctx context.Context, channelID int64) ([]int64, error)
	// memberRooms is Store.VoiceRoomsForMember, the read behind the
	// immediate removal of a disabled principal, and channelRooms is
	// Store.VoiceRoomsForChannel, the read behind that of a removed member.
	// invalid is Store.InvalidVoiceRooms, the invariant check, told what
	// agents were given (Server.invalidVoiceRooms), and
	// retiredRooms is Store.ListRetiredVoiceRooms. Test seams like the two
	// above.
	memberRooms  func(ctx context.Context, principalID int64) ([]store.VoiceRoom, error)
	channelRooms func(ctx context.Context, channelID int64) ([]store.VoiceRoom, error)
	// hookReadTimeout is how long a removal hook waits for memberRooms or
	// channelRooms: voiceEvictTimeout. Tests shorten it so that a store that
	// does not answer is waited out in milliseconds; nothing else may.
	hookReadTimeout time.Duration
	invalid         func(ctx context.Context, now time.Time) ([]store.VoiceViolation, error)
	// given is what agents were given in voice (agent_voice_passes.go).
	given agentGiven
	// stays is the agents the audit log has in voice, with the connection it
	// has each by (agent_voice_audit.go). Under mu.
	stays map[voicePlace]agentStay
	// joins is how far the read of the log at the start has come; only sweeps
	// touch it. unwritten is the rows about agents that could not be written,
	// and rowsAt when a pass tries them again, zero when none waits. Under mu.
	joins     openJoinsRead
	unwritten agentRows
	rowsAt    time.Time
	// openVoiceJoins is Store.OpenVoiceJoins, and voiceIssuers
	// Store.AgentVoiceIssuers. Test seams like the reads above.
	openVoiceJoins func(ctx context.Context, within int64) ([]store.OpenVoiceJoin, error)
	voiceIssuers   func(ctx context.Context, agentID, roomID int64) ([]int64, error)
	// appendAuditLate is Store.AppendAuditEventLate, the write behind a row
	// about an agent that waited. A test seam like the two below.
	appendAuditLate func(ctx context.Context, actor, action, subject, detail string, at time.Time, sponsorID int64) (store.AuditEvent, error)
	// recordHolder is Store.RecordVoiceHolder, called by the session path
	// before a token is signed. A test seam like the others.
	recordHolder func(ctx context.Context, roomID, principalID, credentialID int64) error
	retiredRooms func(ctx context.Context) ([]store.VoiceRoom, error)
	// gap draws the pause before the next pass while a room is in use:
	// voicePassGap. Tests replace it to drive passes exactly; nothing else
	// may, because its unpredictability is part of the transmit rule.
	gap func() time.Duration
	// appendAudit is Store.AppendAuditEventAt, the write behind a row that
	// carries its own time. A test seam like the reads above.
	appendAudit func(ctx context.Context, actor, action, subject, detail string, at time.Time) (store.AuditEvent, error)
	// appendAuditNow is Store.AppendAuditEvent, the write behind a row that
	// takes the time it is written (the share-audio rows among them). A test
	// seam beside appendAudit.
	appendAuditNow func(ctx context.Context, actor, action, subject, detail string) (store.AuditEvent, error)
	// reports bounds transmit reports per principal (voice_transmit.go).
	reports         voiceReportLimiter
	presenceUpdates voiceReportLimiter

	// pass is set while a pass runs, so one that has not finished is not
	// started again.
	pass atomic.Bool
	// wakeLoop interrupts the loop's wait. With no room in use the loop
	// sleeps until the next sweep, up to voiceSweepInterval away; a session
	// issued meanwhile must start the polling now, not then. It holds one
	// queued wake-up and is only ever sent to without blocking. A request
	// sends to it only through wakeIfIdle, which says why.
	wakeLoop chan struct{}

	mu    sync.Mutex
	rooms map[string]*voiceRoomState
	// presenceWakes coalesces control updates in each channel under mu.
	presenceWakes map[int64]*voicePresenceWake
	// shareEnded is why each person's last screen share in a channel ended,
	// shown in their own presence alone (voice_share.go). It outlives the
	// room, since a rotation is one of the reasons, and goes when they claim
	// a share in that channel again.
	shareEnded map[voiceShareEndKey]schema.VoiceShareEnded
	// cameraEnded is why each person's last camera claim in a channel ended,
	// shown in their own presence alone, as shareEnded is (voice_camera.go).
	// It is also the end record a rotation's adoption reads (design §4.2):
	// it outlives the room, and goes when they claim a camera in that
	// channel again.
	cameraEnded map[voiceShareEndKey]schema.VoiceCameraEnded
	// currentJoins is each person's current join in a channel, and joinQuestions
	// bounds asking about it (voice_join.go, issue #3879).
	currentJoins  voiceJoins
	joinQuestions voiceReportLimiter
	// cameraClaims bounds camera claims per principal (voice_camera.go).
	cameraClaims voiceCameraLimiter
	// qualityChanges bounds a holder's quality changes per principal
	// (voice_share.go, issue #1546).
	qualityChanges agentRateLimiter
	// retiring holds each retired room with a share claim still running in
	// it when the room was forgotten (a first claim or a holder's claim
	// again), with the claimer's principal id, until that claim returns
	// (issue #1061). The room is gone from rooms, so
	// without this a revocation's endSharesOf could not find the claim to
	// wait for it: a claim blocked inside LiveKit could then grant the screen
	// after the revocation answered, with the room's deletion failed.
	retiring map[*voiceRoomState]int64
	// claimSeam and endSharesSeam are test seams, nil outside tests (issue
	// #1061): claimSeam(stage) runs in claimShare at "enter", once the
	// request has been admitted, and at "lock", just before the room's
	// claims are taken, at "claimed" (issue #1087), with the claims held and
	// the room knowing the claim is running, before the holder check, and at
	// "retire", in retireRoom between forgetRoom's return and its look at
	// claimer; endSharesSeam(n) runs in endSharesOf, and in
	// waitRunningClaims, once it has found the n rooms whose claims it will
	// take.
	claimSeam     func(stage string)
	endSharesSeam func(rooms int)
	// endCamerasSeam is endSharesSeam's twin for endCamerasOf (issue #1241),
	// run once it has found the rooms whose claims it will take; and
	// endCamerasWaitSeam runs once it has found the retiring rooms whose
	// withdrawals it will wait for. nil outside tests.
	endCamerasSeam     func(rooms int)
	endCamerasWaitSeam func(waits int)
	// liveReadSeam, when set, replaces the liveness read a claim makes after
	// its grant (roomRotatedUnder); nil outside tests (issue #1089).
	liveReadSeam func(ctx context.Context, roomID int64) (bool, error)
	// removed remembers recent successful removals for audit de-duplication.
	removed map[string]time.Time
	// contacted is whether LiveKit has answered at least once; down is the
	// current outage state. Presence is available only when contacted && !down,
	// and, for one channel, when its room has been read since (unreadLocked).
	contacted bool
	down      bool
	backoff   time.Duration
	// retryAt holds back every LiveKit call until it passes, during an outage.
	retryAt   time.Time
	nextSweep time.Time
	// orphansDeleted and orphansFailed are what the last sweep that looked
	// for orphans did (sweepOrphans): whether it deleted one that was not
	// left over from a failure, and the names it could not delete.
	orphansDeleted bool
	orphansFailed  map[string]struct{}

	subs map[*voiceSub]struct{}
	// detached is the subscriptions a kick dropped whose sockets are not yet
	// closed (kickPrincipal to voiceSub.cancel): a loss of membership in
	// between marks them, so the close says the stronger reason.
	detached map[*voiceSub]struct{}
	// beforeCloseReason runs in closeVoiceDropped between its membership
	// read and its choice of close reason. Tests set it; nothing else may.
	beforeCloseReason func()
	// occSubs are the occupancy sockets' subscriptions (voice_occupancy.go):
	// one per viewer, woken when a count, or who is sharing (issue #2555),
	// may have changed, never by a transmit flip.
	occSubs map[*voiceOccupancySub]struct{}
	// occSharing is who each channel's occupancy row showed sharing when the
	// occupancy subscribers were last woken or a presence notification last
	// looked (notify, notifyOccupancy): channels with nobody sharing are
	// absent. It decides whether a presence notification wakes them too.
	occSharing map[int64][]int64
	// watches holds the live temporary rooms by channel id, and nothing for
	// any other channel (temporary_room_close.go, issue #3236).
	watches map[int64]*roomWatch
	closed  bool

	// startRooms is the temporary rooms that were live before this start and
	// are not reconciled yet; startRead is that they were read. Only start and
	// then a sweep touch them.
	startRooms []int64
	startRead  bool
	// liveRooms is Store.LiveTemporaryRooms and heldOpen
	// Store.HoldsTemporaryRoomOpen. Test seams like the reads above.
	liveRooms func(ctx context.Context) ([]int64, error)
	heldOpen  func(ctx context.Context, principalIDs []int64) (bool, error)
	// roomCloseSeam runs inside the transaction that closes an empty room,
	// once the poller agreed to it. Tests set it; nothing else may.
	roomCloseSeam func()
	// awaitRoomCloseSeam runs when a session finds a close being committed,
	// before it waits for it. Tests set it; nothing else may.
	awaitRoomCloseSeam func()
}

func newVoicePoller(s *Server) *voicePoller {
	return &voicePoller{
		s:               s,
		now:             time.Now,
		entitle:         s.voiceEntitlement,
		storedRooms:     s.store.ListVoiceRooms,
		agentsAmong:     s.store.AgentsAmong,
		voiceMuted:      s.store.VoiceMuted,
		mutedIn:         s.store.VoiceMutedIn,
		stays:           make(map[voicePlace]agentStay),
		openVoiceJoins:  s.store.OpenVoiceJoins,
		voiceIssuers:    s.store.AgentVoiceIssuers,
		appendAuditLate: s.store.AppendAuditEventLate,
		memberRooms:     s.store.VoiceRoomsForMember,
		channelRooms:    s.store.VoiceRoomsForChannel,
		hookReadTimeout: voiceEvictTimeout,
		invalid:         s.invalidVoiceRooms,
		retiredRooms:    s.store.ListRetiredVoiceRooms,
		recordHolder:    s.store.RecordVoiceHolder,
		gap:             voicePassGap,
		appendAudit:     s.store.AppendAuditEventAt,
		appendAuditNow:  s.store.AppendAuditEvent,
		wakeLoop:        make(chan struct{}, 1),
		rooms:           make(map[string]*voiceRoomState),
		shareEnded:      make(map[voiceShareEndKey]schema.VoiceShareEnded),
		cameraEnded:     make(map[voiceShareEndKey]schema.VoiceCameraEnded),
		currentJoins:    make(voiceJoins),
		retiring:        make(map[*voiceRoomState]int64),
		removed:         make(map[string]time.Time),
		subs:            make(map[*voiceSub]struct{}),
		detached:        make(map[*voiceSub]struct{}),
		occSubs:         make(map[*voiceOccupancySub]struct{}),
		watches:         make(map[int64]*roomWatch),
		liveRooms:       s.store.LiveTemporaryRooms,
		heldOpen:        s.store.HoldsTemporaryRoomOpen,
	}
}

// ---------------------------------------------------------------------------
// Entitlement

// voiceRole is which of a person's participants a LiveKit identity names
// (issue #932, docs/design/voice-control-plane.md §13).
type voiceRole int

const (
	// voiceRolePerson: p<id>, the person's own connection and the only one
	// that holds a microphone.
	voiceRolePerson voiceRole = iota
	// voiceRoleScreen: p<id>.screen, the companion that publishes the
	// person's screen. It lives and dies with p<id>.
	voiceRoleScreen
	// voiceRoleView: p<id>.view, a viewer. It publishes nothing and needs no
	// p<id>; alone in a room it is the person in the room.
	voiceRoleView
)

// Identity suffixes. A client never chooses one: the identity is the token's
// subject, signed by conchd.
const (
	voiceSuffixScreen = ".screen"
	voiceSuffixView   = ".view"
)

// voiceCompanionGrace is how long a p<id>.screen may be listed on every pass
// with no p<id> in the room before it is removed: one pass gap and the time a
// removal may take, so a person whose connection is being replaced is not
// separated from their companion by a single missed list.
const voiceCompanionGrace = voicePassGapMax + voiceEvictTimeout

// suffix is the identity suffix of role.
func (r voiceRole) suffix() string {
	switch r {
	case voiceRoleScreen:
		return voiceSuffixScreen
	case voiceRoleView:
		return voiceSuffixView
	}
	return ""
}

// label names a companion role in an audit detail; empty for the person.
func (r voiceRole) label() string {
	switch r {
	case voiceRoleScreen:
		return "screen"
	case voiceRoleView:
		return "view"
	}
	return ""
}

// voiceParticipantIdentity is the LiveKit identity of principalID's
// participant in role.
func voiceParticipantIdentity(principalID int64, role voiceRole) string {
	return voiceIdentity(principalID) + role.suffix()
}

// parseVoiceParticipant reads a LiveKit identity of the form conchd signs: "p"
// and a positive decimal id with no sign, no leading zero and at most 18
// digits, then nothing, ".screen" or ".view", exactly and in lower case.
// Anything else names no principal and no role. It is the one reader of
// identities: what it refuses is removed as bad_identity.
func parseVoiceParticipant(identity string) (principalID int64, role voiceRole, ok bool) {
	rest, role := identity, voiceRolePerson
	switch {
	case strings.HasSuffix(identity, voiceSuffixScreen):
		rest, role = strings.TrimSuffix(identity, voiceSuffixScreen), voiceRoleScreen
	case strings.HasSuffix(identity, voiceSuffixView):
		rest, role = strings.TrimSuffix(identity, voiceSuffixView), voiceRoleView
	}
	digits, found := strings.CutPrefix(rest, "p")
	if !found || digits == "" || digits[0] == '0' || len(digits) > 18 {
		return 0, 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, 0, false
		}
	}
	id, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || id <= 0 {
		return 0, 0, false
	}
	return id, role, true
}

// voiceEntitlement is the one question the poller asks of a participant: is
// this identity a current, enabled, human member of the channel the room
// belongs to, who holds voice? An agent, once agents are let into voice, is
// asked what the routes ask it (agentEntitlement). It returns the principal
// id when the identity names one, and an empty reason when the participant is
// entitled; otherwise the reason says why not. A store failure is returned as err and means "could not decide":
// the caller neither shows nor removes the participant on that pass.
func (s *Server) voiceEntitlement(ctx context.Context, identity string, channelID int64) (principalID int64, reason string, err error) {
	id, _, ok := parseVoiceParticipant(identity)
	if !ok {
		return 0, voiceReasonBadIdentity, nil
	}
	p, err := s.store.PrincipalByID(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return 0, voiceReasonUnknownPrincipal, nil
	case err != nil:
		return id, "", err
	}
	switch {
	case p.DisabledAt != nil:
		return id, voiceReasonDisabled, nil
	case p.Kind == store.PrincipalAgent && s.agentVoice:
		return s.agentEntitlement(ctx, id, channelID)
	case p.Kind != store.PrincipalHuman:
		return id, voiceReasonNotHuman, nil
	}
	if p.GuestState != "" && p.GuestState != schema.GuestStateConverted {
		live, err := s.store.GuestLive(ctx, id)
		switch {
		case err != nil:
			return id, "", err
		case !live:
			return id, voiceReasonGuestEnded, nil
		}
	}
	// use_voice, read on every pass as every voice route reads it on the way
	// in (voicePresenceChannel): the role's cell and the person's brake
	// together (design §7.3), so a person whose voice is taken away later, by
	// either, loses the room, and a share of theirs, at the next pass. HeldBy
	// reads the document for the principal read above; a guest holds nothing
	// (permittedTx answers false for every guest, the review of #1013), after
	// the guest checks, so an ended visit keeps its own reason.
	held, err := s.store.HeldBy(ctx, p, schema.PermUseVoice)
	switch {
	case err != nil:
		return id, "", err
	case !held[0]:
		return id, voiceReasonVoiceOff, nil
	}
	member, err := s.store.IsChannelMember(ctx, channelID, id)
	switch {
	case err != nil:
		return id, "", err
	case !member:
		return id, voiceReasonNotMember, nil
	}
	return id, "", nil
}

// ---------------------------------------------------------------------------
// Lifecycle

// start runs the poller until ctx ends or the returned stop is called. stop
// waits for both loops, so nothing is left running after it returns.
func (p *voicePoller) start(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	p.readRoomsAtStart(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { p.loop(ctx) })
	if p.privateCallMedia() != nil {
		wg.Go(func() { p.loopPrivateCallMedia(ctx) })
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

func (p *voicePoller) loop(ctx context.Context) {
	timer := time.NewTimer(0) // the first sweep is immediate: restart recovery
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-p.wakeLoop:
			// Stop the timer and drain it, so the Reset below starts clean.
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		}
		p.tick(ctx)
		timer.Reset(p.nextDelay())
	}
}

// tick is one turn of the loop: a sweep when one is due, then a pass, then the
// temporary rooms that have been empty for long enough are closed.
func (p *voicePoller) tick(ctx context.Context) {
	p.mu.Lock()
	sweepDue := !p.now().Before(p.nextSweep)
	p.mu.Unlock()
	if sweepDue {
		p.runSweep(ctx)
	}
	if ctx.Err() == nil {
		p.runPass(ctx)
	}
	if ctx.Err() == nil {
		p.closeEmptyRooms(ctx)
	}
}

// voicePassGap draws one pause between passes: voicePassGapMin plus an
// exponentially distributed time with mean voicePassGapMean, capped at
// voicePassGapMax, from the operating system's random source. It is drawn
// afresh for every pause and depends on nothing earlier. A generator seeded
// from the clock would not do: its output can be reconstructed by whoever can
// guess the seed.
//
// The exponential is drawn by inversion: 53 random bits make a uniform u in
// (0, 1], and -mean*ln(u) is exponential with that mean. u is never 0, so the
// logarithm is finite; u = 1 gives the shortest gap.
func voicePassGap() time.Duration {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand does not fail on a supported platform (since Go 1.24
		// it aborts the program rather than return an error). If it ever
		// did, there is no unpredictable gap to be had; the shortest one
		// polls most often, which is the direction that records more.
		return voicePassGapMin
	}
	u := (float64(binary.BigEndian.Uint64(b[:])>>11) + 1) / (1 << 53)
	gap := voicePassGapMin + time.Duration(-float64(voicePassGapMean)*math.Log(u))
	return min(gap, voicePassGapMax)
}

// nextDelay is how long the loop waits before its next tick: a freshly drawn
// gap while any room is in use, otherwise until the next sweep, and never
// sooner than the end of a backoff.
func (p *voicePoller) nextDelay() time.Duration {
	p.mu.Lock()
	now := p.now()
	d := p.nextSweep.Sub(now)
	inUse := p.anyInUseLocked(now)
	backoff := p.retryAt.Sub(now)
	rowsAt := p.rowsAt
	p.mu.Unlock()
	if inUse {
		// Drawn only when there is a pass to wait for, and with the lock
		// released: gap is a function a test may replace, and nothing of
		// the poller's may be held while it runs.
		d = min(d, p.gap())
	} else if !rowsAt.IsZero() {
		// A pass writes what waits, also when it has no room to poll.
		d = min(d, rowsAt.Sub(now))
	}
	return max(d, backoff, voiceMinDelay)
}

// anyInUse reports whether a pass would poll a room (for tests).
func (p *voicePoller) anyInUse() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.anyInUseLocked(p.now())
}

// anyInUseLocked reports whether any room is in use at now: whether the loop
// is waiting out a gap between passes rather than sleeping until a sweep. A
// live temporary room counts, occupied or not: its grace period is running.
func (p *voicePoller) anyInUseLocked(now time.Time) bool {
	return len(p.watches) > 0 || p.roomInUseLocked(now)
}

// roomInUseLocked reports whether any room is in use at now. It is what
// decides whether a request may wake the loop, and leaves out a temporary room
// that is only watched: nobody is in it or on their way in, and the passes that
// look at it are up to voicePassGapMax apart, which the first person into an
// ordinary channel should not have to wait for.
func (p *voicePoller) roomInUseLocked(now time.Time) bool {
	for _, r := range p.rooms {
		if r.inUse(now) {
			return true
		}
	}
	return false
}

// wakeIfIdle wakes the loop if idle is true: if no room at all was in use
// before whatever the caller just did (a session issued, a transmit report
// applied) put one in use. Then the loop may be asleep until the next sweep,
// up to voiceSweepInterval away, and the first people into an idle server
// must be seen now, not then.
//
// It is the only way a request wakes the loop, and it must stay conditional on
// every room having been idle (roomInUseLocked), not on the one room. A wake-up runs a
// pass over every room in use and starts a new gap. If a session or a report
// for a room that was idle could wake the loop while another room was in use,
// a member of two channels could run a pass over the first whenever they
// liked by reporting in the second: they would know when a pass had just
// happened and so when none could, and could transmit in between unseen. With
// anything in use the loop is already waiting out a gap of at most
// voicePassGapMax, and the room that has just come into use is polled at the
// end of it. No request brings a pass forward, and none puts one off.
func (p *voicePoller) wakeIfIdle(idle bool) {
	if !idle {
		return
	}
	select {
	case p.wakeLoop <- struct{}{}:
	default: // a wake-up is already queued
	}
}

// noteSession records that a session was issued for room, so the next pass
// polls it. It is called before the token is signed: by the time a token
// exists, the room is already known to be in use. An agent's session is polled
// for like any other, but is no arrival in a temporary room: an agent does not
// keep one open (03 §6.4), however often it asks.
func (p *voicePoller) noteSession(room store.VoiceRoom, agent bool) {
	if room.NetID != 0 {
		return // net rooms arrive with V5; see roomLocked
	}
	now := p.now()
	p.mu.Lock()
	// Before the session is noted: whether the loop had anybody to watch.
	idle := !p.roomInUseLocked(now)
	r := p.roomLocked(room)
	r.lastSession = now
	if !agent {
		r.lastPerson = now
		p.roomArrivalLocked(room.ChannelID, now)
	}
	p.mu.Unlock()
	// With any room in use the loop is waiting out a gap, and this room is
	// polled when it ends. So asking for sessions, in this channel or another,
	// cannot make a pass happen sooner.
	p.wakeIfIdle(idle)
}

// roomLocked returns the state of room, creating it. Only channel-wide rooms
// are tracked: they are the only rooms V3 creates, and a net room's
// entitlement is net membership, which this file does not check, so polling it
// as if it were the channel's room would show the wrong people. Callers pass
// only channel-wide rooms.
func (p *voicePoller) roomLocked(room store.VoiceRoom) *voiceRoomState {
	r := p.rooms[room.RoomName]
	if r == nil {
		r = &voiceRoomState{
			id: room.ID, name: room.RoomName, channelID: room.ChannelID, publishes: voiceRoomPublishes(room), participants: map[int64]voiceSeen{}, evicted: map[int64]uint64{},
			reports: make(chan struct{}, 1), withdrawing: map[voiceWithdrawKey]uint64{},
			shares: map[int64]*voiceShare{}, cameras: map[int64]*voiceCamera{}, camWithdrawing: map[voiceWithdrawKey]uint64{}, camTracks: map[string]*voiceCameraTrack{},
		}
		p.rooms[room.RoomName] = r
	}
	return r
}

// ---------------------------------------------------------------------------
// Sweep

// runSweep rebuilds "in use" and enforces the invariant for every stored room.
//
// First the invariant, from the store alone (so it also runs while LiveKit is
// down): every live room with a holder who is no longer valid is rotated. That
// is what covers a credential expiring, a restart, and any change made without
// going through a hook. Then one ListRooms call: every live stored room that
// LiveKit lists is marked for the next pass, and every retired room that
// LiveKit still lists is deleted, which is how a rotation whose DeleteRoom
// failed, or that a restart interrupted, is finished. Every room LiveKit lists
// that has this instance's exact name shape and that the store holds neither
// live nor retired is deleted as well (orphanRooms): that finishes a clear after a restore that a crash
// or a LiveKit timeout skipped (issue #782), and anything orphaned some other
// way. The listed participant count is never read (it lags a join by
// seconds, design note §10 finding 5). It reports whether it made the call.
//
// The store is read after LiveKit's list, never before, and the orphan rule
// depends on it. Every room this instance makes has its row committed before
// LiveKit is asked to create it (voiceGrantOnce), and a join token is signed
// only for a stored room, so a room in the list already has its row when the
// store is read. A room created a moment ago is therefore never taken for an
// orphan, and no grace period is needed.
func (p *voicePoller) runSweep(ctx context.Context) bool {
	if p.s.lk == nil {
		return false
	}
	joinsAt := p.readOpenJoins(ctx)
	_, invErr := p.rotateInvalid(ctx)
	if invErr != nil && ctx.Err() == nil {
		// Until this read works again, a credential expiring and any change
		// that did not go through a hook rotate nothing.
		slog.ErrorContext(ctx, "voice: sweep could not check the holders of every room; trying again soon", "error", invErr)
	}
	now := p.now()
	p.mu.Lock()
	held := now.Before(p.retryAt)
	if held && invErr != nil {
		// The holder check is tried again soon, but not at once: sweepSoon
		// wakes the loop, and with a due time already past every wake would
		// be another failed check, thousands a second until LiveKit is back.
		p.nextSweep = now.Add(voiceSweepRetry)
	}
	p.mu.Unlock()
	if held {
		return false
	}
	p.readRoomsAtStart(ctx)
	listed, err := p.listRooms(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.fail(ctx, err)
		}
		return true
	}
	inLiveKit := make(map[string]struct{}, len(listed))
	for _, r := range listed {
		inLiveKit[r.Name] = struct{}{}
	}
	stored, err := p.storedRooms(ctx)
	if err != nil {
		// LiveKit answered; the store did not. Nothing is marked. The sweep
		// is tried again soon, but not on every tick: without a new due time
		// the loop would ask LiveKit for its rooms forty times a second for
		// as long as the store stayed broken.
		p.succeed()
		slog.ErrorContext(ctx, "voice: sweep could not read stored rooms", "error", err)
		p.mu.Lock()
		p.nextSweep = now.Add(voiceSweepRetry)
		p.mu.Unlock()
		return true
	}
	// In one step with the end of an outage, or with the first contact: from
	// then on presence says voice is available, and must not say so of a room
	// with people in it that no pass has read yet (issue #3857).
	p.mu.Lock()
	answered := p.now()
	back := p.down || !p.contacted
	for _, sr := range stored {
		if sr.NetID != 0 {
			continue
		}
		r := p.roomLocked(sr)
		// A room LiveKit no longer has is polled while the log has an agent
		// in it: that the agent is gone is for a pass to say.
		_, has := inLiveKit[sr.RoomName]
		if has || p.hasStayLocked(sr.ChannelID) {
			r.marked = true
		}
		if has && back {
			r.hideLocked(answered)
		}
	}
	changed := p.succeedLocked()
	p.mu.Unlock()
	if changed {
		p.notifyAll()
	}
	retired, retiredErr := p.retiredRooms(ctx)
	if retiredErr != nil {
		slog.ErrorContext(ctx, "voice: sweep could not read retired rooms", "error", retiredErr)
	}
	callRooms, callRoomsErr := p.privateCallRoomStates(ctx, listed)
	if callRoomsErr != nil {
		slog.ErrorContext(ctx, "voice: sweep could not read private call rooms", "error", callRoomsErr)
	}
	p.mu.Lock()
	next := now.Add(voiceSweepInterval)
	if invErr != nil || retiredErr != nil || callRoomsErr != nil {
		// The invariant or the cleanup could not be done: look again soon,
		// not in thirty seconds.
		next = now.Add(voiceSweepRetry)
	}
	if !joinsAt.IsZero() && joinsAt.Before(next) {
		next = joinsAt
	}
	p.nextSweep = next
	p.mu.Unlock()

	p.sweepTemporaryRooms(ctx, stored, inLiveKit)

	// A retired room is never polled or shown, and LiveKit is told to delete
	// it for as long as it still lists it.
	var stale []store.VoiceRoom
	for _, rr := range retired {
		p.retireRoom(ctx, rr)
		if _, ok := inLiveKit[rr.RoomName]; ok {
			stale = append(stale, rr)
		}
	}
	p.deleteRooms(ctx, stale)
	p.closeUnpolledStays(ctx, stored, inLiveKit)
	// A room of this instance's that the store holds neither live nor
	// retired is deleted too (issue #782). Only classify orphans when all
	// room reads succeeded, so a failed read cannot cause a false orphan.
	if callRoomsErr == nil {
		p.sweepRetiredPrivateCallRooms(ctx, callRooms)
		if retiredErr == nil && p.maySweepOrphans() {
			p.sweepOrphans(ctx, p.orphanRooms(listed, stored, retired, callRooms))
		}
	}
	// A retired room LiveKit has not listed for a day has nothing left to be
	// found for: its row goes. The day is counted from the last sweep that
	// still found the room in LiveKit, so those rows are stamped first; if
	// that fails nothing is pruned. Only when the retired rooms were read
	// (and so compared with LiveKit's list) in this sweep.
	if retiredErr == nil {
		keep := make([]int64, 0, len(stale))
		for _, rr := range stale {
			keep = append(keep, rr.ID)
		}
		if err := p.s.store.SeenRetiredVoiceRooms(ctx, keep, now); err != nil {
			slog.ErrorContext(ctx, "voice: sweep could not record retired rooms LiveKit still has; nothing pruned", "error", err)
		} else if n, err := p.s.store.PruneRetiredVoiceRooms(ctx, now.Add(-voiceRetiredKeep), keep); err != nil {
			// What it did prune stays pruned; the next sweep goes on.
			slog.ErrorContext(ctx, "voice: sweep could not prune every retired room", "pruned", n, "error", err)
		} else if n > 0 {
			slog.InfoContext(ctx, "voice: pruned retired rooms LiveKit no longer has", "rooms", n)
		}
	}
	return true
}

// listRooms is the sweep's one room listing. In single mode (Config.Host
// nil, or a host without a room feed) it is this Server's own ListRooms, as
// it always was. Under a cell host it is the host's shared listing (issue
// #3288), which holds only the rooms of this cell's exact name shape: one
// ListRooms for the whole host, never one per cell. A listing the host took
// a moment ago is still taken before this sweep reads the store, which is
// all the orphan rule needs (runSweep).
func (p *voicePoller) listRooms(ctx context.Context) ([]livekit.Room, error) {
	if feed := p.s.cfg.Host.roomFeed(); feed != nil {
		return feed.Rooms(ctx, p.s.cfg.Host.community)
	}
	return p.s.lk.ListRooms(ctx)
}

// maySweepOrphans reports whether this sweep may delete the rooms of this
// instance's shape that its store does not hold. Always in single mode.
// Under a cell host, only while every cell of the host is active (issue
// #3288): a peer that is loading, quarantined or stopped may hold rows the
// host cannot see, so no orphan is deleted until all are loaded. Retired
// rooms, which this store names itself, are deleted either way.
func (p *voicePoller) maySweepOrphans() bool {
	if feed := p.s.cfg.Host.roomFeed(); feed != nil {
		return feed.MaySweep()
	}
	return true
}

// ---------------------------------------------------------------------------
// Pass

// runPass polls every room in use, and every live temporary room's, at most
// voicePollConcurrency at a time, and reports whether it ran. A pass is skipped, and reports false, while a
// previous one is still running or while an outage backoff is in force.
func (p *voicePoller) runPass(ctx context.Context) bool {
	if p.s.lk == nil || !p.pass.CompareAndSwap(false, true) {
		return false
	}
	defer p.pass.Store(false)
	// Last, whichever way the pass ends: a write that the database holds up
	// must not keep anybody in a room. A newer row of the same agent has
	// queued behind by then (writeStay).
	defer p.writeWaiting(ctx)

	now := p.now()
	p.mu.Lock()
	if now.Before(p.retryAt) {
		p.mu.Unlock()
		return false
	}
	var due []*voiceRoomState
	for _, r := range p.rooms {
		if p.polledLocked(r, now) {
			due = append(due, r)
		}
	}
	p.mu.Unlock()
	if len(due) == 0 {
		return true
	}

	var (
		wg      sync.WaitGroup
		errMu   sync.Mutex
		failure error
		failed  []*voiceRoomState
		sem     = make(chan struct{}, voicePollConcurrency)
	)
	for _, r := range due {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := p.pollRoom(ctx, r); err != nil {
				errMu.Lock()
				failure = errors.Join(failure, err)
				failed = append(failed, r)
				errMu.Unlock()
			}
		}()
	}
	wg.Wait()
	switch {
	case ctx.Err() != nil:
		// Shutting down: a cancelled call is not an outage.
	case len(failed) == len(due):
		// Nothing could be read: LiveKit is not answering.
		p.fail(ctx, failure)
	default:
		// LiveKit answered for at least one room, so it is reachable. A room
		// it could not answer for (one bad response must not stop enforcement
		// everywhere) is hidden from presence and tried again next pass. Its
		// channel's presence is not available meanwhile (unreadLocked).
		now = p.now()
		counted := false
		p.mu.Lock()
		for _, r := range failed {
			// A room hidden with people in it changes its channel's count.
			counted = counted || !r.stale && len(r.participants) > 0
			r.hideLocked(now)
		}
		changed := p.succeedLocked()
		p.mu.Unlock()
		if changed {
			p.notifyAll()
		}
		if len(failed) > 0 {
			slog.WarnContext(ctx, "voice: some rooms could not be read; they are hidden and retried", "rooms", len(failed), "error", failure)
			// On every pass that fails, not only the first: that is also how
			// the channel's readers learn that voiceUnreadHold has passed. A
			// socket sends nothing when its document is the same.
			for _, r := range failed {
				p.notify(r.channelID)
			}
			if counted {
				p.notifyOccupancy()
			}
		}
	}
	return true
}

// pollRoom asks LiveKit who is in r, removes whoever is not entitled, and
// folds the rest into the room's state. A returned error means LiveKit could
// not be asked. No lock is held across a LiveKit or store call.
func (p *voicePoller) pollRoom(ctx context.Context, r *voiceRoomState) error {
	p.mu.Lock()
	since := r.seq
	p.mu.Unlock()
	look, watched := p.roomLook(r.channelID)
	parts, err := p.s.lk.ListParticipants(ctx, r.name)
	if watched {
		p.roomLooked(ctx, look, participantIdentities(parts), err)
	}
	if err != nil {
		return err
	}
	// seen is who presence shows, one participant per person: p<id>, or
	// p<id>.view when that is all the person has in the room. The suffixed
	// participants are folded into the person, not listed beside them.
	seen := make(map[int64]livekit.Participant, len(parts))
	fold := voiceFold{
		direct: map[int64]bool{}, viaViewer: map[int64]bool{},
		screens: map[int64]livekit.Participant{}, views: map[int64]livekit.Participant{},
		listed: parts,
	}
	// undecided holds the principals whose entitlement could not be read.
	undecided := make(map[int64]struct{})
	// lost holds the principals this pass found no longer entitled: a share
	// of theirs ends with reason=access_lost, and an agent's room is rotated.
	// An agent removed for its marks is not one of them: it has lost no right,
	// so its share ends as one whose holder left, and the room stays
	// (docs/design/voice-control-plane.md §15 says why).
	lost := make(map[int64]bool)
	// again is set when this pass left someone in the room it could not deal
	// with: a removal that failed, or an entitlement it could not read. The
	// room is then polled on the next pass whatever its state says, instead
	// of waiting for the next sweep to notice it is still occupied.
	again := false
	// stuck is who the pass wanted out and LiveKit did not remove.
	var stuck []livekit.Participant
	agents, err := p.agentsListed(ctx, parts)
	agentsUnknown := err != nil
	if agentsUnknown {
		// Nobody is judged as an agent on this pass, and no person's place
		// depends on the answer.
		slog.ErrorContext(ctx, "voice: could not tell the agents in a room; the next pass retries", "channel", r.channelID, "error", err)
		again = true
	}
	p.noteAgentsListed(r, parts, agents, agentsUnknown)
	for _, part := range parts {
		pid, reason, err := p.entitle(ctx, part.Identity, r.channelID)
		_, role, parsed := parseVoiceParticipant(part.Identity)
		if err == nil && reason == "" && !parsed {
			// Whatever decided this identity entitled has not read it the way
			// the poller does: it names nobody, and nobody stays.
			reason = voiceReasonBadIdentity
		}
		if err == nil && reason == "" && slices.Contains(agents, pid) && agentMarksDiffer(pid, part) {
			reason = voiceReasonIdentityMismatch
		}
		if err != nil {
			// Not removed: removing on a database error would let a store
			// hiccup empty every room. Not newly shown either. Someone who
			// was entitled on the last pass keeps the state they had; the
			// next pass decides. Everyone else in the room is still handled
			// now, so a person removed on this pass leaves presence on this
			// pass, whatever happened to a neighbour's check.
			slog.ErrorContext(ctx, "voice: entitlement check failed", "channel", r.channelID, "error", err)
			if pid > 0 {
				undecided[pid] = struct{}{}
			}
			again = true
			continue
		}
		if reason != "" {
			if pid > 0 && reason != voiceReasonIdentityMismatch {
				lost[pid] = true
			}
			if !p.removeObserved(ctx, r, part, pid, reason) {
				again = true
				stuck = append(stuck, part)
			}
			continue
		}
		switch role {
		case voiceRoleScreen:
			fold.screens[pid] = part
		case voiceRoleView:
			fold.views[pid] = part
		default:
			seen[pid] = part
			fold.direct[pid] = true
		}
	}
	// A viewer alone is the person in the room (§13): shown, counted and
	// audited as joining and leaving, with no microphone. A companion alone is
	// not: it is not a person, only something that waits for one.
	for pid, view := range fold.views {
		if !fold.direct[pid] {
			seen[pid] = view
			fold.viaViewer[pid] = true
		}
	}
	fold.agents = p.agentsInRoom(ctx, r, seen, stuck, agents, agentsUnknown, undecided)
	if len(parts) != 0 {
		muted, err := p.mutedIn(ctx, r.channelID)
		if err != nil {
			// Nobody's microphone is touched on this pass, and presence
			// keeps what it showed.
			slog.ErrorContext(ctx, "voice: could not read who is muted in a room; the next pass retries", "channel", r.channelID, "error", err)
			again = true
		} else {
			fold.mutes, fold.mutesKnown = muted, true
		}
	}
	withdraw, camWithdraw, orphans := p.applyRoom(ctx, r, seen, fold, undecided, lost, again, since)
	// A microphone LiveKit lets through or refuses against a moderator's mute
	// is put right first: until then a muted person may be heard.
	if p.repairMutes(ctx, r, seen, fold, agents, agentsUnknown) {
		p.markRoom(r)
	}
	// Companions whose person has been gone past the grace are removed, like
	// the withdrawals, after the pass is applied and outside its locks.
	if p.removeOrphans(ctx, r, orphans) {
		p.mu.Lock()
		r.marked = true
		p.mu.Unlock()
	}
	// Screen-share sources nobody holds the share for are taken away after
	// the pass is applied, outside its locks: it is a LiveKit call.
	if p.withdrawShares(ctx, r, withdraw) {
		p.mu.Lock()
		r.marked = true
		p.mu.Unlock()
	}
	// Likewise the camera sources nobody holds a claim for, and the
	// publishers of tracks no withdrawal can take away (voice_camera.go).
	if p.withdrawCameras(ctx, r, camWithdraw) {
		p.mu.Lock()
		r.marked = true
		p.mu.Unlock()
	}
	// The share's holder is asked again on every pass, as use_voice is
	// (design §7.3): the pass above judged the person's place in the room,
	// this judges their right to share in it. A pass that returned early
	// with an error (LiveKit could not be asked) skips it until the next.
	p.sharesWithheld(ctx, r)
	// And every camera claim's holder their right to a camera (webcam-video
	// §4.5): use_camera, which covers use_voice, the brake and the cell.
	p.camerasWithheld(ctx, r)
	// Last, so that whatever the pass saw is applied: an agent that lost
	// voice, or half of it, has its room rotated (issue #3243), and so has one
	// that lost the right to a share or a camera it was given (issue #3573).
	p.enforceAgents(ctx, r, parts, agents, lost)
	return nil
}

// removeObserved removes a participant a pass found who must not be there.
// A failure is logged and left to the next pass, which finds them again: the
// participant is never added to the room's state, so no snapshot shows them.
// It reports whether the removal succeeded.
func (p *voicePoller) removeObserved(ctx context.Context, r *voiceRoomState, part livekit.Participant, pid int64, reason string) bool {
	identity := part.Identity
	removed, err := p.s.lk.Evict(ctx, r.name, identity)
	if err != nil {
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "voice: removal failed; the next pass retries", "channel", r.channelID, "principal", pid, "reason", reason, "error", err)
		}
		return false
	}
	// Audited when LiveKit actually disconnected someone: a participant who
	// left by themselves between the list and the call was not removed.
	if removed && p.firstRemoval(r.name, identity, part.JoinedAt) {
		_, role, _ := parseVoiceParticipant(identity)
		p.writeEvents(ctx, p.removedEvent(r.channelID, pid, reason, role))
	}
	return true
}

// removedEvent builds the voice_participant_removed row. The actor is the
// system: conchd removed someone. The removed principal is in the detail when
// the identity named one.
//
// For a suffixed participant (role screen or view) the detail gains
// participant=screen|view before source=observed, so that the two or three
// rows one person's loss of access writes are not mistaken for duplicates.
// The person's own row is unchanged.
func (p *voicePoller) removedEvent(channelID, pid int64, reason string, role voiceRole) voiceEvent {
	target := "none"
	if pid > 0 {
		target = strconv.FormatInt(pid, 10)
	}
	which := ""
	if role != voiceRolePerson {
		which = " participant=" + role.label()
	}
	return voiceEvent{
		actor: "system", action: store.AuditVoiceParticipantRemoved, channelID: channelID,
		detail: fmt.Sprintf("channel=%d audience=channel principal=%s reason=%s%s source=observed", channelID, target, reason, which),
	}
}

// sameOccupants reports whether a room's row in the occupancy document is
// unchanged by a pass that replaces old with next: the same principals, or
// nobody both before (a stale room shows nobody) and after.
func sameOccupants(old, next map[int64]voiceSeen, wasStale bool) bool {
	if wasStale {
		return len(next) == 0
	}
	if len(old) != len(next) {
		return false
	}
	for pid := range next {
		if _, ok := old[pid]; !ok {
			return false
		}
	}
	return true
}

// applyRoom replaces r's participants with seen and writes the events that
// follow from the difference between the two passes.
//
// Every join and leave is timed when the pass that noticed it is written, so
// it is accurate to one gap between passes: a join shorter than the gap can be
// missed entirely (design note §7). After an outage the difference spans the
// whole outage.
//
// Transmissions are not derived from the difference any more (issue #135).
// What the pass saw of each microphone goes to the transmit rule, together
// with the reported state as it is at this instant, and the rule's rows are
// written with the times it gives them. The instant of a pass is the moment
// it is applied here, under p.mu, after LiveKit has answered: the pass's time
// is read under the lock, and reportTransmit applies a report and reads its
// time under the same lock. So passes and reports are in one order, their
// times rise in that order, and the reported state a pass reads is the state
// at the instant of that pass.
//
// keep names principals whose entitlement could not be read on this pass: one
// who was in the room's state stays in it unchanged, and one who was not is
// not added. The transmit rule is told nothing about them on this pass.
// again keeps the room marked for the next pass. since is the room's eviction
// count when the pass asked LiveKit: anyone evicted after that is left out,
// because what the pass saw of them is older than their removal. A screen
// companion removed after that is left out of the companion memory only
// (staleScreens below); its parent and the share rule are unaffected.
// lost names those the pass found no longer entitled.
//
// The screen share is judged here too (judgeShareLocked), at the same instant
// and under the same locks, and its rows are written with the pass's. What it
// returns are the screen-share sources to withdraw, for the caller to ask
// LiveKit about once the pass is applied.

func (p *voicePoller) applyRoom(ctx context.Context, r *voiceRoomState, seen map[int64]livekit.Participant, fold voiceFold, keep map[int64]struct{}, lost map[int64]bool, again bool, since uint64) ([]shareWithdrawal, []cameraWithdrawal, []voiceOrphan) {
	next := make(map[int64]voiceSeen, len(seen))
	// gone holds principals evicted since the pass asked LiveKit.
	gone := make(map[int64]bool)

	// From before the transmit rule is fed until its rows are written
	// (voiceRoomState.order): a report in flight has its row in the log
	// before this pass reads the state it left, and no report is applied
	// between this pass and its rows.
	r.order.Lock()
	defer r.order.Unlock()
	releaseStays := p.holdStays(r, fold)
	defer releaseStays()
	p.mu.Lock()
	now := p.now()
	if r.retired {
		// Rotated away while this pass was reading it: whatever it saw is
		// in a room that no longer exists, and nobody is shown for it.
		p.mu.Unlock()
		return nil, nil, nil
	}
	old := r.participants
	for pid := range keep {
		if o, ok := old[pid]; ok {
			next[pid] = o
		}
	}
	for pid, at := range r.evicted {
		if at > since {
			delete(seen, pid)
			gone[pid] = true
			// Still connected as far as this pass saw: look again at once.
			again = true
		} else {
			delete(r.evicted, pid)
		}
	}
	// staleScreens are principals whose screen companion conchd removed after
	// this pass asked LiveKit (issue #2481). What the pass saw of their
	// .screen may be the removed connection, or may be a replacement: it
	// cannot tell which, so it puts neither into r.companions and looks again
	// at once. The share and camera withdrawal rules also defer this screen
	// to the next pass (issue #2524). A token signed since the
	// removal keeps counting as present until a pass that began after the
	// removal has listed the room, so a second request is still refused.
	var staleScreens map[int64]struct{}
	for pid, at := range r.screenRemoved {
		if at <= since {
			delete(r.screenRemoved, pid)
			continue
		}
		if staleScreens == nil {
			staleScreens = make(map[int64]struct{})
		}
		staleScreens[pid] = struct{}{}
		again = true
		if _, issued := r.screenIssued[pid]; issued {
			r.screenIssued[pid] = now
		}
	}
	for pid, part := range seen {
		s := voiceSeen{
			transmitting: part.Transmitting(), joinedAt: part.JoinedAt, joinedKnown: !part.JoinedAt.IsZero(),
			reportedJoin: part.JoinedAt, viaViewer: fold.viaViewer[pid], participantSID: part.SID, presenceOwner: part.Metadata,
		}
		_, s.agent = fold.agents[pid]
		if !s.joinedKnown {
			s.joinedAt = now
			if o, ok := old[pid]; ok {
				s.joinedAt, s.joinedKnown = o.joinedAt, o.joinedKnown
			}
		}
		if o, ok := old[pid]; ok && !o.viaViewer && !s.viaViewer &&
			s.participantSID != "" && o.participantSID == s.participantSID && o.presenceOwner == s.presenceOwner {
			s.muted, s.deafened = o.muted, o.deafened
			s.presenceRevision = o.presenceRevision
			if s.transmitting {
				s.presenceGrace = max(0, o.presenceGrace-1)
				s.presenceGraceUsed = o.presenceGraceUsed
			}
		}
		next[pid] = s
	}
	pids := make([]int64, 0, len(old)+len(next))
	for pid := range old {
		pids = append(pids, pid)
	}
	for pid := range next {
		if _, ok := old[pid]; !ok {
			pids = append(pids, pid)
		}
	}
	// The joins and leaves of agents are not read off old and next: some of
	// these agents are in neither.
	stays := p.passStaysLocked(r, old, fold, keep, gone)
	for pid := range stays {
		if !slices.Contains(pids, pid) {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)

	reconnected := func(pid int64) bool {
		o, wasThere := old[pid]
		n, isThere := next[pid]
		// A viewer standing in for the person, or the person taking over from
		// one, is the same person present, not a connection replaced.
		return wasThere && isThere && o.viaViewer == n.viaViewer && o.joinedKnown && n.joinedKnown && !o.joinedAt.Equal(n.joinedAt)
	}
	// The transmit rule. A connection replaced by another between two passes
	// left: whatever it had open is closed before the new connection is
	// looked at. A reported `started` received since the previous pass is the
	// exception: the new connection may well have made it, and keeps it
	// (transmitTrack.replace, issue #501). Otherwise the new one starts from a
	// reported state of `stopped`.
	left := make(map[int64][]transmitRow)
	mics := make(map[int64]micObservation, len(next))
	for pid, n := range next {
		if _, kept := keep[pid]; kept {
			continue
		}
		if n.viaViewer {
			// No p<id>, so no microphone to observe: the rule sees them as
			// absent, as it would a person who is not in the room.
			continue
		}
		if reconnected(pid) {
			left[pid] = r.transmit.replace(now, pid)
		}
		mics[pid] = micQuiet
		if n.transmitting {
			mics[pid] = micTransmitting
		}
	}
	judged := r.transmit.pass(now, mics, keep)

	// The screen share. A share that ends because its holder left is written
	// before their leaving, as a transmission is; a share nobody granted is
	// written after the pass's joins, so that it follows the joining of whoever
	// published it.
	shareRows, withdraw, changed := p.judgeShareLocked(r, now, seen, fold, keep, lost, since)
	// The cameras, judged the same way, at the same instant (voice_camera.go).
	cameraRows, camWithdraw, camChanged := p.judgeCamerasLocked(r, now, seen, fold, keep, lost, since)
	changed = changed || camChanged
	shareRows = append(shareRows, cameraRows...)
	var events, unclaimed []voiceEvent
	for _, e := range shareRows {
		if e.action == store.AuditVoiceShareUnclaimed || e.action == store.AuditVoiceCameraUnclaimed {
			unclaimed = append(unclaimed, e)
		} else {
			events = append(events, e)
		}
	}
	ev := func(action string, pid int64) {
		if _, agent := stays[pid]; agent {
			return // stays has its rows
		}
		events = append(events, voiceEvent{
			actor: fmt.Sprintf("principal:%d", pid), action: action, channelID: r.channelID,
			detail: fmt.Sprintf("channel=%d audience=channel source=observed", r.channelID),
		})
	}
	for _, pid := range pids {
		o, wasThere := old[pid]
		n, isThere := next[pid]
		replaced := reconnected(pid)
		// A transmission closed because its principal left is written
		// before the leaving, as it always was.
		events = append(events, transmitEvents(r.channelID, left[pid])...)
		if wasThere && (!isThere || n.agent && n.viaViewer) {
			events = append(events, transmitEvents(r.channelID, judged[pid])...)
			delete(judged, pid)
		}
		events = append(events, stays[pid]...)
		switch {
		case wasThere && (!isThere || replaced):
			// Gone, or displaced by a new connection between two passes
			// (the same identity joining again replaces the first).
			ev(store.AuditVoiceLeft, pid)
			changed = true
			if replaced {
				ev(store.AuditVoiceJoined, pid)
			}
		case !wasThere && isThere:
			ev(store.AuditVoiceJoined, pid)
			changed = true
		case wasThere && isThere && o.transmitting != n.transmitting:
			// The poller exposes the observed microphone in presence after
			// the short grace for a reported mute or deafen.
			changed = true
			// For finding a roster that stays on "transmitting" (issue
			// #1041): when the poller saw the flip, as opposed to when the
			// client reported it. Ids only; no room name.
			slog.DebugContext(ctx, "voice: poller saw the microphone change", "channel", r.channelID, "principal", pid, "transmitting", n.transmitting)
		case wasThere && isThere && (o.viaViewer != n.viaViewer || o.muted != n.muted || o.deafened != n.deafened ||
			o.presenceTransmitting() != n.presenceTransmitting()):
			// The viewer can take over without a change in the raw microphone
			// state or the roster. Wake readers to clear the old controls or
			// to expose a live microphone once the grace ends.
			changed = true
		}
		events = append(events, transmitEvents(r.channelID, judged[pid])...)
		delete(judged, pid)
	}
	// What is left belongs to principals who are in neither state: holders
	// who reported and are not in the room.
	rest := make([]int64, 0, len(judged))
	for pid := range judged {
		rest = append(rest, pid)
	}
	slices.Sort(rest)
	for _, pid := range rest {
		events = append(events, transmitEvents(r.channelID, judged[pid])...)
	}
	events = append(events, unclaimed...)
	// What the room's row shows (occupancyLocked): its people, or nobody
	// while it was stale. Only a change to who is shown wakes the occupancy
	// sockets: someone in or out, or one person swapped for another in a
	// single pass, which keeps the count and changes the ids (issue #1103).
	// A transmit flip, a share or a reconnection changes neither; a share
	// starting or ending wakes them through notify (issue #2555).
	counted := !sameOccupants(old, next, r.stale)
	// A stale room shown again shows people it hid, even when they are the
	// same as before the failure and none of the cases above saw a change
	// (issue #610). An empty one makes its channel available again.
	if r.stale {
		changed = true
	}
	orphans := p.foldCompanionsLocked(r, now, fold, keep, gone, staleScreens)
	if p.foldMutesLocked(r, fold, next, since) {
		changed = true
	}
	r.participants = next
	r.stale = false
	r.marked = again
	p.mu.Unlock()

	// Up to the last join or leave of an agent the rows of the stays are to
	// stay in order; the rest is nobody else's concern.
	staysEnd := lastStay(events)
	p.writeEvents(ctx, events[:staysEnd]...)
	releaseStays()
	p.writeEvents(ctx, events[staysEnd:]...)
	if changed {
		p.notify(r.channelID)
	}
	if counted {
		p.notifyOccupancy()
	}
	return withdraw, camWithdraw, orphans
}

// voiceFold is what a pass found of the suffixed participants of the people it
// found entitled (issue #932). direct says p<id> itself is in the room;
// viaViewer, that the participant presence shows for the person is their
// p<id>.view because they have no p<id>; screens and views hold the
// participants of those roles, by principal.
//
// For the audit of agents (agent_voice_audit.go), listed is everybody LiveKit
// listed, entitled or not, and agents every agent that is still in the room as
// far as the pass knows, also one it could not remove.
//
// mutes is everybody muted for everyone in the channel, when mutesKnown says
// it could be read (repairMutes, foldMutesLocked).
type voiceFold struct {
	direct, viaViewer map[int64]bool
	screens, views    map[int64]livekit.Participant
	listed            []livekit.Participant
	agents            map[int64]agentListed
	mutes             []int64
	mutesKnown        bool
}

// voiceOrphan is a p<id>.screen to remove: its person has not been in the room
// for the grace.
type voiceOrphan struct {
	principalID int64
	joinedAt    time.Time
}

// foldCompanionsLocked records which suffixed participants this pass listed,
// and returns the companions whose person has been missing from every pass for
// voiceCompanionGrace. A person whose entitlement could not be read keeps what
// was known of them; one evicted since the pass asked is not looked at. A
// viewer is never an orphan: it needs no p<id>. The caller holds p.mu.
func (p *voicePoller) foldCompanionsLocked(r *voiceRoomState, now time.Time, fold voiceFold, keep map[int64]struct{}, gone map[int64]bool, staleScreens map[int64]struct{}) []voiceOrphan {
	old := r.companions
	next := make(map[int64]voiceCompanion, len(fold.screens)+len(fold.views))
	for pid := range keep {
		if o, ok := old[pid]; ok {
			next[pid] = o
		}
	}
	pids := make([]int64, 0, len(fold.screens)+len(fold.views))
	for pid := range fold.screens {
		pids = append(pids, pid)
	}
	for pid := range fold.views {
		if _, ok := fold.screens[pid]; !ok {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	var orphans []voiceOrphan
	for _, pid := range pids {
		if _, undecided := keep[pid]; undecided || gone[pid] {
			continue
		}
		screen, hasScreen := fold.screens[pid]
		_, hasView := fold.views[pid]
		if _, stale := staleScreens[pid]; stale {
			// Removed after this pass asked LiveKit: see applyRoom.
			screen, hasScreen = livekit.Participant{}, false
			if !hasView {
				continue
			}
		}
		c := voiceCompanion{screen: hasScreen, view: hasView}
		if hasScreen && !fold.direct[pid] {
			c.orphanSince = old[pid].orphanSince
			if c.orphanSince.IsZero() {
				c.orphanSince = now
			}
			if now.Sub(c.orphanSince) >= voiceCompanionGrace {
				orphans = append(orphans, voiceOrphan{principalID: pid, joinedAt: screen.JoinedAt})
			}
		}
		next[pid] = c
	}
	r.companions = next
	return orphans
}

// removeOrphans removes companions whose person is gone, and writes
// voice_companion_removed for each LiveKit actually disconnected. A failure is
// logged and the next pass tries again; it reports whether there was one.
func (p *voicePoller) removeOrphans(ctx context.Context, r *voiceRoomState, orphans []voiceOrphan) (again bool) {
	for _, o := range orphans {
		identity := voiceParticipantIdentity(o.principalID, voiceRoleScreen)
		removed, err := p.s.lk.Evict(ctx, r.name, identity)
		if err != nil {
			if ctx.Err() == nil {
				slog.WarnContext(ctx, "voice: removing an orphaned companion failed; the next pass retries", "channel", r.channelID, "principal", o.principalID, "error", err)
			}
			again = true
			continue
		}
		if removed && p.firstRemoval(r.name, identity, o.joinedAt) {
			p.writeEvents(ctx, voiceEvent{
				actor: "system", action: store.AuditVoiceCompanionRemoved, channelID: r.channelID,
				detail: fmt.Sprintf("channel=%d principal=%d participant=%s reason=orphaned", r.channelID, o.principalID, voiceRoleScreen.label()),
			})
		}
	}
	return again
}

// ---------------------------------------------------------------------------
// Outage state

// fail records that LiveKit could not be asked. The first failure of an
// outage writes one voice_enforcement_unavailable event and tells subscribers
// presence is unavailable; every failure lengthens the wait before the next
// attempt, 1 s doubling to 30 s.
func (p *voicePoller) fail(ctx context.Context, err error) {
	now := p.now()
	p.mu.Lock()
	first := !p.down
	p.down = true
	if p.backoff == 0 {
		p.backoff = voiceBackoffMin
	} else {
		p.backoff = min(p.backoff*2, voiceBackoffMax)
	}
	p.retryAt = now.Add(p.backoff)
	wait := p.backoff
	// What was last seen is no longer known. It stays hidden after LiveKit
	// answers again until each room has been read: a sweep can end the
	// outage before any room is polled. A room no pass would poll holds
	// nobody, as before the outage. It is left alone: nothing would read it,
	// so its channel would wait for ever.
	for _, r := range p.rooms {
		if p.polledLocked(r, now) {
			r.hideLocked(now)
		}
	}
	p.roomsUnknownLocked()
	p.mu.Unlock()
	if first {
		slog.WarnContext(ctx, "voice: livekit unreachable; enforcement and presence are unavailable", "error", err)
		p.writeEvents(ctx, voiceEvent{actor: "system", action: store.AuditVoiceEnforcementUnavailable, detail: "source=observed"})
		p.notifyAll()
		return
	}
	slog.DebugContext(ctx, "voice: livekit still unreachable", "retry_in", wait)
}

// health is what /healthz says about voice (issue #446): the same view the
// presence documents give, available only once LiveKit has answered and while
// it still does.
func (p *voicePoller) health() schema.HealthVoice {
	if p.s.lk == nil {
		return schema.HealthVoiceNotConfigured
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.contacted || p.down {
		return schema.HealthVoiceUnavailable
	}
	return schema.HealthVoiceOK
}

// succeed records that LiveKit answered. It ends an outage and reports the
// first contact; subscribers are told because availability changed.
func (p *voicePoller) succeed() {
	p.mu.Lock()
	changed := p.succeedLocked()
	p.mu.Unlock()
	if changed {
		p.notifyAll()
	}
}

// succeedLocked is succeed for a caller that holds p.mu. It reports whether
// availability changed: the caller then calls notifyAll, with the lock
// released.
func (p *voicePoller) succeedLocked() bool {
	changed := p.down || !p.contacted
	if p.down {
		slog.Info("voice: livekit reachable again")
		// The time a room may keep its channel waiting starts here, not when
		// the outage did.
		now := p.now()
		for _, r := range p.rooms {
			if r.stale {
				r.staleSince = now
			}
		}
	}
	p.down, p.contacted = false, true
	p.backoff, p.retryAt = 0, time.Time{}
	return changed
}

// hideLocked makes r stale: what is known of it is what was last seen. It is
// marked with it, so the next pass reads it, whatever else would have put it
// in use, and every pass after that until one succeeds. The caller holds
// voicePoller.mu.
func (r *voiceRoomState) hideLocked(now time.Time) {
	if !r.stale {
		r.stale, r.staleSince = true, now
	}
	r.marked = true
}

// unreadLocked reports whether a room of channelID is waiting to be read, so
// that who is in the channel's voice is not known: its presence is then not
// available, which is not the same as "nobody is there" (issue #3857: a page
// ends its share when it is told that). It is false again once the room has
// been read, which the pass right after an outage does, and at the latest
// after voiceUnreadHold: a room LiveKit cannot answer for, while it answers
// for others, must not keep people out of the channel's voice. It then shows
// nobody. The caller holds p.mu.
func (p *voicePoller) unreadLocked(channelID int64) bool {
	now := p.now()
	for _, r := range p.rooms {
		if r.channelID == channelID && r.stale && now.Sub(r.staleSince) < voiceUnreadHold {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Removal bookkeeping

// firstRemoval reports whether a successful removal of identity's connection
// to room should be audited: false when the removal of that same connection
// was audited within voiceRemovalDedupe. joinedAt identifies the connection;
// when LiveKit did not report one, any removal of the identity in that time
// counts as the same.
func (p *voicePoller) firstRemoval(room, identity string, joinedAt time.Time) bool {
	now := p.now()
	key := room + "\x00" + identity
	if !joinedAt.IsZero() {
		key += "\x00" + strconv.FormatInt(joinedAt.UnixMilli(), 10)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, at := range p.removed {
		if now.Sub(at) >= voiceRemovalDedupe {
			delete(p.removed, k)
		}
	}
	if _, ok := p.removed[key]; ok {
		return false
	}
	p.removed[key] = now
	return true
}

// evict removes principalID from rooms right now, without waiting for a pass:
// the member was removed, the principal disabled, or its credentials revoked.
// It never fails the caller's request. What it cannot do (LiveKit down, a
// removal refused) is left to the passes: an unentitled participant is found
// by membership. It is the immediate half of the per-pass removal, for
// identities the rotation of a room does not cover (one conchd never issued a
// session to); a holder's room is rotated instead (issue #161).
//
// The participant leaves presence first: nobody who has just lost their place
// is shown to the room for even one more pass.
func (p *voicePoller) evict(ctx context.Context, rooms []store.VoiceRoom, principalID int64, reason string) {
	if p.s.lk == nil || len(rooms) == 0 {
		return
	}
	// A caller who hangs up must not cancel a security action.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), voiceEvictTimeout)
	defer cancel()
	identity := voiceIdentity(principalID)
	var wg sync.WaitGroup
	sem := make(chan struct{}, voicePollConcurrency)
	for _, room := range rooms {
		if room.NetID != 0 {
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			p.evictFromRoom(ctx, room, principalID, identity, reason)
		}()
	}
	wg.Wait()
}

func (p *voicePoller) evictFromRoom(ctx context.Context, room store.VoiceRoom, principalID int64, identity, reason string) {
	// Whatever the transmit rule had open for them is closed, with
	// reason=left, and written at the moment they leave presence (forget):
	// before LiveKit is asked, and so before their removal and their leaving
	// are written.
	was, ok := p.forget(ctx, room.RoomName, principalID)
	// A failure is logged and left to the passes.
	_ = p.evictForgotten(ctx, room, principalID, identity, reason, was, ok)
}

// evictForgotten is the LiveKit half of evictFromRoom, for a principal that
// forget already took out of presence (was and ok are what it returned). It
// reports the first failure to remove the person or their companion or viewer,
// after trying them all: a caller that must not answer success on a failed
// removal (a moderator's, docs/design/moderation.md §4) needs it, the rest
// leave a failure to the passes.
func (p *voicePoller) evictForgotten(ctx context.Context, room store.VoiceRoom, principalID int64, identity, reason string, was voiceSeen, ok bool) error {
	stay := p.stayIn(room, principalID)
	removed, err := p.s.lk.Evict(ctx, room.RoomName, identity)
	var events []voiceEvent
	if err != nil {
		slog.WarnContext(ctx, "voice: immediate removal failed; passes retry", "channel", room.ChannelID, "principal", principalID, "reason", reason, "error", err)
	} else {
		joined := time.Time{}
		if was.joinedKnown {
			joined = was.joinedAt
		}
		// Audited when LiveKit disconnected someone, whether or not a pass
		// had seen them yet: a person removed a moment after joining was
		// still removed.
		if removed && p.firstRemoval(room.RoomName, identity, joined) {
			events = append(events, p.removedEvent(room.ChannelID, principalID, reason, voiceRolePerson))
		}
	}
	// Their companion and viewer go with them, whether or not a pass has
	// listed them: one that connected since the last pass would otherwise keep
	// publishing until the next. LiveKit's not_found is removed=false, so a
	// room with nobody by that identity writes no row. Each removal is its own
	// row.
	companionEvents, companionErr := p.evictCompanions(ctx, room, principalID, reason)
	events = append(events, companionEvents...)
	// An agent has left once LiveKit has let go of all it had there, whether
	// or not presence showed it.
	if stay != nil {
		p.unwritten.order.Lock()
		defer p.unwritten.order.Unlock()
	}
	events = append(events, p.closeEvictedStay(room, principalID, stay, err == nil && companionErr == nil)...)
	if ok {
		if !was.agent {
			actor := fmt.Sprintf("principal:%d", principalID)
			detail := fmt.Sprintf("channel=%d audience=channel source=observed", room.ChannelID)
			events = append(events, voiceEvent{actor: actor, action: store.AuditVoiceLeft, channelID: room.ChannelID, detail: detail})
		}
		p.notify(room.ChannelID)
		p.notifyOccupancy()
	}
	p.writeEvents(ctx, events...)
	return errors.Join(err, companionErr)
}

// evictCompanions removes principalID's companion and viewer from room, whose
// person lost their place for reason, and returns the voice_participant_removed
// rows for those LiveKit disconnected, and the failures joined. A failure is
// logged and left to the passes.
func (p *voicePoller) evictCompanions(ctx context.Context, room store.VoiceRoom, principalID int64, reason string) ([]voiceEvent, error) {
	var events []voiceEvent
	var errs []error
	for _, role := range []voiceRole{voiceRoleScreen, voiceRoleView} {
		identity := voiceParticipantIdentity(principalID, role)
		removed, err := p.s.lk.Evict(ctx, room.RoomName, identity)
		if err != nil {
			slog.WarnContext(ctx, "voice: immediate removal of a companion failed; passes retry", "channel", room.ChannelID, "principal", principalID, "participant", role.label(), "reason", reason, "error", err)
			errs = append(errs, err)
			continue
		}
		if removed && p.firstRemoval(room.RoomName, identity, time.Time{}) {
			events = append(events, p.removedEvent(room.ChannelID, principalID, reason, role))
		}
	}
	return events, errors.Join(errs...)
}

// roomNamed returns the state of the room called name, or nil if the poller
// has none. It does not make one.
func (p *voicePoller) roomNamed(name string) *voiceRoomState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rooms[name]
}

// forgetEverywhere takes principalID out of presence in every room the
// poller has them in, with the events of their leaving, without calling
// LiveKit: used when the rooms to evict from could not be read.
func (p *voicePoller) forgetEverywhere(ctx context.Context, principalID int64) {
	p.mu.Lock()
	var rooms []*voiceRoomState
	for _, r := range p.rooms {
		if _, ok := r.participants[principalID]; ok {
			rooms = append(rooms, r)
		}
	}
	p.mu.Unlock()
	// One room at a time, each under its own order (voiceRoomState.order);
	// in order of channel, so that the rows come out the same way every time.
	slices.SortFunc(rooms, func(a, b *voiceRoomState) int {
		return cmp.Or(cmp.Compare(a.channelID, b.channelID), cmp.Compare(a.name, b.name))
	})
	for _, r := range rooms {
		r.order.Lock()
		p.mu.Lock()
		now := p.now()
		was, ok := r.participants[principalID]
		if r.retired || !ok {
			// Forgotten, or gone from it, while this waited its turn.
			p.mu.Unlock()
			r.order.Unlock()
			continue
		}
		delete(r.participants, principalID)
		r.seq++
		r.evicted[principalID] = r.seq
		// Someone is still connected there: keep the room polled.
		r.marked = true
		actor := fmt.Sprintf("principal:%d", principalID)
		detail := fmt.Sprintf("channel=%d audience=channel source=observed", r.channelID)
		events := p.endShareLocked(r, principalID, voiceShareStopAccessLost)
		events = append(events, p.endCameraLocked(r, principalID, voiceCameraStopAccessLost, 0)...)
		events = append(events, transmitEvents(r.channelID, r.transmit.leave(now, principalID))...)
		if !was.agent { // an agent is still connected: the pass that sees it gone writes that
			events = append(events, voiceEvent{actor: actor, action: store.AuditVoiceLeft, channelID: r.channelID, detail: detail})
		}
		p.mu.Unlock()
		p.writeEvents(ctx, events...)
		r.order.Unlock()
		p.notify(r.channelID)
		p.notifyOccupancy()
	}
}

// forget takes principalID out of the room's presence and reports what it
// held. Whatever the transmit rule had open for them is closed (reason=left,
// timed now: they are gone from presence at this instant) and those rows are
// written here, under the room's order. ok is false when the poller did not
// believe the principal was there.
func (p *voicePoller) forget(ctx context.Context, room string, principalID int64) (voiceSeen, bool) {
	r := p.roomNamed(room)
	if r == nil {
		return voiceSeen{}, false
	}
	r.order.Lock()
	defer r.order.Unlock()
	p.mu.Lock()
	if r.retired {
		// Forgotten while this waited its turn: everyone in it has been
		// recorded as having left already.
		p.mu.Unlock()
		return voiceSeen{}, false
	}
	s, ok := r.participants[principalID]
	delete(r.participants, principalID)
	delete(r.companions, principalID)
	// Recorded even when the poller had not seen them: a pass in flight may
	// be about to.
	r.seq++
	r.evicted[principalID] = r.seq
	// A share of theirs ends now, as they leave presence: they lost their
	// place, and the removal that follows takes the connection away.
	// So does a camera of theirs (ADR-015).
	events := p.endShareLocked(r, principalID, voiceShareStopAccessLost)
	events = append(events, p.endCameraLocked(r, principalID, voiceCameraStopAccessLost, 0)...)
	shareEnded := len(events) > 0
	events = append(events, transmitEvents(r.channelID, r.transmit.leave(p.now(), principalID))...)
	p.mu.Unlock()
	p.writeEvents(ctx, events...)
	if shareEnded && !ok {
		// evictFromRoom tells the channel only when they were in presence.
		p.notify(r.channelID)
	}
	return s, ok
}

// ---------------------------------------------------------------------------
// Audit

// writeEvents appends rows to the audit log. A failure is logged and does not
// stop the poller: presence and enforcement are more important than a
// complete record of one observation. The write is not tied to the pass's
// context, so a shutdown does not drop events already derived.
func (p *voicePoller) writeEvents(ctx context.Context, events ...voiceEvent) {
	ctx = context.WithoutCancel(ctx)
	for _, e := range events {
		if e.agentID != 0 {
			p.writeStay(ctx, e)
			continue
		}
		if err := p.writeEvent(ctx, e); err != nil {
			slog.ErrorContext(ctx, "voice: audit write failed", "action", e.action, "channel", e.channelID, "error", err)
		}
	}
}

// writeEvent appends one row: at the time it carries, or now if it carries
// none.
func (p *voicePoller) writeEvent(ctx context.Context, e voiceEvent) error {
	subject := "voice"
	if e.channelID > 0 {
		subject = fmt.Sprintf("channel:%d", e.channelID)
	}
	if e.agentID != 0 && !e.at.IsZero() {
		_, err := p.appendAuditLate(ctx, e.actor, e.action, subject, e.detail, e.at, e.sponsorID)
		return err
	}
	if e.at.IsZero() {
		_, err := p.appendAuditNow(ctx, e.actor, e.action, subject, e.detail)
		return err
	}
	_, err := p.appendAudit(ctx, e.actor, e.action, subject, e.detail, e.at)
	return err
}

// ---------------------------------------------------------------------------
// Presence documents and subscribers

// snapshot is the whole voice state of a channel as a v1 reader sees it. It
// never contains a room name or a token. Participants last seen are not
// reported while LiveKit cannot be reached (schema: not available implies no
// rooms), and nothing is available until LiveKit has answered once. After an
// outage, a failed read and a start, a channel is available once its room has
// been read (unreadLocked).
//
// viewer is who reads it. Everything in it is the same for every reader but
// share_ended, which says why the viewer's own last share ended and is in
// their snapshot alone, and, with several streams in the room, which one
// stream a v1 reader is shown (voicePresenceSnapshot); a zero viewer gets
// none of the first and the earliest stream.
func (p *voicePoller) snapshot(channelID, viewer int64) schema.VoicePresenceV1 {
	p.mu.Lock()
	defer p.mu.Unlock()
	doc, _ := p.snapshotLocked(channelID, viewer, schema.VoicePresenceSchemaV1)
	v1, _ := doc.(schema.VoicePresenceV1)
	return v1
}

// snapshotV is snapshot for the version named (schema.VoicePresenceSchemaV1
// or a newer version).
func (p *voicePoller) snapshotV(channelID, viewer int64, version string) (voicePresenceDoc, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotLocked(channelID, viewer, version)
}

// voicePresenceDoc is a negotiated presence document: what a socket
// or the GET route validates and encodes.
type voicePresenceDoc interface {
	Validate() error
}

// voicePresenceVersion reads the presence version a request asks for
// (schema.VoicePresenceSchemaParam, issue #1483): absent means v1, an explicit
// name must be a supported version, and a repeated value is refused. It is
// read before the channel is looked at, so a refusal says nothing about the
// channel.
func voicePresenceVersion(q url.Values) (string, bool) {
	values, named := q[schema.VoicePresenceSchemaParam]
	if !named {
		return schema.VoicePresenceSchemaV1, true
	}
	if len(values) == 1 {
		switch values[0] {
		case schema.VoicePresenceSchemaV1, schema.VoicePresenceSchemaV2, schema.VoicePresenceSchemaV3:
			return values[0], true
		}
	}
	return "", false
}

// voiceSharerRow is one started share as a snapshot lists it.
type voiceSharerRow struct {
	principalID int64
	startedAt   time.Time
	audio       bool
	quality     *schema.VoiceShareQualityV3
}

// v1Sharer is the one stream a v1 reader is shown (design §2.3): the
// viewer's own if they hold one, otherwise the earliest-started, ties to the
// lowest principal id, so the picture does not change under a viewer when
// another person starts. 0 when no stream has started.
func v1Sharer(rows []voiceSharerRow, viewer int64) int64 {
	var pick *voiceSharerRow
	for i := range rows {
		row := &rows[i]
		if viewer != 0 && row.principalID == viewer {
			return viewer
		}
		if pick == nil || row.startedAt.Before(pick.startedAt) ||
			(row.startedAt.Equal(pick.startedAt) && row.principalID < pick.principalID) {
			pick = row
		}
	}
	if pick == nil {
		return 0
	}
	return pick.principalID
}

// snapshotLocked builds the presence document of version for channelID as
// viewer reads it, and validates it. The caller holds p.mu.
func (p *voicePoller) snapshotLocked(channelID, viewer int64, version string) (voicePresenceDoc, error) {
	v2 := version == schema.VoicePresenceSchemaV2
	v3 := version == schema.VoicePresenceSchemaV3
	name := schema.VoicePresenceSchemaV1
	if v2 || v3 {
		name = version
	}
	base := schema.VoicePresenceV1{Schema: name, ChannelID: channelID, Rooms: []schema.VoicePresenceRoom{}}
	roomV2 := schema.VoicePresenceRoomV2{Participants: []schema.VoiceParticipantV2{}}
	roomV3 := schema.VoicePresenceRoomV3{Participants: []schema.VoiceParticipantV3{}}
	build := func() voicePresenceDoc {
		if v3 {
			return schema.VoicePresenceV3{Schema: base.Schema, ChannelID: channelID, Configured: base.Configured, Available: base.Available,
				Rooms: []schema.VoicePresenceRoomV3{}, ShareEnded: base.ShareEnded, CameraEnded: base.CameraEnded}
		}
		if v2 {
			return schema.VoicePresenceV2{Schema: base.Schema, ChannelID: channelID, Configured: base.Configured, Available: base.Available,
				Rooms: []schema.VoicePresenceRoomV2{}, ShareEnded: base.ShareEnded, CameraEnded: base.CameraEnded}
		}
		return base
	}
	if p.s.lk == nil {
		return build(), nil
	}
	base.Configured = true
	if ended, ok := p.shareEnded[voiceShareEndKey{channelID: channelID, principalID: viewer}]; ok && viewer != 0 {
		base.ShareEnded = &ended
	}
	// As share_ended: the viewer's own camera's end, in their document alone.
	if ended, ok := p.cameraEnded[voiceShareEndKey{channelID: channelID, principalID: viewer}]; ok && viewer != 0 {
		base.CameraEnded = &ended
	}
	if !p.contacted || p.down || p.unreadLocked(channelID) {
		return build(), nil
	}
	base.Available = true
	roomV1 := schema.VoicePresenceRoom{Participants: []schema.VoiceParticipant{}}
	for _, r := range p.rooms {
		if r.channelID != channelID || r.stale {
			continue
		}
		// The shares that have started, on their holders, for as long as
		// they are shown (voice_share.go); a pending one is not shown yet.
		var rows []voiceSharerRow
		for pid, c := range r.shares {
			if !c.pending {
				rows = append(rows, voiceSharerRow{principalID: pid, startedAt: c.startedAt, audio: c.audio, quality: c.quality})
			}
		}
		shown := v1Sharer(rows, viewer)
		for pid, s := range r.participants {
			// Whoever a moderator muted is never shown transmitting, in any
			// version: what a pass last saw of the microphone can be older
			// than the mute (VoiceParticipantV3.Normalized).
			muted := r.mutes[pid].muted
			transmitting := s.presenceTransmitting() && !muted
			// A camera likewise: from the claim's answer until it ends
			// (ADR-015, design §5), whichever of their participants sends it.
			camera := r.cameras[pid] != nil && !r.cameras[pid].pending
			var row *voiceSharerRow
			for i := range rows {
				if rows[i].principalID == pid {
					row = &rows[i]
				}
			}
			if v2 || v3 {
				part := schema.VoiceParticipantV3{
					PrincipalID: pid,
					// Every V3 member may publish into the channel-wide room
					// (voiceAudiences); a listen-only room arrives with nets.
					CanPublish:   true,
					Transmitting: transmitting,
					JoinedAt:     schema.NewTimestamp(s.joinedAt),
					Camera:       camera,
					Muted:        s.muted,
					Deafened:     s.deafened,
					ServerMuted:  muted,
				}
				if row != nil {
					started := schema.NewTimestamp(row.startedAt)
					part.Sharing, part.SharingAudio, part.ShareStartedAt = true, row.audio, &started
					if row.quality != nil {
						q := *row.quality
						part.ShareQuality = &q
					}
				}
				if v3 {
					roomV3.Participants = append(roomV3.Participants, part.Normalized())
				} else {
					roomV2.Participants = append(roomV2.Participants, part.Legacy())
				}
				continue
			}
			// v1 lists at most one sharer, with v1's fields and no more
			// (design §2.3).
			sharing := row != nil && pid == shown
			roomV1.Participants = append(roomV1.Participants, schema.VoiceParticipant{
				PrincipalID:  pid,
				CanPublish:   true,
				Transmitting: transmitting,
				JoinedAt:     schema.NewTimestamp(s.joinedAt),
				Sharing:      sharing,
				SharingAudio: sharing && row.audio,
				Camera:       camera,
			})
		}
	}
	slices.SortFunc(roomV1.Participants, func(a, b schema.VoiceParticipant) int { return cmp.Compare(a.PrincipalID, b.PrincipalID) })
	slices.SortFunc(roomV2.Participants, func(a, b schema.VoiceParticipantV2) int { return cmp.Compare(a.PrincipalID, b.PrincipalID) })
	slices.SortFunc(roomV3.Participants, func(a, b schema.VoiceParticipantV3) int { return cmp.Compare(a.PrincipalID, b.PrincipalID) })
	var doc voicePresenceDoc
	if v3 {
		d := build().(schema.VoicePresenceV3)
		d.Rooms = append(d.Rooms, roomV3)
		doc = d
	} else if v2 {
		d := build().(schema.VoicePresenceV2)
		d.Rooms = append(d.Rooms, roomV2)
		doc = d
	} else {
		base.Rooms = append(base.Rooms, roomV1)
		doc = base
	}
	if err := doc.Validate(); err != nil {
		return nil, fmt.Errorf("voice: built an invalid %s presence document for channel %d: %w", name, channelID, err)
	}
	return doc, nil
}

// metricCounts is what the metrics endpoint reports of voice (issue #562,
// metrics.go): the rooms with somebody in them, the connections in those
// rooms, and the screen shares that have started, all as presence shows them,
// so nothing during an outage or in a stale room. It names no room and no
// one. A rotated room is gone from rooms, so it stops counting at once.
func (p *voicePoller) metricCounts() (rooms, participants, shares int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.s.lk == nil || !p.contacted || p.down {
		return 0, 0, 0
	}
	for _, r := range p.rooms {
		if r.stale {
			continue
		}
		if n := len(r.participants); n > 0 {
			rooms++
			participants += n
		}
		for _, c := range r.shares {
			if !c.pending {
				shares++
			}
		}
	}
	return rooms, participants, shares
}

// voiceSub is one presence socket's subscription. wake has room for one
// queued notification: the poller only ever does a non-blocking send, so a
// slow socket costs the poller nothing, and several changes collapse into one
// wake-up because the socket reads the whole state, not a delta.
type voiceSub struct {
	p            *voicePoller
	channelID    int64
	principalID  int64
	credentialID int64 // the credential the socket was opened with; 0 for none
	wake         chan struct{}
	dropped      chan struct{}
	gone         bool // guarded by p.mu
	// kicked: dropped by a moderator's voice-only removal (issue #850), with
	// the subscriber still a member. Guarded by p.mu; set before dropped is
	// closed. A kicked subscription stays in p.detached until its socket is
	// closed, so that a loss of membership in the meantime still reaches it.
	kicked bool
	// removed: membership was lost after the kick (dropPrincipal reached the
	// detached subscription). Guarded by p.mu. The close then says
	// "removed", never voice_removed: the stronger reason always wins.
	removed bool
}

// voiceDropCause is why a dropped subscription was dropped, as the close
// frame should say it.
type voiceDropCause int

const (
	// voiceDropOther: the subscription was dropped for a reason the close path
	// reads from the store (credential, membership), or none it knows.
	voiceDropOther voiceDropCause = iota
	// voiceDropKicked: a moderator's voice-only removal, membership kept.
	voiceDropKicked
	// voiceDropRemoved: a voice-only removal followed by a loss of membership
	// before the socket was closed.
	voiceDropRemoved
)

// subscribe registers a subscriber. After closeAll it returns one that is
// already dropped.
func (p *voicePoller) subscribe(channelID, principalID, credentialID int64) *voiceSub {
	sub := &voiceSub{p: p, channelID: channelID, principalID: principalID, credentialID: credentialID, wake: make(chan struct{}, 1), dropped: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		sub.gone = true
		close(sub.dropped)
		return sub
	}
	p.subs[sub] = struct{}{}
	return sub
}

func (s *voiceSub) cancel() {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	delete(s.p.subs, s)
	delete(s.p.detached, s)
}

// dropCause reports why the subscription was dropped, under the lock the
// drop paths take: a removal that reached the poller before this read wins
// over the kick. Known limit (#1458 review): a removal that commits after this
// read and before the frame is sent is still told voice_removed; the window
// is microseconds wide, and their other sockets close with "removed" at once.
func (s *voiceSub) dropCause() voiceDropCause {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	switch {
	case s.removed:
		return voiceDropRemoved
	case s.kicked:
		return voiceDropKicked
	default:
		return voiceDropOther
	}
}

// current returns the channel's snapshot, or ok=false when the subscription
// has been dropped. Checking and reading under one lock means a snapshot is
// never taken for a subscriber after the drop that removed them returned.
func (s *voiceSub) current(version string) (doc voicePresenceDoc, live bool, err error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if s.gone {
		return nil, false, nil
	}
	doc, err = s.p.snapshotLocked(s.channelID, s.principalID, version)
	return doc, true, err
}

func (p *voicePoller) dropLocked(sub *voiceSub) {
	delete(p.subs, sub)
	if !sub.gone {
		sub.gone = true
		close(sub.dropped)
	}
}

// dropPrincipal closes principalID's presence subscriptions on channelID:
// they are no longer a member. A subscription a kick detached but whose
// socket is not yet closed is marked removed, so its close says so. A zero
// principal (no caller) matches nothing.
func (p *voicePoller) dropPrincipal(channelID, principalID int64) {
	if principalID == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for sub := range p.subs {
		if sub.principalID == principalID && sub.channelID == channelID {
			p.dropLocked(sub)
		}
	}
	for sub := range p.detached {
		if sub.principalID == principalID && sub.channelID == channelID {
			sub.removed = true
		}
	}
}

// kickPrincipal closes principalID's presence subscriptions on channelID for
// a moderator's voice-only removal (issue #850): each socket is told it was
// removed from voice, not from the channel (schema.SocketCloseVoiceRemoved,
// issue #1409). Each stays in p.detached until its socket closes.
func (p *voicePoller) kickPrincipal(channelID, principalID int64) {
	if principalID == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for sub := range p.subs {
		if sub.principalID == principalID && sub.channelID == channelID {
			sub.kicked = true
			p.detached[sub] = struct{}{}
			p.dropLocked(sub)
		}
	}
}

// dropPrincipalAll closes principalID's presence subscriptions on every
// channel, and their occupancy subscriptions.
func (p *voicePoller) dropPrincipalAll(principalID int64) {
	if principalID == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for sub := range p.subs {
		if sub.principalID == principalID {
			p.dropLocked(sub)
		}
	}
	for sub := range p.occSubs {
		if sub.principalID == principalID {
			p.dropOccupancyLocked(sub)
		}
	}
}

// dropCredential closes the presence and occupancy subscriptions opened with
// credentialID, on every channel: that one credential was revoked (issue
// #519). A zero credential (no caller) matches nothing.
func (p *voicePoller) dropCredential(credentialID int64) {
	if credentialID == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for sub := range p.subs {
		if sub.credentialID == credentialID {
			p.dropLocked(sub)
		}
	}
	for sub := range p.occSubs {
		if sub.credentialID == credentialID {
			p.dropOccupancyLocked(sub)
		}
	}
}

// closeAll drops every subscription and refuses new ones: shutdown.
func (p *voicePoller) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for channelID, wake := range p.presenceWakes {
		wake.timer.Stop()
		delete(p.presenceWakes, channelID)
	}
	for sub := range p.subs {
		p.dropLocked(sub)
	}
	for sub := range p.occSubs {
		p.dropOccupancyLocked(sub)
	}
}

func (p *voicePoller) isClosed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

// setPresenceState updates the caller's observed connection in a room they
// hold. A holder row only proves a credential was issued some grant for the
// room. Match the credential marker conchd signed into uneditable LiveKit
// metadata, then match the SDK's local participant SID to distinguish joins
// under the same credential. JoinedAt is public and can be reused or absent.
func (p *voicePoller) setPresenceState(ctx context.Context, room store.VoiceRoom, principalID int64, owner string, state schema.VoicePresenceStateV1) (currentRevision int64, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := p.rooms[room.RoomName]
	if p.closed || r == nil || r.retired || ctx.Err() != nil {
		return 0, errVoicePresenceNoConnection
	}
	seen, ok := r.participants[principalID]
	if r.stale || !ok || seen.viaViewer || seen.participantSID != state.ParticipantSID {
		return 0, errVoicePresenceUnobserved
	}
	if seen.presenceOwner != owner {
		return 0, errVoicePresenceNoConnection
	}
	// A retry of an applied PUT is a success and does not restart the grace
	// period or wake subscribers. A conflicting payload still fails.
	if state.Revision == seen.presenceRevision && seen.muted == state.Muted && seen.deafened == state.Deafened {
		return seen.presenceRevision, nil
	}
	if state.Revision <= seen.presenceRevision {
		return seen.presenceRevision, errVoicePresenceStateStale
	}
	changed := seen.muted != state.Muted || seen.deafened != state.Deafened
	// A continuously live microphone gets one grace period. Repeating or
	// flipping the controls cannot prolong it until the SFU sees silence.
	if changed && (state.Muted || state.Deafened) && seen.transmitting && !seen.presenceGraceUsed {
		seen.presenceGrace, seen.presenceGraceUsed = 2, true
	}
	seen.muted, seen.deafened = state.Muted, state.Deafened
	seen.presenceRevision = state.Revision
	r.participants[principalID] = seen
	if changed {
		p.notifyPresenceStateLocked(r.channelID)
	}
	return state.Revision, nil
}

// notify wakes the subscribers of channelID. It never blocks.
//
// Every change to what a channel's presence shows comes through here or
// notifyAll, a share starting or ending included, so this is where the
// occupancy subscribers learn that who is sharing in the channel changed
// (issue #2555): they are woken too when it did, and not otherwise, so a
// transmit flip still wakes none of them.
func (p *voicePoller) notify(channelID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.notifyLocked(channelID)
}

func (p *voicePoller) notifyLocked(channelID int64) {
	for sub := range p.subs {
		if sub.channelID == channelID {
			wake(sub)
		}
	}
	if p.occupancySharingChangedLocked(channelID) {
		p.wakeOccupancyLocked()
	}
}

// notifyAll wakes every subscriber, presence and occupancy: availability
// changed for all channels.
func (p *voicePoller) notifyAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for sub := range p.subs {
		wake(sub)
	}
	p.wakeOccupancyLocked()
}

func wake(sub *voiceSub) {
	select {
	case sub.wake <- struct{}{}:
	default: // one wake-up is already queued
	}
}

// ---------------------------------------------------------------------------
// Rotation (issue #161)

// voiceRotation is one room that was rotated: the retired room and the live
// one that replaced it.
type voiceRotation struct {
	old, next store.VoiceRoom
}

// rotateInvalid is the invariant (design note §5): every live room whose
// holders are not all valid is given a new name in the store and forgotten by
// the poller, whose presence for the old room goes with it. Rotation uses the
// store, so it proceeds whether or not LiveKit answers. It returns the rotations
// it made; the old rooms still have to be deleted in LiveKit, which is the
// caller's job (a hook does it at once, the sweep finds any that were missed).
//
// A store failure is returned, camera claims in rooms still awaiting rotation
// are ended, and a sweep is scheduled soon. A failed rotation does not stop
// the others: one bad row must not keep another channel's removed member in
// a room. Nor does a holder that could not be read: the check returns what it
// found beside its error, and that is rotated, also when what ended the check
// was the caller's time limit. A room whose own holder could not be read
// stays as it is until the sweep, a second later, has read it. A caller that
// was cancelled, as at shutdown, rotates nothing more.
func (p *voicePoller) rotateInvalid(ctx context.Context) ([]voiceRotation, error) {
	sampledAt := p.now()
	violations, failure := p.invalid(ctx, sampledAt)
	if len(violations) != 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		late, cancel := context.WithTimeout(context.WithoutCancel(ctx), voiceRotateLate)
		defer cancel()
		ctx = late
	}
	var done []voiceRotation
	for _, v := range violations {
		var next store.VoiceRoom
		reason := v.Reason
		var rotated bool
		var err error
		if v.Reason == store.VoiceRotateExpired {
			next, reason, rotated, err = p.s.store.RotateExpiredVoiceRoom(ctx, v.Room.ID, sampledAt)
		} else {
			next, rotated, err = p.s.store.RotateVoiceRoom(ctx, v.Room.ID, v.Reason)
		}
		if err != nil {
			slog.ErrorContext(ctx, "voice: rotating a room failed; the sweep retries", "channel", v.Room.ChannelID, "reason", reason, "error", err)
			failure = errors.Join(failure, err)
			continue
		}
		if !rotated {
			// A renewal that made every holder valid also skips the rotation.
			continue // someone else rotated it first
		}
		slog.InfoContext(ctx, "voice: room rotated", "channel", v.Room.ChannelID, "reason", reason)
		p.given.begin(next)
		p.retireRoom(ctx, v.Room)
		done = append(done, voiceRotation{old: v.Room, next: next})
	}
	if failure != nil {
		p.sweepSoon()
		p.endCamerasAwaitingRotation(ctx)
	}
	return done, failure
}

// sweepSoon brings the next sweep forward to voiceSweepRetry from now and
// wakes the loop, after a store failure that left the invariant unchecked or
// a retired room that could not be deleted.
func (p *voicePoller) sweepSoon() {
	at := p.now().Add(voiceSweepRetry)
	p.mu.Lock()
	if p.nextSweep.After(at) {
		p.nextSweep = at
	}
	p.mu.Unlock()
	select {
	case p.wakeLoop <- struct{}{}:
	default:
	}
}

// forgetRoom drops the poller's state for a retired room and tells the
// channel's subscribers: presence shows the new room, empty, until people
// rejoin. Whoever the poller had in the room is recorded as having left. The
// state is marked retired so a pass already reading the room reports nothing.
//
// It reports the state it retired and whose grants are left in it: who held
// the room's share, as started, and every holder of a started camera claim
// (issue #1241), each once (none when nobody did, or when another forget got
// there first), so a caller that holds no claims can withdraw the sources
// (retireRoom). It takes no claims itself: a claim calls it with the room's
// claims held.
//
// Holders from a forget with no claim running are an obligation: the room is
// in retiring with withdrawDone open, and whoever got them must close
// withdrawDone (withdrawFinished) or hand the debt to a claim (owedWithdraw),
// or every later hook hangs in waitRunningClaims. retireRoom is the only
// caller that is not a claim allowed to forget a room.
func (p *voicePoller) forgetRoom(ctx context.Context, name string) (*voiceRoomState, []int64) {
	r := p.roomNamed(name)
	if r == nil {
		return nil, nil
	}
	// Under the room's order (voiceRoomState.order): a report whose row is
	// being written gets it into the log before the rows that close what it
	// opened, and a pass in flight finishes or finds the room retired.
	r.order.Lock()
	defer r.order.Unlock()
	p.mu.Lock()
	if r.retired {
		// Forgotten by someone else while this waited its turn.
		p.mu.Unlock()
		return nil, nil
	}
	delete(p.rooms, name)
	r.retired = true
	// The room's screen share ends with it, written first: deleting the room
	// takes its sources away. A share still pending never started, and its
	// claim finds the room retired (claimShare), which withdraws what it
	// granted. While any claim is running in the room (a holder's again
	// too) the room stays findable in retiring until it returns, so a
	// revocation's endSharesOf waits for the grant and its undoing.
	var events []voiceEvent
	var holders []int64
	for _, pid := range sortedShareHolders(r) {
		c := r.shares[pid]
		if c.pending {
			continue
		}
		events = append(events, p.shareStoppedLocked(r.channelID, c, c.principalID, voiceShareStopRotated)...)
		holders = append(holders, c.principalID)
		r.retiredShares = append(r.retiredShares, c.principalID)
	}
	// Every started camera claim ends with it too (reason=rotated), which is
	// the end record a renewal's adoption reads. A pending one is its claim's
	// to undo: it finds the room retired.
	for _, pid := range sortedCameraHolders(r) {
		if r.cameras[pid].pending {
			continue
		}
		events = append(events, p.endCameraLocked(r, pid, voiceCameraStopRotated, 0)...)
		r.retiredCameras = append(r.retiredCameras, pid)
		if !slices.Contains(holders, pid) {
			holders = append(holders, pid)
		}
	}
	if r.claimer != 0 {
		p.retiring[r] = r.claimer
		if len(holders) > 0 {
			// An ended share or ended cameras are still to be withdrawn, by
			// the claim or by retireRoom: a revocation of share_screen or
			// use_camera waits for that (endSharesOf, endCamerasOf) even if
			// the claim returns first, which then leaves the room in
			// retiring for the withdrawal (claimRunning).
			r.withdrawDone = make(chan struct{})
		}
	} else if len(holders) > 0 {
		// The caller owes the withdrawals (retireRoom); a hook waits for them.
		r.withdrawDone = make(chan struct{})
		p.retiring[r] = 0
	}
	r.shares = map[int64]*voiceShare{}
	// Every transmission still open in the room, reported or unreported, is
	// closed now with reason=left, before the state is dropped
	// (docs/design/conch-voice.md §6). That includes a reported `started`
	// from a holder the poller never saw in the room.
	closing := make(map[int64][]transmitRow)
	for _, row := range r.transmit.drop(p.now()) {
		closing[row.principalID] = append(closing[row.principalID], row)
	}
	pids := make([]int64, 0, len(r.participants)+len(closing))
	for pid := range r.participants {
		pids = append(pids, pid)
	}
	for pid := range closing {
		if _, ok := r.participants[pid]; !ok {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	for _, pid := range pids {
		events = append(events, transmitEvents(r.channelID, closing[pid])...)
		if was, ok := r.participants[pid]; !ok || was.agent {
			continue // an agent has left when the room is gone (retireStaysLocked)
		}
		actor := fmt.Sprintf("principal:%d", pid)
		detail := fmt.Sprintf("channel=%d audience=channel source=observed", r.channelID)
		events = append(events, voiceEvent{actor: actor, action: store.AuditVoiceLeft, channelID: r.channelID, detail: detail})
	}
	p.retireStaysLocked(r)
	channelID := r.channelID
	p.mu.Unlock()
	p.writeEvents(ctx, events...)
	p.notify(channelID)
	p.notifyOccupancy()
	return r, holders
}

// retireRoom forgets a room a rotation retired and, if a share was held in
// it, withdraws the sharer's and the companion's screen grant (withdrawAll)
// whether or not DeleteRoom will succeed (issue #1087): a failed deletion
// leaves the old room, and the grant in it, until the sweep. The share's row
// (reason=rotated) is written by forgetRoom, first. The withdrawal runs under
// the room's claims, taken after forgetRoom has returned, so with no order or
// p.mu held: the lock order (claims, order, p.mu) is kept. A claim running in
// the room is left to pay the withdrawal (owedWithdraw). Call it with no lock
// held, and never from a claim. It is also what the forgets made on behalf of
// a rotation that committed elsewhere call (voiceDropIfRetired, a transmit
// report): whichever forget wins the room's order ends the share, so it must
// be the one to withdraw.
func (p *voicePoller) retireRoom(ctx context.Context, room store.VoiceRoom) {
	r, holders := p.forgetRoom(ctx, room.RoomName)
	if r == nil || len(holders) == 0 {
		return
	}
	// forgetRoom opened withdrawDone for us (no claim was running then);
	// however this returns, it is closed, and only then does a hook waiting
	// on it (waitRunningClaims) go on. Unless a claim took the debt over: its
	// defer closes it, after it has paid.
	owed := false
	defer func() {
		if !owed {
			p.withdrawFinished(r)
		}
	}()
	// The nil-LiveKit guard is unreachable (every caller runs with LiveKit
	// configured); kept so a withdrawal is never attempted without it.
	if p.s.lk == nil {
		return
	}
	// A claim running in the room, whoever's it is, owes the withdrawal: the
	// debt is recorded under p.mu, the lock that also clears claimer, so
	// either the claim sees it in its defer (claimShare) and pays it under
	// the claims before claimDone closes, or claimer is already clear and the
	// claims are free to take here. The claim is not waited for, so a sweep
	// is never held by LiveKit's answer to a grant. One that starts after
	// this read finds the room retired before it grants. The room is also
	// put in retiring (the claim's defer removes it): a claim that looked the
	// room up before forgetRoom and set claimer after it is in neither rooms
	// nor retiring, and waitRunningClaims and endSharesOf would skip it.
	if p.claimSeam != nil {
		p.claimSeam("retire")
	}
	p.mu.Lock()
	if r.claimer != 0 {
		r.owedWithdraw = append(r.owedWithdraw, holders...)
		p.retiring[r] = r.claimer
		owed = true
		p.mu.Unlock()
		return
	}
	// The withdrawal is this call's from here on: the room is (again) in
	// retiring with withdrawDone open until it is made, whatever a claim
	// that ran during forgetRoom did with the entry when it returned, so a
	// hook that looks now waits for it. withdrawFinished closes and removes
	// both.
	if r.withdrawDone == nil {
		r.withdrawDone = make(chan struct{})
	}
	p.retiring[r] = 0
	p.mu.Unlock()
	ctx = context.WithoutCancel(ctx)
	r.claims.Lock()
	defer r.claims.Unlock()
	for _, pid := range holders {
		p.withdrawAll(ctx, r, pid, voiceRoomPublishes(room))
	}
}

// withdrawFinished closes r's withdrawDone, if open, and takes r out of
// retiring unless a claim is registered there (its entry, a principal's id
// and not 0, is the claim's to delete). Nothing is held when it is called.
func (p *voicePoller) withdrawFinished(r *voiceRoomState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.withdrawDone != nil {
		close(r.withdrawDone)
		r.withdrawDone = nil
	}
	if pid, ok := p.retiring[r]; ok && pid == 0 {
		delete(p.retiring, r)
	}
}

// deleteRooms deletes retired rooms in LiveKit, which disconnects everyone in
// them and makes every token for them, LiveKit's own refresh tokens included,
// a token for a room that does not exist. A failure is logged and left to the
// sweep, which deletes any retired room LiveKit still lists and is brought
// forward for it: until the room is gone the people in it, the one who lost
// their place included, are connected and shown in no presence, and removing
// them by name would not keep them out. Rooms are named in logs by channel id.
func (p *voicePoller) deleteRooms(ctx context.Context, rooms []store.VoiceRoom) {
	if p.s.lk == nil || len(rooms) == 0 {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, voicePollConcurrency)
	for _, room := range rooms {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := p.s.lk.DeleteRoom(ctx, room.RoomName); err != nil {
				slog.WarnContext(ctx, "voice: deleting a retired room failed; the sweep retries", "channel", room.ChannelID, "error", err)
				p.sweepSoon()
				return
			}
			p.closeStaysOf(ctx, room.RoomName)
		}()
	}
	wg.Wait()
}

// orphanRooms returns the rooms in LiveKit's list whose name is exactly the
// shape this instance gives its rooms (store.IsOwnVoiceRoomName: its prefix
// and the random part) and that the store holds neither live nor retired. A
// room of another instance on the same LiveKit never matches, even one whose
// prefix begins with this one's. A room under a prefix this instance used
// before is not matched either: it is known by its row, if at all, and
// deleted as a retired room.
func (p *voicePoller) orphanRooms(listed []livekit.Room, stored, retired []store.VoiceRoom, callRooms map[string]bool) []string {
	known := make(map[string]struct{}, len(stored)+len(retired)+len(callRooms))
	for name := range callRooms {
		known[name] = struct{}{}
	}
	for _, r := range stored {
		known[r.RoomName] = struct{}{}
	}
	for _, r := range retired {
		known[r.RoomName] = struct{}{}
	}
	var orphans []string
	for _, r := range listed {
		if _, ok := known[r.Name]; ok || !p.s.store.IsOwnVoiceRoomName(r.Name) {
			continue
		}
		orphans = append(orphans, r.Name)
	}
	return orphans
}

// sweepOrphans deletes a sweep's orphans (deleteOrphans) and says so. A
// restore, a pruned row or a crash leaves orphans once, and the next sweep
// finds none: that is logged at Info. Orphans deleted on two sweeps in a row
// mean rooms keep appearing under this instance's prefix that its database
// never made, most likely another server on the same LiveKit with the same
// --livekit-room-prefix, whose calls this one keeps ending: that is a Warn
// naming the likely cause. A room the previous sweep failed to delete and
// this one deletes is a retry, not a new orphan, and does not count.
func (p *voicePoller) sweepOrphans(ctx context.Context, names []string) {
	p.mu.Lock()
	before, retry := p.orphansDeleted, p.orphansFailed
	p.mu.Unlock()
	deleted, failed := p.deleteOrphans(ctx, names)
	fresh := 0
	for _, name := range deleted {
		if _, ok := retry[name]; !ok {
			fresh++
		}
	}
	p.mu.Lock()
	p.orphansDeleted, p.orphansFailed = fresh > 0, failed
	p.mu.Unlock()
	switch {
	case fresh > 0 && before:
		slog.WarnContext(ctx, "voice: deleted rooms of this instance the database does not know, on two sweeps in a row; another server may be using this room prefix",
			"rooms", len(deleted))
	case len(deleted) > 0:
		slog.InfoContext(ctx, "voice: deleted rooms of this instance the database does not know", "rooms", len(deleted))
	}
}

// deleteOrphans deletes the named rooms in LiveKit, which disconnects
// everyone in them: they belong to no channel the store knows, so nobody is
// entitled to be there. It returns the names it deleted and those it could
// not. A failure is logged once for the sweep, with how many rooms are left,
// and the next sweep is brought forward; it finds them again. An orphan has
// no channel, so no room is named in the log at all.
func (p *voicePoller) deleteOrphans(ctx context.Context, names []string) (deleted []string, failed map[string]struct{}) {
	if p.s.lk == nil || len(names) == 0 {
		return nil, nil
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		failure error
		sem     = make(chan struct{}, voicePollConcurrency)
	)
	for _, name := range names {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			err := p.s.lk.DeleteRoom(ctx, name)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				deleted = append(deleted, name)
				return
			}
			if failed == nil {
				failed = make(map[string]struct{})
			}
			failed[name] = struct{}{}
			if failure == nil {
				failure = err
			}
		}()
	}
	wg.Wait()
	if len(failed) > 0 && ctx.Err() == nil {
		slog.WarnContext(ctx, "voice: deleting rooms of this instance the database does not know failed; the sweep retries", "rooms", len(failed), "error", failure)
		p.sweepSoon()
	}
	return deleted, failed
}

// voiceEnforceHolders checks the invariant now and finishes what it finds: rotate
// every room with an invalid holder and delete the old rooms in LiveKit. It
// is what the four hooks call, on a context that cannot be cancelled by a
// caller who hangs up and that is bounded so a LiveKit that does not answer
// cannot hold the response. It never fails the caller's request.
func (s *Server) voiceEnforceHolders(ctx context.Context) []voiceRotation {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), voiceEvictTimeout)
	defer cancel()
	s.dropAgentWatchers(ctx)
	rotated, err := s.voice.rotateInvalid(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "voice: holder check failed; the sweep retries", "error", err)
	}
	olds := make([]store.VoiceRoom, 0, len(rotated))
	for _, r := range rotated {
		olds = append(olds, r.old)
	}
	s.voice.deleteRooms(ctx, olds)
	// A claim still running may be inside LiveKit's answer to a grant, in a
	// room this rotation retired, one the sweep retired first, or one whose
	// rotation is committed but not yet forgotten. The hook answers only once
	// every such claim has returned: each re-reads the room's liveness after
	// its grant and withdraws what it granted if the room is gone. This
	// covers the hooks that end no share by principal: a credential revoked,
	// every credential revoked. If rotation failed, rotateInvalid already ended
	// the camera claims in affected rooms before reaching this wait.
	s.voice.waitRunningClaims()
	return rotated
}

// waitRunningClaims waits for every share claim running when it is called,
// in a live room or a retired one (retiring), on the claims' done channels
// (voiceRoomState.claimDone), captured in one snapshot under p.mu. Which
// rooms a revocation affects is not known here (a rotation may have been made
// by the sweep, or committed and not yet forgotten), so it waits for them
// all. A claim closes its channel only after it has re-read the room's
// liveness and withdrawn a grant made in a retired room, and before it lets
// the room's claims go. It also waits for a withdrawal a forget owes for a
// share it ended (withdrawDone, issue #1087), so a hook never answers while a
// rotated room's grant is still being taken back, whichever path forgot the
// room. A claim that starts after the snapshot is not waited
// for: its re-read of the revocation (shareEntitled) refuses it, so it cannot
// lengthen the wait however many queue. It takes no claims lock and holds no
// lock while it waits, so it sits outside the lock order (claims, order,
// p.mu).
func (p *voicePoller) waitRunningClaims() {
	p.mu.Lock()
	var done []chan struct{}
	for _, r := range p.rooms {
		// No withdrawDone here: forgetRoom takes the room out of rooms before
		// it opens one, so it is found in retiring below.
		if r.claimer != 0 && r.claimDone != nil {
			done = append(done, r.claimDone)
		}
	}
	for r := range p.retiring {
		if r.claimDone != nil {
			done = append(done, r.claimDone)
		}
		if r.withdrawDone != nil {
			done = append(done, r.withdrawDone)
		}
	}
	p.mu.Unlock()
	if p.endSharesSeam != nil {
		p.endSharesSeam(len(done))
	}
	for _, d := range done {
		<-d
	}
}

// withoutRotated is rooms minus those a rotation just retired.
func withoutRotated(rooms []store.VoiceRoom, rotated []voiceRotation) []store.VoiceRoom {
	out := make([]store.VoiceRoom, 0, len(rooms))
	for _, room := range rooms {
		if !slices.ContainsFunc(rotated, func(r voiceRotation) bool { return r.old.ID == room.ID }) {
			out = append(out, room)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Immediate hooks (members.go, disable.go, credentials.go)
//
// Each runs after the change committed and before the HTTP response is
// written, never fails the request, and runs on a context its caller cannot
// cancel. What it cannot finish (LiveKit down, a store read failing) is left
// to the sweep, which checks the same invariant for every stored room.
//
// A context that cannot be cancelled has no deadline either, so the steps
// that wait on the store or on LiveKit before the response each set one: the
// read of the rooms to remove someone from (hookReadTimeout, issue #210), the
// holder check (voiceEnforceHolders) and the removal by name (evict). The
// audit rows written on the way (writeEvents) are tied to no context, on
// purpose, and have only SQLite's busy timeout.

// voiceMemberRemoved runs after a principal's membership of channelID was
// removed: their presence sockets on the channel close (their occupancy
// sockets lose its row), the invariant is checked (a removed holder rotates
// the room), and they are removed from any of the channel's rooms that were
// not rotated, in case they are in one without having been issued a session.
func (s *Server) voiceMemberRemoved(ctx context.Context, channelID, principalID int64) {
	s.voice.dropPrincipal(channelID, principalID)
	s.voice.forgetJoins(channelID, principalID)
	// Their occupancy sockets stay open and lose the channel's row, before
	// the removal is answered.
	s.voice.occupancyChannelLost(channelID, principalID)
	if s.lk == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	// A read that runs out of time fails like any other: logged below, and
	// the passes remove them by entitlement.
	rctx, cancel := context.WithTimeout(ctx, s.voice.hookReadTimeout)
	rooms, roomsErr := s.voice.channelRooms(rctx, channelID)
	cancel()
	rotated := s.voiceEnforceHolders(ctx)
	// A share of theirs that the rotation did not end (the room outlived
	// them) ends through the stop path, under the room's claims: a claim in
	// flight is waited for and then ended, before this answers (ADR-015
	// decision 6). After the rotation, so a rotated share keeps its reason.
	s.voice.endSharesOf(ctx, principalID, channelID, voiceShareStopAccessLost)
	// And their cameras in the channel, the same way (ADR-015 decision 6).
	s.voice.endCamerasOf(ctx, principalID, channelID, voiceCameraStopAccessLost)
	if roomsErr != nil {
		slog.ErrorContext(ctx, "voice: list rooms for removal failed; passes will remove", "channel", channelID, "error", roomsErr)
		return
	}
	s.voice.evict(ctx, withoutRotated(rooms, rotated), principalID, voiceReasonMemberRemoved)
}

// voiceChannelArchived runs after a channel was archived (issue #844,
// decision 7) and before the settings PUT answers: voice in the channel ends
// as a whole.
//
//  1. Every share and camera claim in the channel ends through the stop paths
//     with the existing wire reason access_lost (no new end reason), first, so
//     that a share keeps that reason: a rotation would end it as rotated.
//  2. Every live room of the channel (VoiceRoomsForChannel, net rooms
//     included, whoever holds them) is rotated with the store reason
//     channel_archived, one voice_room_rotated row each, and forgotten by the
//     poller, which tells presence and occupancy.
//  3. The retired rooms are deleted in LiveKit, which disconnects everyone in
//     them, and the poller waits for the claims in flight.
//
// Restore starts nothing. Nobody can rejoin while the channel is archived:
// the session, share, camera and companion routes refuse it (voiceClaimCaller)
// and voiceGrantOnce re-checks it. It never fails the request: what it cannot
// do (LiveKit down) is left to the sweep, which deletes the retired rooms. ctx
// is made uncancellable and bounded here.
func (s *Server) voiceChannelArchived(ctx context.Context, channelID int64) {
	s.voice.forgetJoins(channelID, 0)
	if s.lk == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), voiceEvictTimeout)
	defer cancel()
	for _, pid := range s.voice.channelClaimants(channelID) {
		s.voice.endSharesOf(ctx, pid, channelID, voiceShareStopAccessLost)
		s.voice.endCamerasOf(ctx, pid, channelID, voiceCameraStopAccessLost)
	}
	rooms, err := s.voice.channelRooms(ctx, channelID)
	if err != nil {
		slog.ErrorContext(ctx, "voice: list rooms of an archived channel failed; the sweep ends nothing but retired rooms", "channel", channelID, "error", err)
		return
	}
	var olds []store.VoiceRoom
	for _, room := range rooms {
		_, rotated, err := s.store.RotateVoiceRoom(ctx, room.ID, store.VoiceRotateChannelArchived)
		if err != nil {
			slog.ErrorContext(ctx, "voice: rotating a room of an archived channel failed", "channel", channelID, "error", err)
			s.voice.sweepSoon()
			continue
		}
		if !rotated {
			continue
		}
		slog.InfoContext(ctx, "voice: room rotated", "channel", channelID, "reason", store.VoiceRotateChannelArchived)
		s.voice.retireRoom(ctx, room)
		olds = append(olds, room)
	}
	s.voice.deleteRooms(ctx, olds)
	s.voice.waitRunningClaims()
}

// channelClaimants is everyone the poller holds a share, a camera claim or a
// running claim for in a room of channelID, live or retiring, or whose last one
// a rotation ended and may still be adopted, each once, in id order. It reads
// p.mu only.
func (p *voicePoller) channelClaimants(channelID int64) []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[int64]bool{}
	for _, r := range p.rooms {
		if r.channelID != channelID {
			continue
		}
		for pid := range r.shares {
			seen[pid] = true
		}
		for pid := range r.cameras {
			seen[pid] = true
		}
		if r.claimer != 0 {
			seen[r.claimer] = true
		}
	}
	for r, pid := range p.retiring {
		if r.channelID == channelID && pid != 0 {
			seen[pid] = true
		}
	}
	for key, end := range p.shareEnded {
		if key.channelID == channelID && p.shareAdoptable(end) {
			seen[key.principalID] = true
		}
	}
	for key, end := range p.cameraEnded {
		if key.channelID == channelID && p.cameraAdoptable(end) {
			seen[key.principalID] = true
		}
	}
	out := make([]int64, 0, len(seen))
	for pid := range seen {
		out = append(out, pid)
	}
	slices.Sort(out)
	return out
}

// voicePrincipalLostAccess runs after a principal was disabled, had every
// credential revoked or lost use_voice: their presence and occupancy sockets
// close and the invariant is checked. A disabled principal, or one who lost
// voice, is also removed, by name (and their companion and viewer with
// them), from the rooms of its channels that were not rotated: losing voice
// rotates no room, since the person still holds their credentials and their
// place (ADR-014 design §7.5). An agent's room is rotated for it, and so is
// one with an agent whose credential the person stands behind: the check of
// the invariant finds both (issue #3243). reason is voiceReasonPrincipalOff,
// voiceReasonCredsRevoked or voiceReasonVoiceOff.
func (s *Server) voicePrincipalLostAccess(ctx context.Context, principalID int64, reason string) {
	s.voice.dropPrincipalAll(principalID)
	if reason == voiceReasonPrincipalOff {
		s.voice.forgetJoins(0, principalID)
	}
	if s.lk == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if reason == voiceReasonPrincipalOff || reason == voiceReasonVoiceOff {
		s.voiceEvictLost(ctx, reason, []int64{principalID})
		return
	}
	s.voiceEnforceHolders(ctx)
}

// voiceEvictLost is the LiveKit half of the hook for people who lost their
// place in voice by name (disabled, or without use_voice): each one's rooms
// are read (bounded, like the read in voiceMemberRemoved), the invariant is
// checked once for all of them (voiceEnforceHolders), and then each has any
// share the rotation did not end ended under the room's claims and is
// removed, with their companion and viewer, from the rooms that were not
// rotated. Their sockets are already dropped; ctx is not cancellable and
// s.lk is set.
func (s *Server) voiceEvictLost(ctx context.Context, reason string, principals []int64) {
	type loss struct {
		rooms []store.VoiceRoom
		err   error
	}
	losses := make([]loss, len(principals))
	for i, pid := range principals {
		// Failing the same way when the time runs out.
		rctx, cancel := context.WithTimeout(ctx, s.voice.hookReadTimeout)
		losses[i].rooms, losses[i].err = s.voice.memberRooms(rctx, pid)
		cancel()
	}
	rotated := s.voiceEnforceHolders(ctx)
	for i, pid := range principals {
		// As in voiceMemberRemoved: a share the rotation did not end is
		// ended under the room's claims.
		s.voice.endSharesOf(ctx, pid, 0, voiceShareStopAccessLost)
		s.voice.endCamerasOf(ctx, pid, 0, voiceCameraStopAccessLost)
		if losses[i].err != nil {
			// Which rooms to call LiveKit for is unknown. The principal still
			// leaves presence at once, from every room the poller has them in,
			// and the next pass removes them by entitlement.
			slog.ErrorContext(ctx, "voice: list rooms for removal failed; passes will remove", "principal", pid, "error", losses[i].err)
			s.voice.forgetEverywhere(ctx, pid)
			continue
		}
		s.voice.evict(ctx, withoutRotated(losses[i].rooms, rotated), pid, reason)
	}
}

// voiceCredentialRevoked runs after credentialID was revoked or replaced: its
// presence and occupancy sockets close and, if a session was issued under it,
// its room is rotated. If rotation fails, the room's cameras end before this
// hook answers, without waiting for the sweep's retry.
func (s *Server) voiceCredentialRevoked(ctx context.Context, credentialID int64) {
	s.voice.dropCredential(credentialID)
	if s.lk == nil {
		return
	}
	s.voiceEnforceHolders(ctx)
}

// voicePrincipals is everyone the poller has anywhere in voice, each once, in
// id order: in a room's presence, as a companion or a viewer, holding the
// room's share or a claim for it, with a claim running in a room just
// retired, or watching on a presence or occupancy socket. It is whom a change that may have taken use_voice from a whole
// column asks again (voiceWithheld). It reads p.mu only.
func (p *voicePoller) voicePrincipals() []int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[int64]bool{}
	for _, r := range p.rooms {
		for pid := range r.participants {
			seen[pid] = true
		}
		for pid := range r.companions {
			seen[pid] = true
		}
		for pid := range r.shares {
			seen[pid] = true
		}
		for pid := range r.cameras {
			seen[pid] = true
		}
		if r.claimer != 0 {
			seen[r.claimer] = true
		}
	}
	for _, pid := range p.retiring {
		if pid != 0 {
			seen[pid] = true
		}
	}
	// Watchers who are in no room: a presence socket on a channel or the
	// occupancy socket has no other check of use_voice than this.
	for sub := range p.subs {
		seen[sub.principalID] = true
	}
	for sub := range p.occSubs {
		seen[sub.principalID] = true
	}
	out := make([]int64, 0, len(seen))
	for pid := range seen {
		if pid != 0 {
			out = append(out, pid)
		}
	}
	slices.Sort(out)
	return out
}

// voiceWithheld runs after a change to the permissions that may have taken
// use_voice from a whole column (ADR-014 design §7.5): everyone the poller
// has in voice or watching it who no longer holds it leaves at once, before
// the change is answered. Their presence and occupancy sockets close first,
// with or without LiveKit; then, with LiveKit, one check of the invariant
// serves them all (voiceEvictLost), the same removal as a person who lost
// voice by name (voice_not_allowed). Rooms are not rotated, but for an
// agent (voicePrincipalLostAccess). Someone who
// connects afterwards on a token signed before the change is found by the
// next pass (voiceEntitlement), so the bound is one pass plus one join-token
// lifetime. A person whose right cannot be read (each read is bounded by the
// hook's read timeout) leaves too: the check fails closed, and they can join
// again once it can be read.
func (s *Server) voiceWithheld(ctx context.Context) {
	s.voiceWithheldAmong(ctx, s.voice.voicePrincipals())
}

// voiceWithheldFor is voiceWithheld for one principal: after a change to that
// principal alone (a role change). It is the same removal.
func (s *Server) voiceWithheldFor(ctx context.Context, principalID int64) {
	s.voiceWithheldAmong(ctx, []int64{principalID})
}

// voiceWithheldAmong removes those of pids who no longer hold use_voice.
func (s *Server) voiceWithheldAmong(ctx context.Context, pids []int64) {
	ctx = context.WithoutCancel(ctx)
	var lost []int64
	for _, pid := range pids {
		rctx, cancel := context.WithTimeout(ctx, s.voice.hookReadTimeout)
		holds, err := s.mediaHeldBy(rctx, pid, schema.PermUseVoice)
		cancel()
		if err != nil {
			slog.ErrorContext(ctx, "voice: read use_voice failed; removing from voice", "principal", pid, "error", err)
		} else if holds {
			continue
		}
		lost = append(lost, pid)
		s.voice.dropPrincipalAll(pid)
	}
	if s.lk == nil || len(lost) == 0 {
		return
	}
	s.voiceEvictLost(ctx, voiceReasonVoiceOff, lost)
}
