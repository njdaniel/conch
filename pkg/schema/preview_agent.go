package schema

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Preview of an agent (Permissions V2 B7a-3, issue #3252;
// docs/design/permissions-v2/03-design.md §5.6, decision D-B7-5;
// docs/design/permission-preview.md §13): an agent may be the target of
// Conch-Preview-As, and the entry read's answer then carries one more block,
// PreviewAgentV1, with what the server holds the agent to. Additive: a
// person's preview and a role simulation carry no agent block, and a client
// that predates it reads the rest of the answer as before.

// PreviewAgentV1 is PreviewResponseV1.Agent: an agent target's capabilities,
// channel grants, brakes, sponsor and suspended grants, as the server treats
// the agent now. It is read-only and grants nothing: it is the manifest the
// caller may already read (GET /v1/principals/{id}/manifest needs the
// manage_members a preview needs), with the ceiling's suspensions beside it,
// redacted to the channels the caller may see.
//
// "The declared surface" of 03 §5.6 is Capabilities (D-B7-5): the routes and
// tools each capability opens are not listed here; they follow from it.
type PreviewAgentV1 struct {
	// Manifest is true when the agent has a stored manifest the server can
	// read. An agent without one, or with one that does not decode, may do
	// nothing (deny by default), and every list below is then [].
	Manifest bool `json:"manifest"`
	// Capabilities is the manifest's capabilities, in its order, as stored:
	// one the ceiling suspends is listed here and in Suspended. Never nil.
	Capabilities []Capability `json:"capabilities"`
	// ChannelGrants is the manifest's channel grants, as stored, for the
	// channels the caller may see (the caller's own channel directory, every
	// channel for a holder of manage_channels). Never nil. Voice grants join
	// it once they exist (B4).
	ChannelGrants []ChannelGrant `json:"channel_grants"`
	// HiddenChannelGrants counts the manifest's grants in channels the
	// caller may not see: they are counted, never named. Always sent, 0
	// included.
	HiddenChannelGrants int `json:"hidden_channel_grants"`
	// Permissions is the agent-grantable operator permissions the manifest
	// lists, as stored, in its order (an AI administrator's grant). What the
	// agent holds of them now is PreviewResponseV1.Permissions. Never nil.
	Permissions []Permission `json:"permissions"`
	// Brakes is the brakes on the agent.
	Brakes PreviewAgentBrakesV1 `json:"brakes"`
	// Sponsor is the person accountable for the agent (B5). Absent for an
	// agent with no sponsor row.
	Sponsor *PreviewSponsorV1 `json:"sponsor,omitempty"`
	// Suspended is the grants of the manifest that the sponsor's ceiling
	// suspends now, as GetAgentManifestResponseV1.Suspended carries them,
	// and for the same two readers: an owner and the agent's sponsor. A
	// reason is a fact about the sponsor, so any other caller gets none.
	// Entries in a channel the caller may not see are left out. Absent when
	// none is suspended or the caller is not shown them.
	Suspended []SuspendedGrantV1 `json:"suspended,omitempty"`
}

// PreviewAgentBrakesV1 is the brakes on a previewed agent: the answers whoami
// would give it. Always sent, false included.
type PreviewAgentBrakesV1 struct {
	// VoiceAllowed is whether the agent may use voice. Every voice route
	// refuses an agent today, so it is false.
	VoiceAllowed bool `json:"voice_allowed"`
}

// PreviewSponsorV1 names a previewed agent's sponsor: an id and a name, as
// the operator's principal list already shows them (PrincipalAdminV1's
// sponsor_id) to a holder of manage_members.
type PreviewSponsorV1 struct {
	PrincipalID int64  `json:"principal_id"`
	Name        string `json:"name"`
}

// MarshalJSON writes the three lists as [] when nil, never null.
func (a PreviewAgentV1) MarshalJSON() ([]byte, error) {
	type wire PreviewAgentV1
	w := wire(a)
	if w.Capabilities == nil {
		w.Capabilities = []Capability{}
	}
	if w.ChannelGrants == nil {
		w.ChannelGrants = []ChannelGrant{}
	}
	if w.Permissions == nil {
		w.Permissions = []Permission{}
	}
	return json.Marshal(w)
}

// Validate reports whether a is a well-formed agent block: known
// capabilities, well-formed channel grants at most one per channel, a
// non-negative hidden count, a sponsor with a positive id, and well-formed
// suspended entries. Permissions are not checked: the vocabulary is
// client-tolerant.
func (a PreviewAgentV1) Validate() error {
	for _, c := range a.Capabilities {
		if !c.Valid() {
			return fmt.Errorf("schema: preview agent capability %q is not known", c)
		}
	}
	seen := make(map[int64]struct{}, len(a.ChannelGrants))
	for _, g := range a.ChannelGrants {
		if err := g.Validate(); err != nil {
			return err
		}
		if _, dup := seen[g.ChannelID]; dup {
			return fmt.Errorf("schema: preview agent lists channel %d more than once", g.ChannelID)
		}
		seen[g.ChannelID] = struct{}{}
	}
	if a.HiddenChannelGrants < 0 {
		return errors.New("schema: preview agent hidden_channel_grants must not be negative")
	}
	if a.Sponsor != nil && a.Sponsor.PrincipalID <= 0 {
		return fmt.Errorf("schema: preview agent sponsor principal_id must be positive, got %d", a.Sponsor.PrincipalID)
	}
	for _, g := range a.Suspended {
		if err := g.Validate(); err != nil {
			return err
		}
	}
	return nil
}
