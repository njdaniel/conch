// Command isolation-check is the private alpha's cross-group check (issue
// #447, docs/design/private-alpha.md §1, exit steps 3 and 7): two groups on
// one server, and a member of one sees nothing of the other's private
// channels, over REST, the sockets and LiveKit's media; and a revoked tester
// is out at once. The private register holds private channel names and ids,
// their content, member lists and voice room names. Principal names and ids,
// public channel names and public content are not private markers: members
// and public channels are community-wide by default (ADR-013, design §8).
// Public content still needs channel membership. The hide-members phase
// checks the narrower view when see_member_directory is off.
//
// It runs a real conchd and, when Docker is there, the pinned LiveKit and lk
// (e2e/internal/lkit, the same as e2e/voice), and calls the public API only:
// every request it makes is checked against internal/server/routes.go at the
// end.
//
//   - The world (world.go): both groups join through member links, including
//     a link made by a B member. Each posts, replies in a thread, whispers,
//     posts to a net, uploads a file, runs an agent's session and run, asks for an
//     intervention and an approval and sends a problem report; A talks in
//     voice and shares a screen.
//   - The sockets (sockets.go): every socket variant stays open on both of
//     B's channels from before A is active to the end of the run, carries
//     B's controls, and no private marker of A in any frame.
//   - The matrix (matrix.go): for every route of the table, B tries A's
//     objects by name and id, as an invited tester, as a member the operator
//     made, and on the agent routes as B's agent (agents.go). Each answer is
//     the stated refusal, holds no marker of A in its body or headers
//     (markers.go), and is the same answer B gets about something that never
//     existed. The coverage check (routes.go) fails the run when a route has
//     no row and no stated exemption.
//   - MCP (agents.go): B's agent calls the tools that take a channel or an
//     id on A's objects; each is refused as for a ghost.
//   - The media half (media.go): B cannot get a session for A's room, a B
//     token bent to name A's room is refused by LiveKit, and a B viewer
//     subscribed to everything in B's room is told nothing of A's.
//   - Occupancy (occupancy.go): B's occupancy sockets, open from before A
//     is active, carry rows for B's channels alone, every count zero while
//     only A is in voice, and what B's own presence says once B is; B reads
//     it as a row of the matrix, and B's agent is refused it.
//   - Revocation (revoke.go): a second credential of a tester's, holding
//     every socket variant, is revoked alone, and the sockets of her first
//     stay open; then the tester, holding every socket variant, a LiveKit
//     participant and the share, is disabled, then everyone from A's
//     member link, then the link is closed. Each is timed and held to its
//     bound: 2 s for a socket, one voice poller pass plus a room rotation for
//     LiveKit (read from the server's source). Then the revoked must stay
//     out: a kept ticket and a kept join grant no longer work.
//   - Moderation (issue #853, moderation.go, modmessages.go, modguests.go): a
//     group of its own, M, with a manager, plain members, an observer, a
//     second channel the targets keep and a net. A member removed and a member
//     banned each hold every socket variant on two credentials, the occupancy
//     socket, a LiveKit participant and a join grant kept from before; each is
//     timed to the revocation bounds, then refused every route and socket as
//     for a ghost, on both credentials, while the unrelated channel stays
//     good. Seeded residual membership and net seats are invisible, cleaned
//     by a repeat ban and by the unban (cleanup first), and stay absent; a
//     ban row beside a live membership is the voice poller's and the repeat
//     ban's; session requests race a ban (both sides of the final voice check).
//     Message removal: who may remove what, each socket family's tombstone, the
//     scoped audience's non-disclosure, every history, thread, search, file
//     and reply surface, reconnects on another credential, and replaying
//     sockets against posting and removing in threes. The guests: a removal
//     before or after a visit's bound, a ban of a guest and the next visit.
//   - The guests (issue #717, guests.go and the files it names): a third
//     part of the world, the plaza, open at the bare address, where members
//     who made accounts there leave private markers before any guest comes.
//     Guests are removed for now (issue #1005): no route starts a visit,
//     so the guests' visits are started beside the server in its database
//     (seed.go), as the entry routes did, each guest calling from a client
//     address of its own through the trusted proxy, and the entry routes
//     are tried as refusals; the guests run the guests' rows of the matrix
//     (the history from the visit's bound alone, nothing of A's, every
//     right a guest may not have refused) and the newcomers' rows; the
//     entry gates are stepped through; a guest becomes a member, and two
//     visits run out on the real clock while the rest goes on; End visit,
//     the operator's end and End all guest visits are timed as the
//     revocations are; and a member's reset, a device link and the
//     operator's sign-in, recent-auth proof and offline recovery hold
//     against the races that matter.
//   - Temporary rooms (issues #3234 and #3236, temporaryrooms.go): a room's
//     owner tries a manager's acts on their lobby, another lobby, a permanent
//     channel and another room, and on the people above them in their own; and
//     a closed room is gone for the one who owned it. An agent with the
//     lobby's voice grants (issue #3249) is told the same of a room as of
//     none, and is put in one by a holder of manage_channels only.
//
// The run says first which commit and conchd it tested.
//
// Without Docker, or without the network to pull the image or lk, the media
// half and LiveKit's side of revocation are skipped with one line and the
// program exits 0, unless CI is set: then any skip is a failure. It prints
// one "isolation-check: PASS" line, with the measured revocation times, when
// everything ran. A SIGINT or SIGTERM stops the run and removes what it
// started.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/njdaniel/conch/e2e/internal/lkit"
)

