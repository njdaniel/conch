package main

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// What this program asks LiveKit's signalling itself, without a probe, and what
// an answer to an attempt to get into a room means (issue #3402).

// verdictOn is what LiveKit made of somebody who wanted into a room.
type verdictOn string

const (
	letIn       verdictOn = "let in"
	roomGone    verdictOn = "refused, the room does not exist"
	hasExpired  verdictOn = "refused, the token has expired"
	toldToLeave verdictOn = "told to leave by a room that exists"
	refusedElse verdictOn = "refused for another reason"
	noAnswer    verdictOn = "no answer that says anything (LiveKit, the network or the probe failed)"
)

// readAnswer is what an HTTP answer to a token means. The words are LiveKit's
// (1.13.7). A refusal for a reason that is not known here is never taken for
// one of the two that are.
func readAnswer(status int, text string) verdictOn {
	switch {
	case status == http.StatusOK:
		return letIn
	case status == http.StatusNotFound && strings.Contains(text, "room does not exist"):
		return roomGone
	case status == http.StatusUnauthorized && strings.Contains(text, "expired"):
		return hasExpired
	case status >= 400 && status < 500:
		return refusedElse
	}
	return noAnswer
}

// The SDK's own words for a refused join: livekit-signaling 0.1.5, SignalError.
// "handshake error" has a status and no text, and says too little.
var sdkRefusal = regexp.MustCompile(`client error: (\d{3})[^-]*- (.*)`)

// readRefusal is what the error of a join that failed in the SDK means.
func readRefusal(text string) verdictOn {
	m := sdkRefusal.FindStringSubmatch(text)
	if m == nil {
		return noAnswer
	}
	status, _ := strconv.Atoi(m[1])
	return readAnswer(status, m[2])
}

// askClient goes to LiveKit directly, whatever proxy the environment names.
var askClient = &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}

func (r *run) request(ctx context.Context, path, tok string) (status int, text string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.srv.apiURL+path, nil)
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := askClient.Do(req) // #nosec G107 G704 -- the container this run started
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, strings.TrimSpace(string(body)), err
}

const (
	validateV0 = "/rtc/validate?protocol=16"
	// The other signalling path wants a request to join with it. This is the shortest
	// one that counts: a WrappedJoinRequest whose join_request (field 2) is a
	// JoinRequest with reconnect (field 7) false.
	validateV1 = "/rtc/v1/validate?join_request=EgI4AA=="
)

// validate asks whether a token would let its holder in now. LiveKit only
// answers.
func (r *run) validate(ctx context.Context, tok string) (verdictOn, error) {
	status, text, err := r.request(ctx, validateV0, tok)
	if err != nil {
		return noAnswer, err
	}
	return readAnswer(status, text), nil
}

// visitor is somebody who joins with no more than a WebSocket: on the list of
// the room, and with no media. LiveKit drops such a one after a while.
type visitor struct {
	asked    time.Time
	answered time.Time // when LiveKit had let in or refused
	verdict  verdictOn
	status   int
	text     string // of a refusal
	conn     *websocket.Conn

	mu   sync.Mutex
	over time.Time // when LiveKit ended it; zero while it is in
	how  string
}

// visit joins with this token. It returns once LiveKit has answered.
func (r *run) visit(tok string) *visitor {
	v := &visitor{asked: time.Now(), verdict: noAnswer}
	ctx, cancel := context.WithTimeout(stopCtx, 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, r.srv.wsURL+"/rtc?protocol=16&auto_subscribe=1", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: askClient.Transport},
		HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}},
	})
	if resp != nil {
		v.status = resp.StatusCode
	}
	if err != nil {
		v.answered = time.Now()
		if resp != nil {
			body, _ := io.ReadAll(resp.Body)
			v.text = strings.TrimSpace(string(body))
			v.verdict = readAnswer(v.status, v.text)
		}
		return v
	}
	conn.SetReadLimit(-1)
	v.conn = conn
	// The first message comes with the answer. It says whether LiveKit let in.
	_, first, err := conn.Read(ctx)
	v.answered = time.Now()
	switch what := signalMessage(first); {
	case err != nil:
		v.end("the connection ended before a message")
	case what == messageJoin:
		v.verdict = letIn
		go v.stay()
	case what == messageLeave:
		v.verdict = toldToLeave
		v.end("told to leave")
	}
	return v
}

// The numbers of the fields of LiveKit's SignalResponse of which one is set.
const messageJoin, messageLeave = 1, 8

// signalMessage is which message of LiveKit's this is, 0 if none.
func signalMessage(data []byte) uint64 {
	tag, n := binary.Uvarint(data)
	if n <= 0 {
		return 0
	}
	return tag >> 3
}

func (v *visitor) stay() {
	for {
		_, message, err := v.conn.Read(context.Background())
		if err != nil {
			v.end("the connection ended")
			return
		}
		if signalMessage(message) == messageLeave {
			v.end("told to leave")
		}
	}
}

// end notes when it was over, the first time.
func (v *visitor) end(how string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.over.IsZero() {
		v.over, v.how = time.Now(), how
	}
}

// ended is when LiveKit ended the visit; zero if it did not.
func (v *visitor) ended() time.Time {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.over
}

func (v *visitor) leave() {
	if v.conn != nil {
		_ = v.conn.CloseNow()
	}
}

// listsRoom is whether LiveKit names the room among those it has.
func (r *run) listsRoom(ctx context.Context, name string) (bool, error) {
	rooms, err := r.api.ListRooms(ctx)
	if err != nil {
		return false, err
	}
	for _, room := range rooms {
		if room.Name == name {
			return true, nil
		}
	}
	return false, nil
}

var errNotDeleted = errors.New("the room could not be deleted")

// delete deletes a room and says when it was asked to and when it answered.
func (r *run) delete(name string) (asked, answered time.Time, err error) {
	ctx, cancel := context.WithTimeout(stopCtx, 5*time.Second)
	defer cancel()
	asked = time.Now()
	err = r.api.DeleteRoom(ctx, name)
	answered = time.Now()
	if err != nil {
		err = errors.Join(errNotDeleted, err)
	}
	return asked, answered, err
}
