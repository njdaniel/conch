package voicehelper

import (
	"bytes"

	"github.com/njdaniel/conch/pkg/schema"
)

// The commands the owner writes, in the version of the session (design note
// §20.2). v2's five shared commands carry v1's fields, so each is built from
// the same arguments; version "" is v1, the version of a session whose hello
// has not been answered. A v6 session's five are v4's bodies under v6's name
// (pkg/schema/voice_control_v6.go), and set_volumes is v6's own.

func isV6(version string) bool { return version == schema.VoiceControlSchemaV6 }

// v6Line is a command v6 carries over: the message in its v4 form, which
// validates it, written with v6's name. pkg/schema has no v6 type for these.
type v6Line struct{ schema.VoiceControlMessage }

// MarshalJSON is the v4 line with its schema field, the first, renamed.
func (l v6Line) MarshalJSON() ([]byte, error) {
	line, err := schema.MarshalVoiceControlLine(l.VoiceControlMessage)
	if err != nil {
		return nil, err
	}
	return bytes.Replace(bytes.TrimSuffix(line, []byte{'\n'}), []byte(`"schema":"`+schema.VoiceControlSchemaV4+`"`),
		[]byte(`"schema":"`+schema.VoiceControlSchemaV6+`"`), 1), nil
}

// setVolumesMsg is v6's set_volumes; no other version has it.
func setVolumesMsg(id int64, volumes []schema.VoiceControlVolumeV6, more bool) schema.VoiceControlMessage {
	return schema.VoiceControlSetVolumesV6{
		Schema: schema.VoiceControlSchemaV6, Kind: schema.VoiceControlCommandV6SetVolumes, ID: id,
		Volumes: volumes, More: more,
	}
}

func isV2(version string) bool { return version == schema.VoiceControlSchemaV2 }

func startMsg(version string, id int64, p Profile, channel string, muted, deafened bool) schema.VoiceControlMessage {
	if isV6(version) {
		return v6Line{schema.VoiceControlStartV4{
			Schema: schema.VoiceControlSchemaV4, Kind: schema.VoiceControlCommandV4Start, ID: id,
			Server: p.Server, Channel: channel, PrincipalID: p.PrincipalID,
			Credential: p.Credential, Muted: muted, Deafened: deafened,
		}}
	}
	if isV2(version) {
		return schema.VoiceControlStartV2{
			Schema: schema.VoiceControlSchemaV2, Kind: schema.VoiceControlCommandStart, ID: id,
			Server: p.Server, Channel: channel, PrincipalID: p.PrincipalID,
			Credential: p.Credential, Muted: muted, Deafened: deafened,
		}
	}
	return schema.VoiceControlStartV1{
		Schema: schema.VoiceControlSchemaV1, Kind: schema.VoiceControlCommandStart, ID: id,
		Server: p.Server, Channel: channel, PrincipalID: p.PrincipalID,
		Credential: p.Credential, Muted: muted, Deafened: deafened,
	}
}

func setMuteMsg(version string, id int64, on bool) schema.VoiceControlMessage {
	if isV6(version) {
		return v6Line{schema.VoiceControlSetMuteV4{Schema: schema.VoiceControlSchemaV4, Kind: schema.VoiceControlCommandV4SetMute, ID: id, Muted: on}}
	}
	if isV2(version) {
		return schema.VoiceControlSetMuteV2{Schema: schema.VoiceControlSchemaV2, Kind: schema.VoiceControlCommandSetMute, ID: id, Muted: on}
	}
	return schema.VoiceControlSetMuteV1{Schema: schema.VoiceControlSchemaV1, Kind: schema.VoiceControlCommandSetMute, ID: id, Muted: on}
}

func setDeafenMsg(version string, id int64, on bool) schema.VoiceControlMessage {
	if isV6(version) {
		return v6Line{schema.VoiceControlSetDeafenV4{Schema: schema.VoiceControlSchemaV4, Kind: schema.VoiceControlCommandV4SetDeafen, ID: id, Deafened: on}}
	}
	if isV2(version) {
		return schema.VoiceControlSetDeafenV2{Schema: schema.VoiceControlSchemaV2, Kind: schema.VoiceControlCommandSetDeafen, ID: id, Deafened: on}
	}
	return schema.VoiceControlSetDeafenV1{Schema: schema.VoiceControlSchemaV1, Kind: schema.VoiceControlCommandSetDeafen, ID: id, Deafened: on}
}

func getState(version string, id int64) schema.VoiceControlMessage {
	if isV6(version) {
		return v6Line{schema.VoiceControlGetStateV4{Schema: schema.VoiceControlSchemaV4, Kind: schema.VoiceControlCommandV4GetState, ID: id}}
	}
	if isV2(version) {
		return schema.VoiceControlGetStateV2{Schema: schema.VoiceControlSchemaV2, Kind: schema.VoiceControlCommandGetState, ID: id}
	}
	return schema.VoiceControlGetStateV1{Schema: schema.VoiceControlSchemaV1, Kind: schema.VoiceControlCommandGetState, ID: id}
}

func leaveMsg(version string, id int64) schema.VoiceControlMessage {
	if isV6(version) {
		return v6Line{schema.VoiceControlLeaveV4{Schema: schema.VoiceControlSchemaV4, Kind: schema.VoiceControlCommandV4Leave, ID: id}}
	}
	if isV2(version) {
		return schema.VoiceControlLeaveV2{Schema: schema.VoiceControlSchemaV2, Kind: schema.VoiceControlCommandLeave, ID: id}
	}
	return schema.VoiceControlLeaveV1{Schema: schema.VoiceControlSchemaV1, Kind: schema.VoiceControlCommandLeave, ID: id}
}
