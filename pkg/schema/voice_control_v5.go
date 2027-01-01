package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Version 5 of the managed voice-helper control protocol (issue #2557; Nick's
// decision of 2026-12-05 on the issue, docs/design/linux-share-audio.md §19).
// A v5 session is a v4 session whose screen-share sound can be one
// application's, matched to the picked window or chosen by the person, rather
// than everything the computer plays:
//
//   - set_share_audio with the application scope may carry the picked
//     window's title ("window"), which the helper matches to the applications
//     playing sound, or the application the person chose ("app"), one of the
//     names the helper reported; at most one of the two. With neither, or
//     with a title that matches no application, the one application playing
//     is captured if it is the only one (and kept, as a match is); with none
//     playing, more than one, or a title that could be more than one
//     application's, nothing is captured, and the helper reports the
//     applications playing sound instead (Nick, 2026-12-06).
//     The system_excluding_call scope is everything but the call, as in v4,
//     and carries neither field.
//   - the state, while share_audio is on, says what the share's sound is now
//     (share_audio_selection: app, system, no_match or ambiguous), which
//     application is captured (share_audio_app, with app only), and the
//     applications playing sound that could be chosen (share_audio_apps).
//
// Every other message is v4's, with v5's name in its schema field: the
// commands, the ack, the protocol error, levels, gate events and call
// quality are read with the v4 rules (ParseVoiceControlCommandV5 and
// ParseVoiceControlEventV5 give them back as v4 values in Carried). The
// application names are display labels the helper read from the audio system
// (PipeWire's application.name, or the process binary), bounded and
// printable; they stay on the control channel and in the trusted desktop UI,
// and are never logged. They are advisory: they say which application the
// helper captures, and prove nothing about who made the sound (the verified
// provenance of §19.1 R-1 is later hardening, #1999). The call and Conch's
// own playback are left out by the v3 rules whatever is chosen.
//
// Negotiation is v4's: the hello is v1's and offers every version the helper
// speaks; v5 is used only when the helper offers it and the owner writes its
// start in v5; a line of another version in a v5 session is unknown_schema.
// v1 to v4 are published and do not change. The fixtures are in
// testdata/voice-control-v5/.

// VoiceControlSchemaV5 is the versioned name every v5 message but the hello
// carries in its schema field. The hello is always v1 (VoiceControlHelloV1).
const VoiceControlSchemaV5 = "conch.voice_control.v5"

const (
	// VoiceControlMaxShareAudioWindowBytes is the longest window title a
	// set_share_audio may carry.
	VoiceControlMaxShareAudioWindowBytes = 512
	// VoiceControlMaxShareAudioAppBytes is the longest application name in a
	// set_share_audio or a state.
	VoiceControlMaxShareAudioAppBytes = 64
	// VoiceControlMaxShareAudioApps is the most applications a state lists.
	// With every name at its bound and every byte a two-byte escape, a state
	// still fits in VoiceControlMaxLineBytes.
	VoiceControlMaxShareAudioApps = 16
)

// VoiceControlShareAudioSelectionV5 is what the share's sound is now, as the
// helper decided it.
type VoiceControlShareAudioSelectionV5 string

// The share-sound selections of v5.
const (
	// VoiceControlShareAudioSelectionApp: one application's playback is
	// captured (share_audio_app names it), matched to the window or chosen.
	VoiceControlShareAudioSelectionApp VoiceControlShareAudioSelectionV5 = "app"
	// VoiceControlShareAudioSelectionSystem: everything but the call, asked
	// for explicitly.
	VoiceControlShareAudioSelectionSystem VoiceControlShareAudioSelectionV5 = "system"
	// VoiceControlShareAudioSelectionNoMatch: the window matched no
	// application playing sound (or no window was named), so nothing is
	// captured.
	VoiceControlShareAudioSelectionNoMatch VoiceControlShareAudioSelectionV5 = "no_match"
	// VoiceControlShareAudioSelectionAmbiguous: the window matched more than
	// one application, so nothing is captured.
	VoiceControlShareAudioSelectionAmbiguous VoiceControlShareAudioSelectionV5 = "ambiguous"
)

// Valid reports whether s is a v5 selection.
func (s VoiceControlShareAudioSelectionV5) Valid() bool {
	switch s {
	case VoiceControlShareAudioSelectionApp, VoiceControlShareAudioSelectionSystem,
		VoiceControlShareAudioSelectionNoMatch, VoiceControlShareAudioSelectionAmbiguous:
		return true
	}
	return false
}

// validVoiceControlShareAudioLabel is the rule of a window title and of an
// application name: 1 to limit bytes of UTF-8 with no control character and
// no bidirectional override or isolate (which could make one name look like
// another), and no space at either end.
func validVoiceControlShareAudioLabel(s string, limit int) bool {
	if s == "" || len(s) > limit || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return false
		}
	}
	return true
}

