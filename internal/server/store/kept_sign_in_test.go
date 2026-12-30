package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

func (w *loginWorld) keptSignIn(t *testing.T) IssuedLogin {
	t.Helper()
	return w.keptSignInFrom(t, KeepSignIn{Client: schema.SignInClientDesktop, Device: "Workstation"})
}

func (w *loginWorld) keptSignInFrom(t *testing.T, keep KeepSignIn) IssuedLogin {
	t.Helper()
	in := TOTPLogin{
		ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(100), Keep: keep,
	}
	out, err := w.s.CompleteTOTPLogin(context.Background(), in, w.now)
	if err != nil {
		t.Fatal(err)
	}
	if out.Credential.Kept == nil || !*out.Credential.Kept {
		t.Fatal("completed login did not produce a kept sign-in")
	}
	return out
}

// keptClients are the clients that may keep an operator sign-in, with the
// bounds each must get (ADR-012: the desktop's 30 days hard and 14 idle; its
// phone amendment, decision A: the Android app's 14 and 7).
var keptClients = []struct {
	client     string
	hard, idle time.Duration
}{
	{schema.SignInClientDesktop, 30 * 24 * time.Hour, 14 * 24 * time.Hour},
	{schema.SignInClientAndroid, 14 * 24 * time.Hour, 7 * 24 * time.Hour},
}

// TestKeptOperatorSignInLifetime runs every client's kept sign-in through
// idle expiry, renewal on use, the daily renewal audit and the hard
// deadline. Each use goes through ResolveRequestCredential and each deadline
// is checked by CredentialLive and ResolveCredential, so the bounds are
// enforced on use, from the row, not only at mint.
func TestKeptOperatorSignInLifetime(t *testing.T) {
	const day = 24 * time.Hour
	for _, kc := range keptClients {
		hard, idle := kc.hard, kc.idle
		for _, tt := range []struct {
			name string
			uses []time.Duration
			// recorded is the use the idle deadline counts from after each
			// of uses; nil when that is always the use itself.
			recorded   []time.Duration
			expireAt   time.Duration
			wantAudits int
		}{
			{"unused expires at the idle bound", nil, nil, idle, 0},
			{"even a use under a day renews", []time.Duration{time.Hour}, nil, idle + time.Hour, 0},
			{"last moment before idle expiry renews", []time.Duration{idle - time.Millisecond}, nil, 2*idle - time.Millisecond, 1},
			// The use at day + 1 ms is within a step (keptActivityStep) of the
			// recorded one, so it writes nothing (issue #3638). The one at day
			// is too, but its audit is due.
			{"audit once per day across frequent uses", []time.Duration{day - time.Millisecond, day, day + time.Millisecond, 2 * day},
				[]time.Duration{day - time.Millisecond, day, day, 2 * day}, 2*day + idle, 2},
			{"renewals stop at original hard deadline", []time.Duration{idle - day, hard - 5*day, hard - time.Millisecond}, nil, hard, 2},
		} {
			t.Run(kc.client+"/"+tt.name, func(t *testing.T) {
				ctx := context.Background()
				w := newLoginWorld(t)
				w.now = w.now.Truncate(time.Millisecond)
				created := w.now
				setCredentialClock(t, &w.now)
				out := w.keptSignInFrom(t, KeepSignIn{Client: kc.client, Device: "Workstation"})
				c := out.Credential
				if c.ExpiresAt == nil || !c.ExpiresAt.Time().Equal(created.Add(hard)) ||
					c.IdleExpiresAt == nil || !c.IdleExpiresAt.Time().Equal(created.Add(idle)) {
					t.Fatalf("issued bounds = %+v", c)
				}
				for i, use := range tt.uses {
					recorded := use
					if tt.recorded != nil {
						recorded = tt.recorded[i]
					}
					w.now = created.Add(use)
					p, cred, err := w.s.ResolveRequestCredential(ctx, out.Token)
					if err != nil || p.ID != w.op.ID || !cred.Kept || !cred.Session || !cred.SelfMade || cred.RecentAuthUntil != nil {
						t.Fatalf("resolve at %v = %+v, %v", use, cred, err)
					}
					subj, err := w.s.PasswordSubject(ctx, w.op.ID, c.ID, w.now)
					want := created.Add(min(recorded+idle, hard))
					if err != nil || subj.IdleExpiresAt == nil || !subj.IdleExpiresAt.Equal(want) ||
						subj.ExpiresAt == nil || !subj.ExpiresAt.Equal(created.Add(hard)) {
						t.Errorf("bounds after use at %v = hard %v idle %v (%v), want idle %v and original hard deadline",
							use, subj.ExpiresAt, subj.IdleExpiresAt, err, want)
					}
				}
				w.now = created.Add(tt.expireAt - time.Millisecond)
				if live, err := w.s.CredentialLive(ctx, c.ID); !live || err != nil {
					t.Errorf("credential live one millisecond before deadline = %t, %v", live, err)
				}
				w.now = created.Add(tt.expireAt)
				if live, err := w.s.CredentialLive(ctx, c.ID); live || err != nil {
					t.Errorf("credential live at deadline = %t, %v", live, err)
				}
				for _, lag := range []time.Duration{0, day} {
					w.now = created.Add(tt.expireAt + lag)
					if _, err := w.s.ResolveCredential(ctx, out.Token); !errors.Is(err, ErrCredentialInvalid) {
						t.Errorf("resolve at deadline + %v = %v, want ErrCredentialInvalid", lag, err)
					}
				}
				renewals := 0
				for _, e := range allAuditEvents(t, w.s) {
					if e.Action != "credential_renewed" {
						continue
					}
					renewals++
					if e.Actor != principalActor(w.op.ID) || e.Subject != e.Actor || e.Detail != credentialDetail(c.ID, keptOperatorSignInLabel) {
						t.Errorf("renewal audit = %+v", e)
					}
				}
				if renewals != tt.wantAudits {
					t.Errorf("renewal audits = %d, want %d", renewals, tt.wantAudits)
				}
			})
		}
	}
}

