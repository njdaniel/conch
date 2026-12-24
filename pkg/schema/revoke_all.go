package schema

// RevokeAllCredentialsResponseV1 is the body of
// POST /v1/principals/{id}/credentials/revoke-all: how many live credentials
// the call revoked. It is additive and carries no schema-name field; it is
// versioned by its V1 suffix.
//
// PasskeysRemoved is set only on the holder's own sign-out everywhere
// (design §7.1): the passkeys it removed, or, from the holder's own session
// that is not self_made, passkeys_left with none removed. It is never set
// on a revoke-all on another principal (by a manage_members holder, or the
// AI admin's revoke_all_credentials), which leaves passkeys alone and
// answers the same whether or not the target has any (T2). A server that
// predates passkeys omits it.
type RevokeAllCredentialsResponseV1 struct {
	Revoked         int                `json:"revoked"`
	PasskeysRemoved *PasskeysRemovedV1 `json:"passkeys_removed,omitempty"`
}

// RevokeAllCredentialsRequestV1 is the optional body of
// POST /v1/principals/{id}/credentials/revoke-all (ADR-025 decision 9): on
// the holder's own sign-out everywhere from a self_made session,
// KeepPasskeys names the passkeys it keeps, and every other passkey it
// applies to is removed, as on a password change (ChangePasswordRequestV1).
// An empty or absent body removes them all. It is ignored on a revoke-all
// on another principal, which removes no passkey.
type RevokeAllCredentialsRequestV1 struct {
	KeepPasskeys []int64 `json:"keep_passkeys,omitempty"`
}

// Validate reports whether the ids are positive and listed once.
func (r RevokeAllCredentialsRequestV1) Validate() error {
	return validatePasskeyIDs("keep_passkeys", r.KeepPasskeys)
}
