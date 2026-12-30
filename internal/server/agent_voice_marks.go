package server

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
)

// How an agent's connections are marked in LiveKit (Permissions V2 B4f, issue
// #3244; docs/design/permissions-v2/03-design.md §5.2 "Marking"; ADR-014 A4).
//
// This is not the mark people see: every client of ours goes by the kind in
// conchd's member record and reads nothing of LiveKit's. It is defence in
// depth, for a LiveKit client that is not ours and for whoever looks at
// LiveKit directly. conchd writes it into every token it signs for an agent,
// its companion's and its viewer's among them, and every token forbids its
// holder to change it (canUpdateOwnMetadata, livekit.JoinToken).
//
// A person's token has no name and no attributes, and nothing here is asked
// about a person, whatever LiveKit lists of them.

// agentNamePrefix begins the LiveKit name of an agent. It comes first, so
// that a name cut short by whoever shows it still has it.
const agentNamePrefix = "[agent] "

// agentMarkAttributes is the one list of the LiveKit attributes that mark an
// agent, and what each says of agent id. Tokens are written from it and the
// passes compare by it, so the two cannot differ. An attribute that is not in
// it is never looked at: LiveKit adds one of its own (lk.rtc.joinRequestTime).
//
// Adding to it evicts an agent that is connected on a token from before, once
// each time it comes back on such a token. P6 adds conch.community, and says
// why no agent is then connected (04-multi-community.md §5.2).
var agentMarkAttributes = []struct {
	key   string
	value func(id int64) string
}{
	{"conch.kind", func(int64) string { return string(store.PrincipalAgent) }},
	{"conch.principal", func(id int64) string { return strconv.FormatInt(id, 10) }},
}

// agentLiveKitName is the LiveKit name of an agent called name. A name may be
// 100 characters of four bytes, and LiveKit admits nobody whose name is longer
// than livekit.MaxNameBytes, so the end is cut off, at a character.
func agentLiveKitName(name string) string {
	name = agentNamePrefix + name
	if len(name) <= livekit.MaxNameBytes {
		return name
	}
	end := livekit.MaxNameBytes
	for !utf8.RuneStart(name[end]) {
		end--
	}
	return name[:end]
}

// voiceMarks is the name and the attributes of a token for p: nothing for a
// person. For anybody else they are read from the store now, and not taken
// from p, which is the principal as the request found it: LiveKit may have
// taken seconds since. The name is the principal's, never the display name in
// the agent's manifest. A read that fails is an error, and no token.
func (s *Server) voiceMarks(ctx context.Context, p store.Principal) (name string, attributes map[string]string, err error) {
	if p.Kind == store.PrincipalHuman {
		return "", nil, nil
	}
	now, err := s.store.PrincipalByID(ctx, p.ID)
	if err != nil {
		return "", nil, fmt.Errorf("voice: read an agent's name: %w", err)
	}
	attributes = make(map[string]string, len(agentMarkAttributes))
	for _, a := range agentMarkAttributes {
		attributes[a.key] = a.value(p.ID)
	}
	return agentLiveKitName(now.Name), attributes, nil
}

// agentMarksDiffer reports whether part, a connection of agent id, is not
// marked as conchd marks one: an attribute of agentMarkAttributes has another
// value or is not there, or the name does not begin with agentNamePrefix.
//
// The rest of the name is not compared. An agent may be renamed while it is
// connected, and the connection keeps the name it was given until its next
// session. Which name that was is not on record, and would be forgotten by a
// restart. It does not have to be known: conchd puts the prefix there
// whatever the agent is called, so neither the agent nor whoever renames it
// can make it look like a person's, and which agent it is, the attribute says.
func agentMarksDiffer(id int64, part livekit.Participant) bool {
	if !strings.HasPrefix(part.Name, agentNamePrefix) {
		return true
	}
	for _, a := range agentMarkAttributes {
		if part.Attributes[a.key] != a.value(id) {
			return true
		}
	}
	return false
}
