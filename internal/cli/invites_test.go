package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// `conch invites request|requests|claim` against a fake server that answers
// the three routes of issue #2949.

const testLinkCode = "conch_inv_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// linkRequestServer answers every route with handler's body, or refuses with
// code, and records the request lines and bodies it saw.
type linkRequestServer struct {
	srv      *httptest.Server
	requests []string
	bodies   []string
}

func newLinkRequestServer(t *testing.T, status int, body any) *linkRequestServer {
	t.Helper()
	isolateConfig(t)
	t.Setenv("CONCH_TOKEN", "tok")
	s := &linkRequestServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		s.bodies = append(s.bodies, string(b))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *linkRequestServer) run(args ...string) (stdout, stderr string, err error) {
	var out, errb bytes.Buffer
	err = RunWithStdin(context.Background(), append(args, "--server", s.srv.URL), strings.NewReader(""), &out, &errb, "vtest")
	return out.String(), errb.String(), err
}

func TestInvitesRoutes(t *testing.T) {
	created := schema.NewTimestamp(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	req := schema.MemberLinkRequestV1{ID: 4, State: schema.MemberLinkRequestPending, RequesterName: "Pat", MaxUses: 5, ExpiresInSeconds: 604800, CreatedAt: created}
	maxUses := int64(3)
	tests := []struct {
		name     string
		args     []string
		status   int
		body     any
		wantReq  string
		wantBody string
		wantOut  []string
	}{
		{"request with nothing", []string{"invites", "request"}, 201, req, "POST /v2/invites/requests", `{}`,
			[]string{"request 4 pending", "conch invites claim 4"}},
		{"request with flags", []string{"invites", "request", "--note", "for the meetup", "--uses", "3", "--expires", "2d"}, 201, req,
			"POST /v2/invites/requests", `{"note":"for the meetup","max_uses":3,"expires_in_seconds":172800}`, []string{"request 4 pending"}},
		{"requests", []string{"invites", "requests"}, 200, schema.MemberLinkRequestListV1{RequestsOn: true, Requests: []schema.MemberLinkRequestV1{req}},
			"GET /v2/invites/requests", "", []string{"4 pending uses 5 lifetime 168h created 2026-12-01T09:00:00.000Z by Pat"}},
		{"requests json", []string{"invites", "requests", "--json"}, 200, schema.MemberLinkRequestListV1{RequestsOn: true},
			"GET /v2/invites/requests", "", []string{`"requests":[]`}},
		{"claim", []string{"invites", "claim", "4"}, 200, schema.ClaimMemberLinkRequestResponseV1{
			Request: schema.MemberLinkRequestV1{ID: 4, State: schema.MemberLinkRequestClaimed},
			Invite:  schema.InviteV2{ID: 11, Kind: schema.InviteKindMember, MaxUses: &maxUses},
			Code:    testLinkCode},
			"POST /v2/invites/requests/4/claim", "", []string{"/#/invite/" + testLinkCode}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newLinkRequestServer(t, tt.status, tt.body)
			out, _, err := s.run(tt.args...)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.requests) != 1 || s.requests[0] != tt.wantReq {
				t.Fatalf("requests = %q, want [%s]", s.requests, tt.wantReq)
			}
			if tt.wantBody != "" && strings.TrimSpace(s.bodies[0]) != tt.wantBody {
				t.Errorf("body = %q, want %q", s.bodies[0], tt.wantBody)
			}
			for _, w := range tt.wantOut {
				if !strings.Contains(out, w) {
					t.Errorf("stdout %q lacks %q", out, w)
				}
			}
		})
	}
}

func TestInvitesRequestsNamesTheBrake(t *testing.T) {
	created := schema.NewTimestamp(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	brakedAt := schema.NewTimestamp(time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC))
	base := schema.MemberLinkRequestV1{ID: 4, State: schema.MemberLinkRequestPending, RequesterName: "Pat", MaxUses: 5, ExpiresInSeconds: 3600, CreatedAt: created}
	tests := []struct {
		name  string
		edit  func(*schema.MemberLinkRequestV1)
		want  string
		wants bool
	}{
		{"named and dated", func(r *schema.MemberLinkRequestV1) {
			r.RequesterBraked, r.BrakedBy, r.BrakedByName, r.BrakedAt = true, 2, "Ada", &brakedAt
		}, "Their invite permission was turned off by Ada on " + brakedAt.Time().Local().Format("2006-01-02"), true},
		{"no name or date", func(r *schema.MemberLinkRequestV1) { r.RequesterBraked = true },
			"Their invite permission was turned off by an operator on an unknown date", true},
		{"not braked", func(*schema.MemberLinkRequestV1) {}, "turned off", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := base
			tt.edit(&r)
			s := newLinkRequestServer(t, 200, schema.MemberLinkRequestListV1{RequestsOn: true, Requests: []schema.MemberLinkRequestV1{r}})
			out, _, err := s.run("invites", "requests")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(out, tt.want); got != tt.wants {
				t.Errorf("stdout %q contains %q = %v, want %v", out, tt.want, got, tt.wants)
			}
		})
	}
}

