package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// stepCheck is a TOTPCheck that accepts any code as step, as the server's
// would a right one; the store tests need no cryptography.
func stepCheck(step int64) TOTPCheck {
	return func(_ []byte, lastStep int64) (int64, error) {
		if step <= lastStep {
			return 0, ErrSecondFactorWrong
		}
		return step, nil
	}
}

// wrongCheck refuses every code.
func wrongCheck([]byte, int64) (int64, error) { return 0, ErrSecondFactorWrong }

// errUnreadable stands for a secret the server cannot open.
var errUnreadable = errors.New("test: cannot open the secret")

func unreadableCheck([]byte, int64) (int64, error) { return 0, errUnreadable }

// challenge makes w's operator a pending login bound to address key "addr"
// and returns its hash.
func (w *loginWorld) challenge(t *testing.T) string {
	t.Helper()
	pending, err := w.s.CreatePendingLogin(context.Background(), w.issue(t, w.op), "addr", w.now)
	if err != nil {
		t.Fatal(err)
	}
	return HashChallenge(pending.Challenge)
}

func (w *loginWorld) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := w.s.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func (w *loginWorld) attempts(t *testing.T, hash string) (int, bool) {
	t.Helper()
	var (
		n     int
		spent bool
	)
	if err := w.s.db.QueryRow("SELECT attempts, spent_at IS NOT NULL FROM pending_logins WHERE challenge_hash = ?", hash).Scan(&n, &spent); err != nil {
		t.Fatal(err)
	}
	return n, spent
}

// A right code completes the challenge once: the operator gets a browser
// session with both bounds, the challenge is spent, the step recorded, and
// login and credential_created are audited.
func TestCompleteTOTPLogin(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	hash := w.challenge(t)
	if _, err := w.s.PendingLoginOf(ctx, hash, w.now); err != nil {
		t.Fatalf("PendingLoginOf = %v", err)
	}
	got, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: hash, AddressMatches: true, Check: stepCheck(100)}, w.now)
	if err != nil {
		t.Fatalf("CompleteTOTPLogin = %v", err)
	}
	if got.Principal.ID != w.op.ID || got.Token == "" || got.Credential.Label != OperatorSessionLabel {
		t.Errorf("issued %+v", got)
	}
	if got.Credential.ExpiresAt == nil || !got.Credential.ExpiresAt.Time().Equal(w.now.Truncate(time.Millisecond).Add(12*time.Hour)) {
		t.Errorf("expires_at = %v, want twelve hours on", got.Credential.ExpiresAt)
	}
	if got.Credential.IdleExpiresAt == nil || !got.Credential.IdleExpiresAt.Time().Equal(w.now.Truncate(time.Millisecond).Add(time.Hour)) {
		t.Errorf("idle_expires_at = %v, want an hour on", got.Credential.IdleExpiresAt)
	}
	p, cred, err := w.s.ResolveRequestCredential(ctx, got.Token)
	if err != nil || p.ID != w.op.ID || !cred.Session || !cred.IdleBounded || cred.Scope != schema.CredentialScopeFull {
		t.Errorf("the session resolves as %+v %+v %v", p, cred, err)
	}
	var lastStep int64
	if err := w.s.db.QueryRow("SELECT last_step FROM totp WHERE principal_id = ?", w.op.ID).Scan(&lastStep); err != nil || lastStep != 100 {
		t.Errorf("last_step = %d, %v; want 100", lastStep, err)
	}
	if _, spent := w.attempts(t, hash); !spent {
		t.Error("the challenge was not spent")
	}
	if _, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: hash, AddressMatches: true, Check: stepCheck(101)}, w.now); !errors.Is(err, ErrChallengeInvalid) {
		t.Errorf("a second completion = %v, want ErrChallengeInvalid", err)
	}
	var actions []string
	for _, e := range allAuditEvents(t, w.s) {
		actions = append(actions, e.Action)
	}
	joined := strings.Join(actions, " ")
	if !strings.HasSuffix(joined, AuditLogin+" credential_created") {
		t.Errorf("audit ends %q, want login credential_created", joined)
	}
}

// recentAuthOf reads credentialID's stored recent-auth proof, nil when
// there is none.
func (w *loginWorld) recentAuthOf(t *testing.T, credentialID int64) *time.Time {
	t.Helper()
	var until sql.NullInt64
	if err := w.s.db.QueryRow("SELECT recent_auth_until FROM credentials WHERE id = ?", credentialID).Scan(&until); err != nil {
		t.Fatal(err)
	}
	return millisPtr(until)
}

// A sign-in with password and code is the recent proof (design §5.3, issue
// #1033): the session it issues holds it from the code's acceptance for
// schema.RecentAuthLifetimeSeconds, and no other credential of the operator
// gets it, an older session or a script credential.
func TestCompleteTOTPLoginIsTheRecentProof(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	older, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(10)}, w.now)
	if err != nil {
		t.Fatal(err)
	}
	script, _, err := w.s.CreateCredential(ctx, "system", w.op.ID, "cli", nil)
	if err != nil {
		t.Fatal(err)
	}
	lifetime := schema.RecentAuthLifetimeSeconds * time.Second
	// The next sign-in comes after the older session's own proof ran out.
	w.now = w.now.Add(lifetime + time.Minute)
	signedIn := w.now.Truncate(time.Millisecond)
	session, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(11)}, w.now)
	if err != nil {
		t.Fatal(err)
	}
	if got := w.recentAuthOf(t, session.Credential.ID); got == nil || !got.Equal(signedIn.Add(lifetime)) {
		t.Errorf("the session's proof runs to %v, want %v", got, signedIn.Add(lifetime))
	}
	for _, c := range []struct {
		name string
		id   int64
	}{{"the older session", older.Credential.ID}, {"the script credential", script.ID}} {
		if ok, err := w.s.RecentAuthStands(ctx, c.id, signedIn); err != nil || ok {
			t.Errorf("%s holds the sign-in's proof (%v)", c.name, err)
		}
	}
	if got := w.recentAuthOf(t, script.ID); got != nil {
		t.Errorf("the script credential has a proof to %v", got)
	}
	tests := []struct {
		name  string
		after time.Duration
		want  bool
	}{
		{"at the sign-in", 0, true},
		{"a minute on", time.Minute, true},
		{"a second before the end", lifetime - time.Second, true},
		{"at the end", lifetime, false},
		{"a second after the end", lifetime + time.Second, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if ok, err := w.s.RecentAuthStands(ctx, session.Credential.ID, signedIn.Add(tt.after)); err != nil || ok != tt.want {
				t.Errorf("RecentAuthStands at +%v = %v, %v; want %v", tt.after, ok, err, tt.want)
			}
		})
	}
	// The sign-in is audited as a sign-in, not as a re-authentication.
	for _, e := range allAuditEvents(t, w.s) {
		if e.Action == AuditReauth {
			t.Errorf("a sign-in audited %s", AuditReauth)
		}
	}
}