func main() {
	os.Exit(realMain())
}

func realMain() int {
	h, err := newHarness()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolation-check: FAIL:", err)
		return 1
	}
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		for n := 1; ; n++ {
			<-sigs
			switch n {
			case 1:
				fmt.Fprintln(os.Stderr, "isolation-check: interrupted; cleaning up")
				stopCancel()
			case 2:
				fmt.Fprintln(os.Stderr, "isolation-check: still cleaning up; signal again to give up (a container may be left behind)")
			default:
				fmt.Fprintln(os.Stderr, "isolation-check: giving up on clean-up")
				os.Exit(130)
			}
		}
	}()

	start := time.Now()
	sum, err := guardedRun(h)
	h.teardown()
	switch {
	case stopCtx.Err() != nil:
		fmt.Fprintln(os.Stderr, "isolation-check: interrupted")
		return 130
	case err != nil:
		fmt.Fprintln(os.Stderr, "isolation-check: FAIL:", h.redact(err.Error()))
		return 1
	case sum.skipped != "":
		fmt.Printf("isolation-check: SKIPPED %s; everything else passed in %s (%s)\n", sum.skipped, time.Since(start).Round(time.Second), sum.line())
		return 0
	}
	fmt.Printf("isolation-check: PASS in %s (%s)\n", time.Since(start).Round(time.Second), sum.line())
	return 0
}

// summary is what the last line reports.
type summary struct {
	skipped string
	timings []timing
	bounds  voiceBounds
}

func (s summary) line() string {
	var parts []string
	for _, t := range s.timings {
		p := fmt.Sprintf("%s: sockets closed within %s", t.what, slowest(t.sockets))
		if len(t.livekit) > 0 {
			p += fmt.Sprintf(", LiveKit participant gone within %s of a %s bound", slowest(t.livekit), s.bounds.total())
		}
		parts = append(parts, p)
	}
	return "revocation: " + strings.Join(parts, "; ")
}

// guardedRun is run, turning a panic into a failure so that realMain still
// tears everything down.
func guardedRun(h *harness) (sum summary, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return run(h)
}

// inCI is true when the job says so. In CI a skip is a failure.
func inCI() bool {
	v := strings.ToLower(os.Getenv("CI"))
	return v != "" && v != "false" && v != "0"
}