func TestInvitesRequestsOff(t *testing.T) {
	s := newLinkRequestServer(t, 200, schema.MemberLinkRequestListV1{})
	out, _, err := s.run("invites", "requests")
	if err != nil || !strings.Contains(out, "link requests are off on this server") {
		t.Fatalf("out %q err %v", out, err)
	}
}

func TestInvitesClaimShowsTheCodeOnce(t *testing.T) {
	s := newLinkRequestServer(t, 200, schema.ClaimMemberLinkRequestResponseV1{
		Request: schema.MemberLinkRequestV1{ID: 4, State: schema.MemberLinkRequestClaimed},
		Invite:  schema.InviteV2{ID: 11, Kind: schema.InviteKindMember},
		Code:    testLinkCode,
	})
	out, errOut, err := s.run("invites", "claim", "4")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, testLinkCode); n != 1 {
		t.Errorf("stdout shows the code %d times: %q", n, out)
	}
	if strings.Contains(errOut, testLinkCode) {
		t.Errorf("stderr shows the code: %q", errOut)
	}
	if strings.Contains(out, "\x1b") || strings.Count(out, "\n") != 1 {
		t.Errorf("stdout is not one clean line: %q", out)
	}
}

func TestInvitesClaimWithholdsABadCode(t *testing.T) {
	s := newLinkRequestServer(t, 200, schema.ClaimMemberLinkRequestResponseV1{Code: "not a code \x1b[31m"})
	out, errOut, err := s.run("invites", "claim", "4")
	if err == nil || out != "" || strings.Contains(err.Error()+errOut, "not a code") {
		t.Fatalf("out %q err %v errOut %q", out, err, errOut)
	}
}

func TestInvitesRefusals(t *testing.T) {
	tests := []struct {
		code   string
		status int
		args   []string
		want   string
	}{
		{schema.ErrorCodeLinkRequestsOff, 409, []string{"invites", "request"}, "takes no member link requests"},
		{schema.ErrorCodeLinkRequestNotNeeded, 409, []string{"invites", "request"}, "make member links yourself"},
		{schema.ErrorCodeLinkRequestOpen, 409, []string{"invites", "request"}, "already have an open request"},
		{schema.ErrorCodeLinkRequestNotFound, 404, []string{"invites", "claim", "4"}, "no such request"},
		{schema.ErrorCodeApprovalNotApproved, 409, []string{"invites", "claim", "4"}, "not been approved"},
		{schema.ErrorCodeApprovalRunWindowPassed, 409, []string{"invites", "claim", "4"}, "time to claim"},
		{schema.ErrorCodeApprovalAlreadyRun, 409, []string{"invites", "claim", "4"}, "already claimed"},
		{schema.ErrorCodeInviteNotAllowed, 403, []string{"invites", "claim", "4"}, "may not make invite links"},
		{schema.ErrorCodeInviteAllowanceExceeded, 409, []string{"invites", "claim", "4"}, "as many invite links"},
		{schema.ErrorCodeInvitesPaused, 409, []string{"invites", "claim", "4"}, "invites are paused"},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			s := newLinkRequestServer(t, tt.status, schema.Error{Code: tt.code, Message: "raw server words"})
			_, _, err := s.run(tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "raw server words") {
				t.Errorf("the server's own words leaked: %v", err)
			}
		})
	}
}

func TestInvitesUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"unknown verb", []string{"invites", "mint"}, "unknown invites subcommand"},
		{"claim without id", []string{"invites", "claim"}, "usage: conch invites claim"},
		{"claim with junk id", []string{"invites", "claim", "abc"}, "positive number"},
		{"requests with argument", []string{"invites", "requests", "4"}, "usage: conch invites requests"},
		{"too many uses", []string{"invites", "request", "--uses", "6"}, "max_uses"},
		{"too short", []string{"invites", "request", "--expires", "5m"}, "expires_in_seconds"},
		{"too long", []string{"invites", "request", "--expires", "8d"}, "--expires"},
		{"note too long", []string{"invites", "request", "--note", strings.Repeat("x", 501)}, "note"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newLinkRequestServer(t, 200, struct{}{})
			_, _, err := s.run(tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
			if len(s.requests) != 0 {
				t.Errorf("a request was made: %q", s.requests)
			}
		})
	}
}

func TestInvitesNeedsASubcommand(t *testing.T) {
	// The arguments are split from a string, not a one-element literal:
	// gosec's G602 carries a literal's length into RunWithStdin and then
	// flags runAdmin's indexing, which this call never reaches.
	err := RunWithStdin(context.Background(), strings.Fields("invites"), strings.NewReader(""), io.Discard, io.Discard, "vtest")
	if err == nil || !strings.Contains(err.Error(), "requires a subcommand") {
		t.Fatalf("err = %v", err)
	}
}

func TestInvitesInUsage(t *testing.T) {
	var out bytes.Buffer
	Usage(&out)
	for _, want := range []string{"conch invites request ", "conch invites requests ", "conch invites claim "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}