// Only the sign-in with both factors is the proof: an operator's
// password-only sign-in and a member's password sign-in make none (issue
// #1033 keeps them out of scope).
func TestPasswordSignInsMakeNoProof(t *testing.T) {
	tests := []struct {
		name   string
		signIn func(t *testing.T, w *modeWorld) (IssuedLogin, error)
	}{
		{"a password-only operator", func(t *testing.T, w *modeWorld) (IssuedLogin, error) {
			w.start(t, setting{ModeTemporary, true})
			return w.s.IssuePasswordOnlyOperatorSession(context.Background(), w.issue(t, w.olga), w.now)
		}},
		{"a member", func(t *testing.T, w *modeWorld) (IssuedLogin, error) {
			return w.s.IssueLoginCredential(context.Background(), w.issue(t, w.member), w.now)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newModeWorld(t)
			issued, err := tt.signIn(t, w)
			if err != nil {
				t.Fatalf("sign-in = %v", err)
			}
			if got := w.recentAuthOf(t, issued.Credential.ID); got != nil {
				t.Errorf("the sign-in made a proof to %v", got)
			}
		})
	}
}

// Every change that cleared a re-authentication's proof clears a sign-in's
// (issue #1033): a password change, a second factor removed by recovery,
// signing out everywhere, and the end of password-only.
func TestSignInProofCleared(t *testing.T) {
	tests := []struct {
		name  string
		clear func(t *testing.T, w *loginWorld, session IssuedLogin)
	}{
		{"a password change", func(t *testing.T, w *loginWorld, session IssuedLogin) {
			issue := w.issue(t, w.op)
			res, err := w.s.ChangePassword(context.Background(), "system", PasswordChange{PrincipalID: w.op.ID, CredentialID: session.Credential.ID,
				AuthGeneration: issue.AuthGeneration, Record: issue.Record, NewRecord: testRecord("new"), SecondFactor: stepCheck(11)}, w.now)
			if err != nil {
				t.Fatalf("ChangePassword = %v", err)
			}
			// The rotated session carries no proof either.
			if got := w.recentAuthOf(t, res.Credential.ID); got != nil {
				t.Errorf("the rotated session has a proof to %v", got)
			}
		}},
		{"a second factor change by recovery", func(t *testing.T, w *loginWorld, _ IssuedLogin) {
			if _, err := w.s.RecoverOperator(context.Background(), w.op.ID, w.now); err != nil {
				t.Fatalf("RecoverOperator = %v", err)
			}
		}},
		{"signing out everywhere", func(t *testing.T, w *loginWorld, _ IssuedLogin) {
			if _, err := w.s.RevokeAllCredentials(context.Background(), principalActor(w.op.ID), w.op.ID); err != nil {
				t.Fatalf("RevokeAllCredentials = %v", err)
			}
		}},
		{"the end of password-only", func(t *testing.T, w *loginWorld, _ IssuedLogin) {
			ctx := context.Background()
			if _, err := w.s.StartMode(ctx, ModeTemporary, true, w.now); err != nil {
				t.Fatal(err)
			}
			if res, err := w.s.StartMode(ctx, ModeNormal, false, w.now); err != nil || !res.Ended {
				t.Fatalf("StartMode = %+v, %v", res, err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			w := newLoginWorld(t)
			session, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(10)}, w.now)
			if err != nil {
				t.Fatal(err)
			}
			if w.recentAuthOf(t, session.Credential.ID) == nil {
				t.Fatal("the sign-in made no proof")
			}
			tt.clear(t, w, session)
			if got := w.recentAuthOf(t, session.Credential.ID); got != nil {
				t.Errorf("the proof survived, to %v", got)
			}
			if ok, _ := w.s.RecentAuthStands(ctx, session.Credential.ID, w.now); ok {
				t.Error("the proof stands")
			}
		})
	}
}

