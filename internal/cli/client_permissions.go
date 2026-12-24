package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

// maxPermissionsBody caps the permissions document a client reads. The
// catalog has twelve rows; a server that sends more than this is not one to
// believe.
const maxPermissionsBody = 1 << 20

// permissionsDoc is the answer decoded into, with its size bounded.
type permissionsDoc struct {
	schema.PermissionsResponseV1
}

func (permissionsDoc) maxBody() int64 { return maxPermissionsBody }

// GetPermissions reads the permissions document (GET /v1/permissions, any
// operator).
func (c *Client) GetPermissions(ctx context.Context) (schema.PermissionsResponseV1, error) {
	var doc permissionsDoc
	if err := c.roundTrip(ctx, "read permissions", http.MethodGet, c.resolve("v1", "permissions"), nil, &doc); err != nil {
		return schema.PermissionsResponseV1{}, err
	}
	return doc.PermissionsResponseV1, nil
}

// PutPermissions changes the permissions document (PUT /v1/permissions). The
// server refuses a stale revision, and wants a recent proof of identity,
// which the client's reauth hook supplies.
func (c *Client) PutPermissions(ctx context.Context, req schema.PutPermissionsRequestV1) (schema.PermissionsResponseV1, error) {
	var doc permissionsDoc
	if err := c.roundTrip(ctx, "write permissions", http.MethodPut, c.resolve("v1", "permissions"), req, &doc); err != nil {
		return schema.PermissionsResponseV1{}, err
	}
	return doc.PermissionsResponseV1, nil
}

// Dry runs (Permissions V2 B7a, issue #3250): the same writes with
// ?dry_run=1, which the server runs to the end of its transaction and rolls
// back. The answer is what the write would produce and its consequences;
// nothing is changed. A refusal is the real write's.

// permissionsDryRunDoc is a dry run's answer, with its size bounded: the
// document and the consequences, whose name lists the server bounds by its
// people.
type permissionsDryRunDoc struct {
	schema.PermissionsDryRunResponseV1
}

func (permissionsDryRunDoc) maxBody() int64 { return 2 * maxPermissionsBody }

// brakeDryRunDoc is a brake's dry-run answer, with its size bounded.
type brakeDryRunDoc struct {
	schema.PrincipalBrakeDryRunResponseV1
}

func (brakeDryRunDoc) maxBody() int64 { return maxPermissionsBody }

// dryRun is endpoint with the dry-run query.
func dryRun(endpoint *url.URL) *url.URL {
	endpoint.RawQuery = "dry_run=1"
	return endpoint
}

// PutPermissionsDryRun is PutPermissions as a dry run.
func (c *Client) PutPermissionsDryRun(ctx context.Context, req schema.PutPermissionsRequestV1) (schema.PermissionsDryRunResponseV1, error) {
	var doc permissionsDryRunDoc
	if err := c.roundTrip(ctx, "dry-run a permissions change", http.MethodPut, dryRun(c.resolve("v1", "permissions")), req, &doc); err != nil {
		return schema.PermissionsDryRunResponseV1{}, err
	}
	return doc.PermissionsDryRunResponseV1, nil
}

// SetVoicePermissionDryRun is SetVoicePermission as a dry run.
func (c *Client) SetVoicePermissionDryRun(ctx context.Context, id int64, allowed bool) (schema.PrincipalBrakeDryRunResponseV1, error) {
	var doc brakeDryRunDoc
	endpoint := dryRun(c.resolve("v1", "principals", strconv.FormatInt(id, 10), "voice-permission"))
	if err := c.roundTrip(ctx, "dry-run a voice permission", http.MethodPut, endpoint, schema.VoicePermissionRequestV1{VoiceAllowed: allowed}, &doc); err != nil {
		return schema.PrincipalBrakeDryRunResponseV1{}, err
	}
	return doc.PrincipalBrakeDryRunResponseV1, nil
}

// SetInvitePermissionDryRun is SetInvitePermission as a dry run.
func (c *Client) SetInvitePermissionDryRun(ctx context.Context, id int64, may bool) (schema.PrincipalBrakeDryRunResponseV1, error) {
	var doc brakeDryRunDoc
	endpoint := dryRun(c.resolve("v1", "principals", strconv.FormatInt(id, 10), "invite-permission"))
	if err := c.roundTrip(ctx, "dry-run an invite permission", http.MethodPut, endpoint, schema.InvitePermissionRequestV1{MayInvite: may}, &doc); err != nil {
		return schema.PrincipalBrakeDryRunResponseV1{}, err
	}
	return doc.PrincipalBrakeDryRunResponseV1, nil
}

// PutPermissionsSetup makes the owner's one-time setup choice (PUT
// /v1/permissions/setup, Permissions V2 B1b). The server refuses anyone but
// an owner, a choice already made (setup_already_chosen) and a stale
// revision, and wants a recent proof of identity, which the client's reauth
// hook supplies.
func (c *Client) PutPermissionsSetup(ctx context.Context, req schema.PermissionsSetupRequestV1) (schema.PermissionsResponseV1, error) {
	var doc permissionsDoc
	if err := c.roundTrip(ctx, "make the setup choice", http.MethodPut, c.resolve("v1", "permissions", "setup"), req, &doc); err != nil {
		return schema.PermissionsResponseV1{}, err
	}
	return doc.PermissionsResponseV1, nil
}

// bodyTooLargeError is a response that ran past its cap.
type bodyTooLargeError struct{ limit int64 }

func (e *bodyTooLargeError) Error() string {
	return fmt.Sprintf("the server's answer is larger than %d bytes", e.limit)
}

// cappedReader fails, rather than ends, once more than limit bytes are read,
// so an over-long document is refused and not decoded from a cut-off prefix.
type cappedReader struct {
	r     io.Reader
	left  int64
	limit int64
}

func (c *cappedReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, &bodyTooLargeError{limit: c.limit}
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left <= 0 {
		return n, &bodyTooLargeError{limit: c.limit}
	}
	return n, err
}
