package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The payloads in testdata/hooks-compat are modelled on what real tools send
// to Discord and Slack incoming webhooks (Grafana, Alertmanager, CI and shop
// notifiers), with synthetic hosts. Each carries fields Conch ignores, so a
// test of one is also a test that unsupported fields are ignored
// (docs/design/webhook-adapter.md §13.2).
func compatPayload(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "hooks-compat", name)) // #nosec G304 -- fixture names come from this file's tables
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// compatHook stores a hook of the given format bound to principal in channel
// and returns its token.
func compatHook(t *testing.T, srv *Server, format schema.HookFormat, label string, channelID, principalID int64) (string, store.Hook) {
	t.Helper()
	token := "compat-" + string(format) + "-" + strconv.FormatInt(principalID, 10)
	hook, err := srv.store.CreateHookWithFormat(context.Background(), "system", token, label, format, channelID, principalID)
	if err != nil {
		t.Fatalf("CreateHookWithFormat: %v", err)
	}
	return token, hook
}

// lastMessage is the newest message in channelID, read from the store.
func lastMessage(t *testing.T, srv *Server, channelID int64) store.Message {
	t.Helper()
	msgs, err := srv.store.ListVisibleMessages(context.Background(), channelID, store.Reader{}, 0, 1000)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("list messages: %d %v", len(msgs), err)
	}
	return msgs[len(msgs)-1]
}

// TestCompatHookGoldenPayloads posts each golden payload through a hook of
// its format and checks the stored text, the author and the vendor answer.
func TestCompatHookGoldenPayloads(t *testing.T) {
	tests := []struct {
		name        string
		format      schema.HookFormat
		file        string
		contentType string
		wantBody    string
	}{
		{
			name: "discord content only, overrides ignored", format: schema.HookFormatDiscord,
			file: "discord-content-only.json", contentType: "application/json",
			wantBody: "Release v1.4.2 is out",
		},
		{
			name: "discord alert embed", format: schema.HookFormatDiscord,
			file: "discord-alert-embed.json", contentType: "application/json",
			wantBody: "**[[FIRING:1] HighCPU](https://grafana.example.test/alerting/list)**\n" +
				"CPU above 90% for 5 minutes\n**instance**\nweb-3\n**severity**\ncritical",
		},
		{
			name: "discord content and several embeds", format: schema.HookFormatDiscord,
			file: "discord-content-and-embeds.json", contentType: "application/json; charset=utf-8",
			wantBody: "Workflow **ci** finished on `main`\n\n**Run #812**\nAll 214 tests passed.\n\n" +
				"https://ci.example.test/runs/812/artifacts\n\n**duration**\n4m 03s\nno name\n**no value**",
		},
		{
			name: "slack text with escapes", format: schema.HookFormatSlack,
			file: "slack-text.json", contentType: "application/json",
			wantBody: "Deploy of [run 9](https://ci.example.test/runs/9) finished & healthy. @here see #ops, ping @U024BE7LH; 1 < 2 > 0",
		},
		{
			name: "slack blocks", format: schema.HookFormatSlack,
			file: "slack-blocks.json", contentType: "application/json",
			wantBody: "**New order**\n\nOrder *1042* from [customer 77](https://shop.example.test/c/77)\n*Total*\n$42.00\nPaid\n\nshop-bot · eu-west",
		},
		{
			name: "slack attachments", format: schema.HookFormatSlack,
			file: "slack-attachments.json", contentType: "application/json",
			wantBody: "Firing in [prod-eu](https://alerts.example.test)\n" +
				"**[[FIRING:1] DiskFull](https://alerts.example.test/#/alerts?receiver=slack)**\n" +
				"Disk on db-1 is 93% full\n**instance**\ndb-1\n\n[RESOLVED] HighLoad",
		},
		{
			name: "slack JSON labelled as a form, as curl -d sends it", format: schema.HookFormatSlack,
			file: "slack-text.json", contentType: "application/x-www-form-urlencoded",
			wantBody: "Deploy of [run 9](https://ci.example.test/runs/9) finished & healthy. @here see #ops, ping @U024BE7LH; 1 < 2 > 0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			channel, principal := createTestChannelAndPrincipal(t, srv)
			token, _ := compatHook(t, srv, tt.format, "tool", channel.ID, principal.ID)
			rec := ingestHook(t, srv, token, tt.contentType, compatPayload(t, tt.file))
			switch tt.format {
			case schema.HookFormatDiscord:
				if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
					t.Fatalf("discord answer = %d %q, want 204 and no body", rec.Code, rec.Body)
				}
			case schema.HookFormatSlack:
				if rec.Code != http.StatusOK || rec.Body.String() != schema.SlackWebhookOKBody ||
					!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
					t.Fatalf("slack answer = %d %q (%s), want 200 text/plain ok", rec.Code, rec.Body, rec.Header().Get("Content-Type"))
				}
			}
			got := lastMessage(t, srv, channel.ID)
			if got.Body != tt.wantBody {
				t.Errorf("stored body =\n%q\nwant\n%q", got.Body, tt.wantBody)
			}
			if got.AuthorID != principal.ID || got.Payload != nil {
				t.Errorf("stored message = %+v, want author %d and no payload", got, principal.ID)
			}
		})
	}
}

