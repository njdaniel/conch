// Package translate is conchd's seam to an optional machine-translation
// provider (issue #2836, slice T2 of #2501; docs/design/chat-translation.md
// §2.3, §4.2; ADR-021).
//
// Input: a provider's configuration (adapter, endpoint, locality, key) and
// message bodies. Output: the provider's language pairs, detections, and
// translations reassembled into schema.TranslationPartV1 parts. It owns the
// HTTP client that talks to the provider (no redirect is followed, proxy
// environment variables are ignored, every call has a timeout), the
// provider's identity (ProviderID), and the split of a message body into
// what is sent and what is kept verbatim (Parse, Assemble).
//
// It holds no authorization, no cache and no state: conchd's server package
// decides who may translate what, before and after every call here.
package translate

import (
	"context"
	"errors"
	"fmt"

	"github.com/njdaniel/conch/pkg/schema"
)

// Provider is one translation service behind conchd. Detection and
// translation are separate calls on purpose (design §3): a detection is
// cached once per message revision and shared by every target.
type Provider interface {
	// Languages returns the provider's pairs: for each source language, the
	// targets it translates into.
	Languages(ctx context.Context) (map[string][]string, error)
	// Detect returns the dominant language of text and the confidence, in
	// whole percent (0–100).
	Detect(ctx context.Context, text string) (Detection, error)
	// Translate translates each segment from source into target, with an
	// explicit source (never "auto"), and returns one output per segment, in
	// order.
	Translate(ctx context.Context, segments []string, source, target string) ([]string, error)
}

// Detection is one detect answer.
type Detection struct {
	Lang       string
	Confidence int
}

// Error is a provider call that failed, with the reason the wire names
// (schema.TranslationReason). Its message never holds the request's text or
// the API key.
type Error struct {
	Reason schema.TranslationReason
	Err    error
}

func (e *Error) Error() string { return fmt.Sprintf("translate: %s: %v", e.Reason, e.Err) }
func (e *Error) Unwrap() error { return e.Err }

// ReasonOf is the wire reason of a provider error: the reason an *Error
// carries, else provider_error.
func ReasonOf(err error) schema.TranslationReason {
	var te *Error
	if errors.As(err, &te) {
		return te.Reason
	}
	return schema.TranslationReasonProviderError
}

// ErrMarkupLost is Assemble's answer when a placeholder did not come back
// exactly once: the translation is refused, never shown broken (design §4.2).
var ErrMarkupLost = errors.New("translate: a placeholder was lost or repeated")

// Bounds on a provider's translation (issue #2836 security review): each
// output may be at most OutputBytesPerInputByte times its input plus
// OutputSlackBytes, and a batch at most MaxOutputBytes in all, before
// anything is recorded or sent to a reader.
const (
	OutputBytesPerInputByte = 8
	OutputSlackBytes        = 256
	MaxOutputBytes          = 256 << 10
)

// CheckOutput refuses a translation of inputs that is out of proportion to
// them: provider_error, a transient failure.
func CheckOutput(inputs, outputs []string) error {
	if len(outputs) != len(inputs) {
		return &Error{Reason: schema.TranslationReasonProviderError, Err: errors.New("the answer has the wrong number of segments")}
	}
	total := 0
	for i, out := range outputs {
		total += len(out)
		if len(out) > OutputBytesPerInputByte*len(inputs[i])+OutputSlackBytes || total > MaxOutputBytes {
			return &Error{Reason: schema.TranslationReasonProviderError, Err: errors.New("the answer is out of proportion to the text sent")}
		}
	}
	return nil
}