// Every way a completion can fail, and what it leaves behind: a wrong code
// or address is an attempt, counted and committed; a change to the operator
// is stale and writes nothing; a check that cannot run counts nothing.
func TestCompleteTOTPLoginRefusals(t *testing.T) {
	tests := []struct {
		name     string
		between  func(t *testing.T, w *loginWorld)
		address  bool
		check    TOTPCheck
		want     error
		attempts int
	}{
		{"a wrong code", func(*testing.T, *loginWorld) {}, true, wrongCheck, ErrSecondFactorWrong, 1},
		{"another address", func(*testing.T, *loginWorld) {}, false, stepCheck(100), ErrSecondFactorWrong, 1},
		{"a replayed step", func(t *testing.T, w *loginWorld) {
			w.exec(t, "UPDATE totp SET last_step = 100 WHERE principal_id = ?", w.op.ID)
		}, true, stepCheck(100), ErrSecondFactorWrong, 1},
		{"the secret cannot be opened", func(*testing.T, *loginWorld) {}, true, unreadableCheck, errUnreadable, 0},
		{"the operator was disabled", func(t *testing.T, w *loginWorld) {
			w.exec(t, "UPDATE principals SET disabled_at = 1 WHERE id = ?", w.op.ID)
		}, true, stepCheck(100), ErrLoginStale, 0},
		{"the operator is a member now", func(t *testing.T, w *loginWorld) {
			w.exec(t, "UPDATE principals SET role = 'member', owner = 0 WHERE id = ?", w.op.ID)
		}, true, stepCheck(100), ErrLoginStale, 0},
		{"the second factor was removed", func(t *testing.T, w *loginWorld) {
			w.exec(t, "DELETE FROM totp WHERE principal_id = ?", w.op.ID)
		}, true, stepCheck(100), ErrLoginStale, 0},
		{"the generation moved", func(t *testing.T, w *loginWorld) {
			w.exec(t, "UPDATE principals SET auth_generation = auth_generation + 1 WHERE id = ?", w.op.ID)
		}, true, stepCheck(100), ErrLoginStale, 0},
		{"the challenge expired", func(t *testing.T, w *loginWorld) {
			w.exec(t, "UPDATE pending_logins SET expires_at = ?", w.now.UnixMilli())
		}, true, stepCheck(100), ErrChallengeInvalid, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newLoginWorld(t)
			hash := w.challenge(t)
			tt.between(t, w)
			before := w.credentials(t)
			_, err := w.s.CompleteTOTPLogin(context.Background(), TOTPLogin{ChallengeHash: hash, AddressMatches: tt.address, Check: tt.check}, w.now)
			if !errors.Is(err, tt.want) {
				t.Fatalf("CompleteTOTPLogin = %v, want %v", err, tt.want)
			}
			if w.credentials(t) != before {
				t.Error("a refused completion issued a credential")
			}
			if n, _ := w.attempts(t, hash); n != tt.attempts {
				t.Errorf("attempts = %d, want %d", n, tt.attempts)
			}
		})
	}
}

// A challenge takes schema.MaxTOTPAttemptsPerChallenge wrong codes and is
// spent at the last: a right code after that is refused.
func TestCompleteTOTPLoginAttemptBound(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	hash := w.challenge(t)
	for i := 1; i <= schema.MaxTOTPAttemptsPerChallenge; i++ {
		if _, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: hash, AddressMatches: true, Check: wrongCheck}, w.now); !errors.Is(err, ErrSecondFactorWrong) {
			t.Fatalf("attempt %d = %v", i, err)
		}
		n, spent := w.attempts(t, hash)
		if n != i || spent != (i == schema.MaxTOTPAttemptsPerChallenge) {
			t.Fatalf("after %d: attempts %d spent %v", i, n, spent)
		}
	}
	if _, err := w.s.PendingLoginOf(ctx, hash, w.now); !errors.Is(err, ErrChallengeInvalid) {
		t.Errorf("PendingLoginOf a spent challenge = %v", err)
	}
	if _, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: hash, AddressMatches: true, Check: stepCheck(100)}, w.now); !errors.Is(err, ErrChallengeInvalid) {
		t.Errorf("a right code after the last attempt = %v, want ErrChallengeInvalid", err)
	}
}

// One code, used at a sign-in and a re-authentication at once, passes
// once: the step is taken in the transaction that checks it (design §5.3).
func TestTOTPStepConsumedOnceAcrossLoginAndReauth(t *testing.T) {
	for round := range 20 {
		ctx := context.Background()
		w := newLoginWorld(t)
		session, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(10)}, w.now)
		if err != nil {
			t.Fatal(err)
		}
		hash := w.challenge(t)
		var (
			wg   sync.WaitGroup
			errs [2]error
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, errs[0] = w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: hash, AddressMatches: true, Check: stepCheck(11)}, w.now)
		}()
		go func() {
			defer wg.Done()
			_, errs[1] = w.s.RecordOperatorRecentAuth(ctx, w.issue(t, w.op), session.Credential.ID, stepCheck(11), w.now)
		}()
		wg.Wait()
		ok := 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case !errors.Is(err, ErrSecondFactorWrong):
				t.Fatalf("round %d: unexpected %v", round, err)
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d of the two uses of one step passed (%v), want exactly 1", round, ok, errs)
		}
	}
}

// An operator's proof needs the code; a wrong one writes nothing.
func TestRecordOperatorRecentAuth(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	session, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(10)}, w.now)
	if err != nil {
		t.Fatal(err)
	}
	// The sign-in's own proof (issue #1033) has run out.
	w.now = w.now.Add(schema.RecentAuthLifetimeSeconds * time.Second)
	if _, err := w.s.RecordOperatorRecentAuth(ctx, w.issue(t, w.op), session.Credential.ID, nil, w.now); !errors.Is(err, ErrSecondFactorRequired) {
		t.Errorf("no check = %v, want ErrSecondFactorRequired", err)
	}
	if _, err := w.s.RecordOperatorRecentAuth(ctx, w.issue(t, w.op), session.Credential.ID, wrongCheck, w.now); !errors.Is(err, ErrSecondFactorWrong) {
		t.Errorf("a wrong code = %v, want ErrSecondFactorWrong", err)
	}
	if ok, _ := w.s.RecentAuthStands(ctx, session.Credential.ID, w.now); ok {
		t.Error("a refused proof stands")
	}
	if _, err := w.s.RecordOperatorRecentAuth(ctx, w.issue(t, w.op), session.Credential.ID, stepCheck(11), w.now); err != nil {
		t.Fatalf("a right code = %v", err)
	}
	if ok, _ := w.s.RecentAuthStands(ctx, session.Credential.ID, w.now); !ok {
		t.Error("the proof does not stand")
	}
	// A script credential of the operator gets none (the S15 boundary).
	script, _, err := w.s.CreateCredential(ctx, "system", w.op.ID, "cli", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.RecordOperatorRecentAuth(ctx, w.issue(t, w.op), script.ID, stepCheck(12), w.now); !errors.Is(err, ErrNotASession) {
		t.Errorf("a script credential = %v, want ErrNotASession", err)
	}
}

