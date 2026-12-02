package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func (w *loginWorld) keptSignIn(t *testing.T) IssuedLogin {
	t.Helper()
	in := TOTPLogin{
		ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(100), KeepDeviceName: "Workstation",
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

func TestKeptOperatorSignInLifetime(t *testing.T) {
	const day = 24 * time.Hour
	for _, tt := range []struct {
		name       string
		uses       []time.Duration
		expireAt   time.Duration
		wantAudits int
	}{
		{"unused expires at fourteen days", nil, 14 * day, 0},
		{"even a use under a day renews", []time.Duration{time.Hour}, 14*day + time.Hour, 0},
		{"last moment before idle expiry renews", []time.Duration{14*day - time.Millisecond}, 28*day - time.Millisecond, 1},
		{"audit once per day across frequent uses", []time.Duration{day - time.Millisecond, day, day + time.Millisecond, 2 * day}, 16 * day, 2},
		{"renewals stop at original hard deadline", []time.Duration{13 * day, 25 * day, 30*day - time.Millisecond}, 30 * day, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			w := newLoginWorld(t)
			w.now = w.now.Truncate(time.Millisecond)
			created := w.now
			setCredentialClock(t, &w.now)
			out := w.keptSignIn(t)
			c := out.Credential
			if c.ExpiresAt == nil || !c.ExpiresAt.Time().Equal(created.Add(30*day)) ||
				c.IdleExpiresAt == nil || !c.IdleExpiresAt.Time().Equal(created.Add(14*day)) {
				t.Fatalf("issued bounds = %+v", c)
			}
			for _, use := range tt.uses {
				w.now = created.Add(use)
				p, cred, err := w.s.ResolveRequestCredential(ctx, out.Token)
				if err != nil || p.ID != w.op.ID || !cred.Kept || !cred.Session || !cred.SelfMade || cred.RecentAuthUntil != nil {
					t.Fatalf("resolve at %v = %+v, %v", use, cred, err)
				}
				subj, err := w.s.PasswordSubject(ctx, w.op.ID, c.ID, w.now)
				want := created.Add(min(use+14*day, 30*day))
				if err != nil || subj.IdleExpiresAt == nil || !subj.IdleExpiresAt.Equal(want) ||
					subj.ExpiresAt == nil || !subj.ExpiresAt.Equal(created.Add(30*day)) {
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

func TestKeptOperatorSignInStartupPolicy(t *testing.T) {
	for _, tt := range []struct {
		name                          string
		beforeOptional, afterOptional bool
		afterKeep, wantLive           bool
		wantReason                    string
	}{
		{"on to off", false, false, false, false, "operator_keep_signin_off"},
		{"required to optional", false, true, true, false, "operator_totp_policy_changed"},
		{"optional to required", true, false, true, false, "operator_totp_policy_changed"},
		{"unchanged policy", false, false, true, true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			w := newLoginWorld(t)
			setCredentialClock(t, &w.now)
			if _, err := w.s.StartModeWithKeepSignIn(ctx, ModeNormal, tt.beforeOptional, true, w.now); err != nil {
				t.Fatal(err)
			}
			out := w.keptSignIn(t)
			member, err := w.s.IssueLoginCredential(ctx, w.issue(t, w.member), w.now)
			if err != nil {
				t.Fatal(err)
			}
			ordinary, err := w.s.CompleteTOTPLogin(ctx, TOTPLogin{
				ChallengeHash: w.challenge(t), AddressMatches: true, Check: stepCheck(101),
			}, w.now)
			if err != nil {
				t.Fatal(err)
			}
			restart, err := w.s.StartModeWithKeepSignIn(ctx, ModeNormal, tt.afterOptional, tt.afterKeep, w.now)
			if err != nil {
				t.Fatal(err)
			}
			for _, check := range []struct {
				name, token string
				wantLive    bool
			}{
				{"kept", out.Token, tt.wantLive},
				{"ordinary operator", ordinary.Token, !tt.beforeOptional || tt.afterOptional},
				{"member", member.Token, true},
			} {
				_, err := w.s.ResolveCredential(ctx, check.token)
				if check.wantLive && err != nil || !check.wantLive && !errors.Is(err, ErrCredentialInvalid) {
					t.Errorf("%s credential after restart = %v, want live=%t", check.name, err, check.wantLive)
				}
			}
			if !tt.wantLive {
				if restart.KeptSignInsRevoked != 1 {
					t.Errorf("restart revoked %d kept sign-ins, want one", restart.KeptSignInsRevoked)
				}
				prefix := fmt.Sprintf("credential=%d ", out.Credential.ID)
				var revoked int
				for _, e := range allAuditEvents(t, w.s) {
					if e.Action == "credential_revoked" && strings.HasPrefix(e.Detail, prefix) && strings.HasSuffix(e.Detail, "reason="+tt.wantReason) {
						revoked++
					}
				}
				if revoked != 1 {
					t.Errorf("found %d revocation audit events, want one with reason %s", revoked, tt.wantReason)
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