// VoiceControlSetShareAudioV5 asks the helper to capture and publish the
// sound of the owner's screen share, or to stop (owner to helper). It is
// VoiceControlSetShareAudioV4 with two more optional fields for the
// application scope.
type VoiceControlSetShareAudioV5 struct {
	Schema string                    `json:"schema"`
	Kind   VoiceControlCommandKindV4 `json:"kind"`
	ID     int64                     `json:"id"`
	// Capturing is true to capture and publish, false to stop.
	Capturing bool `json:"capturing"`
	// Scope is which sound, as in v4: present exactly when capturing.
	Scope VoiceShareAudioScope `json:"scope,omitempty"`
	// ApplicationName is the owner's own application name, left out of the
	// capture, as in v4: present exactly when capturing.
	ApplicationName string `json:"application_name,omitempty"`
	// Window is the picked window's title, for the helper to match to an
	// application playing sound: 1 to VoiceControlMaxShareAudioWindowBytes,
	// application scope only. Never logged.
	Window string `json:"window,omitempty"`
	// App is the application the person chose, one of the names of the
	// helper's share_audio_apps: 1 to VoiceControlMaxShareAudioAppBytes,
	// application scope only, and never with Window.
	App string `json:"app,omitempty"`
}

func (VoiceControlSetShareAudioV5) voiceControlMessage() {}

// Validate checks the head, the v4 rules, and the v5 fields: Window and App
// only with the application scope, at most one of them, each a label under
// its bound.
func (c VoiceControlSetShareAudioV5) Validate() error {
	if c.Schema != VoiceControlSchemaV5 {
		return fmt.Errorf("schema: voice control schema must be %q, got %q", VoiceControlSchemaV5, c.Schema)
	}
	base := VoiceControlSetShareAudioV4{
		Schema: VoiceControlSchemaV4, Kind: c.Kind, ID: c.ID, Capturing: c.Capturing,
		Scope: c.Scope, ApplicationName: c.ApplicationName,
	}
	if err := base.Validate(); err != nil {
		return err
	}
	if c.Window == "" && c.App == "" {
		return nil
	}
	if c.Scope != VoiceShareAudioScopeApplication {
		return errors.New("schema: voice control set_share_audio window and app go with the application scope only")
	}
	if c.Window != "" && c.App != "" {
		return errors.New("schema: voice control set_share_audio carries a window or an app, not both")
	}
	if c.Window != "" && !validVoiceControlShareAudioLabel(c.Window, VoiceControlMaxShareAudioWindowBytes) {
		return fmt.Errorf("schema: voice control set_share_audio window must be 1 to %d bytes of printable text", VoiceControlMaxShareAudioWindowBytes)
	}
	if c.App != "" && !validVoiceControlShareAudioLabel(c.App, VoiceControlMaxShareAudioAppBytes) {
		return fmt.Errorf("schema: voice control set_share_audio app must be 1 to %d bytes of printable text", VoiceControlMaxShareAudioAppBytes)
	}
	return nil
}