// TestKeptOperatorSignInMint covers what each opt-in mints: the bounds of
// the client that kept it, stored on the row; an opt-in from the pending
// login or the code step, the latter winning; an opt-in that may not keep
// failing closed to the ordinary session; and the credential_created row,
// which names the client and the device for a kept sign-in and nothing more
// for an ordinary one.
func TestKeptOperatorSignInMint(t *testing.T) {
	const (
		hour = time.Hour
		day  = 24 * hour
	)
	for _, tt := range []struct {
		name               string
		pending, code      KeepSignIn
		disable, storedOff bool
		wantClient         string // empty: an ordinary operator session
		wantDevice         string
		wantHard, wantIdle time.Duration
	}{
		{name: "desktop at the code step", code: KeepSignIn{Client: "desktop", Device: "Workstation"},
			wantClient: "desktop", wantDevice: "Workstation", wantHard: 30 * day, wantIdle: 14 * day},
		{name: "android at the code step", code: KeepSignIn{Client: "android", Device: "Pixel 8"},
			wantClient: "android", wantDevice: "Pixel 8", wantHard: 14 * day, wantIdle: 7 * day},
		{name: "android at the password step", pending: KeepSignIn{Client: "android", Device: "Android"},
			wantClient: "android", wantDevice: "Android", wantHard: 14 * day, wantIdle: 7 * day},
		{name: "desktop at the password step", pending: KeepSignIn{Client: "desktop", Device: "Desktop"},
			wantClient: "desktop", wantDevice: "Desktop", wantHard: 30 * day, wantIdle: 14 * day},
		{name: "the code step's device name wins for the same client", pending: KeepSignIn{Client: "android", Device: "Android"}, code: KeepSignIn{Client: "android", Device: "Pixel 8"},
			wantClient: "android", wantDevice: "Pixel 8", wantHard: 14 * day, wantIdle: 7 * day},
		// Two steps naming different keeping clients are not one device's
		// opt-in: the ordinary session, in either order (security review).
		{name: "desktop then android fails closed", pending: KeepSignIn{Client: "desktop", Device: "Workstation"}, code: KeepSignIn{Client: "android", Device: "Pixel 8"},
			wantHard: 12 * hour, wantIdle: hour},
		{name: "android then desktop fails closed", pending: KeepSignIn{Client: "android", Device: "Pixel 8"}, code: KeepSignIn{Client: "desktop", Device: "Workstation"},
			wantHard: 12 * hour, wantIdle: hour},
		{name: "pending desktop and android code step with no device fails closed", pending: KeepSignIn{Client: "desktop", Device: "Workstation"}, code: KeepSignIn{Client: "android"},
			wantHard: 12 * hour, wantIdle: hour},
		{name: "pending desktop and a code step with no opt-in keeps the desktop's", pending: KeepSignIn{Client: "desktop", Device: "Workstation"},
			wantClient: "desktop", wantDevice: "Workstation", wantHard: 30 * day, wantIdle: 14 * day},
		{name: "an unknown client fails closed", code: KeepSignIn{Client: "web", Device: "Browser"}, wantHard: 12 * hour, wantIdle: hour},
		{name: "a client with no device fails closed", code: KeepSignIn{Client: "android"}, wantHard: 12 * hour, wantIdle: hour},
		{name: "no opt-in", wantHard: 12 * hour, wantIdle: hour},
		{name: "android with keeping configured off", code: KeepSignIn{Client: "android", Device: "Pixel 8"}, disable: true, wantHard: 12 * hour, wantIdle: hour},
		{name: "android with the stored policy off", code: KeepSignIn{Client: "android", Device: "Pixel 8"}, storedOff: true, wantHard: 12 * hour, wantIdle: hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			w := newLoginWorld(t)
			w.now = w.now.Truncate(time.Millisecond)
			if tt.storedOff {
				if _, err := w.s.StartModeWithKeepSignIn(ctx, ModeNormal, false, false, w.now); err != nil {
					t.Fatal(err)
				}
			}
			pending, err := w.s.CreatePendingLogin(ctx, w.issue(t, w.op), "addr", w.now, tt.pending)
			if err != nil {
				t.Fatal(err)
			}
			out, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{
				ChallengeHash: HashChallenge(pending.Challenge), AddressMatches: true, Check: stepCheck(100),
				Keep: tt.code, DisableKeepSignIn: tt.disable,
			}, w.now)
			if err != nil {
				t.Fatal(err)
			}
			c := out.Credential
			kept := c.Kept != nil && *c.Kept
			if kept != (tt.wantClient != "") || c.DeviceName != tt.wantDevice {
				t.Errorf("kept = %t, device %q; want kept %t, device %q", kept, c.DeviceName, tt.wantClient != "", tt.wantDevice)
			}
			if c.ExpiresAt == nil || !c.ExpiresAt.Time().Equal(w.now.Add(tt.wantHard)) ||
				c.IdleExpiresAt == nil || !c.IdleExpiresAt.Time().Equal(w.now.Add(tt.wantIdle)) {
				t.Errorf("bounds = %v, %v; want %v hard and %v idle", c.ExpiresAt, c.IdleExpiresAt, tt.wantHard, tt.wantIdle)
			}
			// The bounds live on the row, where every use reads them.
			var expiresAt, idleMs int64
			var storedKept bool
			var storedDevice string
			if err := w.s.db.QueryRow("SELECT expires_at, idle_ms, kept, device_name FROM credentials WHERE id = ?", c.ID).
				Scan(&expiresAt, &idleMs, &storedKept, &storedDevice); err != nil {
				t.Fatal(err)
			}
			if expiresAt != w.now.Add(tt.wantHard).UnixMilli() || idleMs != tt.wantIdle.Milliseconds() ||
				storedKept != kept || storedDevice != tt.wantDevice {
				t.Errorf("stored row = expires %d idle %d kept %t device %q", expiresAt, idleMs, storedKept, storedDevice)
			}
			var created []AuditEvent
			for _, e := range allAuditEvents(t, w.s) {
				if e.Action == "credential_created" && strings.HasPrefix(e.Detail, fmt.Sprintf("credential=%d ", c.ID)) {
					created = append(created, e)
				}
			}
			want := credentialDetail(c.ID, OperatorSessionLabel)
			if kept {
				want = fmt.Sprintf("credential=%d label=%q client=%s device=%q", c.ID, keptOperatorSignInLabel, tt.wantClient, tt.wantDevice)
			}
			if len(created) != 1 || created[0].Detail != want || created[0].Actor != principalActor(w.op.ID) || created[0].Subject != created[0].Actor {
				t.Errorf("credential_created rows = %+v, want one with detail %q", created, want)
			}
			if strings.Contains(created[0].Detail, out.Token) {
				t.Error("the mint audit row carries the token")
			}
		})
	}
}

