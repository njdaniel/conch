package server

import (
	"net/http"
	"net/url"
	"slices"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Dry runs of permission writes (Permissions V2 B7a, issue #3250;
// docs/design/permissions-v2/03-design.md §7 item 3 and §13 finding 8;
// decision D-B7-3). PUT /v1/permissions, PUT
// /v1/principals/{id}/invite-permission and PUT
// /v1/principals/{id}/voice-permission take ?dry_run=1. The four rules:
//
//   - Same guard: the route table's guard and recent-authentication rule
//     run before the handler whatever the query says, and the handler runs
//     the real write's checks in the real write's transaction (the store's
//     *DryRun functions), which is then rolled back. A refusal is the real
//     write's.
//   - Strict parsing (dryRunQuery): an unknown or malformed parameter is 400
//     invalid_request before anything is read, never a write.
//   - No side effects: nothing is committed, and the handler skips every
//     effect of a committed write: no event, no notification, no voice,
//     share or camera action, no LiveKit call.
//   - Redaction: the consequences name only the principals the caller may
//     see now (store.DryRunConsequences.People) and count the rest.
//
// The admin door builds its requests without a query, so it offers no dry
// run (B7a); set_permissions through it stays gated.

// dryRunQuery reads the query of a route that takes a dry run: no query is
// a real write, and dry_run=1 or dry_run=true, alone and once, a dry run.
// Anything else (another value, an empty one, a repeat, any other
// parameter, a query that does not parse) is answered 400 invalid_request
// here, and ok is false: the request is neither written nor dry-run.
func dryRunQuery(w http.ResponseWriter, r *http.Request) (dry, ok bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the query does not parse")
		return false, false
	}
	for key, values := range q {
		if key != "dry_run" {
			writeError(w, http.StatusBadRequest, "invalid_request", "this route takes no query parameter but dry_run")
			return false, false
		}
		if len(values) != 1 || (values[0] != "1" && values[0] != "true") {
			writeError(w, http.StatusBadRequest, "invalid_request", "dry_run must be given once, as 1 or true")
			return false, false
		}
		dry = true
	}
	return dry, true
}

// dryRunConsequences is c on the wire, with the live media the server alone
// holds: of the people who would lose use_voice, share_screen or use_camera,
// those in voice, sharing or holding a camera now. It reads the poller's
// state under its lock and calls nothing.
func (s *Server) dryRunConsequences(c store.DryRunConsequences) schema.PermissionConsequencesV1 {
	out := c.V1()
	if s.voice == nil {
		return out
	}
	among := func(ids, live []int64) []int64 {
		var in []int64
		for _, id := range ids {
			if _, found := slices.BinarySearch(live, id); found {
				in = append(in, id)
			}
		}
		return in
	}
	out.VoiceSessionsEnded = c.People(among(c.LoseVoice, s.voice.inVoicePrincipals()))
	out.SharesEnded = c.People(among(c.LoseShare, s.voice.sharingPrincipals()))
	out.CamerasEnded = c.People(among(c.LoseCamera, s.voice.cameraPrincipals()))
	return out
}

// inVoicePrincipals is everyone the poller has in a voice session, each
// once, in id order: in a room's presence, as a companion or a viewer,
// holding a share, a camera or a claim, or with a claim running in a room
// just retired. Unlike voicePrincipals it leaves out watchers who are in no
// room, whose session a loss of use_voice does not end. It reads p.mu only.
func (p *voicePoller) inVoicePrincipals() []int64 {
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
	out := make([]int64, 0, len(seen))
	for pid := range seen {
		if pid != 0 {
			out = append(out, pid)
		}
	}
	slices.Sort(out)
	return out
}
