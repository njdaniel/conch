package schema

import (
	"errors"
	"fmt"
)

// BotInterventionSchemaV1 names the cancel-only projection of an
// intervention a profiled bot is given (issue #2924,
// docs/design/server-chatbots.md §2.2(1)).
const BotInterventionSchemaV1 = "conch.bot_intervention.v1"

// BotInterventionV1 is an intervention as a profiled bot sees it, in both
// the poll (GET /v1/sessions/{id}/interventions, MCP poll_interventions) and
// the ack response (REST and MCP): only a cancel on one of its own runs, and
// only its id, run and kind. Every other kind, and every free text (a body,
// a reason, who asked), is withheld: a model must not be handed text a
// person wrote outside the trigger's context.
type BotInterventionV1 struct {
	// Schema is the document discriminator; always BotInterventionSchemaV1.
	Schema string `json:"schema"`
	ID     int64  `json:"id"`
	RunID  int64  `json:"run_id"`
	// Kind is always cancel.
	Kind InterventionKind `json:"kind"`
}

// Validate reports whether the projection is well-formed: positive ids and
// the kind cancel.
func (b BotInterventionV1) Validate() error {
	if b.Schema != BotInterventionSchemaV1 {
		return fmt.Errorf("schema: bot intervention schema must be %q, got %q", BotInterventionSchemaV1, b.Schema)
	}
	if !validJSONID(b.ID) || !validJSONID(b.RunID) {
		return errors.New("schema: bot intervention id and run_id must be positive ids")
	}
	if b.Kind != InterventionKindCancel {
		return fmt.Errorf("schema: bot intervention kind must be %q, got %q", InterventionKindCancel, b.Kind)
	}
	return nil
}

// BotInterventionFrom projects i for a profiled bot. It reports false for
// every kind but cancel, which a bot is not shown at all.
func BotInterventionFrom(i InterventionV1) (BotInterventionV1, bool) {
	if i.Kind != InterventionKindCancel {
		return BotInterventionV1{}, false
	}
	return BotInterventionV1{Schema: BotInterventionSchemaV1, ID: i.ID, RunID: i.RunID, Kind: i.Kind}, true
}

// ListBotInterventionsResponseV1 is the poll answer for a profiled bot: the
// cancels on its own runs that match, ordered by id. Interventions is always
// a JSON array; producers send an empty slice, never null.
type ListBotInterventionsResponseV1 struct {
	Interventions []BotInterventionV1 `json:"interventions"`
}

// Validate reports whether the list is well-formed.
func (r ListBotInterventionsResponseV1) Validate() error {
	if r.Interventions == nil {
		return errors.New("schema: bot interventions must be an array")
	}
	var last int64
	for i, b := range r.Interventions {
		if err := b.Validate(); err != nil {
			return fmt.Errorf("interventions[%d]: %w", i, err)
		}
		if b.ID <= last {
			return errors.New("schema: bot interventions must be in ascending id order, each once")
		}
		last = b.ID
	}
	return nil
}
