package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/pkg/schema"
)

// Operation names, as results and the summary use them.
const (
	opPost           = "post"      // POST a message, to its acknowledgement
	opFanout         = "fanout"    // post sent -> frame received by another member's socket
	opRead           = "read"      // GET a history page
	opHeartbeat      = "heartbeat" // POST a session heartbeat (the client's refresh)
	opSignIn         = "signin"    // sign in, then the new credential's first request
	opSignOut        = "signout"   // sign that credential out
	opApprovalCreate = "approval_create"
	opApprovalDecide = "approval_decide"
	opWhoami         = "whoami" // the cheapest authenticated request: B-10's per-request overhead
	opVoiceJoin      = "voice_join"
	opSocket         = "socket" // a member's socket ending or refusing
	opDriver         = "driver" // the driver had too many requests in flight
)

const benchChannel = "bench"

// community is one community as the workload sees it: an API base and its
// people. In setup A the base is one conchd; in C it is /c/<slug> on cellhostd.
type community struct {
	name, id   string
	base       string
	channelID  int64
	op         *member
	members    []*member
	signInTurn atomic.Int64 // round-robin over members
	posters    atomic.Int64
}

type member struct {
	name, password, token string
	id, session           int64
	socket                *websocket.Conn
	open                  atomic.Bool
}

func (c *community) wsBase() string {
	return strings.Replace(c.base, "http://", "ws://", 1)
}

var httpClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		MaxIdleConns: 4096, MaxIdleConnsPerHost: 1024, IdleConnTimeout: 90 * time.Second,
	},
}

// statusError is an answer with a status the call did not expect.
type statusError struct {
	status int
	code   string
}

func (e *statusError) Error() string { return fmt.Sprintf("status %d %s", e.status, e.code) }

func isRateLimited(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.status == http.StatusTooManyRequests
}

// call sends one request and decodes the answer into out (when not nil). Any
// status outside want is a statusError carrying the schema.Error code.
func call(ctx context.Context, base, token, method, path string, body, out any, want ...int) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	for _, w := range want {
		if resp.StatusCode == w {
			if out != nil && len(data) > 0 {
				return json.Unmarshal(data, out)
			}
			return nil
		}
	}
	var e schema.Error
	_ = json.Unmarshal(data, &e)
	return &statusError{status: resp.StatusCode, code: e.Code}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ------------------------------------------------------------------- seed

