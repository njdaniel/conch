package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// p316Reactions checks a real conchd, the browser participant's public API,
// the real TUI on a pseudo-terminal, and the scriptable reactor listing.
func (s *suite) p316Reactions() (err error) {
	var events *eventFeed
	var messageID int64
	defer func() {
		if err != nil {
			err = fmt.Errorf("%w\nTUI screen of %s:\n%s\n%s", err, s.tuiA.part,
				s.r.redact(dump(s.tuiA.rows())), s.reactionEventLog(messageID, events))
		}
	}()

	// Observe conchd's live frames independently, using the same principal as
	// the TUI. The probe is subscribed before the browser sends its reaction.
	events, err = s.followEvents(partNick, chGeneral)
	if err != nil {
		return fmt.Errorf("open reaction event probe: %w", err)
	}
	messages, err := s.history(partBrowser, chGeneral, 0)
	if err != nil {
		return fmt.Errorf("find a message for reactions: %w", err)
	}
	if len(messages) == 0 {
		return errors.New("find a message for reactions: browser history is empty")
	}
	messageID = messages[len(messages)-1].ID
	if err := s.tuiA.selectChannel(chGeneral); err != nil {
		return err
	}
	summaryPath := "/v2/channels/" + chGeneral + "/messages/" + strconv.FormatInt(messageID, 10) + "/reactions"
	path := summaryPath + "/" + url.PathEscape("👍")
	browser := s.as(partBrowser)
	var summary schema.ReactionSummaryV1
	if err := browser.call(http.MethodPut, path, nil, &summary); err != nil {
		return fmt.Errorf("browser set: %w", err)
	}
	if err := reactionCount(summary, 1, true); err != nil {
		return fmt.Errorf("browser's first summary: %w", err)
	}
	if err := s.tuiA.awaitScreen("the browser's reaction", 10*time.Second, func(rows []string) bool {
		return showing(rows, "👍 x1")
	}); err != nil {
		return err
	}
	if err := s.until("conchd's reaction frame for the browser's write", 10*time.Second, func() (bool, error) {
		for _, frame := range events.reactionsSeen() {
			if frame.MessageID == messageID && reactionCount(frame, 1, false) == nil {
				return true, nil
			}
		}
		return false, events.closed()
	}); err != nil {
		return err
	}
	if err := s.tuiA.press(keyCtrlR); err != nil {
		return err
	}
	if err := s.tuiA.typeText(":+1:"); err != nil {
		return err
	}
	if err := s.tuiA.press(keyEnter); err != nil {
		return err
	}
	if err := s.tuiA.awaitScreen("the terminal's own reaction and count", 10*time.Second, func(rows []string) bool {
		return showing(rows, "👍 x2 (you)")
	}); err != nil {
		return err
	}
	if err := browser.call(http.MethodGet, summaryPath, nil, &summary); err != nil {
		return fmt.Errorf("browser read after terminal set: %w", err)
	}
	if err := reactionCount(summary, 2, true); err != nil {
		return fmt.Errorf("browser and TUI disagree after terminal set: %w", err)
	}
	out, err := s.cli("reactions", "--text", chGeneral, strconv.FormatInt(messageID, 10), ":+1:")
	if err != nil {
		return err
	}
	for _, want := range []string{":thumbsup: 2 you", "nick-test", "browser-test"} {
		if !strings.Contains(out, want) {
			return fmt.Errorf("reactor listing lacks %q:\n%s", want, out)
		}
	}
	if err := s.tuiA.press(keyCtrlU); err != nil {
		return err
	}
	if err := s.tuiA.typeText(":+1:"); err != nil {
		return err
	}
	if err := s.tuiA.press(keyEnter); err != nil {
		return err
	}
	if err := s.tuiA.awaitScreen("removal of the terminal's own reaction", 10*time.Second, func(rows []string) bool {
		return showing(rows, "👍 x1") && !showing(rows, "(you)")
	}); err != nil {
		return err
	}
	if err := browser.call(http.MethodGet, summaryPath, nil, &summary); err != nil {
		return fmt.Errorf("browser read after terminal removal: %w", err)
	}
	if err := reactionCount(summary, 1, true); err != nil {
		return fmt.Errorf("browser and TUI disagree after terminal removal: %w", err)
	}
	return nil
}

func (s *suite) reactionEventLog(messageID int64, events *eventFeed) string {
	var log strings.Builder
	fmt.Fprintf(&log, "conchd reaction event log for message %d (probe as %s):\n", messageID, partNick)
	if events == nil {
		fmt.Fprintln(&log, "  probe unavailable")
	} else {
		var frames []string
		for _, frame := range events.reactionsSeen() {
			if frame.MessageID == messageID {
				frames = append(frames, fmt.Sprintf("  frame as_of=%s reactions=%+v", frame.AsOf.Time(), frame.Reactions))
			}
		}
		if len(frames) == 0 {
			fmt.Fprintln(&log, "  no reaction frames received")
		} else {
			fmt.Fprintln(&log, tailLines(strings.Join(frames, "\n"), 6))
		}
		if err := events.closed(); err != nil {
			fmt.Fprintf(&log, "  probe ended: %v\n", err)
		}
	}
	audit, err := s.audit()
	if err != nil {
		fmt.Fprintf(&log, "  audit unavailable: %v\n", err)
	} else {
		var writes []string
		subject := "message:" + strconv.FormatInt(messageID, 10)
		for _, entry := range audit {
			if entry.Subject == subject && strings.HasPrefix(entry.Action, "reaction_") {
				writes = append(writes, fmt.Sprintf("  audit id=%d at=%s actor=%s action=%s %s",
					entry.ID, entry.CreatedAt.Time(), entry.Actor, entry.Action, entry.Detail))
			}
		}
		if len(writes) == 0 {
			fmt.Fprintln(&log, "  no reaction writes in the audit log")
		} else {
			fmt.Fprintln(&log, tailLines(strings.Join(writes, "\n"), 6))
		}
	}
	return s.r.redact(strings.TrimRight(log.String(), "\n"))
}

func reactionCount(summary schema.ReactionSummaryV1, want int, me bool) error {
	if len(summary.Reactions) != 1 || summary.Reactions[0].Emoji != "👍" || summary.Reactions[0].Count != want || summary.Reactions[0].Me != me {
		return fmt.Errorf("summary = %+v, want thumbs up x%d, me %v", summary.Reactions, want, me)
	}
	return nil
}