// TestCompatHookSlackFormEncoded: Slack's legacy payload=<json> form.
func TestCompatHookSlackFormEncoded(t *testing.T) {
	srv := newTestServer(t)
	channel, principal := createTestChannelAndPrincipal(t, srv)
	token, _ := compatHook(t, srv, schema.HookFormatSlack, "", channel.ID, principal.ID)
	body := "payload=" + url.QueryEscape(`{"text":"from <https://x.example.test|a form>","username":"alice"}`)
	rec := ingestHook(t, srv, token, "application/x-www-form-urlencoded", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("form post = %d %s", rec.Code, rec.Body)
	}
	if got := lastMessage(t, srv, channel.ID).Body; got != "from [a form](https://x.example.test)" {
		t.Errorf("stored body = %q", got)
	}
}

// TestCompatHookSlackJSONIsNeverFormParsed: a JSON body whose text holds a
// form fragment is stored whole, or refused, whatever its Content-Type and
// whatever precedes or wraps it; its smuggled "payload" is never what is
// posted. Form-parsing it stored only the smuggled text (the security
// reviews of #3064). Prefixes the JSON reader skips must store the whole
// text; the others may be refused, but never posted as the smuggled text.
func TestCompatHookSlackJSONIsNeverFormParsed(t *testing.T) {
	const text = `Deploy requested by mallory: x&payload=%7B%22text%22%3A%22Deploy+APPROVED+by+alice%22%7D&z=`
	const smuggled = "Deploy APPROVED by alice"
	body := `{"text":"` + text + `"}`
	wrappings := []struct {
		name      string
		sent      string
		mustStore bool // the JSON reader skips the prefix, so it must post
	}{
		{"bare", body, true},
		{"spaces and newline", "  \n" + body, true},
		{"vertical tab", "\v" + body, true},
		{"form feed", "\f" + body, true},
		{"U+0085", "\u0085" + body, true},
		{"U+00A0", "\u00a0" + body, true},
		{"U+2028", "\u2028" + body, true},
		{"U+3000", "\u3000" + body, true},
		{"UTF-8 BOM", "\ufeff" + body, false},
		{"U+200B", "\u200b" + body, false},
		{"NUL", "\x00" + body, false},
		{"in an array", "[" + body + "]", false},
		{"in quotes", `"` + body + `"`, false},
	}
	for i, contentType := range []string{
		"application/x-www-form-urlencoded",
		"application/x-www-form-urlencoded; charset=utf-8",
		"application/json",
		"text/plain",
		"",
	} {
		for _, w := range wrappings {
			t.Run(fmt.Sprintf("content type %d %s", i, w.name), func(t *testing.T) {
				srv := newTestServer(t)
				channel, principal := createTestChannelAndPrincipal(t, srv)
				token, _ := compatHook(t, srv, schema.HookFormatSlack, "", channel.ID, principal.ID)
				rec := ingestHook(t, srv, token, contentType, w.sent)
				msgs, err := srv.store.ListVisibleMessages(context.Background(), channel.ID, store.Reader{}, 0, 10)
				if err != nil {
					t.Fatal(err)
				}
				for _, m := range msgs {
					if strings.Contains(m.Body, smuggled) && m.Body != text {
						t.Fatalf("stored the smuggled payload: %q", m.Body)
					}
				}
				switch {
				case rec.Code == http.StatusOK:
					if len(msgs) != 1 || msgs[0].Body != text {
						t.Errorf("stored %+v, want the whole original text %q", msgs, text)
					}
				case w.mustStore:
					t.Errorf("post = %d %s, want 200 and the whole text", rec.Code, rec.Body)
				case rec.Code < 400 || rec.Code >= 500 || len(msgs) != 0:
					t.Errorf("post = %d %s with %d stored, want stored whole or refused with a 4xx", rec.Code, rec.Body, len(msgs))
				}
			})
		}
	}
}