// An operator's change takes the code in the writing transaction, and the
// rotated session keeps its absolute expiry and its idle bound.
func TestChangePasswordOperator(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	session, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(10)}, w.now)
	if err != nil {
		t.Fatal(err)
	}
	issue := w.issue(t, w.op)
	in := PasswordChange{PrincipalID: w.op.ID, CredentialID: session.Credential.ID, AuthGeneration: issue.AuthGeneration,
		Record: issue.Record, NewRecord: testRecord("new")}
	in.SecondFactor = wrongCheck
	if _, err := w.s.ChangePassword(ctx, "system", in, w.now); !errors.Is(err, ErrSecondFactorWrong) {
		t.Fatalf("a wrong code = %v", err)
	}
	in.SecondFactor = stepCheck(11)
	later := w.now.Add(time.Minute)
	res, err := w.s.ChangePassword(ctx, "system", in, later)
	if err != nil {
		t.Fatalf("ChangePassword = %v", err)
	}
	if res.Credential.ExpiresAt == nil || !res.Credential.ExpiresAt.Time().Equal(session.Credential.ExpiresAt.Time()) {
		t.Errorf("rotated expiry %v, want the session's %v", res.Credential.ExpiresAt, session.Credential.ExpiresAt)
	}
	if res.Credential.IdleExpiresAt == nil || !res.Credential.IdleExpiresAt.Time().Equal(later.Truncate(time.Millisecond).Add(time.Hour)) {
		t.Errorf("rotated idle bound %v, want an hour from the change", res.Credential.IdleExpiresAt)
	}
	if _, cred, err := w.s.ResolveRequestCredential(ctx, res.Token); err != nil || !cred.IdleBounded {
		t.Errorf("the rotated session resolves as %+v, %v", cred, err)
	}
}

// setupWorld is an operator with a password and no second factor, as one
// made before passwords is once a password is set, and the setup credential
// a setup token answers.
type setupWorld struct {
	*loginWorld
	setup RedeemedSetup
}

func newSetupWorld(t *testing.T, password bool) *setupWorld {
	t.Helper()
	ctx := context.Background()
	w := newLoginWorld(t)
	w.exec(t, "DELETE FROM totp WHERE principal_id = ?", w.op.ID)
	if !password {
		w.exec(t, "DELETE FROM passwords WHERE principal_id = ?", w.op.ID)
	}
	tok, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := w.s.RedeemSetupToken(ctx, HashSetupToken(tok.Token), w.now)
	if err != nil {
		t.Fatal(err)
	}
	return &setupWorld{loginWorld: w, setup: setup}
}

func (w *setupWorld) revoked(t *testing.T, id int64) bool {
	t.Helper()
	var revoked bool
	if err := w.s.db.QueryRow("SELECT revoked_at IS NOT NULL FROM credentials WHERE id = ?", id).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	return revoked
}

// A setup token is spent once for a setup credential of fifteen minutes,
// which only ResolveRequestCredential resolves; a token that is spent,
// expired, replaced or of an old generation redeems nothing.
func TestSetupTokens(t *testing.T) {
	ctx := context.Background()
	w := newSetupWorld(t, true)
	c := w.setup.Credential
	if c.Scope != schema.CredentialScopeSetup || c.Label != SetupCredentialLabel || c.ExpiresAt == nil ||
		!c.ExpiresAt.Time().Equal(w.now.Truncate(time.Millisecond).Add(15*time.Minute)) {
		t.Errorf("setup credential %+v", c)
	}
	if !w.setup.PasswordSet || w.setup.TOTPEnrolled {
		t.Errorf("setup state %+v", w.setup)
	}
	if _, err := w.s.ResolveCredential(ctx, w.setup.Token); !errors.Is(err, ErrCredentialInvalid) {
		t.Errorf("ResolveCredential(setup) = %v, want ErrCredentialInvalid", err)
	}
	if _, cred, err := w.s.ResolveRequestCredential(ctx, w.setup.Token); err != nil || cred.Scope != schema.CredentialScopeSetup || cred.Session {
		t.Errorf("ResolveRequestCredential(setup) = %+v, %v", cred, err)
	}

	tests := []struct {
		name string
		make func(t *testing.T) string
	}{
		{"spent", func(t *testing.T) string {
			tok, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.s.RedeemSetupToken(ctx, HashSetupToken(tok.Token), w.now); err != nil {
				t.Fatal(err)
			}
			return tok.Token
		}},
		{"expired", func(t *testing.T) string {
			tok, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now.Add(-11*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			return tok.Token
		}},
		{"replaced by a newer one", func(t *testing.T) string {
			tok, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now); err != nil {
				t.Fatal(err)
			}
			return tok.Token
		}},
		{"of an old generation", func(t *testing.T) string {
			tok, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.s.BumpAuthGeneration(ctx, "system", w.op.ID, "test", w.now); err != nil {
				t.Fatal(err)
			}
			return tok.Token
		}},
		{"for an operator disabled since", func(t *testing.T) string {
			tok, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now)
			if err != nil {
				t.Fatal(err)
			}
			w.exec(t, "UPDATE principals SET disabled_at = 1 WHERE id = ?", w.op.ID)
			t.Cleanup(func() { w.exec(t, "UPDATE principals SET disabled_at = NULL WHERE id = ?", w.op.ID) })
			return tok.Token
		}},
		{"unknown", func(*testing.T) string { return schema.SetupTokenPrefix + strings.Repeat("A", 43) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tok := tt.make(t)
			before := w.credentials(t)
			if _, err := w.s.RedeemSetupToken(ctx, HashSetupToken(tok), w.now); !errors.Is(err, ErrSetupTokenInvalid) {
				t.Errorf("RedeemSetupToken = %v, want ErrSetupTokenInvalid", err)
			}
			if w.credentials(t) != before {
				t.Error("a refused token issued a credential")
			}
		})
	}
}