func TestKeptOperatorSignInStartupPolicy(t *testing.T) {
	for _, tt := range []struct {
		name                          string
		beforeOptional, afterOptional bool
		// viaOptional restarts optional between the mints and the last
		// restart: a kept sign-in is minted only where a code is required
		// (issue #3093).
		viaOptional         bool
		afterKeep, wantLive bool
		wantReason          string
	}{
		{"on to off", false, false, false, false, false, "operator_keep_signin_off"},
		// Q22 (issue #3093): the move to optional ends no kept sign-in.
		{"required to optional", false, true, false, true, true, ""},
		{"optional to required", false, false, true, true, false, "operator_totp_policy_changed"},
		{"unchanged policy", false, false, false, true, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			w := newLoginWorld(t)
			setCredentialClock(t, &w.now)
			if _, err := w.s.StartModeWithKeepSignIn(ctx, ModeNormal, tt.beforeOptional, true, w.now); err != nil {
				t.Fatal(err)
			}
			out := w.keptSignIn(t)
			// The phone's kept sign-in falls under the same setting and
			// policy (ADR-012 phone amendment, item 1).
			phone, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{
				ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(101),
				Keep: KeepSignIn{Client: schema.SignInClientAndroid, Device: "Pixel 8"},
			}, w.now)
			if err != nil || phone.Credential.Kept == nil || !*phone.Credential.Kept {
				t.Fatalf("phone sign-in = %+v, %v; want kept", phone.Credential, err)
			}
			member, err := w.s.IssueLoginCredential(ctx, w.issue(t, w.member), w.now)
			if err != nil {
				t.Fatal(err)
			}
			ordinary, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{
				ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(102),
			}, w.now)
			if err != nil {
				t.Fatal(err)
			}
			if tt.viaOptional {
				via, err := w.s.StartModeWithKeepSignIn(ctx, ModeNormal, true, true, w.now)
				if err != nil {
					t.Fatal(err)
				}
				if via.KeptSignInsRevoked != 0 {
					t.Errorf("the move to optional revoked %d kept sign-ins, want none (Q22)", via.KeptSignInsRevoked)
				}
			}
			restart, err := w.s.StartModeWithKeepSignIn(ctx, ModeNormal, tt.afterOptional, tt.afterKeep, w.now)
			if err != nil {
				t.Fatal(err)
			}
			optionalBefore := tt.beforeOptional || tt.viaOptional
			for _, check := range []struct {
				name, token string
				wantLive    bool
			}{
				{"kept", out.Token, tt.wantLive},
				{"kept on android", phone.Token, tt.wantLive},
				{"ordinary operator", ordinary.Token, !optionalBefore || tt.afterOptional},
				{"member", member.Token, true},
			} {
				_, err := w.s.ResolveCredential(ctx, check.token)
				if check.wantLive && err != nil || !check.wantLive && !errors.Is(err, ErrCredentialInvalid) {
					t.Errorf("%s credential after restart = %v, want live=%t", check.name, err, check.wantLive)
				}
			}
			if !tt.wantLive {
				if restart.KeptSignInsRevoked != 2 {
					t.Errorf("restart revoked %d kept sign-ins, want the desktop's and the phone's", restart.KeptSignInsRevoked)
				}
				for _, id := range []int64{out.Credential.ID, phone.Credential.ID} {
					prefix := fmt.Sprintf("credential=%d ", id)
					var revoked int
					for _, e := range allAuditEvents(t, w.s) {
						if e.Action == "credential_revoked" && strings.HasPrefix(e.Detail, prefix) && strings.HasSuffix(e.Detail, "reason="+tt.wantReason) {
							revoked++
						}
					}
					if revoked != 1 {
						t.Errorf("credential %d: found %d revocation audit events, want one with reason %s", id, revoked, tt.wantReason)
					}
				}
				if _, err := w.s.StartModeWithKeepSignIn(ctx, ModeNormal, tt.afterOptional, true, w.now); err != nil {
					t.Fatal(err)
				}
				if _, err := w.s.ResolveCredential(ctx, out.Token); !errors.Is(err, ErrCredentialInvalid) {
					t.Errorf("re-enabled keeping restored a revoked credential: %v", err)
				}
			}
		})
	}
}

