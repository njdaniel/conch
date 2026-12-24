package schema

import (
	"errors"
	"fmt"
)

// A channel's bot policy (issue #2924, docs/design/server-chatbots.md §2.5):
// which profiled bots the channel admits, whether always-on bots listen to
// every channel-wide message, and which hosted bots it opted in to, each
// bound to the provider it was told about. It is set through its own route,
// PUT /v1/channels/{c}/bot-policy (a channel manager, or manage_channels),
// not the general settings route. It concerns profiled bots only; an agent
// with no profile is governed by its manifest alone.

// ChannelBotPolicySchemaV1 names a channel bot policy document.
const ChannelBotPolicySchemaV1 = "conch.channel_bot_policy.v1"

// MaxChannelBotOptIns bounds a channel's hosted_opt_ins. Phase 1 supports at
// most 8 profiled bots per instance (design §2.4, N12); the bound leaves room
// for that to grow without a new version.
const MaxChannelBotOptIns = 64

// ChannelBotsPolicy is which profiled bots a channel admits (design §2.5).
type ChannelBotsPolicy string

const (
	// ChannelBotsOff: no profiled bot (bot_policy_off).
	ChannelBotsOff ChannelBotsPolicy = "off"
	// ChannelBotsSelfHostedOnly: self-hosted bots only
	// (bot_policy_self_hosted_only for a hosted one). The default in a
	// private channel.
	ChannelBotsSelfHostedOnly ChannelBotsPolicy = "self_hosted_only"
	// ChannelBotsAny: self-hosted bots, and hosted bots the channel opted in
	// to. The default in a public channel.
	ChannelBotsAny ChannelBotsPolicy = "any"
)

// Valid reports whether p is a recognized policy.
func (p ChannelBotsPolicy) Valid() bool {
	switch p {
	case ChannelBotsOff, ChannelBotsSelfHostedOnly, ChannelBotsAny:
		return true
	default:
		return false
	}
}

// DefaultChannelBotsPolicy is a channel's policy while none is set (design
// §2.5): any in a public channel, self_hosted_only in a private one.
func DefaultChannelBotsPolicy(private bool) ChannelBotsPolicy {
	if private {
		return ChannelBotsSelfHostedOnly
	}
	return ChannelBotsAny
}

// BotHostedOptInV1 is one hosted bot a channel opted in to, bound to the
// provider_id the bot had when it did. A later provider_id change voids it
// (design §2.5).
type BotHostedOptInV1 struct {
	BotID      int64  `json:"bot_id"`
	ProviderID string `json:"provider_id"`
}

// Validate reports whether the opt-in is well-formed.
func (o BotHostedOptInV1) Validate() error {
	if !validJSONID(o.BotID) {
		return errors.New("schema: hosted opt-in bot_id must be a positive id")
	}
	if !ValidBotProviderID(o.ProviderID) {
		return fmt.Errorf("schema: hosted opt-in provider_id must match %s", BotProviderIDPattern)
	}
	return nil
}

// ChannelBotPolicyV1 is one channel's bot policy: the answer to GET
// /v1/channels/{c}/bot-policy. A channel with none set answers its defaults
// (DefaultChannelBotsPolicy, always_on false, no opt-ins). Opt-ins are kept
// under every policy and act only under any, so turning a channel off and on
// again does not lose them.
type ChannelBotPolicyV1 struct {
	// Schema is the document discriminator; always ChannelBotPolicySchemaV1.
	Schema    string            `json:"schema"`
	ChannelID int64             `json:"channel_id"`
	Bots      ChannelBotsPolicy `json:"bots"`
	// AlwaysOn lets a bot whose trigger is all hear every channel-wide
	// message here.
	AlwaysOn bool `json:"always_on"`
	// HostedOptIns is empty (omitted) when the channel opted in to none.
	HostedOptIns []BotHostedOptInV1 `json:"hosted_opt_ins,omitempty"`
}

// Validate reports whether the policy is well-formed.
func (p ChannelBotPolicyV1) Validate() error {
	if p.Schema != ChannelBotPolicySchemaV1 {
		return fmt.Errorf("schema: channel bot policy schema must be %q, got %q", ChannelBotPolicySchemaV1, p.Schema)
	}
	if !validJSONID(p.ChannelID) {
		return errors.New("schema: channel bot policy channel_id must be a positive id")
	}
	return validateChannelBotPolicy(p.Bots, p.HostedOptIns)
}

// PutChannelBotPolicyRequestV1 is the body of PUT /v1/channels/{c}/bot-policy:
// a full replacement. bots is required; always_on omitted is false and
// hosted_opt_ins omitted is none. A bot may be listed once: a request that
// lists one twice is invalid. Each change is audited
// (bot_channel_policy_changed), posted as a system notice in the channel
// (conch.channel_notice.v1, kind bot_policy_changed; issue #3189), and
// drops the bots' sockets.
type PutChannelBotPolicyRequestV1 struct {
	Bots         ChannelBotsPolicy  `json:"bots"`
	AlwaysOn     bool               `json:"always_on,omitempty"`
	HostedOptIns []BotHostedOptInV1 `json:"hosted_opt_ins,omitempty"`
}

// Validate reports whether the request is well-formed.
func (r PutChannelBotPolicyRequestV1) Validate() error {
	return validateChannelBotPolicy(r.Bots, r.HostedOptIns)
}

// PutChannelBotPolicyResponseV1 is the answer to PUT
// /v1/channels/{c}/bot-policy: the policy as stored.
type PutChannelBotPolicyResponseV1 struct {
	Policy ChannelBotPolicyV1 `json:"policy"`
}

// Validate reports whether the response is well-formed.
func (r PutChannelBotPolicyResponseV1) Validate() error {
	return r.Policy.Validate()
}

// validateChannelBotPolicy checks a policy value and its opt-ins: each valid,
// at most MaxChannelBotOptIns, and no bot listed twice.
func validateChannelBotPolicy(bots ChannelBotsPolicy, optIns []BotHostedOptInV1) error {
	if !bots.Valid() {
		return fmt.Errorf("schema: channel bot policy bots %q is not one of off, self_hosted_only, any", bots)
	}
	if len(optIns) > MaxChannelBotOptIns {
		return fmt.Errorf("schema: channel bot policy holds at most %d hosted opt-ins", MaxChannelBotOptIns)
	}
	seen := make(map[int64]bool, len(optIns))
	for i, o := range optIns {
		if err := o.Validate(); err != nil {
			return fmt.Errorf("hosted_opt_ins[%d]: %w", i, err)
		}
		if seen[o.BotID] {
			return fmt.Errorf("schema: channel bot policy lists bot %d twice in hosted_opt_ins", o.BotID)
		}
		seen[o.BotID] = true
	}
	return nil
}
