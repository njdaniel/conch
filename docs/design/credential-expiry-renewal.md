# Credential expiry renewal

**Status** — Accepted by Nick on 2026-12-02 ("merge 2411 and 2412 with your recommendations"), [issue #2385](https://github.com/njdaniel/conch/issues/2385). The decisions are in §7.
**Baseline** — `69d04295`, 2026-12-02. Credential REST bodies use V1, audit
exports use `conch.audit_event.v1`, and the SQLite migration lock ends at 61.

An operator can extend or shorten the deadline of an existing fixed-expiry
credential. A voice room records the credential ID of each holder. Keeping
that ID lets the room continue past the original deadline when renewed in
time. The room rotates when a holder becomes invalid under the existing
rules. See [voice control plane §5](voice-control-plane.md#5-live-enforcement).

## 1. Wire contract

`POST /v1/credentials/{credential_id}/renew` accepts `RenewCredentialRequestV1`
and returns HTTP 200 with `CredentialV1` directly. `credential_id` is a positive
integer. The response includes the same ID, principal, label and creation time,
with the resulting `expires_at`. It carries neither the bearer nor its hash.

```go
type RenewCredentialRequestV1 struct {
    ExpiresAt Timestamp `json:"expires_at"`
}
```

For example, `{"expires_at":"2026-12-02T16:00:00.000Z"}` sets an absolute
deadline. Use the schema’s RFC 3339 decoding and UTC millisecond precision.
Require the normalized instant to be strictly after the write-time clock. An
earlier or later deadline is valid. The current deadline is a 200 no-op after
the same authorization and liveness checks. Fixed expiries use the same range
as at issuance. The renewable-on-use minimum and maximum apply only to that
separate credential type.

| Status and `schema.Error.code` | Condition |
| --- | --- |
| `400 invalid_request` | Bad ID or JSON, missing or null `expires_at`, or a normalized deadline at or before now. Reject unknown fields and trailing JSON. |
| `413 request_too_large` | Body exceeds the existing decoder bound. |
| `404 credential_not_found` | Unknown credential or an owner’s credential named by a non-owner with renewal permission. Use the same response body for both. |
| `409 credential_revoked` | The credential is revoked, has a stale auth generation, or is setup-scoped. Use rotate’s `currentAuthSQL` rule. |
| `409 principal_disabled` | The target principal is disabled. |
| `409 credential_not_fixed_expiry` | The credential renews on use, has an idle bound, or has no expiry. |
| `409 credential_expired` | The current fixed expiry is at or before now. |

The existing authentication, permission and recent-auth gates supply their
usual 401 and 403 responses. Unexpected store errors use `500 internal_error`.

### Schema version and golden fixtures

The schema-change skill treats a new schema type, an optional field or a
documentation change as compatible, with no version bump. Renewal adds
`RenewCredentialRequestV1` on a new route. Its required field belongs only to
that new type. The response reuses `CredentialV1`, and `credential_extended`
and the new refusal codes are values of existing open string fields in
`AuditEventV1` and `schema.Error`. Confirm that #2385 covers the change before
editing `pkg/schema`.

Removing, renaming or retyping a field, changing published semantics, or
adding a required field to a published type would require Nick’s sign-off
recorded on #2385 before writing code. Add the next version alongside the
published type and update any version registry or type dispatch for that
shape. Published types and golden files are immutable.

Regenerate the golden fixtures under `pkg/schema/testdata/`. This proposal
adds the following files and keeps every existing fixture byte-identical,
including the credential, audit, and error fixtures.

| New file | Coverage |
| --- | --- |
| `renew-credential-request-v1.json` | Required absolute `expires_at` at canonical UTC millisecond precision. |
| `credential-v1-renewed.json` | Bare `CredentialV1` success response with the original ID, principal, label and creation time and the new expiry. |
| `audit-event-v1-credential-renewed.json` | `conch.audit_event.v1` for a kept sign-in’s daily `credential_renewed`, with the same actor and principal subject and detail `credential=<id> label="kept operator sign-in"`. |
| `audit-event-v1-credential-extended.json` | `conch.audit_event.v1` for explicit fixed-expiry `credential_extended`, with the actor, principal subject and canonical old and new deadlines. |

Add the new request to `TSTypes` with family `renew-credential-request-v1`.
Run `go generate ./pkg/schema` and include the regenerated
`web/src/schema/generated.ts` and `web/src/schema/generated.families.ts` in
the implementation PR. The existing `credential-v1` family covers the
renewed response. Generate TypeScript from Go and use the web schema fixture
tests to verify both families.

### Compatibility diff

Use `69d04295` as the old side and test both directions with a valid,
full-scope credential. For the fixture diff in the implementation PR, use
its merge target as `SCHEMA_COMPAT_BASE` and require both
`./scripts/schema-compat.sh` and `go test ./pkg/schema/...` to pass.

| Pairing | Expected wire behavior |
| --- | --- |
| Old client → new server | Existing issue, list, rotate and revoke requests keep their status and body shapes. An old reader decodes the renewed expiry through the existing `expires_at` field. It accepts the new audit row as `conch.audit_event.v1` because `action` accepts any nonempty string. `conch audit export` passes the line through verbatim. A consumer filtering for known actions skips the unmatched action and continues reading. Existing calls receive none of the renewal-only refusal codes. |
| New client → old server | Existing operations and audit rows decode with their existing schemas. Use `/healthz` `version` to recognize releases predating renewal. On an unknown build, an authenticated `POST /v1/credentials/{credential_id}/renew` to the baseline gets the router’s HTTP 404 with `Content-Type: text/plain; charset=utf-8` and body `404 page not found\n`. Treat that as renewal unavailable and stop without issuing or rotating a credential. On the new server, the structured HTTP 404 `{"code":"credential_not_found","message":"credential not found"}` means the route exists and refused the target. With auth enabled, a missing or invalid bearer returns `401 unauthenticated` on either server and gives no indication of renewal support. |

## 2. Authorization and audit

**Security-review correction (PR #2437, issue #2435):** renewal never changes
`issued_by`. The earlier restamp decision was withdrawn because renewal keeps
the bearer and must not re-base the original maker’s authority.

- Use `accessPermission` with `schema.PermActAsMembers` and `reauthAlways`,
  like rotate. A browser operator session needs recent proof. A script
  credential follows the existing script exemption. `--auth off` follows the
  existing `system` actor convention. Setup credentials and preview have no
  access to this route.
- Under the write lock, re-read the actor’s permission and owner standing
  via `requireActorPermissionTx` and `forbidOwnerTx`. Apply rotate’s owner
  masking before inspecting target state. An owner or the system may renew any
  eligible row. A non-owner may renew its own credential or a row whose
  `issued_by` names that caller; another non-owner’s row and an owner-issued
  row are refused with the existing permission-denied error inside the same
  transaction. Apply `issuerCoversTargetTx` before exposing the lifecycle of
  an agent credential. This prevents an operator from extending access to
  agent permissions they do not hold. For an owner or system renewal, the
  original issuer need not be the caller.
- For a changed deadline, leave `issued_by` unchanged and append one
  `credential_extended` audit row via `appendAuditEventTx` in the same
  transaction. Actor is `auditActor(ctx)` and subject is
  `principal:<target_id>`, as for rotate. Detail is
  `credential=<id> from=<old UTC timestamp> to=<new UTC timestamp>` with
  canonical milliseconds. The row contains no bearer, hash or room name.
  A refusal writes no credential change or renewal audit. Existing
  `access_denied` auditing still applies. This change requires a
  security-reviewer pass before merge.

## 3. Store and voice enforcement

`Store.RenewCredential` uses `withImmediateTx`. Recheck the actor before
reading the target and its principal. Apply owner masking, issuer-or-self
authorization, agent grant coverage and eligibility checks in that
transaction. Use `credentialNow()` at millisecond precision just before the
update. Require an enabled principal and a current, full, unrevoked
credential with `expires_at > now`, `renew_ms IS NULL` and `idle_ms IS NULL`.
Update only `expires_at` for that ID, guarding on the old expiry as read,
`expires_at > now`, `revoked_at IS NULL`, fixed-expiry shape and an enabled,
current principal. Require one affected row. Roll back on a failed guard or
audit insert. A revoke that obtains the lock first makes renewal fail. A
revoke that follows a successful renewal still ends the credential normally.

The new deadline uses `credentials.expires_at` from migration `6 credentials`.
The audit row uses the existing text columns from `1 baseline`. Both kinds of
rows keep their current encoding, so existing rows stay readable without a
backfill and this design needs no migration. The baseline’s final entry in
`internal/server/store/migrations.lock` is `61 dm_file_expiry unreleased`.
If implementation changes the persisted shape, ship a SQLite migration in
the same PR and preserve reads of old rows. Append a uniquely named,
lower-snake-case migration to `namedMigrations` and run
`go generate ./internal/server/store` to append its
`<number> <name> unreleased` lock entry in order.
`issued_by`, `self_made`, auth generation, token hash and credential ID stay
intact. Holder rows, socket bindings and private-call endpoints still refer
to that ID. The request does not invoke `credentialRevoked` or emit a voice
or credential event. The DM and private-call authorization and expiry paths
continue to use the current row and its original provenance.

The voice sweep’s first read can see the old deadline in SQLite while a
renewal commits. For a `credential_expired` candidate, re-run the holder
query inside the same write transaction that would retire the room, at the
sweep’s sampled time. Skip retirement when all holders are valid. If another
holder still fails the check, use the current reason and existing precedence.
Only a committed retirement triggers LiveKit deletion. Other rotation
triggers, including revocation, continue through their existing paths.

## 4. Implementation paths

| File and function or table | Change |
| --- | --- |
| `pkg/schema/credential.go` — `RenewCredentialRequestV1`, `Validate` | Add the request, `ErrorCodeCredentialExpired`, `ErrorCodeCredentialNotFixedExpiry` and `AuditActionCredentialExtended`; keep `AuditActionCredentialRenewed` for kept sign-ins. Reuse `CredentialV1` and `schema.Error`. |
| `pkg/schema/ts.go` — `TSTypes` | Register the request. The response already has a generated type. Run `go generate ./pkg/schema` for the web schema. |
| `internal/server/routes.go` — `Server.routeTable`, `recentAuthRoutes` | Register the renew POST with `PermActAsMembers`, `reauthAlways` and the default non-previewable setting. |
| `internal/server/credentials.go` — `Server.handleRenewCredential` | Use `pathID`, `decodeJSONBody`, `authorityWriteGap`, `refuseLostPermission` and the existing audit actor binding. Map store refusals and write the token-free response with `Cache-Control: no-store`. |
| `internal/server/store/credentials.go` — `Store.RenewCredential` | Add the guarded transaction, typed state errors and audit. Reuse `currentAuthSQL` and `msToTimestampPtr`. Automatic renewal still uses `store/resolve.go`’s `renewCredential`. |
| `internal/server/store/voice.go` — `invalidVoiceRooms`, `Store.RotateVoiceRoom`, new `Store.RotateExpiredVoiceRoom` | Let the holder query use the transaction connection. Share the retirement code with the expiry recheck and return the reason actually used. Keep direct archival rotation on `RotateVoiceRoom`. |
| `internal/server/voice_presence.go` — `voicePoller.rotateInvalid` | Use the checked method for expiry candidates and retire or delete only when the store reports a rotation. |
| `docs/manual.md` — credential administration; `docs/design/voice-control-plane.md` — §5; `docs/design/permission-preview.md` — route inventory | Document the REST request, lifecycle refusals, version detection, the expiry recheck and renewal’s place next to rotate. |

## 5. MCP parity

Renewal follows rotate as a REST administration operation. The MCP tools and
`internal/server/admin_actions.go` catalog expose neither operation.
`act_as_members` cannot be granted to an AI administrator. Keep renewal off
the catalog and add the route to the exclusions pinned by
`TestAdminCatalogMatchesRouteTable` in `internal/server/admin_catalog_test.go`.

Review the MCP input and output definitions in `internal/server/mcp.go` in
the same PR as the schema. `describe_admin_actions` continues to return
`AdminCatalogResponseV1`. `submit_admin_action` wraps direct
`list_credentials` and `export_audit` results in `AdminActionResultV1`.
`run_approved_action` uses the same envelope for gated actions. A renewed
timestamp and a new open-string audit action require no MCP definition edits.
Verify that `describe_admin_actions` omits renewal and that an authenticated
AI administrator submitting `renew_credential` gets an MCP tool error with
`schema.Error.code` `admin_action_unknown` (HTTP 400 at the REST admin door).
Sync any affected MCP definitions and REST/WS handler docs in the
implementation PR. The REST additions are listed in §4. The voice WS
contract continues to use its existing events.

## 6. Verification

Reference #2385 and label the implementation PR `area/schema`. The changes
planned for `pkg/schema/audit_test.go`, `pkg/schema/testdata/audit-event-v1-credential-renewed.json`
and `internal/server/admin_catalog_test.go` match the `approval-path` gate in
`.github/workflows/process-checks.yml`. Add `approval-path` and have Nick
merge the PR. The approval wire objects are unaffected by this contract. If
they change during implementation, sync `docs/design/approval-object.md` in
that same PR and apply the version rule in §1.

Exercise the full MCP request → ntfy notification (including degraded mode)
→ human resolution → audit chain with `go run ./e2e/dogfood` per the
dogfood-check skill. Record the passing run in the PR, require the canary to
pass before merge, and rerun it after merge. The normal release canary also
applies.

| Layer | Cases |
| --- | --- |
| Schema | Extend `TestCredentialGoldenFixtures` and `TestAuditEventGoldenFixtures` in `pkg/schema/credential_test.go` and `audit_test.go`. Table-test required `expires_at`, canonicalization and the time boundary. Run `./scripts/schema-compat.sh`, `go test ./pkg/schema/...` and `scripts/schema-ts-check.sh`. |
| Store tables | In `internal/server/store/credentials_test.go`, cover extend, shorten, equal, unknown, revoked, expired, disabled, stale generation, setup scope, renewable, idle and no expiry, plus owner masking and grant coverage. Compare row fields and original bearer resolution before and after. Assert one audit on change and atomic rollback if it fails. Race with revoke in both lock orders and expire while waiting for the lock. |
| Voice regression | In `internal/server/store/voice_test.go` and `internal/server/voice_presence_test.go`, feed an expiry candidate read before the renewal commits. Confirm the recheck keeps the room and holders. At the new deadline assert exactly one `voice_room_rotated` with `credential_expired`. Cover another invalid holder and revocation after renewal. |
| HTTP and authorization tables | Extend `TestCredentialEndpointsTable` and `TestCredentialRedaction` in `internal/server/credentials_test.go`. Pin `routeExpectations` and `routePermissions` in `auth_test.go`, `reauthDecisions` in `operator_auth_test.go`, and add renew rows to `TestAdministrationRouteMatrix` and `TestOwnerProtection` in `administration_test.go`. Exercise valid and bad proof, script access, unauthenticated callers, malformed and oversized requests, byte-identical owner/missing refusals, and no bearer or hash in response/log/audit. Add lost-permission and lost-owner rows to `authority_write_race_test.go`. |
| Isolation | Register the POST in `e2e/isolation/matrix.go` `matrixRows` and verify a B member cannot renew A’s credential by ID. `restricted.go` `restrictedPhase` covers lack of `act_as_members`. Extend `aiadmin.go` `actAsCannotEscalateRow` with an owner-issued fixed-expiry agent credential. Assert refusals leave expiry intact. Use `dmrows.go` and `callrows.go` to verify the same access with a renewed self-made credential and the same refusals with a renewed act-as credential. |
| Real LiveKit | Add `credentialRenewed` in `e2e/voice/scenarios.go` and register it in `e2e/voice/main.go`’s `live.run`. Connect two members to one room, renew one holder mid-call, then span the original expiry and at least one sweep. Assert both original connections still work in the same room and no rotation audit. Revoke before the new expiry and assert both disconnect and the old room is deleted with `credential_revoked`. Run `go run ./e2e/voice`. |

## 7. Decisions (Nick, 2026-12-02: the recommendations adopted)

- **Q1:** a V1 request and a bare `CredentialV1` response, additive, with no version bump.
- **Q2:** renewing to the identical deadline returns 200 and writes no renewal audit.
- **Q3:** renewing an agent credential requires rotate's grant-subset check (coverage of its current grants).
- **Q4:** an expired target is `409 credential_expired`; a requested deadline in the past is `400 invalid_request`.

### The questions as asked


1. Approve a V1 request and a bare `CredentialV1` response? Recommend this
   additive contract so existing clients and fixtures stay compatible.
2. Should an identical deadline be audited? Recommend 200 with no renewal
   audit so a retry records only the actual change.
3. Should renewal of an agent credential require coverage of its current
   grants? Recommend rotate’s grant-subset check because renewal extends access.
4. Should an expired target get the same code as a past requested deadline?
   Recommend `409 credential_expired` for the target and `400 invalid_request`
   for input. Clients can distinguish a dead credential from a correctable date.
