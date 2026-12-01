package main

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// smoke is the protocol-level check of one CLI against one conchd that
// populate set up: the client's stated version, the server's, whoami, a
// channel send seen live by another member's tail, and a direct message
// opened, sent, read in history and marked read. Each check runs whatever
// came before it held or not; one that needs an earlier result it lacks says
// so.
func smoke(ctx context.Context, c client, srv *server, ann, bob person) []Check {
	var checks []Check
	add := func(name string, ok bool, format string, args ...any) {
		checks = append(checks, Check{Name: name, OK: ok, Detail: redact(fmt.Sprintf(format, args...), srv, ann, bob)})
	}
	fail := func(out, errOut string, err error) string {
		return fmt.Sprintf("%v: %s", err, strings.TrimSpace(out+" "+errOut))
	}

	// The versions the binaries state, beside the ones the matrix asked for.
	stated, errOut, err := c.run(ctx, ann, srv, []string{"version"})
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

	// tail first, as bob, so the send below arrives on a live stream.
	text := fmt.Sprintf("compat channel message %d", time.Now().UnixNano())
	t, err := c.startTail(ctx, bob, srv)
	if err != nil {
		add("send", false, "conch tail did not start: %v", err)
		add("tail", false, "conch tail did not start: %v", err)
	} else {
		// The stream says nothing when it is up; give it a moment.
		time.Sleep(1500 * time.Millisecond)
		out, errOut, err = c.run(ctx, ann, srv, []string{"send"}, channel, text)
		add("send", err == nil, "%s", orOK(err, fail(out, errOut, err)))
		seen := t.waitFor(text, 10*time.Second)
		t.stop()
		add("tail", seen, "bob's tail %s: %s", map[bool]string{true: "showed the message", false: "did not show the message in 10s"}[seen], firstLines(t.text(), 3))
	}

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
	if conv == "" {
		add("dm-send", false, "no conversation: dm open did not give one")
		add("dm-history", false, "no conversation: dm open did not give one")
		add("read-state", false, "no conversation: dm open did not give one")
		return checks
	}
	dmText := fmt.Sprintf("compat direct message %d", time.Now().UnixNano())
	out, errOut, err = c.run(ctx, ann, srv, []string{"dm", "send"}, conv, dmText)
	msgID := ""
	if err != nil {
		add("dm-send", false, "%s", fail(out, errOut, err))
	} else {
		msgID = strings.TrimSpace(out)
		_, perr := strconv.ParseInt(msgID, 10, 64)
		add("dm-send", perr == nil, "message id %q", msgID)
	}
	out, errOut, err = c.run(ctx, bob, srv, []string{"dm", "history"}, conv)
	if err != nil {
		add("dm-history", false, "%s", fail(out, errOut, err))
	} else {
		add("dm-history", strings.Contains(out, dmText), "bob's history: %s", firstLines(out, 3))
	}
	if msgID == "" {
		add("read-state", false, "no message id: dm send did not give one")
		return checks
	}
	before, _, _ := c.run(ctx, bob, srv, []string{"dm", "list"})
	out, errOut, err = c.run(ctx, bob, srv, []string{"dm", "mark-read"}, conv, msgID)
	if err != nil {
		add("read-state", false, "%s", fail(out, errOut, err))
		return checks
	}
	after, errOut, err := c.run(ctx, bob, srv, []string{"dm", "list"})
	ok := err == nil && strings.Contains(before, "1 unread") && strings.Contains(after, conv) && strings.Contains(after, " 0 unread")
	add("read-state", ok, "before: %s; mark-read: %s; after: %s %s",
		firstLines(before, 1), strings.TrimSpace(out), firstLines(after, 1), strings.TrimSpace(errOut))
	return checks
}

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

func orOK(err error, detail string) string {
	if err == nil {
		return "ok"
	}
	return detail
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
