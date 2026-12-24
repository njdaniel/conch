package main

import (
	"strings"
	"testing"
)

// --bots-hosted-private is refused at start until hosted server bots ship
// (issue #2926, server-chatbots.md §2.5): set, conchd does not start; unset
// or false, it does. No environment variable turns it on.
func TestParseServeArgsBotsHostedPrivate(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		refused bool
	}{
		{name: "default is off"},
		{name: "explicitly off", args: []string{"--bots-hosted-private=false"}},
		{name: "on is refused", args: []string{"--bots-hosted-private"}, refused: true},
		{name: "true is refused", args: []string{"--bots-hosted-private=true"}, refused: true},
		{name: "no environment variable turns it on", env: map[string]string{"CONCHD_BOTS_HOSTED_PRIVATE": "1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			_, err := parseServeArgs(append([]string{"--data", t.TempDir()}, tt.args...))
			switch {
			case tt.refused && (err == nil || !strings.Contains(err.Error(), "--bots-hosted-private")):
				t.Fatalf("err = %v, want the refusal", err)
			case !tt.refused && err != nil:
				t.Fatal(err)
			}
		})
	}
}