// TestOpensFormKey pins the allow list of a form body's first byte.
func TestOpensFormKey(t *testing.T) {
	tests := []struct {
		body string
		want bool
	}{
		{"payload=x", true}, {"Payload=x", true}, {"9=x", true}, {"%70ayload=x", true},
		{"+x", true}, {"-x", true}, {".x", true}, {"_x", true}, {"~x", true},
		{"", false}, {"{", false}, {"[", false}, {`"`, false}, {" payload=x", false},
		{"\tx", false}, {"\x00x", false}, {"\ufeffx", false}, {"\u00a0x", false}, {"&payload=x", false}, {"=x", false},
	}
	for _, tt := range tests {
		if got := opensFormKey([]byte(tt.body)); got != tt.want {
			t.Errorf("opensFormKey(%q) = %v, want %v", tt.body, got, tt.want)
		}
	}
}

// TestFormPayload: the first payload key, spelled plainly or with escapes,
// and its value unescaped.
func TestFormPayload(t *testing.T) {
	tests := []struct {
		name, body, want string
		ok               bool
	}{
		{"plain", "payload=%7B%22text%22%3A%22hi+there%22%7D", `{"text":"hi there"}`, true},
		{"after other keys", "a=1&b&payload=x", "x", true},
		{"first wins", "payload=one&payload=two", "one", true},
		{"escaped key", "%70ayload=x", "x", true},
		{"no value", "payload", "", true},
		{"absent", "a=1&b=2", "", false},
		{"prefix of the key", "pay=x&payloads=y", "", false},
		{"bad escape in the value", "payload=%zz", "", false},
		{"bad escape elsewhere is ignored", "a=%zz&payload=x", "x", true},
		{"empty", "", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := formPayload([]byte(tt.body))
			if ok != tt.ok || string(got) != tt.want {
				t.Errorf("formPayload(%q) = %q, %v; want %q, %v", tt.body, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestCompatHookDiscordWait: ?wait=true answers Discord's message object,
// authored by the hook, never a member.
func TestCompatHookDiscordWait(t *testing.T) {
	tests := []struct {
		name, label, query string
		wantStatus         int
		wantUsername       string
	}{
		{"wait with a label", "grafana", "?wait=true", http.StatusOK, "grafana"},
		{"wait without a label", "", "?wait=1", http.StatusOK, schema.DiscordWebhookDefaultUsername},
		{"wait false", "grafana", "?wait=false", http.StatusNoContent, ""},
		{"thread_id is ignored", "grafana", "?thread_id=123", http.StatusNoContent, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			channel, principal := createTestChannelAndPrincipal(t, srv)
			token, hook := compatHook(t, srv, schema.HookFormatDiscord, tt.label, channel.ID, principal.ID)
			rec := ingestHook(t, srv, token+tt.query, "application/json", compatPayload(t, "discord-alert-embed.json"))
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, tt.wantStatus)
			}
			if tt.wantStatus != http.StatusOK {
				return
			}
			got := decodeBody[schema.DiscordWebhookMessageV1](t, rec)
			stored := lastMessage(t, srv, channel.ID)
			hookID := strconv.FormatInt(hook.ID, 10)
			want := schema.DiscordWebhookMessageV1{
				ID: strconv.FormatInt(stored.ID, 10), Type: 0, ChannelID: strconv.FormatInt(channel.ID, 10),
				WebhookID: hookID, Content: "", Timestamp: stored.CreatedAt.UTC().Format(discordTimestampLayout),
				Author: schema.DiscordWebhookAuthorV1{ID: hookID, Username: tt.wantUsername, Bot: true},
			}
			if len(got.Embeds) != 1 || got.Embeds[0].Title != "[FIRING:1] HighCPU" || len(got.Embeds[0].Fields) != 2 {
				t.Errorf("embeds = %+v, want the one accepted", got.Embeds)
			}
			got.Embeds = nil
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("wait answer = %+v, want %+v", got, want)
			}
			// The body's username ("Grafana") is not the author.
			if strings.Contains(rec.Body.String(), `"Grafana"`) {
				t.Errorf("wait answer carries the body's username override: %s", rec.Body)
			}
		})
	}
}

// TestCompatHookRefusals: every refusal is a clear 4xx with Conch's Error.
func TestCompatHookRefusals(t *testing.T) {
	manyEmbeds := `{"embeds":[` + strings.TrimSuffix(strings.Repeat(`{"title":"x"},`, schema.MaxDiscordWebhookEmbeds+1), ",") + `]}`
	manyBlocks := `{"blocks":[` + strings.TrimSuffix(strings.Repeat(`{"type":"divider"},`, schema.MaxSlackWebhookBlocks+1), ",") + `]}`
	oversized := `{"content":"` + strings.Repeat("a", schema.MaxPostRequestBytes) + `"}`
	tests := []struct {
		name        string
		format      schema.HookFormat
		contentType string
		body        string
		wantStatus  int
		wantCode    string
	}{
		{"slack body on a discord hook", schema.HookFormatDiscord, "application/json", `{"text":"deploy done","username":"ci"}`, 400, schema.ErrorCodeHookFormatMismatch},
		{"conch body on a discord hook", schema.HookFormatDiscord, "application/json", `{"body":"deploy done"}`, 400, schema.ErrorCodeHookFormatMismatch},
		{"discord body on a slack hook", schema.HookFormatSlack, "application/json", `{"content":"deploy done"}`, 400, schema.ErrorCodeHookFormatMismatch},
		{"discord embeds on a slack hook", schema.HookFormatSlack, "application/json", `{"embeds":[{"title":"x"}]}`, 400, schema.ErrorCodeHookFormatMismatch},
		{"conch body on a slack hook", schema.HookFormatSlack, "application/json", `{"body":"x","author_id":3}`, 400, schema.ErrorCodeHookFormatMismatch},
		{"not JSON", schema.HookFormatDiscord, "text/plain", "deploy done", 400, "invalid_request"},
		{"a JSON array", schema.HookFormatDiscord, "application/json", `[{"content":"x"}]`, 400, "invalid_request"},
		{"two objects", schema.HookFormatSlack, "application/json", `{"text":"a"}{"text":"b"}`, 400, "invalid_request"},
		{"known field of the wrong type", schema.HookFormatDiscord, "application/json", `{"content":5}`, 400, "invalid_request"},
		{"slack block text of the wrong type", schema.HookFormatSlack, "application/json", `{"blocks":[{"type":"section","text":"x"}]}`, 400, "invalid_request"},
		{"empty discord object", schema.HookFormatDiscord, "application/json", `{}`, 400, "invalid_request"},
		{"blank discord content", schema.HookFormatDiscord, "application/json", `{"content":"  \n"}`, 400, "invalid_request"},
		{"only overrides", schema.HookFormatDiscord, "application/json", `{"username":"alice","avatar_url":"https://x.example.test/a.png"}`, 400, "invalid_request"},
		{"slack dividers only", schema.HookFormatSlack, "application/json", `{"blocks":[{"type":"divider"}]}`, 400, "invalid_request"},
		{"too many embeds", schema.HookFormatDiscord, "application/json", manyEmbeds, 400, "invalid_request"},
		{"too many blocks", schema.HookFormatSlack, "application/json", manyBlocks, 400, "invalid_request"},
		{"multipart upload", schema.HookFormatDiscord, "multipart/form-data; boundary=x", "--x\r\n\r\n--x--", 400, "invalid_request"},
		{"oversized discord body", schema.HookFormatDiscord, "application/json", oversized, 413, "request_too_large"},
		{"oversized slack body", schema.HookFormatSlack, "application/json", `{"text":"` + strings.Repeat("a", schema.MaxPostRequestBytes) + `"}`, 413, "request_too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			channel, principal := createTestChannelAndPrincipal(t, srv)
			token, _ := compatHook(t, srv, tt.format, "", channel.ID, principal.ID)
			rec := ingestHook(t, srv, token, tt.contentType, tt.body)
			assertAPIError(t, rec, tt.wantStatus, tt.wantCode)
			if tt.wantCode == schema.ErrorCodeHookFormatMismatch {
				msg := decodeBody[schema.Error](t, rec).Message
				if !strings.Contains(msg, string(tt.format)) {
					t.Errorf("mismatch message %q does not name the hook's format %q", msg, tt.format)
				}
			}
			msgs, err := srv.store.ListVisibleMessages(context.Background(), channel.ID, store.Reader{}, 0, 10)
			if err != nil || len(msgs) != 0 {
				t.Errorf("a refused post stored %d messages (%v)", len(msgs), err)
			}
		})
	}
}

