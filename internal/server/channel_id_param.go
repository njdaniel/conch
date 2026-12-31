package server

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// channelIDMatches checks the optional precondition schema.ChannelIDParam: the
// id of the channel the caller means by the name in its request (issue #3736).
// It writes the response and returns false for a value that is not one positive
// integer (400) and for the id of another channel than the name resolved to
// (409 channel_mismatch).
//
// Call it after the access checks and before any effect. After, because the 409
// says that a channel holds the name: whoever may not see that channel must
// have been answered channel_not_found already. Before, because nothing may be
// stored, removed or audited for a channel the caller did not mean.
//
// channelID is the id the handler resolved the name to, once, and works with
// from then on. So the comparison needs no transaction with the write that
// follows: a rename that commits in between moves the name, not the write,
// which still goes to the channel the caller meant.
func channelIDMatches(w http.ResponseWriter, r *http.Request, channelID int64) bool {
	serr := channelIDRefusal(r, channelID)
	switch {
	case serr == nil:
		return true
	case serr.Code == schema.ErrorCodeChannelMismatch:
		writeError(w, http.StatusConflict, serr.Code, serr.Message)
	default:
		writeError(w, http.StatusBadRequest, serr.Code, serr.Message)
	}
	return false
}

// channelIDRefusal is channelIDMatches without the response: the refusal, or
// nil.
func channelIDRefusal(r *http.Request, channelID int64) *schema.Error {
	malformed := &schema.Error{Code: "invalid_request", Message: "channel_id must be a positive integer, given once"}
	// Not r.URL.Query(), which drops what it cannot read: an id that the
	// caller gave must never be passed over in silence.
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil && strings.Contains(r.URL.RawQuery, schema.ChannelIDParam) {
		return malformed
	}
	values, present := query[schema.ChannelIDParam]
	if !present {
		return nil
	}
	if len(values) != 1 {
		return malformed
	}
	id, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || id <= 0 {
		return malformed
	}
	if id != channelID {
		return &schema.Error{Code: schema.ErrorCodeChannelMismatch, Message: "the channel name now resolves to another channel"}
	}
	return nil
}
