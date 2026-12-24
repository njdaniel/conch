package schema

import "fmt"

// MaxHookLabelLength is the longest allowed hook label, in characters.
const MaxHookLabelLength = 100

// HookFormat is the body format a hook's ingest URL reads (issue #3036,
// docs/design/webhook-adapter.md §13). It is set once, at creation, and is
// never sniffed from a body. The empty value means HookFormatConch.
type HookFormat string

const (
	// HookFormatConch reads a v1 post object or text/plain: every hook
	// created before formats existed, and the default.
	HookFormatConch HookFormat = "conch"
	// HookFormatDiscord reads a Discord execute-webhook body
	// (DiscordWebhookPayloadV1) and answers as Discord does.
	HookFormatDiscord HookFormat = "discord"
	// HookFormatSlack reads a Slack incoming-webhook body
	// (SlackWebhookPayloadV1) and answers as Slack does.
	HookFormatSlack HookFormat = "slack"
)

// Normalize returns f with the empty value read as HookFormatConch.
func (f HookFormat) Normalize() HookFormat {
	if f == "" {
		return HookFormatConch
	}
	return f
}

// Validate reports whether f is a known format; empty is allowed and means
// HookFormatConch.
func (f HookFormat) Validate() error {
	switch f.Normalize() {
	case HookFormatConch, HookFormatDiscord, HookFormatSlack:
		return nil
	}
	return fmt.Errorf("schema: hook format must be %q, %q or %q", HookFormatConch, HookFormatDiscord, HookFormatSlack)
}

// ErrorCodeHookFormatMismatch is the 400 a hook's ingest answers when the
// body is not in the hook's format and looks like another format's
// (docs/design/webhook-adapter.md §13.5). The message names both formats.
const ErrorCodeHookFormatMismatch = "hook_format_mismatch"

// CreateHookRequest is the request body for provisioning a webhook ingest
// token bound to a channel and an attributed principal. Label is an optional
// operator-chosen name that helps tell hooks apart when listing them.
type CreateHookRequest struct {
	Channel   string `json:"channel"`
	Principal int64  `json:"principal"`
	Label     string `json:"label,omitempty"`
	// Format is the body format the hook reads (issue #3036). Omitted or
	// empty means HookFormatConch. Additive: a server that predates it
	// refuses a request carrying it, since create requests decode strictly.
	Format HookFormat `json:"format,omitempty"`
}

// Validate reports whether the optional label and format are acceptable. The
// label is shown in lists and written to the audit log, so it passes the
// display-name rule of ValidateDisplayName; empty stays allowed.
func (r CreateHookRequest) Validate() error {
	if err := r.Format.Validate(); err != nil {
		return err
	}
	if r.Label == "" {
		return nil
	}
	return ValidateDisplayName("hook label", r.Label, MaxHookLabelLength)
}

// CreateHookResponse is the response body after a hook is provisioned. The
// token is shown once at creation and never again. ID is the handle for
// listing and revoking the hook; it is omitted by servers that predate it.
type CreateHookResponse struct {
	ID    int64  `json:"id,omitempty"`
	Token string `json:"token"`
}

// HookV1 describes one webhook hook. It never contains the token or its hash:
// the token is shown once, in the create response. RevokedAt is omitted while
// the hook is active.
type HookV1 struct {
	ID        int64      `json:"id"`
	Channel   string     `json:"channel"`
	Principal int64      `json:"principal"`
	Label     string     `json:"label"`
	CreatedAt Timestamp  `json:"created_at"`
	RevokedAt *Timestamp `json:"revoked_at,omitempty"`
	// Format is the body format the hook reads (issue #3036). Omitted for
	// HookFormatConch, and by a server that predates formats, whose every
	// hook is a conch hook.
	Format HookFormat `json:"format,omitempty"`
}

// ListHooksResponseV1 is the response to listing hooks, newest first, revoked
// ones included. Producers must send an empty slice, not nil, so the wire form
// is [] rather than null.
type ListHooksResponseV1 struct {
	Hooks []HookV1 `json:"hooks"`
	// OtherHooks is how many hooks the list leaves out because they post in
	// a channel the reader is not in and the reader does not hold
	// manage_channels (ADR-014, docs/design/admin-roles.md §7.3). Omitted
	// when 0, and by a server that predates it.
	OtherHooks int64 `json:"other_hooks,omitempty"`
}
