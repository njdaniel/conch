package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// Mistakes `conch admin join` and `conch admin guest` can see are refused
// before any request (issue #715).
func TestAdminJoinAndGuestUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no change", []string{"join", "set"}, "the request changes no setting"},
		{"an unknown mode", []string{"join", "set", "--open-joining", "sometimes"}, "open_joining must be one of"},
		{"a switch that is not on or off", []string{"join", "set", "--guests", "maybe"}, "--guests must be on or off"},
		{"a duration that is not one", []string{"join", "set", "--guest-idle", "5"}, "--guest-idle must be a whole number of seconds"},
		{"both channel flags", []string{"join", "set", "--open-channel", "lobby", "--no-open-channels"}, "not both"},
		{"an unknown state", []string{"guest", "list", "--state", "gone"}, "--state must be active, ended or converted"},
		{"an unknown origin", []string{"guest", "list", "--origin", "door"}, "--origin must be address or invite"},
		{"an invite from the address", []string{"guest", "end-all", "--origin", "address", "--invite", "3"}, "origin cannot be address"},
		{"a dry run that is done", []string{"guest", "end-all", "--dry-run", "--yes"}, "not both"},
		{"no id", []string{"guest", "end"}, "expected <id>"},
		{"a permit for too long", []string{"guest", "permit", "2", "--expires", "2h"}, "expires_at must be within"},
		{"the join-as flag is retired", []string{"invite", "create", "--expires", "1h", "--join-as", "visitor"}, "--join-as no longer exist"},
		{"a link of another purpose", []string{"principal", "sign-in-link", "2", "--purpose", "device"}, "a device link is not made on this route"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			var requests atomic.Int32
			fake := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
			defer fake.Close()
			stdout, stderr, err := runCLI(t, "", append(append([]string{"admin"}, tt.args...), "--server", fake.URL)...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.want)
			}
			if stdout != "" || stderr != "" || requests.Load() != 0 {
				t.Errorf("stdout %q, stderr %q, %d requests; want none", stdout, stderr, requests.Load())
			}
		})
	}
}

func TestAdminJoinWhoCanInvite(t *testing.T) {
	const settingsOutput = `server name: conch.example
open joining: off
guests: off
joining paused: no
voice for joiners: yes
max guests: 10 (3 per address)
a guest visit lasts: at most 24h, and ends after 1h unused
live guests: 0
open sign-up: off
default channels: lobby
`
	tests := []struct {
		name               string
		members, operators bool
		want               string
	}{
		{"members and operators", true, true, "The address doesn’t let anyone in. Who can invite: members and operators.\n"},
		{"operators only", false, true, "The address doesn’t let anyone in. Who can invite: operators only.\n"},
		{"owners only", false, false, "The address doesn’t let anyone in. Who can invite: owners only.\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			openSignup := false
			settings := schema.JoinSettingsResponseV1{
				ServerName: "conch.example",
				Settings: schema.JoinSettingsV1{
					OpenJoining: schema.OpenJoiningOff, OpenSignup: &openSignup, JoinVoice: true,
					MaxGuests: 10, MaxGuestsPerAddress: 3, GuestAbsoluteSeconds: 86400, GuestIdleSeconds: 3600,
				},
				DefaultChannels: []schema.InviteChannelV1{{ID: 1, Name: "lobby"}},
				Warnings:        []schema.JoinWarning{},
			}
			if tt.members {
				settings.Warnings = append(settings.Warnings, schema.JoinWarningMembersCanInvite)
			}
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/join/settings", "PUT /v1/join/settings":
					_ = json.NewEncoder(w).Encode(settings)
				case "GET /v1/permissions":
					_ = json.NewEncoder(w).Encode(schema.PermissionsResponseV1{Rows: []schema.PermissionRowV1{{
						Permission: schema.PermMakeMemberLinks, Member: tt.members, Operator: tt.operators,
					}}})
				default:
					http.NotFound(w, r)
				}
			}))
			defer fake.Close()
			for _, args := range [][]string{{"status"}, {"set", "--paused", "off"}} {
				stdout, stderr, err := runCLI(t, "", append(append([]string{"admin", "join"}, args...), "--server", fake.URL)...)
				if err != nil || stderr != "" {
					t.Fatalf("%v: stderr = %q, err = %v", args, stderr, err)
				}
				if want := settingsOutput + tt.want; stdout != want {
					t.Errorf("%v: stdout = %q, want %q", args, stdout, want)
				}
			}
		})
	}
}
