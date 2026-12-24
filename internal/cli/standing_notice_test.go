package cli

import (
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestStandingNoticeLine: the words conch notices prints for a membership of
// a private channel written on operator standing (issue #3158), and for a
// manager grant made so (issue #3208).
func TestStandingNoticeLine(t *testing.T) {
	at := schema.NewTimestamp(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	tests := []struct {
		name string
		n    schema.AccountNoticeV1
		want string
	}{
		{"self-add", schema.AccountNoticeV1{ByName: "opal", ChannelName: "cove", MemberName: "opal", At: at},
			"opal joined #cove using operator standing, at 2026-12-22T12:00:00.000Z"},
		{"someone else", schema.AccountNoticeV1{ByName: "opal", ChannelName: "cove", MemberName: "dave", At: at},
			"opal added dave to #cove using operator standing, at 2026-12-22T12:00:00.000Z"},
		{"act-as", schema.AccountNoticeV1{ByName: "opal", ChannelName: "cove", MemberName: "dave", IssuerName: "root", At: at},
			"opal added dave to #cove using operator standing, at 2026-12-22T12:00:00.000Z, with a credential root issued"},
		{"a manager grant", schema.AccountNoticeV1{Kind: schema.AccountNoticeKindOperatorGrantedManagesByStanding, ByName: "opal", ChannelName: "cove", MemberName: "dave", At: at},
			"opal made dave a manager of #cove using operator standing, at 2026-12-22T12:00:00.000Z"},
		{"a manager grant to oneself, act-as", schema.AccountNoticeV1{Kind: schema.AccountNoticeKindOperatorGrantedManagesByStanding, ByName: "opal", ChannelName: "cove", MemberName: "opal", IssuerName: "root", At: at},
			"opal made themselves a manager of #cove using operator standing, at 2026-12-22T12:00:00.000Z, with a credential root issued"},
		{"a control character in a name", schema.AccountNoticeV1{ByName: "op\x1bal", ChannelName: "cove", MemberName: "op\x1bal", At: at},
			`op\x1bal joined #cove using operator standing, at 2026-12-22T12:00:00.000Z`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := standingNoticeLine(tt.n); got != tt.want {
				t.Errorf("standingNoticeLine = %q, want %q", got, tt.want)
			}
		})
	}
}