func TestKeptOperatorSignInCannotRotate(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	out := w.keptSignIn(t)
	if _, _, err := w.s.RotateCredential(ctx, "system", out.Credential.ID); !errors.Is(err, ErrKeptCredentialRotation) {
		t.Fatalf("rotation = %v, want ErrKeptCredentialRotation", err)
	}
	if _, err := w.s.ResolveCredential(ctx, out.Token); err != nil {
		t.Errorf("refused rotation changed the kept credential: %v", err)
	}
}

// TestKeptSignInClientMigration is migration 74 on a database that holds
// pending logins from before it: an in-flight opt-in, which only the desktop
// could make then, is backfilled as the desktop's and completes with the
// desktop's 30 and 14 days; a pending login without one stays ordinary.
func TestKeptSignInClientMigration(t *testing.T) {
	ctx := context.Background()
	w := newLoginWorld(t)
	w.now = w.now.Truncate(time.Millisecond)
	var stmts []string
	for _, m := range namedMigrations {
		if m.name == "kept_sign_in_client" {
			stmts = m.stmts
		}
	}
	if len(stmts) == 0 {
		t.Fatal("migration kept_sign_in_client is not registered")
	}
	withKeep, err := w.s.CreatePendingLogin(ctx, w.issue(t, w.op), "addr", w.now, KeepSignIn{Client: "desktop", Device: "Workstation"})
	if err != nil {
		t.Fatal(err)
	}
	without, err := w.s.CreatePendingLogin(ctx, w.issue(t, w.op), "addr", w.now)
	if err != nil {
		t.Fatal(err)
	}
	// The table as it was before the migration, then the migration's own
	// statements, wherever it sits in the list.
	for _, stmt := range append([]string{"ALTER TABLE pending_logins DROP COLUMN keep_client"}, stmts...) {
		if _, err := w.s.db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(stmt, err)
		}
	}
	for _, tt := range []struct {
		name, challenge    string
		step               int64
		wantClient         string
		wantKept           bool
		wantHard, wantIdle time.Duration
	}{
		{"in-flight desktop opt-in", withKeep.Challenge, 100, "desktop", true, 30 * 24 * time.Hour, 14 * 24 * time.Hour},
		{"pending login without an opt-in", without.Challenge, 101, "", false, 12 * time.Hour, time.Hour},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var client string
			if err := w.s.db.QueryRowContext(ctx, "SELECT keep_client FROM pending_logins WHERE challenge_hash = ?",
				HashChallenge(tt.challenge)).Scan(&client); err != nil || client != tt.wantClient {
				t.Fatalf("backfilled keep_client = %q, %v; want %q", client, err, tt.wantClient)
			}
			out, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{ChallengeHash: HashChallenge(tt.challenge), AddressMatches: true, Check: stepCheck(tt.step)}, w.now)
			if err != nil {
				t.Fatal(err)
			}
			c := out.Credential
			if kept := c.Kept != nil && *c.Kept; kept != tt.wantKept ||
				!c.ExpiresAt.Time().Equal(w.now.Add(tt.wantHard)) || !c.IdleExpiresAt.Time().Equal(w.now.Add(tt.wantIdle)) {
				t.Errorf("completed = kept %t, %v hard, %v idle; want kept %t, %v and %v", kept, c.ExpiresAt, c.IdleExpiresAt, tt.wantKept, tt.wantHard, tt.wantIdle)
			}
		})
	}
}
