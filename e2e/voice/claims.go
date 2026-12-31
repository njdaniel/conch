package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"time"
)

// The token conchd signs is the gate to a room, so the program reads it. This
// file shares no code with internal/server/livekit on purpose: the claim set
// below is written out here from the design note (§4) and from what LiveKit's
// access-token grant means, so that a change on either side shows up as a
// disagreement rather than as two copies of the same mistake.

// joinClaimLifetime is the lifetime conchd gives a join token (design note
// §4). The check allows a second either way: nbf and exp have one-second
// resolution.
const joinClaimLifetime = 15 * time.Second

// joinClaims is every top-level claim a join token may carry. Decoding is
// strict, so a claim added to the token is a failure here.
type joinClaims struct {
	Iss        string            `json:"iss"`
	Sub        string            `json:"sub"`
	Jti        string            `json:"jti"`
	Nbf        int64             `json:"nbf"`
	Exp        int64             `json:"exp"`
	Video      map[string]any    `json:"video"`
	Metadata   string            `json:"metadata"`
	Name       string            `json:"name"`
	Attributes map[string]string `json:"attributes"`
}

// tokenMarks is the name and the attributes a join token must carry: an
// agent's marks (03-design §5.2), and nothing for a person.
type tokenMarks struct {
	name       string
	attributes map[string]string
}

// marks is what a token for p must be marked with.
func (p *person) marks() tokenMarks {
	if !p.agent {
		return tokenMarks{}
	}
	return tokenMarks{name: "[agent] " + p.name, attributes: kaAttrs(fmt.Sprint(p.id))}
}

// checkJoinToken decodes a join token, verifies its HMAC-SHA256 signature with
// the API secret this run chose, and checks every claim: who it is for, which
// one room it admits to, what it lets the holder do, and how long it lives.
// It also requires that no two tokens seen in this run share a jti. It never
// returns the token in an error.
func (h *harness) checkJoinToken(token string, lk *livekitSettings, sub, room string, canPublish bool, expiresAt time.Time, marks tokenMarks) error {
	want := map[string]any{
		"roomJoin":             true,
		"room":                 room,
		"canSubscribe":         true,
		"canPublish":           canPublish,
		"canPublishData":       false,
		"canPublishSources":    []any{"microphone"},
		"canUpdateOwnMetadata": false,
	}
	return h.checkClaims(token, lk, sub, room, want, true, expiresAt, marks, "join+subscribe+publish(microphone only) for the one room")
}

// checkCompanionToken is checkJoinToken for the second participant of a person
// (issue #933): the companion (publishScreen) may publish the screen-share
// source and nothing else; the viewer publishes nothing, and its source list
// is an empty array. Neither names a microphone, share audio or data, and
// neither sets hidden. canSubscribe is what the request asked for.
func (h *harness) checkCompanionToken(token string, lk *livekitSettings, sub, room string, publishScreen, canSubscribe bool, expiresAt time.Time, marks tokenMarks) error {
	sources := []any{}
	if publishScreen {
		sources = []any{"screen_share"}
	}
	want := map[string]any{
		"roomJoin":             true,
		"room":                 room,
		"canSubscribe":         canSubscribe,
		"canPublish":           publishScreen,
		"canPublishData":       false,
		"canPublishSources":    sources,
		"canUpdateOwnMetadata": false,
	}
	return h.checkClaims(token, lk, sub, room, want, false, expiresAt, marks, "exactly the companion's grant for the one room")
}

