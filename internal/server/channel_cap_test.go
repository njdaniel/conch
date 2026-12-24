package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The lifetime channel cap through POST /v1/channels (Permissions V2 B6,
// issue #3157): a member at channels_per_member is refused 409
// channel_cap_reached with the cap and the count, audited as a collision
// is; under it, creation works; a holder of manage_channels is not bound;
// and the host flag is a ceiling.

// createAs is POST /v1/channels as tok.
func (f *inviteFixture) createAs(t *testing.T, tok, name string) (int, schema.Error, http.Header) {
	t.Helper()
	rec := f.do(t, http.MethodPost, "/v1/channels", tok, fmt.Sprintf(`{"name":%q,"visibility":"public"}`, name))
	var e schema.Error
	if rec.Code != http.StatusCreated {
		e = decodeBody[schema.Error](t, rec)
	}
	return rec.Code, e, rec.Header()
}

func TestChannelCapRefusal(t *testing.T) {
	for _, tt := range []struct {
		name     string
		cap      int64
		made     int
		wantText string
	}{
		{"a cap of 2", 2, 2, "you have created 2 channels, archived ones included, and this server allows each member at most 2"},
		{"a cap of 0", 0, 0, "the cap is 0, and you have created 0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newLimitsFixture(t)
			if code, e, _ := f.putLimits(t, f.rootTok, limitSet(schema.LimitChannelsPerMember, tt.cap)); code != http.StatusOK {
				t.Fatalf("set the cap = %d %+v", code, e)
			}
			for i := 0; i < tt.made; i++ {
				if code, e, _ := f.createAs(t, f.aliceTok, fmt.Sprintf("mine-%d", i)); code != http.StatusCreated {
					t.Fatalf("creation %d under the cap = %d %+v", i, code, e)
				}
			}
			// Archiving refunds nothing.
			if tt.made > 0 {
				ch, err := f.srv.store.ChannelByName(context.Background(), "mine-0")
				if err != nil {
					t.Fatal(err)
				}
				if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/%d/settings", ch.ID), f.rootTok, `{"archived":true}`); rec.Code != http.StatusOK {
					t.Fatalf("archive = %d %s", rec.Code, rec.Body)
				}
			}
			code, e, h := f.createAs(t, f.aliceTok, "one-more")
			if code != http.StatusConflict || e.Code != schema.ErrorCodeChannelCapReached || !strings.Contains(e.Message, tt.wantText) {
				t.Fatalf("at the cap = %d %+v, want 409 channel_cap_reached saying %q", code, e, tt.wantText)
			}
			if h.Get("Retry-After") != "" || e.RetryAfterSeconds != 0 {
				t.Errorf("Retry-After %q, retry_after_seconds %d; want none: waiting does not cure it", h.Get("Retry-After"), e.RetryAfterSeconds)
			}
			if _, err := f.srv.store.ChannelByName(context.Background(), "one-more"); err == nil {
				t.Error("the refused channel exists")
			}
			// Audited as a refused creation, with the cap and the count
			// and without the name.
			events, err := f.srv.store.ListAuditEvents(context.Background(), 0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			var refused []store.AuditEvent
			for _, ev := range events {
				if ev.Action == store.AuditChannelCreateRefused {
					refused = append(refused, ev)
				}
			}
			want := fmt.Sprintf("reason=channel_cap_reached cap=%d count=%d", tt.cap, tt.made)
			if len(refused) != 1 || refused[0].Actor != fmt.Sprintf("principal:%d", f.alice.ID) || refused[0].Detail != want {
				t.Errorf("refused rows %+v, want one of alice's with %q", refused, want)
			}
			// A holder of manage_channels is not bounded.
			if code, e, _ := f.createAs(t, f.rootTok, "the-owners"); code != http.StatusCreated {
				t.Errorf("the owner at the cap = %d %+v, want created", code, e)
			}
			// Raising the cap cures it.
			if code, e, _ := f.putLimits(t, f.rootTok, limitSet(schema.LimitChannelsPerMember, tt.cap+1)); code != http.StatusOK {
				t.Fatalf("raise = %d %+v", code, e)
			}
			if code, e, _ := f.createAs(t, f.aliceTok, "one-more"); code != http.StatusCreated {
				t.Errorf("after raising = %d %+v, want created", code, e)
			}
		})
	}
}

// The default on this new database is 10: the eleventh is refused.
func TestChannelCapDefault(t *testing.T) {
	f := newLimitsFixture(t)
	// Out of channels_per_day's way: this test is about the lifetime cap.
	for i := 0; i < store.DefaultChannelsPerMember; i++ {
		f.advance(25 * time.Hour)
		if code, e, _ := f.createAs(t, f.aliceTok, fmt.Sprintf("mine-%d", i)); code != http.StatusCreated {
			t.Fatalf("creation %d = %d %+v", i, code, e)
		}
	}
	f.advance(25 * time.Hour)
	if code, e, _ := f.createAs(t, f.aliceTok, "eleventh"); code != http.StatusConflict || e.Code != schema.ErrorCodeChannelCapReached {
		t.Errorf("the eleventh = %d %+v, want 409 channel_cap_reached", code, e)
	}
}

// --channels-per-member is a ceiling: it bounds the default and a stored
// value, and a write above it is refused.
func TestChannelCapHostCeiling(t *testing.T) {
	f := newInviteFixture(t, Config{ChannelsPerMember: store.BoundOf(1)})
	rec := f.do(t, http.MethodGet, "/v1/permissions", f.rootTok, "")
	doc := decodeBody[schema.PermissionsResponseV1](t, rec)
	if v := limitOf(t, doc, schema.LimitChannelsPerMember); !limitIs(v.Ceiling, 1) || !limitIs(v.Effective, 1) || !limitIs(v.Default, 10) {
		t.Errorf("channels_per_member = %+v, want ceiling and effective 1 over the default 10", v)
	}
	if code, e, _ := f.putLimits(t, f.rootTok, limitSet(schema.LimitChannelsPerMember, 2)); code != http.StatusConflict || e.Code != schema.ErrorCodeLimitAboveCeiling {
		t.Errorf("above the ceiling = %d %+v, want 409 limit_above_ceiling", code, e)
	}
	if code, e, _ := f.createAs(t, f.aliceTok, "first"); code != http.StatusCreated {
		t.Fatalf("first = %d %+v", code, e)
	}
	if code, e, _ := f.createAs(t, f.aliceTok, "second"); code != http.StatusConflict || e.Code != schema.ErrorCodeChannelCapReached {
		t.Errorf("second under a ceiling of 1 = %d %+v, want 409 channel_cap_reached", code, e)
	}
}
