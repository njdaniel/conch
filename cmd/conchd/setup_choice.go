package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/setupchoice"
	"github.com/njdaniel/conch/pkg/schema"
)

// The setup choice at bootstrap (Permissions V2 B1b, issue #2675,
// docs/design/permissions-v2/03-design.md §4.1): --members open|restricted
// on `conchd bootstrap-operator` and `conchd operator bootstrap`. The choice
// is made in the bootstrap's own transaction through the store's setup
// write (store.BootstrapOptions.Members), the rules of PUT
// /v1/permissions/setup: the new owner chooses, only while the choice is
// pending, every cell written, setup_chosen audited.
//
//   - With the flag, the chosen description is printed and the choice made;
//     on a database whose choice is not pending, the bootstrap is refused
//     and nothing is written.
//   - With no flag, on a terminal, on a pending database, both descriptions
//     are printed in full and the person is asked.
//   - With no flag and no terminal, the choice stays pending and one line
//     says so: a script never answers for the owner.

// membersFlagUsage is the --members flag's help.
const membersFlagUsage = "open or restricted: what members can do (the setup choice); restricted hides the member directory from members. Without it a terminal is asked, and a script leaves the choice to the owner"

// setupTerminal is the reader a bootstrap asks on, and whether it is a
// terminal. Tests replace it.
var setupTerminal = func() (io.Reader, bool) {
	return os.Stdin, term.IsTerminal(int(os.Stdin.Fd())) //nolint:gosec // fds fit in int
}

// parseMembers checks --members before anything is opened or written: ""
// when it was not given.
func parseMembers(cmd, raw string, given bool) (schema.SetupChoice, error) {
	if !given {
		return "", nil
	}
	c := schema.SetupChoice(raw)
	if !c.Choosable() {
		return "", fmt.Errorf("%s: --members must be open or restricted; nothing changed", cmd)
	}
	return c, nil
}

// chooseMembers decides the setup choice a bootstrap makes on st: the flag's,
// or on a terminal the person's answer, or "" to leave it as it is. It
// prints both descriptions before it asks. With a flag on a database whose
// choice is not pending it refuses, before anything is written (the store
// refuses it again inside the bootstrap's transaction).
func chooseMembers(ctx context.Context, cmd string, st *store.Store, flagged schema.SetupChoice, stderr io.Writer) (schema.SetupChoice, error) {
	rec, err := st.SetupChoice(ctx)
	if err != nil {
		return "", fmt.Errorf("%s: %w", cmd, err)
	}
	if flagged != "" {
		if rec.Choice != schema.SetupChoicePending {
			return "", setupChosenRefusal(cmd, rec.Choice)
		}
		return flagged, nil
	}
	if rec.Choice != schema.SetupChoicePending {
		return "", nil
	}
	in, tty := setupTerminal()
	if !tty {
		return "", nil
	}
	_, _ = fmt.Fprintf(stderr, "What can members do on this server? You choose once; after it, permissions change with `conch admin permissions`.\n%s", setupchoice.Both())
	r := bufio.NewReader(in)
	for {
		_, _ = fmt.Fprint(stderr, "Members [open/restricted]: ")
		line, err := r.ReadString('\n')
		answer := schema.SetupChoice(strings.ToLower(strings.TrimSpace(line)))
		if answer.Choosable() {
			return answer, nil
		}
		if err != nil {
			return "", fmt.Errorf("%s: no setup choice was given; nothing changed (pass --members open|restricted)", cmd)
		}
		_, _ = fmt.Fprintln(stderr, "Type open or restricted.")
	}
}

// setupChosenRefusal is what --members says on a database whose choice is
// not pending.
func setupChosenRefusal(cmd string, now schema.SetupChoice) error {
	return fmt.Errorf("%s: the setup choice on this database is already %s, so --members is refused; nothing changed (change permissions with `conch admin permissions`)", cmd, now)
}

// reportMembers says what became of the setup choice after a bootstrap that
// succeeded: the choice made, with its description, or, on a database still
// pending, the one-line notice that the owner will be asked.
func reportMembers(st *store.Store, choice schema.SetupChoice, res store.SetupChoiceWrite, stderr io.Writer) {
	if choice == "" {
		rec, err := st.SetupChoice(context.Background())
		if err == nil && rec.Choice == schema.SetupChoicePending {
			_, _ = fmt.Fprintln(stderr, "note: the setup choice is pending: members can do what the defaults allow (open) until an owner chooses open or restricted, at first sign-in or with `conch admin permissions setup`")
		}
		return
	}
	_, _ = fmt.Fprintf(stderr, "members: %s: %s\n", choice, setupchoice.Description(choice))
	if len(res.Clamped) > 0 {
		names := make([]string, len(res.Clamped))
		for i, p := range res.Clamped {
			names[i] = string(p)
		}
		_, _ = fmt.Fprintf(stderr, "note: kept off for members because it is off for operators: %s\n", strings.Join(names, ", "))
	}
}

// isSetupChosen reports whether err is the store's refusal of a choice no
// longer pending.
func isSetupChosen(err error) bool { return errors.Is(err, store.ErrSetupAlreadyChosen) }
