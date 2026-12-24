package schema

import "testing"

func TestAccountNoticeFixtures(t *testing.T) {
	tests := []struct {
		file string
		new  func() any
	}{
		{"account-notice-v1.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-kept.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-passkey-added.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-passkey-removed.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-operator-joined-by-standing.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-operator-joined-by-standing-act-as.json", func() any { return new(AccountNoticeV1) }},
		{"account-notice-v1-operator-granted-manages-by-standing.json", func() any { return new(AccountNoticeV1) }},
		{"list-account-notices-response-v1.json", func() any { return new(ListAccountNoticesResponseV1) }},
		{"list-account-notices-response-v1-empty.json", func() any { return new(ListAccountNoticesResponseV1) }},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) { assertGoldenFixture(t, tt.file, tt.new) })
	}
}

func TestAccountNoticeValidate(t *testing.T) {
	ok := AccountNoticeV1{ID: 1, Kind: AccountNoticeKindPasswordSetByLink, ByName: "admin"}
	tests := []struct {
		name    string
		mutate  func(*AccountNoticeV1)
		wantErr bool
	}{
		{"valid", func(*AccountNoticeV1) {}, false},
		{"zero id", func(n *AccountNoticeV1) { n.ID = 0 }, true},
		{"unknown kind", func(n *AccountNoticeV1) { n.Kind = "other" }, true},
		{"empty kind", func(n *AccountNoticeV1) { n.Kind = "" }, true},
		// Only the channel membership notice names a channel, the person
		// added and an issuer (issue #3158).
		{"channel name on a password notice", func(n *AccountNoticeV1) { n.ChannelName = "cove" }, true},
		{"member name on a password notice", func(n *AccountNoticeV1) { n.MemberName = "dave" }, true},
		{"issuer name on a password notice", func(n *AccountNoticeV1) { n.IssuerName = "root" }, true},
		{"standing join notice", func(n *AccountNoticeV1) {
			n.Kind, n.ChannelName, n.MemberName, n.IssuerName = AccountNoticeKindOperatorJoinedByStanding, "cove", "dave", "root"
		}, false},
		{"standing join notice with no issuer", func(n *AccountNoticeV1) {
			n.Kind, n.ChannelName, n.MemberName = AccountNoticeKindOperatorJoinedByStanding, "cove", "admin"
		}, false},
		{"standing join notice naming an agent", func(n *AccountNoticeV1) {
			n.Kind, n.ChannelName, n.AgentName = AccountNoticeKindOperatorJoinedByStanding, "cove", "helper"
		}, true},
		{"standing join notice with a device", func(n *AccountNoticeV1) {
			n.Kind, n.ChannelName, n.DeviceName = AccountNoticeKindOperatorJoinedByStanding, "cove", "Workstation"
		}, true},
		// The manager grant notice names the same things (issue #3208).
		{"standing manager grant notice", func(n *AccountNoticeV1) {
			n.Kind, n.ChannelName, n.MemberName, n.IssuerName = AccountNoticeKindOperatorGrantedManagesByStanding, "cove", "dave", "root"
		}, false},
		{"standing manager grant notice with a device", func(n *AccountNoticeV1) {
			n.Kind, n.ChannelName, n.DeviceName = AccountNoticeKindOperatorGrantedManagesByStanding, "cove", "Workstation"
		}, true},
		{"standing manager grant notice naming an agent", func(n *AccountNoticeV1) {
			n.Kind, n.ChannelName, n.AgentName = AccountNoticeKindOperatorGrantedManagesByStanding, "cove", "helper"
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := ok
			tt.mutate(&n)
			if err := n.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestOperatorStandingNames pins the wire names issues #3158 and #3208 add.
func TestOperatorStandingNames(t *testing.T) {
	for _, name := range []struct{ got, want string }{
		{string(AccountNoticeKindOperatorJoinedByStanding), "operator_joined_by_standing"},
		{AuditActionChannelJoinedByOperatorStanding, "channel_joined_by_operator_standing"},
		{string(AccountNoticeKindOperatorGrantedManagesByStanding), "operator_granted_manages_by_standing"},
		{AuditActionChannelManagesGrantedByOperatorStanding, "channel_manages_granted_by_operator_standing"},
	} {
		if name.got != name.want {
			t.Errorf("name %q, want %q", name.got, name.want)
		}
	}
	for _, k := range []AccountNoticeKind{AccountNoticeKindOperatorJoinedByStanding, AccountNoticeKindOperatorGrantedManagesByStanding} {
		if !k.Valid() {
			t.Errorf("%s is not a valid notice kind", k)
		}
	}
}
