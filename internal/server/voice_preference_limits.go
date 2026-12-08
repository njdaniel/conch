package server

import (
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Limits of the voice preferences routes (issue #2630).
//
// They are the notification routes' limiter over again
// (notification_limits.go), with buckets of their own: a token bucket per
// key, in memory only, and a refusal that is 429 rate_limited with
// Retry-After, answered before the store is touched. A restart refills every
// bucket, so the worst case is one extra burst.
//
//   - Writes (PUT): one bucket per principal, burst 60, refilling 60 per 10
//     minutes. Each Mute, Unmute or volume change is one PUT of the whole
//     document, so a person working through a noisy room never meets it; a
//     client that sent one on every step of a slider would, and should send
//     when the slider is let go.
//
//   - Reads (GET): one bucket per credential, burst 30, refilling 30 per
//     minute. A client reads once on sign-in, and the CLI once before each
//     change.
//
// The buckets are their own so that muting a room does not spend a person's
// notification or block writes, and those do not spend these. They are keyed
// by id (principal, credential), never by token or address.
const (
	voicePreferenceWriteBurst  = 60
	voicePreferenceWriteWindow = 10 * time.Minute
	voicePreferenceReadBurst   = 30
	voicePreferenceReadWindow  = time.Minute
)

func defaultVoicePreferenceWriteLimit() inviteLimit {
	return inviteLimit{"voice_preference_writes", voicePreferenceWriteBurst, voicePreferenceWriteWindow}
}

func defaultVoicePreferenceReadLimit() inviteLimit {
	return inviteLimit{"voice_preference_reads", voicePreferenceReadBurst, voicePreferenceReadWindow}
}

// voicePreferenceLimiter holds the write buckets by principal and the read
// buckets by credential.
type voicePreferenceLimiter struct {
	mu            sync.Mutex
	writeLimit    inviteLimit
	readLimit     inviteLimit
	writes, reads bucketSet
}

func newVoicePreferenceLimiter(write, read inviteLimit) *voicePreferenceLimiter {
	return &voicePreferenceLimiter{writeLimit: write, readLimit: read}
}

// takeWrite spends one write of principalID. The table is bounded by
// bucketSet: past its size new keys share the overflow bucket.
func (l *voicePreferenceLimiter) takeWrite(principalID int64, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.writes.bucket(l.writeLimit, strconv.FormatInt(principalID, 10), inviteOverflowKey, now).take(l.writeLimit, now)
}

// takeRead spends one read of credentialID.
func (l *voicePreferenceLimiter) takeRead(credentialID int64, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads.bucket(l.readLimit, strconv.FormatInt(credentialID, 10), inviteOverflowKey, now).take(l.readLimit, now)
}

// setVoicePreferenceLimits replaces the limits and forgets every bucket. For
// tests, before the server serves.
func (s *Server) setVoicePreferenceLimits(write, read inviteLimit) {
	s.voicePreferenceLimits = newVoicePreferenceLimiter(write, read)
}

// takeVoicePreferenceWriteToken spends one write of principalID; when there
// is none it answers 429 and reports false.
func (s *Server) takeVoicePreferenceWriteToken(w http.ResponseWriter, principalID int64) bool {
	ok, retry := s.voicePreferenceLimits.takeWrite(principalID, s.now())
	if ok {
		return true
	}
	writeRateLimited(w, &rateLimitedError{retryAfter: retry})
	return false
}

// takeVoicePreferenceReadToken spends one read of credentialID; when there is
// none it answers 429 and reports false.
func (s *Server) takeVoicePreferenceReadToken(w http.ResponseWriter, credentialID int64) bool {
	ok, retry := s.voicePreferenceLimits.takeRead(credentialID, s.now())
	if ok {
		return true
	}
	writeRateLimited(w, &rateLimitedError{retryAfter: retry})
	return false
}