// Who may be given a setup token on the host without recovery: an operator
// whose setup is incomplete.
func TestIssueSetupTokenRefusals(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	if _, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now); !errors.Is(err, ErrSetupComplete) {
		t.Errorf("a complete operator = %v, want ErrSetupComplete", err)
	}
	if _, err := w.s.IssueSetupToken(ctx, w.member.ID, w.now); !errors.Is(err, ErrNotAnOperator) {
		t.Errorf("a member = %v, want ErrNotAnOperator", err)
	}
	if _, err := w.s.IssueSetupToken(ctx, 9999, w.now); !errors.Is(err, ErrPrincipalNotFound) {
		t.Errorf("nobody = %v, want ErrPrincipalNotFound", err)
	}
	w.exec(t, "DELETE FROM totp WHERE principal_id = ?", w.op.ID)
	w.exec(t, "UPDATE principals SET disabled_at = 1 WHERE id = ?", w.op.ID)
	if _, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now); !errors.Is(err, ErrPrincipalDisabled) {
		t.Errorf("a disabled operator = %v, want ErrPrincipalDisabled", err)
	}
}

// Enrolment is pending until a code confirms it; a second enrolment replaces
// a pending one; the confirmation records the code's step and, with a
// password set, completes setup by revoking the setup credential.
func TestTOTPEnrollmentAndConfirm(t *testing.T) {
	for _, password := range []bool{true, false} {
		t.Run(map[bool]string{true: "with a password", false: "before the password"}[password], func(t *testing.T) {
			ctx := context.Background()
			w := newSetupWorld(t, password)
			id, cred := w.op.ID, w.setup.Credential.ID
			if _, err := w.s.ConfirmTOTP(ctx, "system", TOTPConfirmation{PrincipalID: id, CredentialID: cred, Check: stepCheck(5)}, w.now); !errors.Is(err, ErrTOTPNotEnrolled) {
				t.Errorf("confirm before enrolling = %v, want ErrTOTPNotEnrolled", err)
			}
			if err := w.s.BeginTOTPEnrollment(ctx, id, cred, []byte("first"), w.now); err != nil {
				t.Fatal(err)
			}
			if err := w.s.BeginTOTPEnrollment(ctx, id, cred, []byte("second"), w.now); err != nil {
				t.Fatal(err)
			}
			var seen []byte
			check := func(sealed []byte, last int64) (int64, error) {
				seen = sealed
				return stepCheck(5)(sealed, last)
			}
			if _, err := w.s.ConfirmTOTP(ctx, "system", TOTPConfirmation{PrincipalID: id, CredentialID: cred, Check: wrongCheck}, w.now); !errors.Is(err, ErrSecondFactorWrong) {
				t.Errorf("a wrong code = %v", err)
			}
			res, err := w.s.ConfirmTOTP(ctx, "system", TOTPConfirmation{PrincipalID: id, CredentialID: cred, Check: check}, w.now)
			if err != nil {
				t.Fatalf("ConfirmTOTP = %v", err)
			}
			if !bytes.Equal(seen, []byte("second")) {
				t.Errorf("the code was checked against %q, want the latest enrolment", seen)
			}
			if (res.SetupEnded != 0) != password || w.revoked(t, cred) != password {
				t.Errorf("setup ended %d, credential revoked %v; want both %v", res.SetupEnded, w.revoked(t, cred), password)
			}
			var lastStep int64
			if err := w.s.db.QueryRow("SELECT last_step FROM totp WHERE principal_id = ?", id).Scan(&lastStep); err != nil || lastStep != 5 {
				t.Errorf("last_step = %d, %v; want 5", lastStep, err)
			}
			if !password {
				if err := w.s.BeginTOTPEnrollment(ctx, id, cred, []byte("third"), w.now); !errors.Is(err, ErrTOTPAlreadyEnrolled) {
					t.Errorf("enrol again = %v, want ErrTOTPAlreadyEnrolled", err)
				}
				// The password, set after, completes the setup.
				up, err := w.s.EnrollPassword(ctx, "system", PasswordEnrollment{PrincipalID: id, CredentialID: cred, Record: testRecord("op")}, w.now)
				if err != nil || up.SetupEnded != cred || !w.revoked(t, cred) {
					t.Errorf("EnrollPassword after the second factor = %+v, %v; want the setup credential ended", up, err)
				}
			}
		})
	}
}

