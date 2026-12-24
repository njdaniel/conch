package store

import "context"

// withoutDecidingCredential is ctx marked for a member decision that
// deliberately names no credential: CastMemberDecision otherwise refuses it
// with ErrNoDecidingCredential. Store tests use it to exercise membership and
// authority rules without a credential row; the credential checks
// themselves are tested with WithDecidingCredential.
func withoutDecidingCredential(ctx context.Context) context.Context {
	return context.WithValue(ctx, noDecidingCredentialKey{}, true)
}
