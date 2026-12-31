package schema

// ChannelIDParam is an optional query parameter of the routes and sockets that
// name a channel (issue #3736): the positive id of the channel the caller
// means. A channel can be renamed and its name given to another, and a name
// alone then reaches the other one. After resolving the name and checking
// access, conchd refuses a different id with ErrorCodeChannelMismatch, before
// any effect. Absent, the name alone decides, as before; malformed or repeated
// values are 400 invalid_request. It is in the query, never in a body: bodies
// are decoded strictly, so an older conchd would refuse the field, while it
// ignores a query parameter it does not know. A server older than the parameter
// therefore answers for whatever channel holds the name.
const ChannelIDParam = "channel_id"

// ErrorCodeChannelMismatch (409) means the name resolved to another channel
// than ChannelIDParam gave, and nothing was done. It is only told to a caller
// who may see that other channel; anyone else gets 404 channel_not_found, as
// for any name they may not see. Clients may follow the held id to its current
// name.
const ErrorCodeChannelMismatch = "channel_mismatch"
