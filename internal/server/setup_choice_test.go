package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// The setup choice on the wire (Permissions V2 B1, issue #2674,
// docs/design/permissions-v2/03-design.md §4.1): GET /v1/permissions and the
// admin door's get_permissions report the stored choice, so a client knows
// whether to ask the owner, and no route decides anything on it (B1
// criterion 6).
func TestSetupChoiceReportedNotDecided(t *testing.T) {
	d := newDoorFixture(t, schema.PermChangeServerSettings)

	setChoice := func(choice schema.SetupChoice) {
		t.Helper()
		var by, at any
		switch choice {
		case schema.SetupChoiceOpen, schema.SetupChoiceRestricted:
			by, at = d.root.ID, int64(100)
		case schema.SetupChoiceExisting:
			at = int64(100)
		}
		if _, err := d.db.Exec(`UPDATE setup_choice SET choice = ?, chosen_by = ?, chosen_at = ? WHERE id = 1`,
			string(choice), by, at); err != nil {
			t.Fatalf("set the choice %s: %v", choice, err)
		}
	}
	// outcomes is what a set of routes answer: the status of each, and the
	// body of those whose body says what someone holds.
	outcomes := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, r := range []struct {
			name, method, path, tok, body string
			keepBody                      bool
		}{
			{"owner whoami", http.MethodGet, "/v1/whoami", d.rootTok, "", true},
			{"member whoami", http.MethodGet, "/v1/whoami", d.aliceTok, "", true},
			{"member reads the permissions", http.MethodGet, "/v1/permissions", d.aliceTok, "", false},
			{"agent reads the permissions directly", http.MethodGet, "/v1/permissions", d.agentTok, "", false},
			{"member sets a cell", http.MethodPut, "/v1/permissions", d.aliceTok,
				`{"revision":1,"changes":[{"permission":"use_voice","role":"member","granted":false}]}`, false},
			{"stale revision", http.MethodPut, "/v1/permissions", d.rootTok,
				`{"revision":99,"changes":[{"permission":"use_voice","role":"member","granted":false}]}`, false},
			{"member reads the join settings", http.MethodGet, "/v1/join/settings", d.aliceTok, "", false},
		} {
			rec := d.do(t, r.method, r.path, r.tok, r.body)
			v := fmt.Sprint(rec.Code)
			if r.keepBody {
				v += " " + rec.Body.String()
			}
			out[r.name] = v
		}
		return out
	}
	// read is the permissions answer through REST, as the owner, and through
	// the admin door, as the AI administrator.
	read := func() (rest, door schema.PermissionsResponseV1) {
		t.Helper()
		rec := d.do(t, http.MethodGet, "/v1/permissions", d.rootTok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /v1/permissions = %d %s", rec.Code, rec.Body)
		}
		rest = decodeBody[schema.PermissionsResponseV1](t, rec)
		rec = d.do(t, http.MethodPost, "/v1/admin/actions", d.agentTok, submitBody(schema.AdminActionGetPermissions, nil, `{}`, ""))
		result := decodeBody[schema.AdminActionResultV1](t, rec)
		if rec.Code != http.StatusOK || result.Status != schema.AdminActionRan || result.HTTPStatus != http.StatusOK {
			t.Fatalf("get_permissions = %d %+v", rec.Code, result)
		}
		if err := json.Unmarshal(result.Result, &door); err != nil {
			t.Fatalf("get_permissions result: %v", err)
		}
		return rest, door
	}

	// A test server's database is new: pending.
	rest, door := read()
	if rest.SetupChoice != schema.SetupChoicePending || door.SetupChoice != schema.SetupChoicePending {
		t.Fatalf("setup_choice = %q over REST, %q through the door; want pending", rest.SetupChoice, door.SetupChoice)
	}
	wantOutcomes := outcomes()
	base := rest
	base.SetupChoice = ""

	for _, choice := range []schema.SetupChoice{
		schema.SetupChoiceOpen, schema.SetupChoiceRestricted, schema.SetupChoiceExisting, schema.SetupChoicePending,
	} {
		t.Run(string(choice), func(t *testing.T) {
			setChoice(choice)
			rest, door := read()
			if rest.SetupChoice != choice || door.SetupChoice != choice {
				t.Errorf("setup_choice = %q over REST, %q through the door; want %s", rest.SetupChoice, door.SetupChoice, choice)
			}
			// Everything else in the answer is as it was.
			rest.SetupChoice = ""
			if !reflect.DeepEqual(rest, base) {
				t.Errorf("the answer under %s = %+v,\nwant %+v", choice, rest, base)
			}
			if got := outcomes(); !reflect.DeepEqual(got, wantOutcomes) {
				for k, v := range wantOutcomes {
					if got[k] != v {
						t.Errorf("%s under %s = %s, want %s", k, choice, got[k], v)
					}
				}
			}
		})
	}
}
