package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"

	"github.com/njdaniel/conch/pkg/schema"
)

// Personal voice preferences (issue #2630,
// docs/design/voice-control-plane.md §14): the caller's own document, through
// the same two REST routes the browser uses.
//
//	conch voice mute <principal-id>
//	conch voice unmute <principal-id>
//	conch voice mutes
//
// A mute saves the caller's preference across devices. Clients apply it to
// playback once they support voice preferences. It removes nobody from
// anything, and the one muted is not told.
//
// The server keeps one document, how loud each participant plays for the
// caller, and takes it whole. So mute and unmute read it, change the one
// entry and send it back; an entry this command does not name goes back as
// it was read. If the server has a newer document, the command starts over
// from that one.

var voicePreferencesTagValue = regexp.MustCompile(`[0-9a-f]{64}`)

// VoicePreferences reads the caller's voice preferences. A document that
// fails its own Validate is an error and is never shown, nor sent back.
func (c *Client) VoicePreferences(ctx context.Context) (schema.VoicePreferencesV1, error) {
	prefs, _, err := c.readVoicePreferences(ctx)
	return prefs, err
}

func (c *Client) readVoicePreferences(ctx context.Context) (schema.VoicePreferencesV1, string, error) {
	var doc voicePreferencesDoc
	var headers http.Header
	if err := c.roundTripWithHeaders(ctx, "voice preferences", http.MethodGet, c.resolve("v1", "voice", "preferences"), nil, &doc, nil, &headers); err != nil {
		return schema.VoicePreferencesV1{}, "", err
	}
	result := doc.VoicePreferencesV1
	if err := result.Validate(); err != nil {
		return schema.VoicePreferencesV1{}, "", fmt.Errorf("cli: invalid voice preferences: %w", err)
	}
	// Use the same strong tag as the browser. A missing or rewritten tag
	// leaves the write unconditional.
	tag := headers.Get("ETag")
	if len(tag) != 66 || tag[0] != '"' || tag[65] != '"' || !voicePreferencesTagValue.MatchString(tag[1:65]) {
		tag = ""
	}
	return result, tag, nil
}

// SetVoicePreferences replaces the caller's voice preferences with prefs and
// returns what the server stored, which it normalises: an entry at full
// volume is not kept, and the rest are in ascending principal id order. A
// document the server would refuse for its shape is not sent.
func (c *Client) SetVoicePreferences(ctx context.Context, prefs schema.VoicePreferencesV1) (schema.VoicePreferencesV1, error) {
	return c.writeVoicePreferences(ctx, prefs, "")
}

func (c *Client) writeVoicePreferences(ctx context.Context, prefs schema.VoicePreferencesV1, tag string) (schema.VoicePreferencesV1, error) {
	if err := prefs.Validate(); err != nil {
		return schema.VoicePreferencesV1{}, fmt.Errorf("cli: set voice preferences: %w", err)
	}
	var doc voicePreferencesDoc
	var headers http.Header
	if tag != "" {
		headers = http.Header{"If-Match": {tag}}
	}
	if err := c.roundTripWithHeaders(ctx, "set voice preferences", http.MethodPut, c.resolve("v1", "voice", "preferences"), prefs, &doc, headers, nil); err != nil {
		return schema.VoicePreferencesV1{}, err
	}
	result := doc.VoicePreferencesV1
	if err := result.Validate(); err != nil {
		return schema.VoicePreferencesV1{}, fmt.Errorf("cli: invalid voice preferences: %w", err)
	}
	return result, nil
}

// editVoicePreferences reapplies the same edit to a fresh read after a 412.
func (c *Client) editVoicePreferences(ctx context.Context, edit func(schema.VoicePreferencesV1) (schema.VoicePreferencesV1, bool, error)) (schema.VoicePreferencesV1, bool, error) {
	const maxAttempts = 3
	for range maxAttempts {
		prefs, tag, err := c.readVoicePreferences(ctx)
		if err != nil {
			return schema.VoicePreferencesV1{}, false, voicePreferenceFailure(err)
		}
		next, changed, err := edit(prefs)
		if err != nil || !changed {
			return prefs, false, err
		}
		saved, err := c.writeVoicePreferences(ctx, next, tag)
		if err == nil {
			return saved, true, nil
		}
		var refusal *ServerError
		var status *statusError
		if errors.As(err, &refusal) && refusal.Status == http.StatusPreconditionFailed ||
			errors.As(err, &status) && status.status == http.StatusPreconditionFailed {
			continue
		}
		return schema.VoicePreferencesV1{}, false, voicePreferenceFailure(err)
	}
	return schema.VoicePreferencesV1{}, false, errors.New("your voice preferences kept changing. Run the command again")
}

