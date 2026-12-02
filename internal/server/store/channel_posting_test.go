package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestChannelPostingMigration(t *testing.T) {
	previousVersion := slices.Index(MigrationNames(), "channel_posting")
	if previousVersion < 0 {
		t.Fatal("channel_posting migration is missing")
	}
	ctx := context.Background()
	s, _ := migrateTo(t, previousVersion, []string{
		`INSERT INTO channels (name, name_key, name_skel, created_at) VALUES ('old', 'old', 'old', 1)`,
	})
	t.Cleanup(func() { _ = s.Close() })

	old, err := s.ChannelByName(ctx, "old")
	if err != nil || old.Posting != schema.ChannelPostingEveryone {
		t.Fatalf("existing channel = %+v, %v", old, err)
	}
	fresh, err := s.CreateChannel(ctx, "fresh")
	if err != nil || fresh.Posting != schema.ChannelPostingEveryone {
		t.Fatalf("new channel = %+v, %v", fresh, err)
	}
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Fatalf("user_version = %d, %v", version, err)
	}
}

func TestChannelPostingSettingsAudit(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	op, _, _, err := s.BootstrapOperator(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	channel, err := s.CreateChannel(ctx, "progress")
	if err != nil {
		t.Fatal(err)
	}
	public := schema.ChannelPublic
	managers, everyone := schema.ChannelPostingManagers, schema.ChannelPostingEveryone
	archived, restored := true, false
	actor := principalActor(op.ID)
	for _, tt := range []struct {
		name   string
		change ChannelSettingsChange
		mode   schema.ChannelPosting
		detail string
	}{
		{"combined", ChannelSettingsChange{Posting: &managers, Visibility: &public}, managers, "visibility=private->public posting=everyone->managers"},
		{"repeat", ChannelSettingsChange{Posting: &managers}, managers, ""},
		{"archive", ChannelSettingsChange{Archived: &archived}, managers, "archived=false->true"},
		{"restore", ChannelSettingsChange{Archived: &restored}, managers, "archived=true->false"},
		{"reopen", ChannelSettingsChange{Posting: &everyone}, everyone, "posting=managers->everyone"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before, err := s.ListAuditEvents(ctx, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.ChannelSettings(ctx, actor, op.ID, channel.ID, tt.change, time.Now())
			if err != nil || got.Channel.Posting != tt.mode || got.Changed != (tt.detail != "") {
				t.Fatalf("ChannelSettings = %+v, %v", got, err)
			}
			after, err := s.ListAuditEvents(ctx, before[len(before)-1].ID, 100)
			if err != nil {
				t.Fatal(err)
			}
			if tt.detail == "" {
				if len(after) != 0 {
					t.Fatalf("no-op wrote audit events: %+v", after)
				}
			} else if len(after) != 1 || after[0].Actor != actor || after[0].Action != AuditChannelSettingsChanged ||
				after[0].Subject != channelSubject(channel.ID) || after[0].Detail != tt.detail {
				t.Fatalf("audit = %+v, want %s", after, tt.detail)
			}
		})
	}
}

func TestChannelPostingWrites(t *testing.T) {
	ctx := context.Background()
	f := newAudienceFixture(t)
	s, channel := f.s, f.ch.ID
	op, _, _, err := s.BootstrapOperator(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRole(ctx, principalActor(op.ID), op.ID, f.dave.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetChannelMemberManages(ctx, "system", channel, f.alice.ID, true); err != nil {
		t.Fatal(err)
	}
	agent, err := s.CreatePrincipal(ctx, PrincipalAgent, "bot")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChannelMember(ctx, "system", channel, agent.ID, 0); err != nil {
		t.Fatal(err)
	}
	f.put(t, "n1", agent, schema.NetRoleMember)
	guest, err := s.CreateGuest(ctx, "system", NewGuest{Label: "Visitor", Origin: schema.GuestOriginAddress,
		Channels: []int64{channel}, Idle: time.Hour, Absolute: 2 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	grant := func(post bool) {
		t.Helper()
		req := manifestRequest()
		req.Channels[0].ChannelID = channel
		if !post {
			req.Channels[0].Permissions = []schema.ChannelPermission{schema.ChannelPermissionRead}
		}
		if _, _, err := s.PutAgentManifest(ctx, "system", agent.ID, req); err != nil {
			t.Fatal(err)
		}
	}
	root := f.wide(t, f.alice, "root")
	netRoot, _ := f.toNet(t, f.alice, f.n1, "net root")
	managers, everyone := schema.ChannelPostingManagers, schema.ChannelPostingEveryone
	setMode := func(mode schema.ChannelPosting) {
		t.Helper()
		if _, err := s.ChannelSettings(ctx, "system", 0, channel, ChannelSettingsChange{Posting: &mode}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CheckChannelPosting(ctx, f.ch, f.bob.ID, PostingAuthenticated); err != nil {
		t.Fatalf("posting before mode changed: %v", err)
	}
	setMode(managers)
	for _, who := range []struct {
		name   string
		id     int64
		origin PostingOrigin
		post   bool
	}{
		{"member", f.bob.ID, PostingAuthenticated, false},
		{"manager", f.alice.ID, PostingAuthenticated, true},
		{"operator", f.dave.ID, PostingAuthenticated, true},
		{"guest", guest.Principal.ID, PostingAuthenticated, false},
		{"agent with post", agent.ID, PostingAuthenticated, true},
		{"agent with revoked post", agent.ID, PostingAuthenticated, false},
		{"webhook as manager", f.alice.ID, PostingWebhook, false},
		{"auth off as manager", f.alice.ID, PostingUnverified, false},
	} {
		t.Run(who.name, func(t *testing.T) {
			if who.id == agent.ID {
				grant(who.post)
			}
			reader := Reader{Scoped: true, PrincipalID: who.id}
			if who.origin != PostingAuthenticated {
				reader = ChannelWideOnly
			}
			file := NewFile{Origin: who.origin, ChannelID: channel, UploaderID: who.id, Filename: "p.txt", MediaType: "text/plain", Size: 1, SHA256: strings.Repeat("a", 64)}
			placed := false
			uploads := &MessageUploads{Files: []NewFile{file}, Place: func() error { placed = true; return nil }}
			net := schema.Audience{Kind: schema.AudienceKindNet, NetID: f.n1.ID}
			whisper := schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{f.frank.ID}}.Normalize(who.id)
			check := func(name string, do func() error) {
				t.Helper()
				t.Run(name, func(t *testing.T) {
					before := rowCounts(t, s)
					want := error(nil)
					if !who.post {
						want = ErrChannelAnnouncementOnly
					}
					if err := do(); !errors.Is(err, want) {
						t.Fatalf("write = %v, want %v", err, want)
					}
					if !who.post && rowCounts(t, s) != before {
						t.Fatal("refused write changed stored rows")
					}
				})
			}
			check("wide", func() error {
				_, err := s.InsertMessageV1(ctx, channel, who.id, "wide", nil, who.origin)
				return err
			})
			check("inline upload", func() error {
				_, err := s.InsertMessageWithUploads(ctx, channel, who.id, "inline", uploads, who.origin)
				if placed != who.post {
					t.Errorf("inline placement = %t, want %t", placed, who.post)
				}
				return err
			})
			check("raw upload", func() error { _, err := s.InsertFile(ctx, file); return err })
			if who.origin != PostingAuthenticated {
				return
			}
			check("whisper", func() error {
				_, _, err := s.InsertScopedMessage(ctx, ScopedPost{ChannelID: channel, AuthorID: who.id, Origin: who.origin, Audience: whisper, Body: "whisper"})
				return err
			})
			// This net's transmission and root visibility rules are independent.
			if who.id == f.alice.ID || who.id == f.dave.ID || who.id == agent.ID {
				check("net", func() error {
					_, _, err := s.InsertScopedMessage(ctx, ScopedPost{ChannelID: channel, AuthorID: who.id, Origin: who.origin, Audience: net, Body: "net"})
					return err
				})
			}
			if who.id == guest.Principal.ID {
				return // The guest's history bound hides both roots.
			}
			check("wide reply", func() error {
				_, _, err := s.InsertReplyMessage(ctx, ReplyPost{ChannelID: channel, AuthorID: who.id, RootID: root, Body: "reply"}, reader)
				return err
			})
			if who.id == f.alice.ID || who.id == f.dave.ID {
				check("scoped reply", func() error {
					_, _, err := s.InsertReplyMessage(ctx, ReplyPost{ChannelID: channel, AuthorID: who.id, RootID: netRoot, Body: "reply"}, reader)
					return err
				})
			}
			if who.id == agent.ID {
				return // Editing requires a human.
			}
			setMode(everyone)
			ownRoot := f.wide(t, Principal{ID: who.id}, "original")
			pending, err := s.InsertFile(ctx, file)
			if err != nil {
				t.Fatal(err)
			}
			setMode(managers)
			check("edit", func() error {
				_, err := s.EditOwnMessage(ctx, channel, reader, ownRoot, "edited", time.Now)
				return err
			})
			data, err := json.Marshal(schema.FileAttachmentV1{FileIDs: []int64{pending.ID}})
			if err != nil {
				t.Fatal(err)
			}
			payload := &schema.Payload{Schema: schema.FileAttachmentV1Name, Data: data}
			check("attach pending", func() error {
				_, err := s.InsertMessageV1(ctx, channel, who.id, "publish", payload, who.origin)
				return err
			})
			if _, err := s.SetReaction(ctx, channel, reader, root, "👍", time.Now); err != nil {
				t.Fatalf("SetReaction in managers mode: %v", err)
			}
		})
	}
}
