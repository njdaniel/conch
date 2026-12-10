package main

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/setupchoice"
	"github.com/njdaniel/conch/pkg/schema"
)

// The bootstrap's --members (Permissions V2 B1b, issue #2675, B1 criterion
// 11): the six cases, for both bootstrap commands.

// bootstrapCommands are the two commands that take --members, each run with
// the data directory, the extra arguments and the operator's name.
var bootstrapCommands = []struct {
	name string
	run  func(dir string, extra []string, stdout, stderr io.Writer) error
}{
	{"bootstrap-operator", func(dir string, extra []string, stdout, stderr io.Writer) error {
		return runBootstrapOperator(append([]string{"--data", dir, "--name", "root"}, extra...), stdout, stderr)
	}},
	{"operator bootstrap", func(dir string, extra []string, stdout, stderr io.Writer) error {
		return runOperator(append(append([]string{"bootstrap", "--data", dir}, extra...), "root"), stdout, stderr)
	}},
}

// withTerminal makes the bootstrap's terminal answer input, or no terminal.
func withTerminal(t *testing.T, tty bool, input string) {
	t.Helper()
	old := setupTerminal
	setupTerminal = func() (io.Reader, bool) { return strings.NewReader(input), tty }
	t.Cleanup(func() { setupTerminal = old })
}

// setupState is what a data directory holds after a bootstrap: its setup
// choice, its operators, its cell rows and its setup_chosen rows. A
// directory with no database reads as nothing.
type setupState struct {
	choice                 schema.SetupChoice
	operators, cells, rows int
}

func readSetupState(t *testing.T, dir string) setupState {
	t.Helper()
	path := filepath.Join(dir, "conch.db")
	if _, err := os.Stat(path); err != nil {
		return setupState{}
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var s setupState
	var choice string
	for _, q := range []struct {
		query string
		dest  any
	}{
		{`SELECT choice FROM setup_choice WHERE id = 1`, &choice},
		{`SELECT COUNT(*) FROM principals WHERE role = 'operator'`, &s.operators},
		{`SELECT COUNT(*) FROM role_permissions`, &s.cells},
		{`SELECT COUNT(*) FROM audit_events WHERE action = 'setup_chosen'`, &s.rows},
	} {
		if err := db.QueryRow(q.query).Scan(q.dest); err != nil {
			t.Fatalf("%s: %v", q.query, err)
		}
	}
	s.choice = schema.SetupChoice(choice)
	return s
}

// configurableCells is the number of cells a setup choice writes a row for.
func configurableCells() int {
	n := 0
	for _, p := range schema.Permissions {
		for _, r := range []schema.PermissionRole{schema.PermissionRoleMember, schema.PermissionRoleOperator} {
			if fixed, _ := p.Fixed(r); !fixed {
				n++
			}
		}
	}
	return n
}

func TestBootstrapMembersFlag(t *testing.T) {
	both := []string{setupchoice.Description(schema.SetupChoiceOpen), setupchoice.Description(schema.SetupChoiceRestricted), setupchoice.DirectorySentence}
	const notice = "note: the setup choice is pending"
	for _, cmd := range bootstrapCommands {
		for _, tt := range []struct {
			name string
			args []string
			// tty and input are the terminal's.
			tty   bool
			input string
			// prior is a choice already on the database, "" for a new one.
			prior      schema.SetupChoice
			wantErr    string
			wantStderr []string
			notStderr  []string
			want       setupState
		}{
			{name: "open", args: []string{"--members", "open"},
				wantStderr: []string{"members: open: " + setupchoice.Description(schema.SetupChoiceOpen)}, notStderr: []string{notice},
				want: setupState{choice: schema.SetupChoiceOpen, operators: 1, cells: configurableCells(), rows: 1}},
			{name: "restricted", args: []string{"--members", "restricted"},
				wantStderr: []string{"members: restricted: " + setupchoice.Description(schema.SetupChoiceRestricted), setupchoice.DirectorySentence},
				notStderr:  []string{notice},
				want:       setupState{choice: schema.SetupChoiceRestricted, operators: 1, cells: configurableCells(), rows: 1}},
			{name: "no flag on a terminal asks after both descriptions", tty: true, input: "maybe\nrestricted\n",
				wantStderr: append([]string{"Members [open/restricted]: ", "Type open or restricted."}, both...), notStderr: []string{notice},
				want: setupState{choice: schema.SetupChoiceRestricted, operators: 1, cells: configurableCells(), rows: 1}},
			{name: "no answer on a terminal writes nothing", tty: true, input: "",
				wantErr: "no setup choice was given; nothing changed", wantStderr: both,
				want: setupState{choice: schema.SetupChoicePending}},
			{name: "no flag and no terminal stays pending with a notice",
				wantStderr: []string{notice}, notStderr: []string{"Members [open/restricted]"},
				want: setupState{choice: schema.SetupChoicePending, operators: 1}},
			{name: "an invalid value is refused before anything is written", args: []string{"--members", "private"},
				wantErr: "--members must be open or restricted; nothing changed", want: setupState{}},
			{name: "an empty value is refused", args: []string{"--members", ""},
				wantErr: "--members must be open or restricted; nothing changed", want: setupState{}},
			{name: "the flag on an existing database is refused", args: []string{"--members", "open"}, prior: schema.SetupChoiceExisting,
				wantErr: "already existing, so --members is refused; nothing changed", want: setupState{choice: schema.SetupChoiceExisting}},
			{name: "a terminal is not asked on an existing database", tty: true, input: "open\n", prior: schema.SetupChoiceExisting,
				notStderr: []string{"Members [open/restricted]", notice}, want: setupState{choice: schema.SetupChoiceExisting, operators: 1}},
		} {
			t.Run(cmd.name+"/"+tt.name, func(t *testing.T) {
				withTerminal(t, tt.tty, tt.input)
				dir := t.TempDir()
				if tt.prior != "" {
					st, err := store.Open(context.Background(), filepath.Join(dir, "conch.db"))
					if err != nil {
						t.Fatal(err)
					}
					_ = st.Close()
					db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "conch.db"))
					if err != nil {
						t.Fatal(err)
					}
					if _, err := db.Exec(`UPDATE setup_choice SET choice = ?, chosen_at = 1 WHERE id = 1`, string(tt.prior)); err != nil {
						t.Fatal(err)
					}
					_ = db.Close()
				}
				var out, errOut bytes.Buffer
				err := cmd.run(dir, tt.args, &out, &errOut)
				if tt.wantErr == "" && err != nil {
					t.Fatalf("bootstrap: %v\n%s", err, errOut.String())
				}
				if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				for _, frag := range tt.wantStderr {
					if !strings.Contains(errOut.String(), frag) {
						t.Errorf("stderr = %q, want it to contain %q", errOut.String(), frag)
					}
				}
				for _, frag := range tt.notStderr {
					if strings.Contains(errOut.String(), frag) {
						t.Errorf("stderr = %q, must not contain %q", errOut.String(), frag)
					}
				}
				if tt.wantErr != "" && out.Len() != 0 {
					t.Errorf("stdout = %q on a refusal, want nothing (no token)", out.String())
				}
				if got := readSetupState(t, dir); got != tt.want {
					t.Errorf("after: %+v, want %+v", got, tt.want)
				}
			})
		}
	}
}