// Only an operator's setup credential enrols (review F7).
func TestTOTPEnrollmentRefusals(t *testing.T) {
	ctx := context.Background()
	w := newSetupWorld(t, true)
	script, _, err := w.s.CreateCredential(ctx, "system", w.op.ID, "cli", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.BeginTOTPEnrollment(ctx, w.op.ID, script.ID, []byte("x"), w.now); !errors.Is(err, ErrSetupOnHost) {
		t.Errorf("a script credential = %v, want ErrSetupOnHost", err)
	}
	member, _, err := w.s.CreateCredential(ctx, "system", w.member.ID, "cli", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.s.BeginTOTPEnrollment(ctx, w.member.ID, member.ID, []byte("x"), w.now); !errors.Is(err, ErrSetupOnHost) {
		t.Errorf("a member = %v, want ErrSetupOnHost", err)
	}
	if err := w.s.BeginTOTPEnrollment(ctx, w.op.ID, w.setup.Credential.ID, []byte("x"), w.now.Add(16*time.Minute)); !errors.Is(err, ErrLoginStale) {
		t.Errorf("an expired setup credential = %v, want ErrLoginStale", err)
	}
}

// Recovery revokes every credential, removes the password and the second
// factor, ends every pending login and moves the generation on, audits it all
// and makes a setup token that works.
func TestRecoverOperator(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	session, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(10)}, w.now)
	if err != nil {
		t.Fatal(err)
	}
	pending := w.challenge(t)
	old, err := w.s.IssueSetupToken(ctx, w.op.ID, w.now)
	if !errors.Is(err, ErrSetupComplete) {
		t.Fatalf("IssueSetupToken = %+v, %v", old, err)
	}
	rec, err := w.s.RecoverOperator(ctx, w.op.ID, w.now)
	if err != nil {
		t.Fatalf("RecoverOperator = %v", err)
	}
	if rec.Revoked < 2 || rec.Setup.Token == "" || !strings.HasPrefix(rec.Setup.Token, schema.SetupTokenPrefix) {
		t.Errorf("recovery %+v", rec)
	}
	if live, _ := w.s.CredentialLive(ctx, session.Credential.ID); live {
		t.Error("the operator's session survived recovery")
	}
	if _, err := w.s.PendingLoginOf(ctx, pending, w.now); !errors.Is(err, ErrChallengeInvalid) {
		t.Errorf("a pending login survived recovery: %v", err)
	}
	if c, _, _ := w.s.LoginCandidate(ctx, "root"); c.TOTPEnrolled || c.Record != "" {
		t.Errorf("after recovery: second factor %v, password %q; want neither", c.TOTPEnrolled, c.Record)
	}
	actions := map[string]bool{}
	for _, e := range allAuditEvents(t, w.s) {
		actions[e.Action] = true
		for _, secret := range []string{rec.Setup.Token, session.Token} {
			if strings.Contains(e.Detail, secret) || strings.Contains(e.Detail, HashSetupToken(secret)) {
				t.Errorf("audit %s holds a secret", e.Action)
			}
		}
	}
	for _, want := range []string{AuditOperatorRecovered, AuditAuthGenerationBumped, AuditSetupTokenIssued, "credential_revoked"} {
		if !actions[want] {
			t.Errorf("no %s row", want)
		}
	}
	if _, err := w.s.RedeemSetupToken(ctx, HashSetupToken(rec.Setup.Token), w.now); err != nil {
		t.Errorf("the recovery's token = %v", err)
	}
	if _, err := w.s.RecoverOperator(ctx, w.member.ID, w.now); !errors.Is(err, ErrNotAnOperator) {
		t.Errorf("recovering a member = %v, want ErrNotAnOperator", err)
	}
	if c, _, _ := w.s.LoginCandidate(ctx, "wren"); c.Record == "" {
		t.Error("a refused recovery took the member's password")
	}
}

// On every server mode, with or without an authenticator before, the old
// password earns nothing after a recovery (issue #3175), whether it is
// verified afresh or was verified just before; recovering again is safe, and
// the last token sets a password that signs in.
func TestRecoverOperatorEndsThePassword(t *testing.T) {
	for _, mode := range []struct {
		name string
		setting
	}{
		{"required", setting{ModeNormal, false}},
		{"optional", setting{ModeNormal, true}},
		{"temporary", setting{ModeTemporary, true}},
	} {
		for _, enrolled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, enrolled %t", mode.name, enrolled), func(t *testing.T) {
				ctx := context.Background()
				w := newLoginWorld(t)
				if !enrolled {
					w.exec(t, "DELETE FROM totp WHERE principal_id = ?", w.op.ID)
				}
				if _, err := w.s.StartMode(ctx, mode.mode, mode.passwordOnly, w.now); err != nil {
					t.Fatal(err)
				}
				verified := w.issue(t, w.op)
				// earns asks for everything a password sign-in can earn.
				earns := func(in LoginIssue) string {
					if _, err := w.s.IssuePasswordOnlyOperatorSession(ctx, in, w.now); !errors.Is(err, ErrLoginStale) {
						return fmt.Sprintf("a session: %v", err)
					}
					if _, err := w.s.CreatePendingLogin(ctx, in, "addr", w.now); !errors.Is(err, ErrLoginStale) {
						return fmt.Sprintf("a challenge: %v", err)
					}
					return ""
				}
				first, err := w.s.RecoverOperator(ctx, w.op.ID, w.now)
				if err != nil {
					t.Fatal(err)
				}
				again, err := w.s.RecoverOperator(ctx, w.op.ID, w.now)
				if err != nil {
					t.Fatalf("recovering again = %v", err)
				}
				if !first.PasswordRemoved || again.PasswordRemoved {
					t.Errorf("password removed %v, then %v; want true, then false", first.PasswordRemoved, again.PasswordRemoved)
				}
				if got := earns(verified); got != "" {
					t.Errorf("a password verified before the recovery earned %s", got)
				}
				// The record as it was, under the present generation: only the
				// missing password can refuse it.
				fresh := w.issue(t, w.op)
				if fresh.Record != "" {
					t.Errorf("the operator still has the record %q", fresh.Record)
				}
				fresh.Record = verified.Record
				if got := earns(fresh); got != "" {
					t.Errorf("the old password after the recovery earned %s", got)
				}

				if _, err := w.s.RedeemSetupToken(ctx, HashSetupToken(first.Setup.Token), w.now); !errors.Is(err, ErrSetupTokenInvalid) {
					t.Errorf("the first recovery's token = %v, want ErrSetupTokenInvalid", err)
				}
				setup, err := w.s.RedeemSetupToken(ctx, HashSetupToken(again.Setup.Token), w.now)
				if err != nil || setup.PasswordSet || setup.TOTPEnrolled {
					t.Fatalf("redeem = %+v, %v", setup, err)
				}
				if _, err := w.s.EnrollPassword(ctx, "system", PasswordEnrollment{PrincipalID: w.op.ID, CredentialID: setup.Credential.ID,
					Record: testRecord("new")}, w.now); err != nil {
					t.Fatal(err)
				}
				if !mode.passwordOnly {
					enrollTOTP(t, w.s, w.op.ID)
					w.challenge(t)
					return
				}
				if _, err := w.s.IssuePasswordOnlyOperatorSession(ctx, w.issue(t, w.op), w.now); err != nil {
					t.Errorf("sign-in with the new password = %v", err)
				}
			})
		}
	}
}