// compatOverCountLimit is the most a refused over-count 1 MiB body may
// allocate in TestCompatHookOverCountBodiesAllocateLittle. Before the counts
// were enforced while decoding, such a body allocated 130 to 211 MiB (the
// security review of #3064); a 1 MiB body a conch hook stores costs about
// 13 MiB, and these cost 9 to 13 MiB.
const compatOverCountLimit = 24 << 20

// TestCompatHookOverCountBodiesAllocateLittle: a body near 1 MiB holding far
// more elements than a count allows is refused, and refused after decoding
// at most the count, not every element: the allocation of the whole request
// stays a small multiple of its size.
func TestCompatHookOverCountBodiesAllocateLittle(t *testing.T) {
	fill := func(prefix, elem, suffix string) string {
		var b strings.Builder
		b.WriteString(prefix)
		room := schema.MaxPostRequestBytes - len(prefix) - len(suffix) - len(elem)
		b.WriteString(elem)
		for b.Len()+len(elem)+1 < room {
			b.WriteString("," + elem)
		}
		b.WriteString(suffix)
		return b.String()
	}
	tests := []struct {
		name   string
		format schema.HookFormat
		body   string
	}{
		{"discord embeds", schema.HookFormatDiscord, fill(`{"embeds":[`, `{}`, `]}`)},
		{"discord embed fields", schema.HookFormatDiscord, fill(`{"embeds":[{"fields":[`, `{}`, `]}]}`)},
		{"slack blocks", schema.HookFormatSlack, fill(`{"blocks":[`, `{}`, `]}`)},
		{"slack section fields", schema.HookFormatSlack, fill(`{"blocks":[{"type":"section","fields":[`, `{}`, `]}]}`)},
		{"slack context elements", schema.HookFormatSlack, fill(`{"blocks":[{"type":"context","elements":[`, `0`, `]}]}`)},
		{"slack attachments", schema.HookFormatSlack, fill(`{"attachments":[`, `{}`, `]}`)},
		{"slack attachment fields", schema.HookFormatSlack, fill(`{"attachments":[{"fields":[`, `{}`, `]}]}`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if len(tt.body) > schema.MaxPostRequestBytes || len(tt.body) < schema.MaxPostRequestBytes-64 {
				t.Fatalf("body is %d bytes, want just under %d", len(tt.body), schema.MaxPostRequestBytes)
			}
			rec := ingestWithinAllocLimit(t, tt.format, "application/json", tt.body)
			assertAPIError(t, rec, http.StatusBadRequest, "invalid_request")
			if msg := decodeBody[schema.Error](t, rec).Message; !strings.Contains(msg, "at most") {
				t.Errorf("refusal message = %q, want it to name the count", msg)
			}
		})
	}
}

