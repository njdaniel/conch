package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// route is the conchd endpoint a check needs, probed only when the check
// fails, to tell a release that lacks it from one that broke it. Only the
// direct-message checks have one: they are the newest surface, and a
// release before it has no handler for these. A channel send, a tail or a
// whoami that fails is always a fail.
type route struct{ method, path string }

func dmRoutes(conv string) map[string]route {
	if conv == "" {
		conv = "0" // the router matches the pattern whatever the id
	}
	return map[string]route{
		"dm-open":    {http.MethodPost, "/v1/dms"},
		"dm-send":    {http.MethodPost, "/v1/dms/" + conv + "/messages"},
		"dm-history": {http.MethodGet, "/v1/dms/" + conv + "/messages"},
		"read-state": {http.MethodPut, "/v1/dms/" + conv + "/read-state"},
	}
}

// smoke is the protocol-level check of one CLI against one conchd that
// populate set up: the client's stated version, the server's, whoami, a
// channel send seen live by another member's tail, and a direct message
// opened, sent, read in history and marked read. Each check runs whatever
// came before it held or not; one that needs an earlier result it lacks says
// so. A failing check is then looked at for positive evidence that one side
// lacks it (missing).
func smoke(ctx context.Context, c client, srv *server, ann, bob person) []Check {
	var checks []Check
	add := func(name string, ok bool, format string, args ...any) {
		checks = append(checks, Check{Name: name, OK: ok, Detail: redact(fmt.Sprintf(format, args...), srv, ann, bob)})
	}
	fail := func(out, errOut string, err error) string {
		return fmt.Sprintf("%v: %s", err, strings.TrimSpace(out+" "+errOut))
	}

	// The versions the binaries state, beside the ones the matrix asked for.
	stated, errOut, err := c.run(ctx, ann, nil, []string{"version"})
	stated = strings.TrimSpace(stated)
	switch {
	case err != nil:
		add("client-version", false, "%s", fail(stated, errOut, err))
	default:
		add("client-version", stated == c.version, "conch version states %q; the matrix ran it as %s", stated, c.version)
	}
	if h, err := srv.health(ctx); err != nil {
		add("server-version", false, "/healthz: %v", err)
	} else {
		add("server-version", h.Version == srv.version, "/healthz states %q, status %q; the matrix ran it as %s", h.Version, h.Status, srv.version)
	}

	out, errOut, err := c.run(ctx, ann, srv, []string{"whoami"})
	if err != nil {
		add("whoami", false, "%s", fail(out, errOut, err))
	} else {
		ok := strings.Contains(out, "name: ann")
		add("whoami", ok, "%s", firstLines(out, 4))
	}

	sendOK, tailDetail, seen := sendAndTail(ctx, c, srv, ann, bob)
	add("send", sendOK, "%s", tailDetail.send)
	add("tail", seen, "%s", tailDetail.tail)

	// Direct messages: ann opens and sends, bob reads and marks read.
	out, errOut, err = c.run(ctx, ann, srv, []string{"dm", "open"}, strconv.FormatInt(bob.id, 10))
	conv := ""
	if err != nil {
		add("dm-open", false, "%s", fail(out, errOut, err))
	} else {
		f := strings.Fields(out)
		if len(f) > 0 {
			if _, perr := strconv.ParseInt(f[0], 10, 64); perr == nil {
				conv = f[0]
			}
		}
		add("dm-open", conv != "", "%s", firstLines(out, 1))
	}
	msgID := ""
	if conv == "" {
		add("dm-send", false, "%s", noConversation)
		add("dm-history", false, "%s", noConversation)
		add("read-state", false, "%s", noConversation)
	} else {
		dmText := fmt.Sprintf("compat direct message %d", time.Now().UnixNano())
		out, errOut, err = c.run(ctx, ann, srv, []string{"dm", "send"}, conv, dmText)
		if err != nil {
			add("dm-send", false, "%s", fail(out, errOut, err))
		} else {
			id := strings.TrimSpace(out)
			if _, perr := strconv.ParseInt(id, 10, 64); perr == nil {
				msgID = id
			}
			add("dm-send", msgID != "", "message id %q", id)
		}
		out, errOut, err = c.run(ctx, bob, srv, []string{"dm", "history"}, conv)
		if err != nil {
			add("dm-history", false, "%s", fail(out, errOut, err))
		} else {
			add("dm-history", strings.Contains(out, dmText), "bob's history: %s", firstLines(out, 3))
		}
		checks = append(checks, readState(ctx, c, srv, ann, bob, conv, msgID))
	}

	routes := dmRoutes(conv)
	for i := range checks {
		ch := &checks[i]
		if ch.OK {
			continue
		}
		if cliUnknownCommand(ch.Detail) {
			ch.MissingIn = c.version
			ch.Detail += fmt.Sprintf("; conch %s has no such command", c.version)
			continue
		}
		if r, ok := routes[ch.Name]; ok {
			if missing, what := srv.routeMissing(ctx, bob.token, r.method, r.path); missing {
				ch.MissingIn = srv.version
				ch.Detail += fmt.Sprintf("; conchd %s has no handler: %s", srv.version, what)
			}
		}
	}
	return skippedForMissingCLI(checks, c.version)
}

// noConversation is the detail of a DM check that never ran because dm open
// gave no conversation.
const noConversation = "no conversation: dm open did not give one"

