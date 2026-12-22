// Package benchwire is the harness-internal protocol between the benchmark
// driver (e2e/bench) and its setup-C process (e2e/bench/cellsd), issue #3206.
//
// Input and output: the JSON bodies of cellsd's admin listener, which only the
// driver calls, to seed accounts before a run. It owns nothing else. These are
// not product wire shapes: no client of conchd ever sees them, and the routes
// exist only in a benchmark binary on the spike branch. Everything the
// measured load says to either setup is a pkg/schema type.
package benchwire

// CommunitiesPath lists the communities cellsd made, with each operator's
// instance credential (GET, admin listener only).
const CommunitiesPath = "/bench/admin/communities"

// LinkPath gives a principal of one cell an instance account, a live link and
// an instance credential, and records its password for sign-in (POST, admin
// listener only).
const LinkPath = "/bench/admin/link"

// SignInPath is the instance sign-in that stands in for the one P2 builds:
// the spike has no instance sign-in route. It takes schema.LoginRequestV1 and
// answers schema.LoginResponseV1 (POST, front listener).
const SignInPath = "/bench/instance/sign-in"

// Community is one community cellsd serves.
type Community struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	OperatorID    int64  `json:"operator_id"`
	OperatorToken string `json:"operator_token"`
}

// Communities is the answer of CommunitiesPath.
type Communities struct {
	Communities []Community `json:"communities"`
}

// LinkRequest is the body of LinkPath.
type LinkRequest struct {
	CommunityID string `json:"community_id"`
	PrincipalID int64  `json:"principal_id"`
	Name        string `json:"name"`
	Password    string `json:"password"`
}

// LinkResponse is the answer of LinkPath: an instance credential, shown once.
type LinkResponse struct {
	Token string `json:"token"`
}