// VoiceControlStateV5 is VoiceControlStateV4 with what the share's sound is
// now.
type VoiceControlStateV5 struct {
	Schema string                  `json:"schema"`
	Kind   VoiceControlEventKindV4 `json:"kind"`
	Seq    int64                   `json:"seq"`
	// Phase, Reason and RetryInMS are as in VoiceControlStateV2.
	Phase     VoiceControlPhase  `json:"phase"`
	Reason    VoiceControlReason `json:"reason,omitempty"`
	RetryInMS *int64             `json:"retry_in_ms,omitempty"`
	// ParticipantSID is the helper's own LiveKit participant ID while connected.
	ParticipantSID string `json:"participant_sid,omitempty"`
	// Capture is the state of the microphone stream. Always written. It says
	// nothing of a share's sound, which is ShareAudio.
	Capture VoiceControlCapture `json:"capture"`
	// Playback is the state of the speakers' stream. Always written.
	Playback VoiceControlPlayback `json:"playback"`
	// Transmitting is whether the microphone's audio is leaving now, release
	// tail included. A share's sound is not counted.
	Transmitting bool `json:"transmitting"`
	// Muted and Deafened are as the push-to-talk machine has them.
	Muted    bool `json:"muted"`
	Deafened bool `json:"deafened"`
	// Blocked is as in VoiceControlStateV2. Always a JSON array.
	Blocked []VoiceControlBlock `json:"blocked"`
	// TalkMode is the mode in force, as in VoiceControlStateV2.
	TalkMode VoiceControlTalkMode `json:"talk_mode"`
	// PTT and PTTProblem are as in VoiceControlStateV2.
	PTT        VoiceControlPTT        `json:"ptt"`
	PTTProblem VoiceControlPTTProblem `json:"ptt_problem,omitempty"`
	// ShareAudio, ShareAudioMuted, ShareAudioProblem and ShareAudioSources
	// are as in VoiceControlStateV4.
	ShareAudio        VoiceControlShareAudio        `json:"share_audio"`
	ShareAudioMuted   bool                          `json:"share_audio_muted"`
	ShareAudioProblem VoiceControlShareAudioProblem `json:"share_audio_problem,omitempty"`
	ShareAudioSources int64                         `json:"share_audio_sources"`
	// Processing is as in VoiceControlStateV4. Always written.
	Processing VoiceControlProcessingV4 `json:"processing"`
	// ShareAudioSelection is what the share's sound is now: present exactly
	// when ShareAudio is on.
	ShareAudioSelection VoiceControlShareAudioSelectionV5 `json:"share_audio_selection,omitempty"`
	// ShareAudioApp is the application captured: present exactly when the
	// selection is app.
	ShareAudioApp string `json:"share_audio_app,omitempty"`
	// ShareAudioApps is the applications playing sound that the share could
	// carry (the call and Conch left out), each named once, at most
	// VoiceControlMaxShareAudioApps: a JSON array, possibly empty, present
	// exactly when ShareAudio is on. A pointer, so that an empty list is
	// written as one and a missing one is left out.
	ShareAudioApps *[]string `json:"share_audio_apps,omitempty"`
}

func (VoiceControlStateV5) voiceControlMessage() {}

// v4 is the state without the v5 fields, under v4's name.
func (s VoiceControlStateV5) v4() VoiceControlStateV4 {
	return VoiceControlStateV4{
		Schema: VoiceControlSchemaV4, Kind: s.Kind, Seq: s.Seq, Phase: s.Phase, Reason: s.Reason,
		RetryInMS: s.RetryInMS, Capture: s.Capture, Playback: s.Playback, Transmitting: s.Transmitting,
		Muted: s.Muted, Deafened: s.Deafened, Blocked: s.Blocked, TalkMode: s.TalkMode, PTT: s.PTT,
		PTTProblem: s.PTTProblem, ShareAudio: s.ShareAudio, ShareAudioMuted: s.ShareAudioMuted,
		ShareAudioProblem: s.ShareAudioProblem, ShareAudioSources: s.ShareAudioSources, Processing: s.Processing,
	}
}