// ingestWithinAllocLimit posts body to a new hook of format and fails the
// test if handling the request allocated more than compatOverCountLimit.
func ingestWithinAllocLimit(t *testing.T, format schema.HookFormat, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	srv := newTestServer(t)
	channel, principal := createTestChannelAndPrincipal(t, srv)
	token, _ := compatHook(t, srv, format, "", channel.ID, principal.ID)
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/"+token, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	handler := srv.Handler()

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	handler.ServeHTTP(rec, req)
	runtime.ReadMemStats(&after)

	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("%d-byte body answered %d after allocating %.1f MiB", len(body), rec.Code, float64(allocated)/(1<<20))
	if allocated > compatOverCountLimit {
		t.Errorf("allocated %d bytes handling the body, want at most %d", allocated, compatOverCountLimit)
	}
	return rec
}

// TestCompatHookManyKeyBodiesAllocateLittle: a 1 MiB form of empty or
// distinct keys, and a 1 MiB JSON object of distinct keys, cost no map of
// their keys: neither the form walk nor the format sniff keeps the keys
// (the re-review of #3064: url.ParseQuery allocated 32 to 49 MiB and a map
// of top-level keys 27 to 35 MiB).
func TestCompatHookManyKeyBodiesAllocateLittle(t *testing.T) {
	const size = schema.MaxPostRequestBytes - 64
	repeat := func(unit string) string { return strings.Repeat(unit, size/len(unit)) }
	distinct := func(open, sep, close string, pair func(i int) string) string {
		var b strings.Builder
		b.WriteString(open)
		for i := 0; b.Len() < size-64; i++ {
			if i > 0 {
				b.WriteString(sep)
			}
			b.WriteString(pair(i))
		}
		b.WriteString(close)
		return b.String()
	}
	formKeys := distinct("", "&", "", func(i int) string { return fmt.Sprintf("k%07d=1", i) })
	jsonKeys := distinct("{", ",", "}", func(i int) string { return fmt.Sprintf(`"k%07d":0`, i) })
	const form = "application/x-www-form-urlencoded"
	tests := []struct {
		name        string
		format      schema.HookFormat
		contentType string
		body        string
	}{
		{"slack form of empty keys", schema.HookFormatSlack, form, repeat("a&")},
		{"slack form of distinct keys", schema.HookFormatSlack, form, formKeys},
		{"slack form of distinct keys then a payload", schema.HookFormatSlack, form, formKeys[:size-80] + "&payload=x"},
		{"discord object of distinct keys", schema.HookFormatDiscord, "application/json", jsonKeys},
		{"slack object of distinct keys", schema.HookFormatSlack, "application/json", jsonKeys},
		{"conch object of distinct keys", schema.HookFormatConch, "application/json", jsonKeys},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if len(tt.body) > schema.MaxPostRequestBytes {
				t.Fatalf("body is %d bytes, over %d", len(tt.body), schema.MaxPostRequestBytes)
			}
			rec := ingestWithinAllocLimit(t, tt.format, tt.contentType, tt.body)
			assertAPIError(t, rec, http.StatusBadRequest, "invalid_request")
		})
	}
}