// A sign-in that races a recovery made on the host, through a second handle
// on the database as the command has: it is refused, or it came first and its
// credential is dead.
func TestRecoverOperatorRacesSignIn(t *testing.T) {
	ctx := context.Background()
	path := newTestDBPath(t)
	s, host := openTestStoreAt(t, path), openTestStoreAt(t, path)
	op, _, _, err := s.BootstrapOperator(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := s.StartMode(ctx, ModeNormal, true, now); err != nil {
		t.Fatal(err)
	}
	w := &loginWorld{s: s, op: op, now: now}
	const rounds, signIns = 8, 4
	refused := 0
	for round := range rounds {
		if _, err := s.SetPassword(ctx, "system", op.ID, testRecord(fmt.Sprint(round)), "test", now); err != nil {
			t.Fatal(err)
		}
		in := w.issue(t, op)
		start := make(chan struct{})
		var wg sync.WaitGroup
		logins, errs := make([]IssuedLogin, signIns), make([]error, signIns)
		for i := range signIns {
			wg.Go(func() {
				<-start
				logins[i], errs[i] = s.IssuePasswordOnlyOperatorSession(ctx, in, now)
			})
		}
		var recoverErr error
		wg.Go(func() {
			<-start
			_, recoverErr = host.RecoverOperator(ctx, op.ID, now)
		})
		close(start)
		wg.Wait()
		if recoverErr != nil {
			t.Fatal(recoverErr)
		}
		for i, err := range errs {
			switch {
			case errors.Is(err, ErrLoginStale):
				refused++
			case err != nil:
				t.Errorf("round %d: a racing sign-in = %v", round, err)
			default:
				if live, err := s.CredentialLive(ctx, logins[i].Credential.ID); err != nil || live {
					t.Errorf("round %d: a sign-in that came first outlived the recovery (live %v, %v)", round, live, err)
				}
			}
		}
	}
	t.Logf("%d of %d sign-ins refused, the rest revoked", refused, rounds*signIns)
}

// What a password set through a setup credential ends. A first one ends the
// operator's other setup credentials, so a token somebody else redeemed
// cannot replace it, and keeps the script credentials, whatever moved the
// generation on before. One that finishes a recovery, or replaces a password,
// ends every other credential, one another administrator made meanwhile
// included.
func TestSetupPasswordEnds(t *testing.T) {
	ctx := context.Background()
	recover := func(w *loginWorld, id int64) error {
		_, err := w.s.RecoverOperator(ctx, id, w.now)
		return err
	}
	for _, tt := range []struct {
		name   string
		before func(w *loginWorld, id int64) error
		// keeps says the script credential made after before stays.
		keeps bool
		// cause is the generation's move, "" when it does not move.
		cause string
	}{
		{"after a bootstrap", func(*loginWorld, int64) error { return nil }, true, ""},
		{"after a restore", func(w *loginWorld, _ int64) error {
			_, err := w.s.InvalidateRestored(ctx, w.now)
			return err
		}, true, ""},
		{"after a revoke-all", func(w *loginWorld, id int64) error {
			_, err := w.s.RevokeAllCredentials(ctx, "system", id)
			return err
		}, true, ""},
		{"after a disable", func(w *loginWorld, id int64) error {
			if _, err := w.s.DisablePrincipal(ctx, "system", id); err != nil {
				return err
			}
			_, err := w.s.EnablePrincipal(ctx, "system", id)
			return err
		}, true, ""},
		{"after another operator's recovery", func(w *loginWorld, id int64) error {
			if _, err := w.s.RevokeAllCredentials(ctx, "system", id); err != nil {
				return err
			}
			return recover(w, w.op.ID)
		}, true, ""},
		{"after a recovery", recover, false, "recovery_finished"},
		{"after a recovery and a revoke-all", func(w *loginWorld, id int64) error {
			if err := recover(w, id); err != nil {
				return err
			}
			_, err := w.s.RevokeAllCredentials(ctx, "system", id)
			return err
		}, false, "recovery_finished"},
		{"with a password again since a recovery", func(w *loginWorld, id int64) error {
			if err := recover(w, id); err != nil {
				return err
			}
			_, err := w.s.SetPassword(ctx, "system", id, testRecord("since"), "test", w.now)
			return err
		}, false, "password_replaced"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newLoginWorld(t)
			if _, err := w.s.StartMode(ctx, ModeNormal, true, w.now); err != nil {
				t.Fatal(err)
			}
			// An operator with no password, as bootstrap-operator makes one.
			ops, err := w.s.CreatePrincipal(ctx, PrincipalHuman, "ops")
			if err != nil {
				t.Fatal(err)
			}
			w.exec(t, "UPDATE principals SET role = 'operator' WHERE id = ?", ops.ID)
			if err := tt.before(w, ops.ID); err != nil {
				t.Fatal(err)
			}
			script, _, err := w.s.CreateCredential(ctx, principalActor(w.op.ID), ops.ID, "cron", nil)
			if err != nil {
				t.Fatal(err)
			}
			redeem := func() int64 {
				t.Helper()
				tok, err := w.s.IssueSetupToken(ctx, ops.ID, w.now)
				if err != nil {
					t.Fatal(err)
				}
				got, err := w.s.RedeemSetupToken(ctx, HashSetupToken(tok.Token), w.now)
				if err != nil {
					t.Fatal(err)
				}
				return got.Credential.ID
			}
			stranger, own := redeem(), redeem()
			bumps := func() (causes []string) {
				for _, e := range allAuditEvents(t, w.s) {
					if e.Action == AuditAuthGenerationBumped && e.Subject == principalActor(ops.ID) {
						causes = append(causes, strings.TrimPrefix(strings.Fields(e.Detail)[0], "cause="))
					}
				}
				return causes
			}
			had := len(bumps())
			res, err := w.s.EnrollPassword(ctx, "system", PasswordEnrollment{PrincipalID: ops.ID, CredentialID: own, Record: testRecord("mine")}, w.now)
			if err != nil {
				t.Fatal(err)
			}
			if res.Bumped != (tt.cause != "") || res.SetupRestricted != own {
				t.Errorf("the password did %+v, want a generation moved %v", res, tt.cause != "")
			}
			if moved := strings.Join(bumps()[had:], ","); moved != tt.cause {
				t.Errorf("the generation moved for %q, want %q", moved, tt.cause)
			}
			if live, err := w.s.CredentialLive(ctx, script.ID); err != nil || live != tt.keeps {
				t.Errorf("the script credential: live %v, %v; want %v", live, err, tt.keeps)
			}
			if _, err := w.s.EnrollPassword(ctx, "system", PasswordEnrollment{PrincipalID: ops.ID, CredentialID: stranger, Record: testRecord("theirs")}, w.now); !errors.Is(err, ErrLoginStale) {
				t.Errorf("the other setup credential replaced the password: %v", err)
			}
			if got := w.issue(t, ops).Record; got != testRecord("mine") {
				t.Errorf("the password is %q, want the one set first", got)
			}
		})
	}
}