// Validate checks the v4 rules, and the v5 fields:
//
//   - the selection and the list are present exactly when share_audio is on;
//   - share_audio_app is present exactly when the selection is app;
//   - with no_match or ambiguous nothing is captured: share_audio_sources is 0
//     (and so share_audio_problem is no_sources, by the v4 rule);
//   - each listed name is a label under its bound, listed once.
//
// A chosen application that has stopped playing is app with no sources, and
// the list need not name it.
func (s VoiceControlStateV5) Validate() error {
	if s.Schema != VoiceControlSchemaV5 {
		return fmt.Errorf("schema: voice control schema must be %q, got %q", VoiceControlSchemaV5, s.Schema)
	}
	if err := s.v4().Validate(); err != nil {
		return err
	}
	if s.ParticipantSID != "" && s.Phase != VoiceControlPhaseConnected {
		return errors.New("schema: voice control state carries participant_sid only while connected")
	}
	on := s.ShareAudio == VoiceControlShareAudioOn
	if !on {
		if s.ShareAudioSelection != "" || s.ShareAudioApp != "" || s.ShareAudioApps != nil {
			return errors.New("schema: voice control state carries share_audio_selection, share_audio_app and share_audio_apps only with share_audio on")
		}
		return nil
	}
	if !s.ShareAudioSelection.Valid() {
		return fmt.Errorf("schema: voice control state share_audio_selection %q is not one of app, system, no_match, ambiguous", s.ShareAudioSelection)
	}
	if s.ShareAudioApps == nil {
		return errors.New("schema: voice control state with share_audio on needs share_audio_apps")
	}
	if (s.ShareAudioSelection == VoiceControlShareAudioSelectionApp) != (s.ShareAudioApp != "") {
		return errors.New("schema: voice control state share_audio_app is present exactly when share_audio_selection is app")
	}
	if s.ShareAudioApp != "" && !validVoiceControlShareAudioLabel(s.ShareAudioApp, VoiceControlMaxShareAudioAppBytes) {
		return fmt.Errorf("schema: voice control state share_audio_app must be 1 to %d bytes of printable text", VoiceControlMaxShareAudioAppBytes)
	}
	if (s.ShareAudioSelection == VoiceControlShareAudioSelectionNoMatch || s.ShareAudioSelection == VoiceControlShareAudioSelectionAmbiguous) && s.ShareAudioSources != 0 {
		return errors.New("schema: voice control state with share_audio_selection no_match or ambiguous captures nothing")
	}
	apps := *s.ShareAudioApps
	if len(apps) > VoiceControlMaxShareAudioApps {
		return fmt.Errorf("schema: voice control state share_audio_apps lists at most %d", VoiceControlMaxShareAudioApps)
	}
	for i, app := range apps {
		if !validVoiceControlShareAudioLabel(app, VoiceControlMaxShareAudioAppBytes) {
			return fmt.Errorf("schema: voice control state share_audio_apps entry %d must be 1 to %d bytes of printable text", i, VoiceControlMaxShareAudioAppBytes)
		}
		if slices.Contains(apps[:i], app) {
			return fmt.Errorf("schema: voice control state share_audio_apps names entry %d twice", i)
		}
	}
	return nil
}

// VoiceControlCommandV5 is one v5 command as ParseVoiceControlCommandV5 read
// it: either SetShareAudio, or Carried holding the command v5 carries over
// from v4 (its Schema field is v4's name: the body and its rules are v4's).
// It is not a wire shape.
type VoiceControlCommandV5 struct {
	Carried       VoiceControlCommandV4
	SetShareAudio *VoiceControlSetShareAudioV5
}

// Kind is the kind of the command held.
func (c VoiceControlCommandV5) Kind() VoiceControlCommandKindV4 {
	if c.SetShareAudio != nil {
		return VoiceControlCommandV4SetShareAudio
	}
	return c.Carried.Kind()
}

// ID is the id of the command held, or 0 if none is.
func (c VoiceControlCommandV5) ID() int64 {
	if c.SetShareAudio != nil {
		return c.SetShareAudio.ID
	}
	return c.Carried.ID()
}

// VoiceControlEventV5 is one v5 event as ParseVoiceControlEventV5 read it:
// either State, or Carried holding the event v5 carries over from v4 (with
// v4's name in its Schema field), or Carried.Unknown set to the kind of an
// event this version does not know. It is not a wire shape.
type VoiceControlEventV5 struct {
	Carried VoiceControlEventV4
	State   *VoiceControlStateV5
}

// ParseVoiceControlCommandV5 reads one v5 command line, without its line
// feed, with the framing rules and the order of refusals of
// ParseVoiceControlCommandV4. A line of any other version is unknown_schema.
// window and app follow the rule of every optional string: absent is absent,
// and present and empty is invalid.
func ParseVoiceControlCommandV5(line []byte) (VoiceControlCommandV5, error) {
	fields, err := decodeVoiceControlObject(line)
	if err != nil {
		return VoiceControlCommandV5{}, err
	}
	if err := checkVoiceControlSchemaIs(fields, VoiceControlSchemaV5); err != nil {
		return VoiceControlCommandV5{}, err
	}
	return parseVoiceControlCommandV5Fields(fields)
}