// checkClaims is the check both share: the token's signature, its top-level
// claims, its lifetime, and its video grant, which must be exactly want. marker
// is whether it carries the credential marker of a channel voice grant, and
// marks the name and attributes it must have, exactly.
func (h *harness) checkClaims(token string, lk *livekitSettings, sub, room string, want map[string]any, marker bool, expiresAt time.Time, marks tokenMarks, grantName string) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("join token is not a three-part JWT")
	}
	rawHeader, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return errors.New("join token header is not base64url")
	}
	var header map[string]any
	if err := json.Unmarshal(rawHeader, &header); err != nil || !reflect.DeepEqual(header, map[string]any{"alg": "HS256", "typ": "JWT"}) {
		return errors.New("join token header is not exactly {alg: HS256, typ: JWT}")
	}
	mac := hmac.New(sha256.New, []byte(lk.secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(mac.Sum(nil))), []byte(parts[2])) {
		return errors.New("join token is not signed with the configured API secret")
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("join token payload is not base64url")
	}
	var c joinClaims
	dec := json.NewDecoder(bytes.NewReader(rawPayload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return fmt.Errorf("join token carries a claim outside iss, sub, jti, nbf, exp, video, metadata, name, attributes: %w", err)
	}
	now := time.Now().Unix()
	life := time.Duration(c.Exp-c.Nbf) * time.Second
	switch {
	case c.Iss != lk.key:
		return fmt.Errorf("join token iss %q, want the configured key %q", c.Iss, lk.key)
	case c.Sub != sub:
		return fmt.Errorf("join token sub %q, want %q", c.Sub, sub)
	case c.Jti == "":
		return errors.New("join token has no jti, so two tokens issued in one second would be the same string")
	case (c.Metadata != "") != marker:
		return errors.New("join token must carry a credential marker only on channel voice grants")
	case c.Name != marks.name || !maps.Equal(c.Attributes, marks.attributes):
		return fmt.Errorf("join token has the name %q and attributes %v, want %q and %v", c.Name, c.Attributes, marks.name, marks.attributes)
	case life < joinClaimLifetime-time.Second || life > joinClaimLifetime+time.Second:
		return fmt.Errorf("join token lives %s (exp-nbf), want %s", life, joinClaimLifetime)
	case c.Exp-now > int64(joinClaimLifetime/time.Second)+1:
		return fmt.Errorf("join token expires %d s from now, want at most %d", c.Exp-now, int64(joinClaimLifetime/time.Second))
	case c.Nbf > now+1 || c.Nbf < now-5:
		return fmt.Errorf("join token not-before is %d s from now, want about now", c.Nbf-now)
	case c.Exp-expiresAt.Unix() > 1 || expiresAt.Unix()-c.Exp > 1:
		return fmt.Errorf("join token exp differs from the response's expires_at by %d s", c.Exp-expiresAt.Unix())
	}
	if !reflect.DeepEqual(c.Video, want) {
		// Say which grants differ without printing the room name.
		var diff []string
		for k, v := range c.Video {
			if k == "room" {
				if v != room {
					diff = append(diff, "room is not the granted room")
				}
				continue
			}
			if w, ok := want[k]; !ok {
				diff = append(diff, fmt.Sprintf("extra grant %s=%v", k, v))
			} else if !reflect.DeepEqual(w, v) {
				diff = append(diff, fmt.Sprintf("%s=%v, want %v", k, v, w))
			}
		}
		for k := range want {
			if _, ok := c.Video[k]; !ok {
				diff = append(diff, "missing grant "+k)
			}
		}
		return fmt.Errorf("join token video grant is not %s: %s", grantName, strings.Join(diff, "; "))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.jtis[c.Jti] {
		return errors.New("two join tokens in this run share a jti")
	}
	h.jtis[c.Jti] = true
	return nil
}

// The screen share (issue #443) is not in any token conchd signs: the join
// token above stays microphone only. A share is granted by conchd setting the
// permission of the sharer's connection, and that grant is checked here in
// the two places it can be seen: the permission LiveKit reports for the
// connection, and the token LiveKit then sends the connection of its own.

// publishSources is what a connection may publish: the microphone, while it
// holds the room's share the screen and its sound, and while it holds a
// camera claim (ADR-015, issue #1241) the camera, in that order. names are
// the four sources' spellings, in that order.
func publishSources(share, camera bool, names ...string) []any {
	out := []any{names[0]}
	if share {
		out = append(out, names[1], names[2])
	}
	if camera {
		out = append(out, names[3])
	}
	return out
}

// checkSharePermission checks the permission LiveKit's ListParticipants
// reports for a participant against exactly the join grant, plus the two
// screen-share sources while share is true. Every field is compared, so that
// a grant conchd set wider than that (data, metadata, hidden, an empty source
// list, which LiveKit reads as every source) is a failure.
func checkSharePermission(perm map[string]any, share bool) error {
	return checkPublishPermission(perm, share, false)
}

// checkPublishPermission is checkSharePermission with the camera: the join
// grant, the share's two sources while share is true, and the camera while
// camera is true (ADR-015). Nothing else, exactly.
func checkPublishPermission(perm map[string]any, share, camera bool) error {
	return checkPermissionSources(perm, publishSources(share, camera, "MICROPHONE", "SCREEN_SHARE", "SCREEN_SHARE_AUDIO", "CAMERA"))
}

// checkMutedPermission is checkPublishPermission for a person muted by a
// moderator with a camera claim (issue #3607): the camera, and no microphone.
func checkMutedPermission(perm map[string]any) error {
	return checkPermissionSources(perm, []any{"CAMERA"})
}

// checkPermissionSources checks perm against a permission to publish exactly
// sources.
func checkPermissionSources(perm map[string]any, sources []any) error {
	want := map[string]any{
		"can_subscribe":            true,
		"can_publish":              true,
		"can_publish_data":         false,
		"can_publish_sources":      sources,
		"hidden":                   false,
		"recorder":                 false,
		"can_update_metadata":      false,
		"agent":                    false,
		"can_subscribe_metrics":    false,
		"can_manage_agent_session": false,
		// Reported since LiveKit 1.14.0 (1.13.7 has no such field): the
		// classes of sensitive data it may be sent. None.
		"can_receive_sensitive_data": []any{},
	}
	if !reflect.DeepEqual(perm, want) {
		return fmt.Errorf("permission is %v, want exactly %v", perm, want)
	}
	return nil
}

// checkLiveKitToken checks a token LiveKit sent a connected participant after
// conchd changed its permission: signed with the API secret this run chose,
// for sub, and granting exactly the join grant for the one room plus the two
// screen-share sources while share is true. LiveKit spells out three more
// permissions as false once a permission has been set (measured on 1.13.7);
// they are part of the exact grant. The token is never put in an error.
func (h *harness) checkLiveKitToken(token string, lk *livekitSettings, sub, room string, share bool) error {
	return h.checkLiveKitTokenGrant(token, lk, sub, room, share, false)
}

// checkLiveKitTokenGrant is checkLiveKitToken with the camera too (ADR-015):
// the token LiveKit sends after conchd granted or withdrew a camera carries
// exactly the camera's source while camera is true (K4).
func (h *harness) checkLiveKitTokenGrant(token string, lk *livekitSettings, sub, room string, share, camera bool) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("LiveKit's token is not a three-part JWT")
	}
	mac := hmac.New(sha256.New, []byte(lk.secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal([]byte(base64.RawURLEncoding.EncodeToString(mac.Sum(nil))), []byte(parts[2])) {
		return errors.New("LiveKit's token is not signed with the configured API secret")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("LiveKit's token payload is not base64url")
	}
	var c struct {
		Sub   string         `json:"sub"`
		Video map[string]any `json:"video"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return errors.New("LiveKit's token payload is not JSON")
	}
	if c.Sub != sub {
		return fmt.Errorf("LiveKit's token is for %q, want %q", c.Sub, sub)
	}
	want := map[string]any{
		"roomJoin":              true,
		"room":                  room,
		"canSubscribe":          true,
		"canPublish":            true,
		"canPublishData":        false,
		"canPublishSources":     publishSources(share, camera, "microphone", "screen_share", "screen_share_audio", "camera"),
		"canUpdateOwnMetadata":  false,
		"canSubscribeMetrics":   false,
		"canManageAgentSession": false,
	}
	if !reflect.DeepEqual(c.Video, want) {
		var diff []string
		for k, v := range c.Video {
			if k == "room" {
				if v != room {
					diff = append(diff, "room is not the granted room")
				}
				continue
			}
			if w, ok := want[k]; !ok {
				diff = append(diff, fmt.Sprintf("extra grant %s=%v", k, v))
			} else if !reflect.DeepEqual(w, v) {
				diff = append(diff, fmt.Sprintf("%s=%v, want %v", k, v, w))
			}
		}
		for k := range want {
			if _, ok := c.Video[k]; !ok {
				diff = append(diff, "missing grant "+k)
			}
		}
		return fmt.Errorf("LiveKit's token does not grant exactly the join grant with share=%v camera=%v: %s", share, camera, strings.Join(diff, "; "))
	}
	return nil
}
