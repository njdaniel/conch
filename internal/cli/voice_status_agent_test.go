package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/njdaniel/conch/pkg/schema"
)

// `conch voice status` adds kind=agent for an agent, from conchd's member list
// and by principal id (issue #3540). The lines are written out in full because
// scripts split them.
func TestVoiceStatusMarksAgents(t *testing.T) {
	const at = "2026-10-09T08:30:00Z"
	const stamp = "--- 2026-10-09T09:00:00Z\n"
	const person, agent, stranger, late = 3, 9, 42, 50
	member := func(id int64, name string, kind schema.PrincipalKind) schema.ChannelMemberV1 {
		return schema.ChannelMemberV1{PrincipalID: id, Name: name, Kind: kind}
	}
	members := []schema.ChannelMemberV1{
		member(person, "ann", schema.PrincipalHuman),
		member(agent, "bot", schema.PrincipalAgent),
	}
	withLate := append([]schema.ChannelMemberV1{member(late, "bot2", schema.PrincipalAgent)}, members...)
	people := func(ids ...int64) schema.VoicePresenceV2 {
		var list []schema.VoiceParticipantV2
		for _, id := range ids {
			list = append(list, voicePerson(id, false))
		}
		return voiceDoc(true, true, list...)
	}
	sharer := sharingPerson(agent, 35, nil, true)
	sharer.JoinedAt = voicePerson(agent, false).JoinedAt
	netRoom := people(person)
	netRoom.Rooms = append(netRoom.Rooms, schema.VoicePresenceRoomV2{
		Audience:     &schema.Audience{Kind: schema.AudienceKindNet, NetID: 4},
		Participants: []schema.VoiceParticipantV2{voicePerson(agent, false)},
	})

	tests := []struct {
		name string
		self string // the caller's own name; the caller is person
		docs []schema.VoicePresenceV2
		// lists answers each member read in turn, the last one repeating;
		// a nil entry is a refusal.
		lists     [][]schema.ChannelMemberV1
		want      []string // one block of lines per document
		wantReads int32
	}{
		{
			name:      "a person, an agent and someone with no member record",
			docs:      []schema.VoicePresenceV2{people(person, agent, stranger)},
			lists:     [][]schema.ChannelMemberV1{members},
			want:      []string{"3 - quiet " + at + "\n9 - quiet " + at + " kind=agent\n42 - quiet " + at + "\n"},
			wantReads: 1,
		},
		{
			name:      "an agent sharing a screen",
			docs:      []schema.VoicePresenceV2{voiceDoc(true, true, sharer)},
			lists:     [][]schema.ChannelMemberV1{members},
			want:      []string{"9 - quiet+share " + at + " kind=agent share_since=2026-10-09T08:35:00Z sound\n"},
			wantReads: 1,
		},
		{
			name:      "an agent in a narrower room",
			docs:      []schema.VoicePresenceV2{netRoom},
			lists:     [][]schema.ChannelMemberV1{members},
			want:      []string{"3 - quiet " + at + "\n9 - quiet " + at + " net:4 kind=agent\n"},
			wantReads: 1,
		},
		{
			name:  "a refused read changes nothing",
			docs:  []schema.VoicePresenceV2{people(person, agent)},
			lists: [][]schema.ChannelMemberV1{nil},
			want:  []string{"3 - quiet " + at + "\n9 - quiet " + at + "\n"}, wantReads: 1,
		},
		{
			name: "nobody connected asks nothing",
			docs: []schema.VoicePresenceV2{people()},
			want: []string{"nobody is connected to voice in general\n"},
		},
		{
			name:      "a person named like the field",
			self:      "kind=agent",
			docs:      []schema.VoicePresenceV2{people(person)},
			lists:     [][]schema.ChannelMemberV1{members},
			want:      []string{`3 "kind\x3dagent" quiet ` + at + "\n"},
			wantReads: 1,
		},
		{
			name:      "a name with the field between spaces",
			self:      "a kind=agent b",
			docs:      []schema.VoicePresenceV2{people(person)},
			lists:     [][]schema.ChannelMemberV1{members},
			want:      []string{`3 "a kind\x3dagent b" quiet ` + at + "\n"},
			wantReads: 1,
		},
		{
			name:      "a name with a tab",
			self:      "a\tkind=agent",
			docs:      []schema.VoicePresenceV2{people(person)},
			lists:     [][]schema.ChannelMemberV1{members},
			want:      []string{`3 "a\tkind\x3dagent" quiet ` + at + "\n"},
			wantReads: 1,
		},
		{
			name:      "an agent's name does not mark a person",
			self:      "bot",
			docs:      []schema.VoicePresenceV2{people(person)},
			lists:     [][]schema.ChannelMemberV1{members},
			want:      []string{"3 bot quiet " + at + "\n"},
			wantReads: 1,
		},
		{
			name: "watch reads again only for someone new",
			docs: []schema.VoicePresenceV2{
				people(person, stranger), people(person, stranger), people(person, agent, stranger),
				people(person, late), people(person, late),
			},
			lists: [][]schema.ChannelMemberV1{members, withLate},
			want: []string{
				"3 - quiet " + at + "\n42 - quiet " + at + "\n",
				"3 - quiet " + at + "\n42 - quiet " + at + "\n",
				"3 - quiet " + at + "\n9 - quiet " + at + " kind=agent\n42 - quiet " + at + "\n",
				"3 - quiet " + at + "\n50 - quiet " + at + " kind=agent\n",
				"3 - quiet " + at + "\n50 - quiet " + at + " kind=agent\n",
			},
			wantReads: 2, // the first document, and the one that brought 50
		},
		{
			name: "watch does not repeat a failed read until someone joins",
			docs: []schema.VoicePresenceV2{
				people(agent), people(agent), people(person, agent),
			},
			lists: [][]schema.ChannelMemberV1{nil, members},
			want: []string{
				"9 - quiet " + at + "\n",
				"9 - quiet " + at + "\n",
				"3 - quiet " + at + "\n9 - quiet " + at + " kind=agent\n",
			},
			wantReads: 2,
		},
		{
			name:      "watch asks again about an unlisted person who returns",
			docs:      []schema.VoicePresenceV2{people(late), people(), people(late)},
			lists:     [][]schema.ChannelMemberV1{members, withLate},
			want:      []string{"50 - quiet " + at + "\n", "nobody is connected to voice in general\n", "50 - quiet " + at + " kind=agent\n"},
			wantReads: 2,
		},
	}
	voiceNow = func() time.Time { return time.Date(2026, time.October, 9, 9, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { voiceNow = time.Now })
	for _, tt := range tests {
		for _, watch := range []bool{false, true} {
			if !watch && len(tt.docs) > 1 {
				continue
			}
			mode := "once"
			if watch {
				mode = "watch"
			}
			t.Run(tt.name+"/"+mode, func(t *testing.T) {
				isolateConfig(t)
				var reads atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/v1/whoami":
						_ = json.NewEncoder(w).Encode(schema.WhoAmIResponseV1{ID: person, Name: tt.self})
					case "/v1/channels/general/members":
						n := int(reads.Add(1))
						if len(tt.lists) == 0 || tt.lists[min(n, len(tt.lists))-1] == nil {
							w.WriteHeader(http.StatusForbidden)
							_ = json.NewEncoder(w).Encode(schema.Error{Code: "forbidden", Message: "refused by test"})
							return
						}
						_ = json.NewEncoder(w).Encode(schema.ListChannelMembersResponseV1{Members: tt.lists[min(n, len(tt.lists))-1]})
					case "/v1/channels/general/voice":
						_ = json.NewEncoder(w).Encode(asAsked(tt.docs[0], r))
					case "/v1/voice/ws":
						conn, err := websocket.Accept(w, r, nil)
						if err != nil {
							return
						}
						defer func() { _ = conn.CloseNow() }()
						ctx := context.WithoutCancel(r.Context())
						for _, doc := range tt.docs {
							_ = wsjson.Write(ctx, conn, asAsked(doc, r))
						}
						_ = conn.Close(websocket.StatusNormalClosure, "")
					default:
						w.WriteHeader(http.StatusNotFound)
					}
				}))
				defer server.Close()
				args := []string{"voice", "status", "general", "--server", server.URL}
				want := strings.Join(tt.want, "")
				if watch {
					args = append(args, "--watch")
					want = stamp + strings.Join(tt.want, stamp)
				}
				stdout, stderr, err := runCLI(t, "", args...)
				if err != nil || stderr != "" {
					t.Fatalf("err = %v, stderr = %q, want a clean exit", err, stderr)
				}
				if stdout != want {
					t.Errorf("stdout =\n%s\nwant\n%s", stdout, want)
				}
				if got := reads.Load(); got != tt.wantReads {
					t.Errorf("member list read %d times, want %d", got, tt.wantReads)
				}
			})
		}
	}
}
