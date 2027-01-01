package schema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestTypingGoldenFixtures(t *testing.T) {
	request := func() any { return new(TypingRequestV1) }
	frame := func() any { return new(TypingV1) }
	tests := []struct {
		file string
		new  func() any
	}{
		{"typing-request-v1.json", request},
		{"typing-request-v1-net.json", request},
		{"typing-request-v1-whisper.json", request},
		{"typing-request-v1-thread.json", request},
		{"typing-request-v1-stopped.json", request},
		{"typing-v1.json", frame},
		{"typing-v1-thread.json", frame},
		{"typing-v1-stopped.json", frame},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
			doc := tt.new()
			decodeFixture(t, tt.file, doc)
			if err := doc.(interface{ Validate() error }).Validate(); err != nil {
				t.Errorf("Validate = %v", err)
			}
		})
	}
}

func TestTypingRequestV1Validate(t *testing.T) {
	net := &Audience{Kind: AudienceKindNet, NetID: 3}
	tests := []struct {
		name    string
		req     TypingRequestV1
		wantErr string
	}{
		{"the channel", TypingRequestV1{}, ""},
		{"a net", TypingRequestV1{Audience: net}, ""},
		{"a whisper", TypingRequestV1{Audience: &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: []int64{4}}}, ""},
		{"a thread", TypingRequestV1{ThreadRootID: 9}, ""},
		{"stopped", TypingRequestV1{ThreadRootID: 9, Stopped: true}, ""},
		{"a thread and an audience", TypingRequestV1{Audience: net, ThreadRootID: 9}, "cannot be combined"},
		{"a negative thread", TypingRequestV1{ThreadRootID: -1}, "thread_root_id"},
		{"a bad audience", TypingRequestV1{Audience: &Audience{Kind: "everyone"}}, "audience kind"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { checkTypingErr(t, tt.req.Validate(), tt.wantErr) })
	}
}

func TestTypingV1Validate(t *testing.T) {
	ok := TypingV1{Schema: TypingSchemaV1, ChannelID: 2, PrincipalID: 7, ExpiresInMS: 8000}
	tests := []struct {
		name    string
		mutate  func(*TypingV1)
		wantErr string
	}{
		{"valid", func(*TypingV1) {}, ""},
		{"a thread", func(f *TypingV1) { f.ThreadRootID = 41 }, ""},
		{"stopped", func(f *TypingV1) { f.ExpiresInMS = 0 }, ""},
		{"the longest", func(f *TypingV1) { f.ExpiresInMS = MaxTypingExpiresInMS }, ""},
		{"another schema", func(f *TypingV1) { f.Schema = BlocksChangedSchemaV1 }, "typing schema"},
		{"no channel", func(f *TypingV1) { f.ChannelID = 0 }, "channel_id"},
		{"nobody", func(f *TypingV1) { f.PrincipalID = 0 }, "principal_id"},
		{"a negative thread", func(f *TypingV1) { f.ThreadRootID = -1 }, "thread_root_id"},
		{"a negative expiry", func(f *TypingV1) { f.ExpiresInMS = -1 }, "expires_in_ms"},
		{"too long", func(f *TypingV1) { f.ExpiresInMS = MaxTypingExpiresInMS + 1 }, "expires_in_ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := ok
			tt.mutate(&f)
			checkTypingErr(t, f.Validate(), tt.wantErr)
		})
	}
}

// The frame says who, where and for how long. A field that said more (the
// text, its length, whom it is for) would have to be added here on purpose.
func TestTypingV1CarriesNoContent(t *testing.T) {
	raw, err := json.Marshal(TypingV1{Schema: TypingSchemaV1, ChannelID: 1, PrincipalID: 2, ThreadRootID: 3, ExpiresInMS: 4})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"schema": TypingSchemaV1, "channel_id": 1.0, "principal_id": 2.0, "thread_root_id": 3.0, "expires_in_ms": 4.0,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("frame = %v, want exactly %v", got, want)
	}
}

func checkTypingErr(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("Validate = %v, want nil", err)
	case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
		t.Errorf("Validate = %v, want an error naming %q", err, want)
	}
}