// seed makes every community's channel and members through the API, as an
// operator would, then each member's session and socket. Only the credential
// step differs between setups (target.issue).
func seed(ctx context.Context, t target, coms []*community, mix Mix, rec *recorder, fan *fanout) error {
	var wg sync.WaitGroup
	errs := make([]error, len(coms))
	for i, c := range coms {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = seedOne(ctx, t, c, mix, rec, fan)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func seedOne(ctx context.Context, t target, c *community, mix Mix, rec *recorder, fan *fanout) error {
	var who schema.WhoAmIResponseV1
	if err := call(ctx, c.base, c.op.token, http.MethodGet, "/v1/whoami", nil, &who, http.StatusOK); err != nil {
		return fmt.Errorf("%s: operator whoami: %w", c.name, err)
	}
	c.op.id = who.ID
	var ch schema.CreateChannelResponse
	if err := call(ctx, c.base, c.op.token, http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: benchChannel}, &ch, http.StatusCreated, http.StatusOK); err != nil {
		return fmt.Errorf("%s: create channel: %w", c.name, err)
	}
	c.channelID = ch.Channel.ID
	addMember := func(id int64) error {
		return call(ctx, c.base, c.op.token, http.MethodPut, fmt.Sprintf("/v1/channels/%s/members/%d", benchChannel, id), nil, nil,
			http.StatusOK, http.StatusNoContent, http.StatusCreated, http.StatusConflict)
	}
	if err := addMember(c.op.id); err != nil {
		return fmt.Errorf("%s: add operator to channel: %w", c.name, err)
	}
	for j := 0; j < mix.Members; j++ {
		m := &member{name: fmt.Sprintf("%s-m%03d", c.name, j), password: "bench-" + randHex(12)}
		var created schema.CreatePrincipalResponse
		if err := call(ctx, c.base, c.op.token, http.MethodPost, "/v0/principals",
			schema.CreatePrincipalRequest{Kind: schema.PrincipalHuman, Name: m.name}, &created, http.StatusCreated, http.StatusOK); err != nil {
			return fmt.Errorf("%s: create %s: %w", c.name, m.name, err)
		}
		m.id = created.Principal.ID
		tok, err := t.issue(ctx, c, m.id, m.name, m.password)
		if err != nil {
			return fmt.Errorf("%s: credential for %s: %w", c.name, m.name, err)
		}
		m.token = tok
		if err := addMember(m.id); err != nil {
			return fmt.Errorf("%s: add %s to channel: %w", c.name, m.name, err)
		}
		var sess schema.SessionV1
		if err := call(ctx, c.base, m.token, http.MethodPost, "/v1/sessions", schema.CreateSessionRequestV1{Client: "conch-bench"}, &sess, http.StatusCreated, http.StatusOK); err != nil {
			return fmt.Errorf("%s: session for %s: %w", c.name, m.name, err)
		}
		m.session = sess.ID
		c.members = append(c.members, m)
	}
	for _, m := range c.members {
		if err := openSocket(ctx, c, m, rec, fan); err != nil {
			return fmt.Errorf("%s: socket for %s: %w", c.name, m.name, err)
		}
	}
	return nil
}

// ---------------------------------------------------------------- fan-out

// fanout matches frames to the posts that caused them. A post's body carries
// a nonce; a socket that receives it records the time since the post was
// sent.
type fanout struct {
	mu       sync.Mutex
	sent     map[string]sentPost
	expected atomic.Int64
	received atomic.Int64
}

type sentPost struct {
	at     time.Time
	author int64
}

func newFanout() *fanout { return &fanout{sent: map[string]sentPost{}} }

func (f *fanout) send(nonce string, author int64, at time.Time) {
	f.mu.Lock()
	f.sent[nonce] = sentPost{at: at, author: author}
	f.mu.Unlock()
}

func (f *fanout) lookup(nonce string) (sentPost, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.sent[nonce]
	return p, ok
}

// sweep forgets posts older than a minute.
func (f *fanout) sweep(now time.Time) {
	f.mu.Lock()
	for k, p := range f.sent {
		if now.Sub(p.at) > time.Minute {
			delete(f.sent, k)
		}
	}
	f.mu.Unlock()
}

const bodyPrefix = "bench "

// nonceOf returns the nonce of a bench post's body.
func nonceOf(body string) (string, bool) {
	n, ok := strings.CutPrefix(body, bodyPrefix)
	if !ok || n == "" {
		return "", false
	}
	return n, true
}

func openSocket(ctx context.Context, c *community, m *member, rec *recorder, fan *fanout) error {
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(dctx, c.wsBase()+"/v2/ws?channel="+benchChannel,
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + m.token}}, HTTPClient: httpClient})
	if err != nil {
		if resp != nil {
			return fmt.Errorf("upgrade refused: status %d", resp.StatusCode)
		}
		return err
	}
	conn.SetReadLimit(1 << 20)
	m.socket = conn
	m.open.Store(true)
	go readSocket(ctx, c, m, conn, rec, fan)
	return nil
}

func readSocket(ctx context.Context, c *community, m *member, conn *websocket.Conn, rec *recorder, fan *fanout) {
	defer m.open.Store(false)
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() == nil {
				rec.fail(c.name, opSocket, time.Now(), fmt.Errorf("socket of %s ended: %w", m.name, err))
			}
			return
		}
		now := time.Now()
		var msg schema.MessageV2
		if json.Unmarshal(data, &msg) != nil {
			continue
		}
		nonce, ok := nonceOf(msg.Body)
		if !ok || msg.AuthorID == m.id {
			continue
		}
		if p, ok := fan.lookup(nonce); ok && p.author != m.id {
			rec.ok(c.name, opFanout, now.Sub(p.at))
			fan.received.Add(1)
		}
	}
}

func (c *community) openOthers(author *member) int64 {
	var n int64
	for _, m := range c.members {
		if m != author && m.open.Load() {
			n++
		}
	}
	return n
}

// --------------------------------------------------------------------- ops

// driver runs the measured operations.
type driver struct {
	t        target
	rec      *recorder
	fan      *fanout
	inflight chan struct{}
	voice    bool
	// req is the context requests run under: the run's, not the measured
	// window's, so a request in flight when the window ends completes and
	// is counted rather than cancelled.
	req context.Context
}

// timed runs fn and records its latency or its failure under op.
func (d *driver) timed(c *community, op string, fn func() error) error {
	t0 := time.Now()
	err := fn()
	switch {
	case err == nil:
		d.rec.ok(c.name, op, time.Since(t0))
	case isRateLimited(err):
		d.rec.limit(c.name, op)
	default:
		d.rec.fail(c.name, op, time.Now(), err)
	}
	return err
}