// parseVoiceControlCommandV5Fields reads a v5 command from the fields of a
// line that has passed the framing rules and whose schema has been checked:
// v5's, or v6's for a command v6 carries over (voice_control_v6.go).
func parseVoiceControlCommandV5Fields(fields map[string]json.RawMessage) (VoiceControlCommandV5, error) {
	carried, err := parseVoiceControlCommandV4Fields(fields)
	if err != nil {
		return VoiceControlCommandV5{}, err
	}
	old := carried.SetShareAudio
	if old == nil {
		return VoiceControlCommandV5{Carried: carried}, nil
	}
	r := fieldReader{fields: fields}
	c := &VoiceControlSetShareAudioV5{
		Schema: VoiceControlSchemaV5, Kind: old.Kind, ID: old.ID, Capturing: old.Capturing,
		Scope: old.Scope, ApplicationName: old.ApplicationName,
		Window: r.optWord("window"), App: r.optWord("app"),
	}
	if r.missing != "" {
		return VoiceControlCommandV5{}, voiceControlErr(VoiceControlErrorInvalid, c.ID, "%s needs %s of the right type", c.Kind, r.missing)
	}
	if err := c.Validate(); err != nil {
		return VoiceControlCommandV5{}, &VoiceControlError{Code: VoiceControlErrorInvalid, ID: c.ID, detail: err.Error()}
	}
	return VoiceControlCommandV5{SetShareAudio: c}, nil
}

// ParseVoiceControlEventV5 reads one v5 event line, without its line feed,
// with the framing rules and the order of refusals of
// ParseVoiceControlEventV4. A line of any other version is unknown_schema; a
// hello in v5 is invalid. share_audio_selection and share_audio_app are
// optional words (present and empty is invalid); share_audio_apps is an
// optional array of strings.
func ParseVoiceControlEventV5(line []byte) (VoiceControlEventV5, error) {
	fields, err := decodeVoiceControlObject(line)
	if err != nil {
		return VoiceControlEventV5{}, err
	}
	if err := checkVoiceControlSchemaIs(fields, VoiceControlSchemaV5); err != nil {
		return VoiceControlEventV5{}, err
	}
	return parseVoiceControlEventV5Fields(fields)
}

// parseVoiceControlEventV5Fields reads a v5 event from the fields of a line
// that has passed the framing rules and whose schema has been checked: v5's,
// or v6's, which adds no event of its own (voice_control_v6.go).
func parseVoiceControlEventV5Fields(fields map[string]json.RawMessage) (VoiceControlEventV5, error) {
	carried, err := parseVoiceControlEventV4Fields(fields)
	if err != nil {
		return VoiceControlEventV5{}, err
	}
	old := carried.State
	if old == nil {
		return VoiceControlEventV5{Carried: carried}, nil
	}
	r := fieldReader{fields: fields}
	s := &VoiceControlStateV5{
		Schema: VoiceControlSchemaV5, Kind: old.Kind, Seq: old.Seq, Phase: old.Phase, Reason: old.Reason,
		RetryInMS: old.RetryInMS, Capture: old.Capture, Playback: old.Playback, Transmitting: old.Transmitting,
		Muted: old.Muted, Deafened: old.Deafened, Blocked: old.Blocked, TalkMode: old.TalkMode, PTT: old.PTT,
		PTTProblem: old.PTTProblem, ShareAudio: old.ShareAudio, ShareAudioMuted: old.ShareAudioMuted,
		ShareAudioProblem: old.ShareAudioProblem, ShareAudioSources: old.ShareAudioSources, Processing: old.Processing,
	}
	s.ParticipantSID = r.optWord("participant_sid")
	s.ShareAudioSelection = VoiceControlShareAudioSelectionV5(r.optWord("share_audio_selection"))
	s.ShareAudioApp = r.optWord("share_audio_app")
	var apps []string
	if r.take("share_audio_apps", &apps, false) {
		if apps == nil {
			apps = []string{}
		}
		s.ShareAudioApps = &apps
	}
	if r.missing != "" {
		return VoiceControlEventV5{}, voiceControlErr(VoiceControlErrorInvalid, 0, "state needs %s of the right type", r.missing)
	}
	if err := s.Validate(); err != nil {
		return VoiceControlEventV5{}, &VoiceControlError{Code: VoiceControlErrorInvalid, detail: err.Error()}
	}
	return VoiceControlEventV5{State: s}, nil
}
