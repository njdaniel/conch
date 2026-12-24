package cli

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// moreLine is the line that ends a page with more after it.
var moreLine = regexp.MustCompile(`(?m)^more: run again with --before (\d+)$`)

// `conch admin audit permissions` pages through the view against a real
// server: each page is at most --limit rows, newest first, and its last line
// gives the --before of the next, until a page has none.
func TestAdminAuditPermissionsPages(t *testing.T) {
	e := newAdminEnv(t)
	id := strconv.FormatInt(e.memberID, 10)
	// Three role changes: three principal_role_changed rows, in the
	// permissions category.
	for _, role := range []string{"operator", "member", "operator"} {
		if _, _, err := e.admin(t, e.operatorToken, "", "principal", "role", id, role); err != nil {
			t.Fatalf("role %s: %v", role, err)
		}
	}
	var ids []int64
	args := []string{"audit", "permissions", "--category", "permissions", "--limit", "1"}
	for n := 0; ; n++ {
		if n > 20 {
			t.Fatal("the pages do not end")
		}
		out, _, err := e.admin(t, e.operatorToken, "", args...)
		if err != nil {
			t.Fatalf("page %d: %v", n, err)
		}
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		for _, l := range lines {
			if !strings.Contains(l, " actor ") {
				continue
			}
			rowID, err := strconv.ParseInt(strings.Fields(l)[0], 10, 64)
			if err != nil {
				t.Fatalf("row line %q", l)
			}
			ids = append(ids, rowID)
		}
		if !strings.Contains(out, "members created 0 channel(s) in the last 7 days\n") {
			t.Errorf("page %d has no activity line: %q", n, out)
		}
		m := moreLine.FindStringSubmatch(out)
		if m == nil {
			break
		}
		args = []string{"audit", "permissions", "--category", "permissions", "--limit", "1", "--before", m[1]}
	}
	roleRows := 0
	for i, rowID := range ids {
		if i > 0 && rowID >= ids[i-1] {
			t.Errorf("rows not newest first: %v", ids)
		}
	}
	out, _, err := e.admin(t, e.operatorToken, "", "audit", "permissions", "--category", "permissions", "--limit", "200")
	if err != nil {
		t.Fatal(err)
	}
	roleRows = strings.Count(out, " principal_role_changed actor ")
	if roleRows != 3 || len(ids) < 3 || moreLine.MatchString(out) {
		t.Errorf("one page of 200: %d role rows, paged %d rows, output %q", roleRows, len(ids), out)
	}

	// --json prints the server's page.
	out, _, err = e.admin(t, e.operatorToken, "", "audit", "permissions", "--category", "permissions", "--limit", "2", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var page schema.PermissionAuditPageV1
	if err := json.Unmarshal([]byte(out), &page); err != nil {
		t.Fatalf("--json output %q: %v", out, err)
	}
	if page.Category != schema.PermissionAuditPermissions || len(page.Events) != 2 || page.NextBefore == 0 || page.Activity == nil {
		t.Errorf("--json page = %+v", page)
	}

	// An empty category says so.
	out, _, err = e.admin(t, e.operatorToken, "", "audit", "permissions", "--category", "temporary_rooms")
	if err != nil || !strings.HasPrefix(out, "no temporary_rooms rows\n") || moreLine.MatchString(out) {
		t.Errorf("empty category = %q, %v", out, err)
	}

	// A member is refused in this client's words.
	if _, _, err := e.admin(t, e.memberToken, "", "audit", "permissions"); err == nil || !strings.Contains(err.Error(), "read_audit_log") {
		t.Errorf("a member's read = %v, want the refusal naming read_audit_log", err)
	}
}

// Flags the server would refuse are refused before any request.
func TestAdminAuditPermissionsFlags(t *testing.T) {
	isolateConfig(t)
	t.Setenv("CONCH_TOKEN", "conch_"+strings.Repeat("a", 43))
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"--category", "nope"}, "--category must be one of"},
		{[]string{"--limit", "0"}, "--limit must be between 1 and 200"},
		{[]string{"--limit", "201"}, "--limit must be between 1 and 200"},
		{[]string{"--before", "0"}, "--before must be a positive"},
		{[]string{"--before", "-4"}, "--before must be a positive"},
		{[]string{"extra"}, "usage"},
	} {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			// The server is a port nothing listens on: a request would fail
			// with a connection error, not the flag's.
			_, _, err := runCLI(t, "", append([]string{"admin", "audit", "permissions", "--server", "http://127.0.0.1:1"}, tt.args...)...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}