func (d *driver) post(ctx context.Context, c *community, m *member) {
	nonce := randHex(8)
	at := time.Now()
	d.fan.send(nonce, m.id, at)
	others := c.openOthers(m)
	if d.timed(c, opPost, func() error {
		return call(ctx, c.base, m.token, http.MethodPost, "/v2/channels/"+benchChannel+"/messages",
			schema.PostMessageRequestV2{Body: bodyPrefix + nonce}, nil, http.StatusCreated, http.StatusOK)
	}) == nil {
		d.fan.expected.Add(others)
	}
}

func (d *driver) read(ctx context.Context, c *community, m *member) {
	_ = d.timed(c, opRead, func() error {
		return call(ctx, c.base, m.token, http.MethodGet, "/v2/channels/"+benchChannel+"/messages?limit=50", nil, nil, http.StatusOK)
	})
}

func (d *driver) heartbeat(ctx context.Context, c *community, m *member) {
	_ = d.timed(c, opHeartbeat, func() error {
		return call(ctx, c.base, m.token, http.MethodPost, fmt.Sprintf("/v1/sessions/%d/heartbeat", m.session), nil, nil, http.StatusOK)
	})
}

func (d *driver) whoami(ctx context.Context, c *community, m *member) {
	_ = d.timed(c, opWhoami, func() error {
		return call(ctx, c.base, m.token, http.MethodGet, "/v1/whoami", nil, nil, http.StatusOK)
	})
}

// signIn signs a member in, makes the new credential's first community
// request (in C, the one that mints its shadow), and signs it out again, so
// credentials do not pile up over a run.
func (d *driver) signIn(ctx context.Context, c *community) {
	m := c.members[int(c.signInTurn.Add(1))%len(c.members)]
	var tok string
	if d.timed(c, opSignIn, func() error {
		var err error
		if tok, err = d.t.signIn(ctx, c, m.name, m.password); err != nil {
			return err
		}
		return call(ctx, c.base, tok, http.MethodGet, "/v1/whoami", nil, nil, http.StatusOK)
	}) != nil || tok == "" {
		return
	}
	_ = d.timed(c, opSignOut, func() error { return d.t.signOut(ctx, c, tok) })
}

func (d *driver) approval(ctx context.Context, c *community) {
	m := c.members[int(c.posters.Add(1))%len(c.members)]
	var created schema.CreateApprovalResponseV1
	if d.timed(c, opApprovalCreate, func() error {
		return call(ctx, c.base, m.token, http.MethodPost, "/v1/approvals", schema.CreateApprovalRequestV1{
			RequesterID: m.id, ChannelID: c.channelID, Title: "bench approval", Body: "bench",
			Options: []schema.Option{
				{ID: "approve", Label: "Approve", Kind: schema.OptionKindApprove},
				{ID: "reject", Label: "Reject", Kind: schema.OptionKindReject},
			},
			Deadline: schema.NewTimestamp(time.Now().Add(time.Hour)),
		}, &created, http.StatusCreated)
	}) != nil {
		return
	}
	_ = d.timed(c, opApprovalDecide, func() error {
		return call(ctx, c.base, c.op.token, http.MethodPost, fmt.Sprintf("/v1/approvals/%d/decisions", created.Approval.ID),
			schema.CastDecisionRequestV1{PrincipalID: c.op.id, OptionID: "approve", Reason: "bench"}, nil, http.StatusOK, http.StatusCreated)
	})
}

func (d *driver) voiceJoin(ctx context.Context, c *community, m *member) {
	_ = d.timed(c, opVoiceJoin, func() error {
		return call(ctx, c.base, m.token, http.MethodPost, "/v1/channels/"+benchChannel+"/voice/session", nil, nil, http.StatusOK)
	})
}

// every runs fn once per interval until ctx ends, open loop: a slow answer
// does not slow the schedule. The first run is offset by phase so that
// communities do not tick in step. When the driver already has its cap of
// requests in flight, the tick is recorded as a failure (the server is not
// keeping up) and skipped.
func (d *driver) every(ctx context.Context, wg *sync.WaitGroup, c *community, interval, phase time.Duration, fn func()) {
	if interval <= 0 {
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case <-ctx.Done():
			return
		case <-time.After(phase):
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case d.inflight <- struct{}{}:
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() { <-d.inflight }()
					fn()
				}()
			default:
				d.rec.fail(c.name, opDriver, time.Now(), fmt.Errorf("%d requests in flight", cap(d.inflight)))
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}