// errVoiceVolumesFull is mute's refusal of one more entry than the document
// may hold, said here because the server would say only invalid_request.
var errVoiceVolumesFull = fmt.Errorf("your voice preferences already name %d people, the most they hold; unmute someone, or set someone back to full volume, first", schema.MaxVoiceVolumes)

// muteVoiceVolume returns prefs with principalID muted, and whether that
// changed anything. A volume the caller had turned down is kept as what an
// unmute returns to. One already muted is left as it is, with what it
// remembers. prefs is not modified.
func muteVoiceVolume(prefs schema.VoicePreferencesV1, principalID int64) (schema.VoicePreferencesV1, bool, error) {
	out := schema.VoicePreferencesV1{Volumes: append([]schema.VoiceVolumeV1{}, prefs.Volumes...)}
	for i, v := range out.Volumes {
		if v.PrincipalID != principalID {
			continue
		}
		if v.Muted() {
			return out, false, nil
		}
		out.Volumes[i] = schema.VoiceVolumeV1{PrincipalID: principalID, VolumePercent: 0}
		if v.VolumePercent < schema.MaxVoiceVolumePercent {
			out.Volumes[i].UnmutePercent = v.VolumePercent
		}
		return out, true, nil
	}
	if len(out.Volumes) >= schema.MaxVoiceVolumes {
		return prefs, false, errVoiceVolumesFull
	}
	out.Volumes = append(out.Volumes, schema.VoiceVolumeV1{PrincipalID: principalID, VolumePercent: 0})
	return out, true, nil
}

// unmuteVoiceVolume returns prefs with principalID's mute undone, the volume
// they now play at in percent, and whether that changed anything. A mute
// returns to the volume it remembers, or to full volume, which is no entry at
// all. One who is not muted is left as they are, a volume the caller turned
// down included: unmute undoes a mute, it does not reset a volume. prefs is
// not modified.
func unmuteVoiceVolume(prefs schema.VoicePreferencesV1, principalID int64) (schema.VoicePreferencesV1, int, bool) {
	out := schema.VoicePreferencesV1{Volumes: append([]schema.VoiceVolumeV1{}, prefs.Volumes...)}
	for i, v := range out.Volumes {
		if v.PrincipalID != principalID {
			continue
		}
		if !v.Muted() {
			return out, v.VolumePercent, false
		}
		if v.UnmutePercent > 0 && v.UnmutePercent < schema.MaxVoiceVolumePercent {
			out.Volumes[i] = schema.VoiceVolumeV1{PrincipalID: principalID, VolumePercent: v.UnmutePercent}
			return out, v.UnmutePercent, true
		}
		out.Volumes = append(out.Volumes[:i], out.Volumes[i+1:]...)
		return out, schema.MaxVoiceVolumePercent, true
	}
	return out, schema.MaxVoiceVolumePercent, false
}

// voicePreferenceRefusals are the mute commands' own sentences for a
// refusal, by the server's code; what the server wrote is never printed.
var voicePreferenceRefusals = refusalLines{
	schema.ErrorCodeVoiceRequiresAuth: "this server has authentication off, so it keeps no voice preferences",
	schema.ErrorCodeOwnSignInRequired: "voice preferences require your own sign-in. Sign in with your password or a device link you made, then try again",
	// The only caller these routes answer forbidden is an agent.
	"forbidden": "only a person may do this: agents do not use voice",
	// The document sent is checked before it leaves, so what the server
	// still refuses in it is the caller's own id.
	"invalid_request": "the server did not accept the change: you cannot mute yourself",
}

// voicePreferenceFailure is a mute command's failure as the one line it
// prints: a refusal in this client's words, and anything else made safe for
// one line.
func voicePreferenceFailure(err error) error {
	err = refused(err, voicePreferenceRefusals)
	// A proxy can echo a tag in a redirect or a malformed HTTP response.
	line := voicePreferencesTagValue.ReplaceAllString(err.Error(), "[redacted]")
	return &serverText{msg: safeLine(line), err: err}
}