// skippedForMissingCLI marks the DM checks that were skipped for want of a
// conversation absent in the client's version, when dm open failed because
// that CLI has no dm command: they could not have run with it. A DM check
// skipped because dm open failed for any other reason stays as it is (a
// fail).
func skippedForMissingCLI(checks []Check, clientVersion string) []Check {
	cliLacksDM := false
	for _, ch := range checks {
		if ch.Name == "dm-open" && !ch.OK && ch.MissingIn == clientVersion {
			cliLacksDM = true
		}
	}
	if !cliLacksDM {
		return checks
	}
	for i := range checks {
		ch := &checks[i]
		if !ch.OK && ch.MissingIn == "" && ch.Detail == noConversation {
			ch.MissingIn = clientVersion
			ch.Detail += fmt.Sprintf("; not run: conch %s has no dm command", clientVersion)
		}
	}
	return checks
}

type sendTail struct{ send, tail string }

// sendAndTail starts bob's tail, then has ann send until the tail shows one
// of her messages, up to three times: the tail says nothing when its stream
// is up, so a send can beat it.
func sendAndTail(ctx context.Context, c client, srv *server, ann, bob person) (bool, sendTail, bool) {
	t, err := c.startTail(ctx, bob, srv)
	if err != nil {
		d := fmt.Sprintf("conch tail did not start: %v", err)
		return false, sendTail{d, d}, false
	}
	defer t.stop()
	time.Sleep(time.Second)
	var d sendTail
	for attempt := 1; attempt <= 3; attempt++ {
		text := fmt.Sprintf("compat channel message %d", time.Now().UnixNano())
		out, errOut, err := c.run(ctx, ann, srv, []string{"send"}, channel, text)
		if err != nil {
			d.send = fmt.Sprintf("%v: %s", err, strings.TrimSpace(out+" "+errOut))
			d.tail = "nothing was sent for bob's tail to show"
			return false, d, false
		}
		d.send = "ok"
		if t.waitFor(text, 5*time.Second) {
			d.tail = fmt.Sprintf("bob's tail showed the message (send %d of 3): %s", attempt, firstLines(t.text(), 1))
			return true, d, true
		}
	}
	d.tail = "bob's tail showed none of 3 messages in 5s each: " + firstLines(t.text(), 3)
	return true, d, false
}

// readState has bob mark ann's message read and checks his unread count
// goes from 1 to 0.
func readState(ctx context.Context, c client, srv *server, ann, bob person, conv, msgID string) Check {
	ch := Check{Name: "read-state"}
	if msgID == "" {
		ch.Detail = "no message id: dm send did not give one"
		return ch
	}
	before, beforeErrOut, beforeErr := c.run(ctx, bob, srv, []string{"dm", "list"})
	if beforeErr != nil {
		before = fmt.Sprintf("(dm list: %v: %s)", beforeErr, strings.TrimSpace(before+" "+beforeErrOut))
	}
	out, errOut, err := c.run(ctx, bob, srv, []string{"dm", "mark-read"}, conv, msgID)
	if err != nil {
		ch.Detail = redact(fmt.Sprintf("%v: %s", err, strings.TrimSpace(out+" "+errOut)), srv, ann, bob)
		return ch
	}
	after, errOut, err := c.run(ctx, bob, srv, []string{"dm", "list"})
	ch.OK = err == nil && strings.Contains(before, "1 unread") && strings.Contains(after, conv) && strings.Contains(after, " 0 unread")
	ch.Detail = redact(fmt.Sprintf("before: %s; mark-read: %s; after: %s %s",
		firstLines(before, 1), strings.TrimSpace(out), firstLines(after, 1), strings.TrimSpace(errOut)), srv, ann, bob)
	return ch
}

// cliUnknownRE is the CLI's own refusal of a command it does not have:
// "unknown command" or "unknown dm subcommand", or the usage text it prints
// for a top-level word it does not know.
var cliUnknownRE = regexp.MustCompile(`unknown (\w+ )?(sub)?command|conch — the Conch command-line client`)

func cliUnknownCommand(detail string) bool { return cliUnknownRE.MatchString(detail) }

// migrationChecks are run after the candidate conchd took over a previous
// release's database: it started, ann's old sign-in still works, the
// message written under the old release is still there, and a new one can
// be sent.
func migrationChecks(ctx context.Context, c client, srv *server, ann, bob person, oldText string) []Check {
	var checks []Check
	add := func(name string, ok bool, format string, args ...any) {
		checks = append(checks, Check{Name: name, OK: ok, Detail: redact(fmt.Sprintf(format, args...), srv, ann, bob)})
	}
	if h, err := srv.health(ctx); err != nil {
		add("upgrade-starts", false, "/healthz: %v", err)
	} else {
		add("upgrade-starts", h.Version == srv.version && h.DB == "ok", "/healthz states %q, db %q", h.Version, h.DB)
	}
	out, errOut, err := c.run(ctx, ann, srv, []string{"whoami"})
	add("whoami", err == nil && strings.Contains(out, "name: ann"), "%s %s", firstLines(out, 1), strings.TrimSpace(errOut))
	word := oldText[strings.LastIndex(oldText, " ")+1:]
	out, errOut, err = c.run(ctx, bob, srv, []string{"search"}, channel, word)
	add("history-kept", err == nil && strings.Contains(out, oldText), "search %s: %s %s", word, firstLines(out, 1), strings.TrimSpace(errOut))
	out, errOut, err = c.run(ctx, ann, srv, []string{"send"}, channel, "compat after the upgrade")
	add("send", err == nil, "%s %s", firstLines(out, 1), strings.TrimSpace(errOut))
	return checks
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, " / ")
}

// redact keeps every token of the run out of the evidence.
func redact(s string, srv *server, people ...person) string {
	if srv != nil && srv.op != "" {
		s = strings.ReplaceAll(s, srv.op, "[operator token]")
	}
	for _, p := range people {
		if p.token != "" {
			s = strings.ReplaceAll(s, p.token, "["+p.name+"'s token]")
		}
	}
	return s
}