func run(h *harness) (summary, error) {
	var sum summary
	// The coverage check first: it needs nothing running.
	table, err := h.checkCoverage()
	if err != nil {
		return sum, err
	}
	h.say("ok   coverage: each of the %d routes of internal/server/routes.go has a row in the matrix (%d rows, %d more as an agent, %d as a guest, %d as a newcomer) or a stated exemption (%d)",
		len(table), len(matrixRows()), len(agentRows()), len(guestRows()), len(entryRows()), len(exempt))
	if sum.bounds, err = readVoiceBounds(h.repo); err != nil {
		return sum, err
	}
	h.say("ok   bounds: sockets %s; LiveKit %s", socketBound, sum.bounds)

	if err := h.build(); err != nil {
		return sum, fmt.Errorf("build conchd: %w", err)
	}
	var lk *liveKit
	lkBin, reason, err := h.kit.Prepare(stopCtx)
	if err != nil {
		return sum, err
	}
	if reason != "" {
		if inCI() {
			return sum, fmt.Errorf("the media half cannot run in CI: %s", reason)
		}
		sum.skipped = "the media half and LiveKit's side of revocation: " + reason
	} else {
		srv, err := h.kit.StartLiveKit(stopCtx)
		if err != nil {
			return sum, err
		}
		lk = &liveKit{srv: srv, adm: srv.Admin(), lkBin: lkBin}
		if err := lk.checkMissingRoom(); err != nil {
			return sum, err
		}
		h.say("ok   LiveKit %s: asked who is in a room it does not have, it answers nobody, and deleting that room is no error to conchd's client", lkit.ImageVersion())
		dir, err := h.mkdir("ogg-")
		if err != nil {
			return sum, err
		}
		lk.ogg = filepath.Join(dir, "silence.ogg")
		if err := lkit.WriteSilentOpus(lk.ogg, 900); err != nil {
			return sum, err
		}
		h.say("ok   LiveKit is up (container %s, the pinned image, auto_create off)", srv.Name)
	}
	var srv *lkit.Server
	if lk != nil {
		srv = lk.srv
	}
	d, err := h.startConchd(srv)
	if err != nil {
		return sum, err
	}
	if err := h.recordBuild(d); err != nil {
		return sum, err
	}
	w := newWorld(h, d, lk)

	if err := w.buildGroups(); err != nil {
		return sum, fmt.Errorf("the groups: %w", err)
	}
	h.say("ok   the groups: A (%d people and an agent) joined through the operator's member link; B (%d people) through member links, the second made by a B tester, and one the operator made by hand, with an agent",
		len(w.a.people), len(w.b.people))

	// amy's ring to abe runs out while the rest goes on (issue #2240).
	if err := w.ringOutA(); err != nil {
		return sum, fmt.Errorf("group A's unanswered ring: %w", err)
	}

	bob := w.b.people[1]
	bsock, err := openBSockets(bob, w.b.channels)
	if err != nil {
		return sum, fmt.Errorf("group B's sockets: %w", err)
	}
	if err := w.activityA(); err != nil {
		return sum, fmt.Errorf("group A's activity: %w", err)
	}
	if err := w.publicA(); err != nil {
		return sum, fmt.Errorf("group A's public channel: %w", err)
	}
	if err := w.privateAnnouncementA(); err != nil {
		return sum, fmt.Errorf("group A's private announcement channel: %w", err)
	}

	// The ring ends before amy goes into voice: a person's call and their
	// place in a channel's room share one LiveKit identity.
	ringWait := time.Until(w.a.missedCallEnds)
	if err := w.checkMissedCallA(); err != nil {
		return sum, fmt.Errorf("group A's missed call: %w", err)
	}
	h.say("ok   missed call: amy's unanswered ring gave abe, its callee, one missed-call entry and amy, its caller, none (waited %s past A's activity for it to run out); B's pending-feed row keeps it from B", max(ringWait, 0).Round(time.Second))

	var v *voiceA
	if lk != nil {
		if v, err = w.startVoiceA(); err != nil {
			return sum, fmt.Errorf("group A in voice: %w", err)
		}
		if err := bsock.checkOccupancyWhileAIsInVoice(w); err != nil {
			return sum, fmt.Errorf("group B's occupancy sockets: %w", err)
		}
	}
	text, secrets, ids := w.marks.count()
	h.say("ok   A is active: messages (v0, v1, v2, a thread, a whisper, a net), a file, read state, an agent's session and run, an intervention, an approval, a report%s; markers: %d pieces of A's text, %d secrets, %d ids",
		map[bool]string{true: ", voice and a screen share", false: ""}[lk != nil], text, secrets, ids)

	c, err := w.controlB(1)
	if err != nil {
		return sum, fmt.Errorf("group B's control: %w", err)
	}
	if err := bsock.checkQuiet(w, c); err != nil {
		return sum, fmt.Errorf("group B's sockets: %w", err)
	}
	h.say("ok   sockets: B's %d open sockets (every socket variant on both B channels, and the occupancy socket with the bearer and a ticket) carried B's control, none with anything of A", len(bsock.feeds))

	if err := w.acceptCallA(); err != nil {
		return sum, fmt.Errorf("group A's accepted call: %w", err)
	}
	if err := w.seedRecoveryQueue(); err != nil {
		return sum, fmt.Errorf("the recovery queue fixture: %w", err)
	}
	total := 0
	for _, m := range []*member{w.b.people[0], w.b.people[2]} {
		n, err := w.runMatrix(m, matrixRows())
		if err != nil {
			return sum, err
		}
		total += n
	}
	n, err := w.runMatrix(w.b.agent, agentRows())
	if err != nil {
		return sum, err
	}
	if err := w.checkAgentDMDenials(w.b.agent); err != nil {
		return sum, fmt.Errorf("DM isolation in agent denial audits: %w", err)
	}
	total += n
	h.say("ok   matrix: %d rows as each of two B members (one invited, one made by the operator) and %d as B's agent, %d requests; every refusal as stated and the same as for a thing that never existed, every success B's own, and no body or header with anything of A",
		len(matrixRows()), len(agentRows()), total)

	// Member profiles (issue #3159, design 03 §11 B6): the owner chooses
	// each profile through the real PUT, the acts it decides follow its
	// member cells, and the matrix runs again under it.
	fn, err := w.profilePhase()
	if err != nil {
		return sum, fmt.Errorf("member profiles: %w", err)
	}
	h.say("ok   member profiles: %d rows; Private, Community and Workplace each chosen through PUT /v1/permissions and answered as the stored label with its member cells and channel cap; a member's link and public and private channel followed each profile's cells, every refusal naming its permission; the matrix's core and person-stream rows (%d) ran as a B member under each, reaching nothing of A's; the member column then edited back to the defaults, which made the label custom", fn, len(profileMatrixRows()))
	if err := w.checkDMOperator(); err != nil {
		return sum, fmt.Errorf("DM isolation for the operator: %w", err)
	}
	h.say("ok   DMs: manage_channels grants no access to the other pair by id, in the inbox or on the person stream")
	if err := w.checkLiveDMIsolation(bob); err != nil {
		return sum, fmt.Errorf("DM isolation on a live person stream: %w", err)
	}
	h.say("ok   DMs: the participant received the live DM; the outsider's person stream stayed open without anything of the pair's DM")
	sort.Strings(w.onBehalf)
	h.say("     acting as an A member on B's own channel and approval was answered: %s", strings.Join(slices.Compact(w.onBehalf), ", "))
	n, codes, err := w.runMCP()
	if err != nil {
		return sum, err
	}
	h.say("ok   MCP: %d tool calls as B's agent about A's objects and ghosts, each refused alike and with nothing of A (%s)", n, strings.Join(codes, ", "))

	if err := w.checkMemberLinkRedemption(); err != nil {
		return sum, fmt.Errorf("member-link redemption: %w", err)
	}
	h.say("ok   member link: a newcomer through A's member link landed in the default channels as they are now and in none of A's private channels")

	if n, err = w.channelsChangedRows(bsock); err != nil {
		return sum, fmt.Errorf("the channel-list signal: %w", err)
	}
	h.say("ok   channel list: ann added to and removed from a channel of A's, with ola of B in it, the channel renamed, archived and restored; each conch.channels_changed.v1 went to its subject alone, exactly %s, and none of %d events sockets (bob's, ola's, the operator's, both agents') carried one of another's (L1-L4, L7, L8)", channelsChangedWire, n)

	if n, err = w.directoryChangedRows(bsock); err != nil {
		return sum, fmt.Errorf("the directory signal: %w", err)
	}
	h.say("ok   directory: a membership change sent no events socket a conch.directory_changed.v1, and ann's rename (and rename back) sent exactly one, exactly %s, to each human one (ann's, the operator's, ola's and bob's) and to neither agent's, of %d events sockets (D1-D3)", directoryChangedWire, n)

	if n, err = w.typingRows(bsock); err != nil {
		return sum, fmt.Errorf("typing: %w", err)
	}
	h.say("ok   typing: ann's whisper, net and thread drafts reached the events sockets of the people they were for, and nothing went to ola of B in the same channel, to A's agent there, or to any of bob's; what ann wrote to the whole channel reached them all (T1-T5, %d events sockets)", n)

	if v != nil {
		if err := w.mediaB(v); err != nil {
			return sum, fmt.Errorf("media: %w", err)
		}
	}

	if sum.timings, err = w.revoke(v, sum.bounds); err != nil {
		return sum, fmt.Errorf("revocation: %w", err)
	}
	took, err := w.removalDropsTheRow()
	if err != nil {
		return sum, fmt.Errorf("removal from a channel: %w", err)
	}
	h.say("ok   removal: bea, removed from one of B's channels, keeps her occupancy sockets, which lost that channel's row within %s (bound %s); she is put back", took.Round(100*time.Microsecond), socketBound)

	// The plaza and its guests (issue #717). B's sockets stay open through
	// it, and the second control scans them for the plaza's private markers
	// too.
	gt, err := w.guestPhase(sum.bounds)
	if err != nil {
		return sum, fmt.Errorf("the guests: %w", err)
	}
	sum.timings = append(sum.timings, gt...)

	// Moderation (issue #853, docs/design/moderation.md §9): membership
	// removal, bans, residual membership, the ban's race with the final voice
	// check, message removal and the guests', on a real server.
	if err := w.moderationPhase(sum.bounds, bsock); err != nil {
		return sum, fmt.Errorf("moderation: %w", err)
	}

	// The restricted operator (issue #1015, ADR-014 design §7.7 item 1):
	// the owner cuts the operator column through the real PUT, the
	// restricted operator's rows run, and the column is given back.
	rn, err := w.restrictedPhase()
	if err != nil {
		return sum, fmt.Errorf("the restricted operator: %w", err)
	}
	h.say("ok   restricted operator: %d rows; with manage_members, act_as_members and manage_channels cut through PUT /v1/permissions, every permission route named its permission, A's channel answered as one that never existed, its own channel gave it a manager's rights, and what it made before the cut was judged again", rn)

	// The personal preset (issue #1017, design §7.7 item 3): the owner
	// applies personal and group through the real PUT.
	pn, err := w.presetPhase()
	if err != nil {
		return sum, fmt.Errorf("the personal preset: %w", err)
	}
	h.say("ok   personal preset: %d rows; with personal applied as the owner's restricted setup choice through PUT /v1/permissions/setup (refused a second time) a member's link (v1 and v2) was refused invite_not_allowed naming make_member_links and its channel creation permission_denied naming the permission of the visibility; the directory narrowed to the people a member may know (bob's and zed's names and ids in none of the routes alice reads, carol known through her link, the authors route naming the departed author alone), conch.directory_changed.v1 reached exactly the viewers whose answer changed; group gave link and channel creation back, widened the directory and signalled it", pn)

	// Preview as member (issue #1516, design docs/design/permission-preview.md
	// section 10 P3): an operator reads as alice and bob, under both presets.
	vn, err := w.previewPhase(table)
	if err != nil {
		return sum, fmt.Errorf("preview as member: %w", err)
	}
	h.say("ok   preview as member: %d requests; with Conch-Preview-As an operator's five reads were alice's and bob's own bytes under group and personal (hiding off: the directory lists everyone and never the other's room, whose members are the ghost's 404; hiding on: the owner and herself), the other's id and name and room in none of them and nothing beyond what the operator can read; every other route of the table (sockets, ws-ticket, hook and the exempt routes) answered the same 403 preview_read_only with nothing written; owner protection, agents, guests and the restricted operator held; the audit names the administrator and never the target", vn)

	// Temporary rooms (issue #3234, design 03 §6.5): what a room's owner is
	// refused everywhere but in their room.
	tn, err := w.temporaryRoomPhase()
	if err != nil {
		return sum, fmt.Errorf("temporary rooms: %w", err)
	}
	h.say("ok   temporary rooms: %d requests; the server starts none yet; a room's owner, who changes their own, was refused every manager's act on both lobbies, a permanent channel and another room, every act on the server's owner in their own, and the community's settings; a room its owner ended and one the switch closed were gone for their owners; an invite-only room, made so or switched to it, answered the lobby's manager and a stranger as one that never existed, joining and adding included; a ban on the lobby reached its rooms; an agent with the lobby's voice grants was told the same of a room and of none and was listed only the room it was in, no manifest named a room, no room's owner added it, and one the server's owner put in an invite-only room had no voice, no run and no chat there, as every agent until voice is opened to them", tn)

	// B's sockets have been open through all of it: a second control, and
	// every frame since they opened is scanned again.
	if c, err = w.controlB(2); err != nil {
		return sum, fmt.Errorf("group B's second control: %w", err)
	}
	if err := bsock.checkQuiet(w, c); err != nil {
		return sum, fmt.Errorf("group B's sockets, at the end: %w", err)
	}
	h.say("ok   sockets at the end: B's %d sockets, open through the matrix, the media half, every revocation and the guests' phase, carried B's second control and %d frames in all, none with anything of A's or anything private of the plaza's", len(bsock.feeds), bsock.frames())

	dn, dr, err := w.aiAdminPhase()
	if err != nil {
		return sum, fmt.Errorf("the AI administrator: %w", err)
	}
	h.say("ok   AI administrator: B's agent granted every agent-grantable permission was refused on each of %d administrative routes it called directly, exactly as B's ungranted agent was; through the admin door %d of its catalog's reads answered", dn, dr)
	if err := w.ceilingPhase(); err != nil {
		return sum, fmt.Errorf("the agent grant ceiling: %w", err)
	}
	if err := w.memberGrantPhase(); err != nil {
		return sum, fmt.Errorf("the member-like agent grants: %w", err)
	}
	if err := w.agentVoicePhase(); err != nil {
		return sum, fmt.Errorf("an agent's voice grants: %w", err)
	}
	for _, setting := range []string{"on", "off"} {
		if err := h.keepSignInRows(setting); err != nil {
			return sum, fmt.Errorf("the keep sign-in rows with the switch %s: %w", setting, err)
		}
	}

	// A column cut closes B's voice sockets. Run it after their final scan.
	if lk != nil {
		if err := w.voiceWithheldAmongRow(w.b.main()); err != nil {
			return sum, fmt.Errorf("the use_voice column cut: %w", err)
		}
		h.say("ok   voiceWithheldAmong: the member column cut removed a live participant and was audited before the PUT answered; with the cell back the member joined and stayed")
	} else {
		h.say("     skipped, no LiveKit in this run: voiceWithheldAmong's live participant and restored-cell control")
	}

	if err := h.checkCalls(table); err != nil {
		return sum, err
	}
	if err := h.scanLogs(); err != nil {
		return sum, err
	}
	h.say("ok   the run used only routes of the public table, and no credential, ticket, token, recovery code or reset link secret is in conchd's or lk's output or the operator setup and recover stderr")
	return sum, nil
}