// voiceMuteArgs parses a mute command's flags and its one positional, the
// principal id. Flags may follow the id.
func voiceMuteArgs(name string, args []string, stderr io.Writer) (server string, asJSON bool, principalID int64, err error) {
	fs := newFlagSet(name, stderr)
	serverFlag := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	jsonFlag := fs.Bool("json", false, "print the server's document")
	pos, err := reactionPositionals(fs, args)
	if err != nil {
		return "", false, 0, fmt.Errorf("cli: %s: %w", name, err)
	}
	if len(pos) != 1 {
		return "", false, 0, fmt.Errorf("cli: %s: expected <principal-id>", name)
	}
	principalID, err = positiveID(pos[0])
	if err != nil {
		return "", false, 0, fmt.Errorf("cli: %s: principal-id must be a positive integer", name)
	}
	return *serverFlag, *jsonFlag, principalID, nil
}

// runVoiceMute mutes one participant for the caller: it reads the caller's
// voice preferences, sets that participant's volume to zero, and sends the
// document back. Muting one who is already muted writes nothing. --json
// prints the document as it now is.
func runVoiceMute(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	server, asJSON, principalID, err := voiceMuteArgs("voice mute", args, stderr)
	if err != nil {
		return err
	}
	client, _, err := NewAuthClient(server)
	if err != nil {
		return err
	}
	prefs, changed, err := client.editVoicePreferences(ctx, func(prefs schema.VoicePreferencesV1) (schema.VoicePreferencesV1, bool, error) {
		return muteVoiceVolume(prefs, principalID)
	})
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(stdout).Encode(prefs)
	}
	if !changed {
		_, err = fmt.Fprintf(stdout, "principal %d was already muted for you in voice\n", principalID)
		return err
	}
	_, err = fmt.Fprintf(stdout, "saved voice mute for principal %d. Playback changes once your client supports voice preferences.\n", principalID)
	return err
}

// runVoiceUnmute undoes the caller's mute of one participant: back to the
// volume the mute remembers, or to full volume. Unmuting one who is not
// muted writes nothing and is not an error. --json prints the document as it
// now is.
func runVoiceUnmute(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	server, asJSON, principalID, err := voiceMuteArgs("voice unmute", args, stderr)
	if err != nil {
		return err
	}
	client, _, err := NewAuthClient(server)
	if err != nil {
		return err
	}
	var percent int
	prefs, changed, err := client.editVoicePreferences(ctx, func(prefs schema.VoicePreferencesV1) (schema.VoicePreferencesV1, bool, error) {
		next, volume, changed := unmuteVoiceVolume(prefs, principalID)
		percent = volume
		return next, changed, nil
	})
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(stdout).Encode(prefs)
	}
	switch {
	case !changed:
		_, err = fmt.Fprintf(stdout, "principal %d is not muted for you in voice\n", principalID)
	case percent >= schema.MaxVoiceVolumePercent:
		_, err = fmt.Fprintf(stdout, "saved voice unmute for principal %d at full volume. Playback changes once your client supports voice preferences.\n", principalID)
	default:
		_, err = fmt.Fprintf(stdout, "saved voice unmute for principal %d at %d%% volume. Playback changes once your client supports voice preferences.\n", principalID, percent)
	}
	return err
}

// runVoiceMutes prints whom the caller has muted in voice, one line each in
// principal id order:
//
//	<principal-id> muted unmute_percent=<volume an unmute returns to>
//
// A participant whose volume is only turned down is not a mute and is not
// listed; --json prints the whole document, those entries included.
func runVoiceMutes(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("voice mutes", stderr)
	server := fs.String("server", serverEnvOr(), "conchd HTTP URL")
	asJSON := fs.Bool("json", false, "print the server's document")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("cli: voice mutes: %w", err)
	}
	if fs.NArg() != 0 {
		return errors.New("cli: voice mutes: takes no arguments")
	}
	client, _, err := NewAuthClient(*server)
	if err != nil {
		return err
	}
	prefs, err := client.VoicePreferences(ctx)
	if err != nil {
		return voicePreferenceFailure(err)
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(prefs)
	}
	muted := 0
	for _, v := range prefs.Volumes {
		if !v.Muted() {
			continue
		}
		muted++
		back := v.UnmutePercent
		if back == 0 {
			back = schema.MaxVoiceVolumePercent
		}
		if _, err := fmt.Fprintf(stdout, "%d muted unmute_percent=%d\n", v.PrincipalID, back); err != nil {
			return err
		}
	}
	if muted == 0 {
		_, err = fmt.Fprintln(stdout, "you have not muted anyone in voice")
		return err
	}
	return nil
}