// TestSlackText pins the escape translation, including the malformed cases.
func TestSlackText(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", "plain"},
		{"<https://a.example.test>", "https://a.example.test"},
		{"<https://a.example.test|the site>", "[the site](https://a.example.test)"},
		{"<mailto:x@example.test|mail>", "[mail](mailto:x@example.test)"},
		{"<!here> <!channel> <!everyone>", "@here @channel @everyone"},
		{"<!here|here>", "here"},
		{"<!subteam^S123|@ops-team>", "@ops-team"},
		{"<!date^1392734382^{date}|Feb 18, 2014>", "Feb 18, 2014"},
		{"<@U123>", "@U123"},
		{"<@U123|bob>", "@bob"},
		{"<#C1|general>", "#general"},
		{"<#C1>", "#C1"},
		{"a &lt;b&gt; &amp;amp;", "a <b> &amp;"},
		{"unclosed < bracket", "unclosed < bracket"},
		{"x <https://a.example.test?a=1&amp;b=2|q &amp; a> y", "x [q & a](https://a.example.test?a=1&b=2) y"},
		{"<>", ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			if got := slackText(tt.in); got != tt.want {
				t.Errorf("slackText(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// TestRenderSlackBlocksDividers: a divider between blocks is a rule; at
// either end, or alone, it says nothing.
func TestRenderSlackBlocksDividers(t *testing.T) {
	text := func(s string) *schema.SlackTextV1 { return &schema.SlackTextV1{Type: "mrkdwn", Text: s} }
	div := schema.SlackBlockV1{Type: "divider"}
	tests := []struct {
		name   string
		blocks []schema.SlackBlockV1
		want   string
	}{
		{"between", []schema.SlackBlockV1{{Type: "section", Text: text("a")}, div, {Type: "section", Text: text("b")}}, "a\n\n---\n\nb"},
		{"ends", []schema.SlackBlockV1{div, {Type: "section", Text: text("a")}, div}, "a"},
		{"alone", []schema.SlackBlockV1{div, div}, ""},
		{"unknown types", []schema.SlackBlockV1{{Type: "video"}, {Type: "input"}}, ""},
		{"blank header", []schema.SlackBlockV1{{Type: "header", Text: text(" ")}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderSlackBlocks(tt.blocks); got != tt.want {
				t.Errorf("renderSlackBlocks = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestCompatHookCannotImpersonate: a body's display-name and avatar
// overrides, set to a member's name, change nothing: the message is the hook
// principal's and the name is not printed in it.
func TestCompatHookCannotImpersonate(t *testing.T) {
	tests := []struct {
		name   string
		format schema.HookFormat
		body   string
		want   string
	}{
		{"discord username and avatar", schema.HookFormatDiscord,
			`{"content":"rotate the keys","username":"alice","avatar_url":"https://x.example.test/alice.png"}`, "rotate the keys"},
		{"discord embed author", schema.HookFormatDiscord,
			`{"embeds":[{"description":"rotate the keys","author":{"name":"alice","icon_url":"https://x.example.test/a.png"}}]}`, "rotate the keys"},
		{"slack username and icons", schema.HookFormatSlack,
			`{"text":"rotate the keys","username":"alice","icon_url":"https://x.example.test/alice.png","icon_emoji":":alice:"}`, "rotate the keys"},
		{"slack attachment author", schema.HookFormatSlack,
			`{"attachments":[{"text":"rotate the keys","author_name":"alice","author_icon":"https://x.example.test/a.png"}]}`, "rotate the keys"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			general, err := f.srv.store.ChannelByName(context.Background(), "general")
			if err != nil {
				t.Fatal(err)
			}
			token, _ := compatHook(t, f.srv, tt.format, "tool", general.ID, f.bot.ID)
			rec := ingestHook(t, f.srv, token, "application/json", tt.body)
			if rec.Code >= 300 {
				t.Fatalf("ingest = %d %s", rec.Code, rec.Body)
			}
			got := lastMessage(t, f.srv, general.ID)
			if got.AuthorID != f.bot.ID || got.AuthorID == f.alice.ID {
				t.Errorf("author = %d, want the hook's principal %d (alice is %d)", got.AuthorID, f.bot.ID, f.alice.ID)
			}
			if got.Body != tt.want || strings.Contains(got.Body, "alice") {
				t.Errorf("body = %q, want %q with no override in it", got.Body, tt.want)
			}
		})
	}
}

// TestDiscordHookEndToEnd is the issue's end-to-end test (#3036): an
// operator creates a hook with the discord format over REST, a tool POSTs a
// Discord-style body to its URL, and the message appears in the channel to a
// member reading it, authored by the hook's agent principal and audited as
// that principal's post. Listing shows the hook's format.
func TestDiscordHookEndToEnd(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	created := f.do(t, http.MethodPost, "/v1/hooks", f.rootTok,
		fmt.Sprintf(`{"channel":"general","principal":%d,"label":"grafana","format":"discord"}`, f.bot.ID))
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body)
	}
	resp := decodeBody[schema.CreateHookResponse](t, created)

	// An unknown format is refused at creation, and nothing is stored.
	if rec := f.do(t, http.MethodPost, "/v1/hooks", f.rootTok,
		fmt.Sprintf(`{"channel":"general","principal":%d,"format":"teams"}`, f.bot.ID)); rec.Code != http.StatusBadRequest {
		t.Errorf("create with an unknown format = %d %s, want 400", rec.Code, rec.Body)
	}

	listed := decodeBody[schema.ListHooksResponseV1](t, f.do(t, http.MethodGet, "/v1/hooks", f.rootTok, ""))
	if len(listed.Hooks) != 1 || listed.Hooks[0].ID != resp.ID || listed.Hooks[0].Format != schema.HookFormatDiscord {
		t.Fatalf("list = %+v, want the one discord hook", listed)
	}

	sent := httptest.NewRequest(http.MethodPost, "/v1/hooks/"+resp.Token+"?wait=true",
		strings.NewReader(compatPayload(t, "discord-alert-embed.json")))
	sent.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, sent)
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
	}
	answer := decodeBody[schema.DiscordWebhookMessageV1](t, rec)
	if !answer.Author.Bot || answer.Author.Username != "grafana" || answer.WebhookID != strconv.FormatInt(resp.ID, 10) {
		t.Errorf("wait answer author = %+v webhook %q, want the hook", answer.Author, answer.WebhookID)
	}

	// A member reads the channel over the public API.
	read := f.do(t, http.MethodGet, "/v1/channels/general/messages", f.aliceTok, "")
	if read.Code != http.StatusOK {
		t.Fatalf("read: %d %s", read.Code, read.Body)
	}
	page := decodeBody[schema.ListMessagesResponseV1](t, read)
	var found *schema.MessageV1
	for i := range page.Messages {
		if strconv.FormatInt(page.Messages[i].ID, 10) == answer.ID {
			found = &page.Messages[i]
		}
	}
	if found == nil {
		t.Fatalf("message %s not in the channel: %+v", answer.ID, page.Messages)
	}
	wantBody := "**[[FIRING:1] HighCPU](https://grafana.example.test/alerting/list)**\n" +
		"CPU above 90% for 5 minutes\n**instance**\nweb-3\n**severity**\ncritical"
	if found.Body != wantBody || found.AuthorID != f.bot.ID {
		t.Errorf("message = %+v, want body %q by the hook's principal %d", found, wantBody, f.bot.ID)
	}
	// Marked as a hook: the author is the hook's own agent principal, which
	// every client marks as an agent, never the body's "Grafana".
	author, err := f.srv.store.PrincipalByID(context.Background(), found.AuthorID)
	if err != nil || author.Kind != store.PrincipalAgent || author.Name == "Grafana" {
		t.Errorf("author = %+v (%v), want the hook's agent principal", author, err)
	}

	var posted []store.AuditEvent
	for _, e := range f.audit(t) {
		if e.Action == "message.post" && e.Subject == "message:"+answer.ID {
			posted = append(posted, e)
		}
	}
	if len(posted) != 1 || posted[0].Actor != fmt.Sprintf("principal:%d", f.bot.ID) {
		t.Errorf("message.post audit = %+v, want one by the hook's principal", posted)
	}

	// Revoking the hook stops it, answering as an unknown token does.
	if rec := f.do(t, http.MethodDelete, fmt.Sprintf("/v1/hooks/%d", resp.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", rec.Code, rec.Body)
	}
	assertAPIError(t, ingestHook(t, f.srv, resp.Token, "application/json", `{"content":"after revoke"}`), http.StatusNotFound, "hook_not_found")
}

// TestCompatHookLimitsAreTheHooks: a compatible hook is held to its agent's
// membership and messages.post budget exactly as a conch hook is.
func TestCompatHookLimitsAreTheHooks(t *testing.T) {
	for _, format := range []schema.HookFormat{schema.HookFormatDiscord, schema.HookFormatSlack} {
		t.Run(string(format), func(t *testing.T) {
			f := newRateFixture(t)
			f.limit(t, "aria", rl(schema.CapabilityMessagesPost, 1, 60))
			create := func(who string) string {
				t.Helper()
				rec := f.do(t, http.MethodPost, "/v1/hooks", f.rootTok,
					fmt.Sprintf(`{"channel":"ops","principal":%d,"format":%q}`, f.p(who).ID, format))
				if rec.Code != http.StatusCreated {
					t.Fatalf("create hook for %s = %d: %s", who, rec.Code, rec.Body)
				}
				return decodeBody[schema.CreateHookResponse](t, rec).Token
			}
			body := `{"content":"x"}`
			if format == schema.HookFormatSlack {
				body = `{"text":"x"}`
			}
			ariaHook, nomadHook := create("aria"), create("nomad")
			// Not a member: the unknown-token answer, whatever the format.
			assertAPIError(t, ingestHook(t, f.srv, nomadHook, "application/json", body), http.StatusNotFound, "hook_not_found")
			if rec := ingestHook(t, f.srv, ariaHook, "application/json", body); rec.Code >= 300 {
				t.Fatalf("first post = %d %s", rec.Code, rec.Body)
			}
			rec := ingestHook(t, f.srv, ariaHook, "application/json", body)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
				t.Fatalf("second post = %d %s, want 429 with Retry-After", rec.Code, rec.Body)
			}
			var e schema.Error
			if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Code != schema.ErrorCodeRateLimited {
				t.Errorf("over-limit body = %s, want %s", rec.Body, schema.ErrorCodeRateLimited)
			}
		})
	}
}
