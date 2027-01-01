package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

var moderationRefusals = refusalLines{
	schema.ErrorCodeVoiceUnavailable: "voice removal is incomplete; the participant may not have been removed; retry the command",
	schema.ErrorCodeMessageNotFound:  "no such message, or you cannot see it; nothing was changed",
}

func confirmModeration(prompt *prompter, yes bool, question string) error {
	if yes {
		return nil
	}
	if !prompt.interactive() {
		return errors.New("cli: moderation needs confirmation on a terminal, or --yes for non-interactive use; nothing changed")
	}
	ok, err := prompt.confirm(question)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("moderation not confirmed; nothing changed")
	}
	return nil
}

func runVoiceKick(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := newFlagSet("voice kick", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	yes := fs.Bool("yes", false, "remove without asking")
	pos, err := reactionPositionals(fs, args)
	if err != nil {
		return fmt.Errorf("cli: voice kick: %w", err)
	}
	if len(pos) != 2 {
		return errors.New("cli: voice kick: expected <channel> <principal-id>")
	}
	principalID, err := positiveID(pos[1])
	if err != nil {
		return errors.New("cli: voice kick: principal-id must be a positive integer")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	channel := safeLine(pos[0])
	question := fmt.Sprintf("Remove principal %d from voice in %s now. They can rejoin; chat access is unchanged.", principalID, channel)
	if err := confirmModeration(newPrompter(ctx, stdin, stderr), *yes, question); err != nil {
		return err
	}
	if err := client.KickVoiceParticipant(ctx, pos[0], principalID); err != nil {
		return refused(err, moderationRefusals)
	}
	_, err = fmt.Fprintf(stdout, "voice removal completed for principal %d in %s (they may already have been absent); they can rejoin; chat access is unchanged\n", principalID, channel)
	return err
}

// The moderator's voice mute (docs/design/moderation.md §12, issue #3608):
//
//	conch voice server-mute <channel> <principal-id>
//	conch voice server-unmute <channel> <principal-id>
//	conch voice server-mutes [--json] <channel>
//
// It holds for everyone in the channel. 'voice mute' is another thing, the
// caller's own playback preference. Unlike the other moderation it asks for no
// confirmation: the other command undoes it (design §12.5).

// voiceMuteRouteMissing is what all three say to a server without the routes.
const voiceMuteRouteMissing = "this server has no way to mute in voice for everyone; it may be older than this conch"

var serverMuteRefusals = refusalLines{
	"forbidden": "the server does not allow this: muting in voice takes an owner, an operator holding manage_channels or a manager of the channel, and some people may be muted only by an owner or such an operator",
}

var serverUnmuteRefusals = refusalLines{
	"forbidden": "the server does not allow this: lifting a mute takes an owner, an operator holding manage_channels or a manager of the channel, and lifting your own takes an owner or manage_channels",
}

// voiceModerationFailure is a moderator's mute command's failure as the one
// line it prints.
func voiceModerationFailure(err error, lines refusalLines) error {
	if routeMissing(err) {
		return &refusalError{line: voiceMuteRouteMissing, cause: err}
	}
	return voiceFailure(refused(err, lines))
}

// serverMuteArgs parses '<channel> <principal-id>', flags anywhere.
func serverMuteArgs(name string, args []string, stderr io.Writer) (server, channel string, principalID int64, err error) {
	fs := newFlagSet(name, stderr)
	serverFlag := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	pos, err := reactionPositionals(fs, args)
	if err != nil {
		return "", "", 0, fmt.Errorf("cli: %s: %w", name, err)
	}
	if len(pos) != 2 {
		return "", "", 0, fmt.Errorf("cli: %s: expected <channel> <principal-id>", name)
	}
	principalID, err = positiveID(pos[1])
	if err != nil {
		return "", "", 0, fmt.Errorf("cli: %s: principal-id must be a positive integer", name)
	}
	return *serverFlag, pos[0], principalID, nil
}

func runVoiceServerMute(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	server, channel, principalID, err := serverMuteArgs("voice server-mute", args, stderr)
	if err != nil {
		return err
	}
	client, _, err := NewAuthClient(server)
	if err != nil {
		return err
	}
	if err := client.MuteInVoice(ctx, channel, principalID); err != nil {
		return voiceModerationFailure(err, serverMuteRefusals)
	}
	_, err = fmt.Fprintf(stdout, "principal %d is muted for everyone in the voice of %s (they may already have been); they can still listen, and a camera or screen share, with its sound, goes on\n", principalID, safeLine(channel))
	return err
}

func runVoiceServerUnmute(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	server, channel, principalID, err := serverMuteArgs("voice server-unmute", args, stderr)
	if err != nil {
		return err
	}
	client, _, err := NewAuthClient(server)
	if err != nil {
		return err
	}
	if err := client.UnmuteInVoice(ctx, channel, principalID); err != nil {
		return voiceModerationFailure(err, serverUnmuteRefusals)
	}
	_, err = fmt.Fprintf(stdout, "principal %d has no moderator's mute in the voice of %s (any there was is lifted); their own mute is not changed\n", principalID, safeLine(channel))
	return err
}

// runVoiceServerMutes prints a channel's moderator mutes, every page, one line
// each in principal id order:
//
//	<principal-id> <name> muted-by <principal-id|unknown> at <RFC 3339>
//
// --json prints them as one list document.
func runVoiceServerMutes(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("voice server-mutes", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's document")
	pos, err := reactionPositionals(fs, args)
	if err != nil {
		return fmt.Errorf("cli: voice server-mutes: %w", err)
	}
	if len(pos) != 1 {
		return errors.New("cli: voice server-mutes: expected <channel>")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	all := schema.ListChannelVoiceMutesResponseV1{Mutes: []schema.ChannelVoiceMuteV1{}}
	var after int64
	for n := 0; ; n++ {
		if n == maxListPages {
			return errors.New("cli: voice server-mutes: the server's pages do not end")
		}
		page, err := client.ListChannelVoiceMutes(ctx, pos[0], after)
		if err != nil {
			return voiceModerationFailure(err, serverMuteRefusals)
		}
		all.Mutes = append(all.Mutes, page.Mutes...)
		if page.NextAfter == 0 {
			break
		}
		if page.NextAfter <= after {
			return errors.New("cli: voice server-mutes: the server's pages do not end")
		}
		after = page.NextAfter
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(all)
	}
	if len(all.Mutes) == 0 {
		_, err = fmt.Fprintf(stdout, "nobody is muted by a moderator in the voice of %s\n", safeLine(pos[0]))
		return err
	}
	for _, m := range all.Mutes {
		by := "unknown"
		if m.CreatedBy > 0 {
			by = strconv.FormatInt(m.CreatedBy, 10)
		}
		if _, err := fmt.Fprintf(stdout, "%d %s muted-by %s at %s\n", m.PrincipalID, voiceName(m.Name), by, m.CreatedAt.Time().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return nil
}

func adminBanList(ctx context.Context, r *adminRun) error {
	result, err := r.client.ListChannelBans(ctx, r.pos[0])
	if err != nil {
		return refused(err, moderationRefusals)
	}
	if r.opts.asJSON {
		return r.printJSON(result)
	}
	return printBans(r.say, safeLine(r.pos[0]), result)
}

// printBans says a channel's bans with say, one a line.
func printBans(say func(format string, a ...any) error, channel string, result schema.ListChannelBansResponseV1) error {
	if len(result.Bans) == 0 {
		return say("no bans in %s\n", channel)
	}
	for _, ban := range result.Bans {
		createdBy := "unknown"
		if ban.CreatedBy > 0 {
			createdBy = strconv.FormatInt(ban.CreatedBy, 10)
		}
		if err := say("%d %s banned-by %s at %s\n", ban.PrincipalID, safeLine(ban.Name), createdBy, ban.CreatedAt.Time().Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return nil
}

func adminBanAdd(ctx context.Context, r *adminRun) error {
	channel := safeLine(r.pos[0])
	question := fmt.Sprintf("Remove principal %d from %s and block this principal from being added again. Other channels are unaffected. A new account or guest visit is not identified by this ban. If this is you, you will lose access and need an operator to unban and re-add you.", r.id, channel)
	if err := confirmModeration(r.prompt, r.opts.moderationYes, question); err != nil {
		return err
	}
	if err := r.client.BanChannelMember(ctx, r.pos[0], r.id); err != nil {
		return refused(err, moderationRefusals)
	}
	return r.say("ban is in force for principal %d in %s (it may already have been); membership and nets were removed; other channels are unaffected\n", r.id, channel)
}

func adminBanRemove(ctx context.Context, r *adminRun) error {
	channel := safeLine(r.pos[0])
	question := fmt.Sprintf("Lift the ban on principal %d in %s. This does not re-add them or restore any rights.", r.id, channel)
	if err := confirmModeration(r.prompt, r.opts.moderationYes, question); err != nil {
		return err
	}
	if err := r.client.UnbanChannelMember(ctx, r.pos[0], r.id); err != nil {
		return refused(err, moderationRefusals)
	}
	return r.say("principal %d is unbanned or was already not banned in %s; membership and rights are not restored\n", r.id, channel)
}

func adminMessageRemove(ctx context.Context, r *adminRun) error {
	channel := safeLine(r.pos[0])
	question := fmt.Sprintf("Remove message %d in %s for everyone in its audience. Future reads show a tombstone; server backups and copies already received cannot be recalled.", r.id, channel)
	if err := confirmModeration(r.prompt, r.opts.moderationYes, question); err != nil {
		return err
	}
	if err := r.client.RemoveMessage(ctx, r.pos[0], r.id); err != nil {
		return refused(err, moderationRefusals)
	}
	return r.say("message %d in %s is removed or was already removed; future reads show a tombstone and received copies are not erased\n", r.id, channel)
}

// runRemoveOwnMessage is deliberately separate from the admin command.
func runRemoveOwnMessage(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := newFlagSet("remove-message", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	yes := fs.Bool("yes", false, "remove without asking")
	pos, err := reactionPositionals(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return errors.New("cli: remove-message: expected <channel> <message-id>")
	}
	id, err := positiveID(pos[1])
	if err != nil {
		return errors.New("cli: message id must be a positive integer")
	}
	question := fmt.Sprintf("Remove your message %d in %s for everyone in its audience. Future reads show a tombstone; text stays in the database and backups; copies already received cannot be recalled.", id, safeLine(pos[0]))
	if err := confirmModeration(newPrompter(ctx, stdin, stderr), *yes, question); err != nil {
		return err
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	if err := client.RemoveOwnMessage(ctx, pos[0], id); err != nil {
		return refused(err, moderationRefusals)
	}
	_, err = fmt.Fprintf(stdout, "message %d is removed or was already removed; received copies are not erased\n", id)
	return err
}
