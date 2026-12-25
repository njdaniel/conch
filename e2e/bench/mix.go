package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// Mix is the load one run puts on each community. The defaults are §8.3's
// workloads (docs/design/multi-community/08-benchmarks-ops.md): Chat is 20
// members per community with 3 active posters at one message every 5 s;
// Voice is one room of 5 participants. Rates the plan leaves open (reads,
// refreshes, sign-ins, approvals) are set here, the same for both setups,
// and written into every result.
type Mix struct {
	Scenario string `json:"scenario"`
	Members  int    `json:"members"` // per community, each with a session and a socket
	Posters  int    `json:"posters"` // of the members, the ones who post
	// Each interval is per poster, per member or per community, as named;
	// zero is off.
	PostEvery      Duration `json:"post_every_per_poster"`
	ReadEvery      Duration `json:"read_every_per_member"`
	HeartbeatEvery Duration `json:"heartbeat_every_per_member"`
	WhoamiEvery    Duration `json:"whoami_every_per_community"`
	SignInEvery    Duration `json:"sign_in_every_per_community"`
	ApprovalEvery  Duration `json:"approval_every_per_community"`
	// Voice: in the first VoiceCommunities communities, VoiceParticipants
	// members each ask for a voice session once per VoiceJoinEvery. Only
	// with a LiveKit (--voice).
	VoiceCommunities  int      `json:"voice_communities"`
	VoiceParticipants int      `json:"voice_participants"`
	VoiceJoinEvery    Duration `json:"voice_join_every_per_participant"`
	// B-3's noisy neighbour: community 0 posts FloodPostsPerSec in all and
	// signs in FloodSignInsPerSec, on top of its Chat load.
	FloodPostsPerSec   float64 `json:"flood_posts_per_sec,omitempty"`
	FloodSignInsPerSec float64 `json:"flood_sign_ins_per_sec,omitempty"`
}

// Duration marshals as Go's duration text.
type Duration time.Duration

// MarshalText renders the duration as time.Duration does.
//
//nolint:unparam // the error is encoding.TextMarshaler's
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// UnmarshalText parses time.Duration text.
func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	*d = Duration(v)
	return err
}

func (d Duration) d() time.Duration { return time.Duration(d) }

// scenarios are the workloads of §8.3 and B-3.
var scenarios = []string{"idle", "chat", "mixed", "noisy"}

// mixFor returns a scenario's mix.
func mixFor(scenario string) (Mix, error) {
	chat := Mix{
		Scenario: scenario, Members: 20, Posters: 3,
		PostEvery:      Duration(5 * time.Second),
		ReadEvery:      Duration(60 * time.Second),
		HeartbeatEvery: Duration(30 * time.Second),
		WhoamiEvery:    Duration(10 * time.Second),
		SignInEvery:    Duration(30 * time.Second),
		ApprovalEvery:  Duration(60 * time.Second),
	}
	switch scenario {
	case "idle":
		// Members signed in, sockets open, no traffic.
		return Mix{Scenario: scenario, Members: 20}, nil
	case "chat":
		return chat, nil
	case "mixed":
		// §8.3 Mixed: every community chats, two are in voice. The stream
		// leg is LiveKit's and is not driven here.
		chat.VoiceCommunities, chat.VoiceParticipants = 2, 5
		chat.VoiceJoinEvery = Duration(60 * time.Second)
		return chat, nil
	case "noisy":
		// B-3: one community floods (100 msgs/s, a join storm) while the
		// others run Chat.
		chat.FloodPostsPerSec, chat.FloodSignInsPerSec = 100, 5
		return chat, nil
	}
	return Mix{}, fmt.Errorf("unknown scenario %q (want one of %v)", scenario, scenarios)
}

// scaled multiplies every rate by f (f < 1 is lighter load), for a smoke run
// or a step of a ramp.
func (m Mix) scaled(f float64) Mix {
	if f <= 0 || f == 1 {
		return m
	}
	div := func(d Duration) Duration {
		if d == 0 {
			return 0
		}
		return Duration(float64(d) / f)
	}
	m.PostEvery, m.ReadEvery, m.HeartbeatEvery = div(m.PostEvery), div(m.ReadEvery), div(m.HeartbeatEvery)
	m.WhoamiEvery, m.SignInEvery, m.ApprovalEvery = div(m.WhoamiEvery), div(m.SignInEvery), div(m.ApprovalEvery)
	m.VoiceJoinEvery = div(m.VoiceJoinEvery)
	m.FloodPostsPerSec *= f
	m.FloodSignInsPerSec *= f
	return m
}

func perSec(r float64) time.Duration {
	if r <= 0 {
		return 0
	}
	return time.Duration(float64(time.Second) / r)
}

// phase is a random offset within one interval.
func phase(interval time.Duration) time.Duration {
	if interval <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(interval)))
}

// schedule starts every operation of the mix on every community. The
// returned wait group ends when ctx has ended and every request in flight
// has returned.
func (d *driver) schedule(ctx context.Context, coms []*community, mix Mix) *sync.WaitGroup {
	wg := &sync.WaitGroup{}
	for i, c := range coms {
		for p := 0; p < mix.Posters && p < len(c.members); p++ {
			m := c.members[p]
			iv := mix.PostEvery.d()
			d.every(ctx, wg, c, iv, phase(iv), func() { d.post(d.req, c, m) })
		}
		for _, m := range c.members {
			iv := mix.ReadEvery.d()
			d.every(ctx, wg, c, iv, phase(iv), func() { d.read(d.req, c, m) })
			iv = mix.HeartbeatEvery.d()
			d.every(ctx, wg, c, iv, phase(iv), func() { d.heartbeat(d.req, c, m) })
		}
		if len(c.members) > 0 {
			who := c.members[len(c.members)-1]
			iv := mix.WhoamiEvery.d()
			d.every(ctx, wg, c, iv, phase(iv), func() { d.whoami(d.req, c, who) })
			iv = mix.SignInEvery.d()
			d.every(ctx, wg, c, iv, phase(iv), func() { d.signIn(d.req, c) })
			iv = mix.ApprovalEvery.d()
			d.every(ctx, wg, c, iv, phase(iv), func() { d.approval(d.req, c) })
		}
		if d.voice && i < mix.VoiceCommunities {
			for p := 0; p < mix.VoiceParticipants && p < len(c.members); p++ {
				m := c.members[len(c.members)-1-p]
				iv := mix.VoiceJoinEvery.d()
				d.every(ctx, wg, c, iv, 0, func() { d.voiceJoin(d.req, c, m) })
			}
		}
		if i == 0 && mix.Posters > 0 && len(c.members) > 0 {
			// The flood is spread over the posters, so each one's own
			// limits (if any) apply as to a real flooder.
			n := min(mix.Posters, len(c.members))
			iv := perSec(mix.FloodPostsPerSec / float64(n))
			for p := 0; p < n; p++ {
				m := c.members[p]
				d.every(ctx, wg, c, iv, phase(iv), func() { d.post(d.req, c, m) })
			}
			iv = perSec(mix.FloodSignInsPerSec)
			d.every(ctx, wg, c, iv, phase(iv), func() { d.signIn(d.req, c) })
		}
	}
	return wg
}