// Only RecoverOperator deletes a password, once: recoveryUnfinishedTx takes
// an operator who was recovered and has none for one whose setup is not
// finished. Anything else that deletes a password must give that function
// another way to tell.
func TestOnlyRecoveryDeletesAPassword(t *testing.T) {
	deletes := regexp.MustCompile(`(?i)(DELETE\s+FROM|DROP\s+TABLE(\s+IF\s+EXISTS)?|REPLACE\s+INTO)\s+["\x60]?passwords\b`)
	var found []string
	for _, dir := range []string{"../../../internal", "../../../cmd"} {
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path) // #nosec G304 G122 -- this repository's own source files
			if err != nil {
				return err
			}
			for _, at := range deletes.FindAllIndex(src, -1) {
				fn := "no function"
				for _, m := range regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?(\w+)`).FindAllSubmatch(src[:at[0]], -1) {
					fn = string(m[1])
				}
				found = append(found, filepath.Base(path)+" "+fn)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"operator_auth.go RecoverOperator"}; !slices.Equal(found, want) {
		t.Errorf("passwords are deleted in %q, want only %q: see recoveryUnfinishedTx", found, want)
	}
}

// The first operator made with a setup token has no credential at all
// until setup is done.
func TestBootstrapOperatorSetup(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	res, err := s.BootstrapOperatorWith(ctx, "root", BootstrapOptions{Setup: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Token != "" || res.Credential.ID != 0 || res.SetupToken.Token == "" || res.SetupToken.PrincipalID != res.Principal.ID {
		t.Errorf("bootstrap %+v", res)
	}
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM credentials").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d credentials, %v; want none", n, err)
	}
	got, err := s.RedeemSetupToken(ctx, HashSetupToken(res.SetupToken.Token), time.Now())
	if err != nil || got.PasswordSet || got.TOTPEnrolled {
		t.Errorf("redeem = %+v, %v", got, err)
	}
}

// The sweep deletes spent and expired challenges and keeps live ones.
func TestSweepPendingLogins(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	live, spent, expired := w.challenge(t), w.challenge(t), w.challenge(t)
	w.exec(t, "UPDATE pending_logins SET spent_at = 1 WHERE challenge_hash = ?", spent)
	w.exec(t, "UPDATE pending_logins SET expires_at = ? WHERE challenge_hash = ?", w.now.UnixMilli(), expired)
	n, err := w.s.SweepPendingLogins(ctx, w.now)
	if err != nil || n != 2 {
		t.Fatalf("SweepPendingLogins = %d, %v; want 2", n, err)
	}
	if _, err := w.s.PendingLoginOf(ctx, live, w.now); err != nil {
		t.Errorf("the live challenge was swept: %v", err)
	}
}

// The first password set through a setup credential spends the operator's
// unredeemed setup tokens, on every mode, after a bootstrap as after a
// recovery: a token printed meanwhile must not replace the password just set
// (security review of issue #3175).
func TestFirstSetupPasswordSpendsOtherTokens(t *testing.T) {
	for _, mode := range []struct {
		name string
		setting
	}{
		{"required", setting{ModeNormal, false}},
		{"optional", setting{ModeNormal, true}},
		{"temporary", setting{ModeTemporary, true}},
	} {
		for _, recovered := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, recovered %t", mode.name, recovered), func(t *testing.T) {
				ctx := context.Background()
				s, now := openTestStore(t), time.Now()
				if _, err := s.StartMode(ctx, mode.mode, mode.passwordOnly, now); err != nil {
					t.Fatal(err)
				}
				boot, err := s.BootstrapOperatorWith(ctx, "root", BootstrapOptions{Setup: true})
				if err != nil {
					t.Fatal(err)
				}
				op, first := boot.Principal.ID, boot.SetupToken
				if recovered {
					rec, err := s.RecoverOperator(ctx, op, now)
					if err != nil {
						t.Fatal(err)
					}
					first = rec.Setup
				}
				setup, err := s.RedeemSetupToken(ctx, HashSetupToken(first.Token), now)
				if err != nil {
					t.Fatal(err)
				}
				unused, err := s.IssueSetupToken(ctx, op, now)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.EnrollPassword(ctx, "system", PasswordEnrollment{PrincipalID: op, CredentialID: setup.Credential.ID,
					Record: testRecord("mine")}, now); err != nil {
					t.Fatal(err)
				}
				if _, err := s.RedeemSetupToken(ctx, HashSetupToken(unused.Token), now); !errors.Is(err, ErrSetupTokenInvalid) {
					t.Errorf("a token left from before the password = %v, want ErrSetupTokenInvalid", err)
				}
				// One made afterwards, to add the authenticator, works.
				later, err := s.IssueSetupToken(ctx, op, now)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.RedeemSetupToken(ctx, HashSetupToken(later.Token), now); err != nil {
					t.Errorf("a token made after the password = %v", err)
				}
			})
		}
	}
}
