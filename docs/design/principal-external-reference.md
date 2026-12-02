# Design: an external reference for principal creation

- **Status** Proposed for Nick’s schema sign-off on [#2386](https://github.com/njdaniel/conch/issues/2386).
- **Touches** [ADR-001](../adr/ADR-001-mcp-native-architecture.md), [AI administrators](ai-administrators.md), [admin roles](admin-roles.md), and the [migration lock](../../internal/server/store/migrations.lock).
- **Current-code baseline** `69d04295`. Creation claims folded and skeleton name keys in an IMMEDIATE transaction. The admin principal list hides hidden rows by default. MCP `list_members` forwards the REST response body.

A provisioner that loses a `201` can retry by external reference and recover the
same principal ID after the principal has been renamed, disabled, or hidden.
Names continue to serve as display names and retain their existing uniqueness rules.

## 1. Decisions in one page

| Question | Recommendation |
| --- | --- |
| Identity | One immutable, case-sensitive `external_ref` per principal, unique across kinds and states within the instance. |
| Write | `POST /v0/principals` accepts an optional ref. First create returns `201`, same-kind replay `200`, different-kind replay `409 external_ref_conflict`. |
| Read | `GET /v1/principals` includes the ref on authorized REST list items. `?external_ref=` selects at most one row, including hidden rows by default. |
| Version | Keep REST v0/v1 and existing schema versions. Advance SQLite `user_version` by one. Gate ref use by a known supporting build. |
| Audit | Add `external_ref_set=true` to the existing transactional `principal_created` detail when a ref is set. |
| MCP | Keep the current create and list action parameters. Omit the ref from admin-door responses. |

## 2. Published shapes for sign-off

| Endpoint or schema | Exact change |
| --- | --- |
| `POST /v0/principals`, `CreatePrincipalRequest` | Keep required `kind` and `name`. Add `ExternalRef *string` with `json:"external_ref,omitempty"`. Omission or JSON `null` means absent. A supplied string must contain 1–128 bytes in `0x21`–`0x7e` inclusive. Validate decoded bytes without trimming, folding, or normalization. |
| `CreatePrincipalResponse` and `PrincipalV0` | Both success statuses use the existing `{"principal":{"id":…, "kind":…, "name":…, "created_at":…}}` shape. A replay returns the stored ID, current name (the replacement name if hidden), kind, and original timestamp. The operator list carries `disabled_at` and `hidden_at`. |
| `GET /v1/principals`, `ListPrincipalsResponseV1`, `PrincipalAdminV1` | Add the optional URL-encoded query parameter `external_ref`. Keep the `principals` array and `next_before` envelope. Add `ExternalRef string` with `json:"external_ref,omitempty"` to `PrincipalAdminV1`, populated on both filtered and unfiltered REST list items when stored. Other producers of this shared type omit it. |
| `schema.Error` | Add `ErrorCodeExternalRefConflict = "external_ref_conflict"` for a `409`. The message says the ref is already assigned to a principal of a different kind. It carries neither an ID nor the value. |

`ValidateExternalRef` in `pkg/schema/principal.go` supplies the same rule for
body, query, and store. `CreatePrincipalRequest.Validate` keeps the kind/name
checks. Empty, non-string (apart from `null`), oversized, whitespace, control,
DEL, and non-ASCII inputs fail with `400 invalid_request` at the route. Go and
generated TypeScript clients represent absence by omitting the key.

For the query, an omitted key keeps the existing list behavior. A present key
must have exactly one valid value. Empty or repeated values and malformed ref
encoding return `400 invalid_request` without echoing the value. Parse the ref
query pair with error reporting so bad escaping cannot trigger a full listing.
Clients URL-encode the value, including `+`, `&`, and `%`. Exact ref lookup
skips the ordinary default state predicate. Explicit `state` and other existing
filters, including `before`, still narrow the result. It returns `200` with
`{"principals":[]}` or a single item and omits `next_before` in either case.

### 2.1 Compatibility

All wire changes are additive under `schema-change`. Keep the route versions,
schema families, and existing fixtures byte-identical. Old clients omit the new
request field, receive the usual `201` or name conflict, and can ignore optional
response keys. Existing Conch HTTP response readers tolerate additive fields.

An older server strictly rejects a create body carrying `external_ref` with
`400 invalid_request`. It silently ignores the new query key and can return an
ordinary page. Provisioners check `/healthz` `version` against builds known to
contain #2386, starting with the first release that includes it, or an explicit
support signal from #2147 when available. Treat unknown builds as unsupported
unless support is known independently. Keep ref-dependent provisioning off on an
unsupported server. Retrying without the field or inferring identity from a name
would lose the retry guarantee.

## 3. Store and transaction

Append `principal_external_ref` to `namedMigrations` after `dm_file_expiry` in
`internal/server/store/store.go` and run `go generate ./internal/server/store`.
The generated line is `62 principal_external_ref unreleased` on this baseline.
If another migration lands first, append after it and regenerate at the next
position. The existing migrator applies both statements and bumps SQLite
`user_version` in one transaction.

```sql
ALTER TABLE principals ADD COLUMN external_ref TEXT COLLATE BINARY;
CREATE UNIQUE INDEX principals_external_ref_unique
    ON principals(external_ref) WHERE external_ref IS NOT NULL;
```

Existing rows and creates without a ref have `NULL`, including sign-up, invite
redemption, and bootstrap. The index covers active, disabled, and hidden rows
across both kinds. Rename, disable, hide, and enable preserve the binding. Any
authorized provisioner can replay another’s ref. Provisioners sharing an instance
should namespace their values. An older binary refuses the migrated database as
newer than it supports. Rollback to that binary requires the pre-upgrade backup.

| Case, in order | Transaction and response |
| --- | --- |
| Ref absent | Use current create behavior and insert `NULL`. Any new principal returns `201`. |
| Ref present | Recheck `manage_members` under the existing IMMEDIATE lock, then do a bound lookup by exact ref before claiming the name. |
| Ref found, different kind | Return `409 external_ref_conflict` before considering name availability. |
| Ref found, same kind | Return `200` with the current stored principal even if the valid supplied name differs or has since been taken. Leave the principal, credentials, and memberships untouched. Emit no creation audit or directory notification. |
| Ref missing | Claim the requested name using the existing folded/skeleton rules. A taken or reserved name is still `409 principal_exists`. A name with invalid keys is `400 invalid_request`. A refusal leaves the ref available. |
| Name claim succeeds | Insert the principal with its ref and append its audit row in the same transaction. After commit send the existing directory notification and return `201`. |

Concurrent creates serialize before the ref lookup, so one inserts and the other
sees the committed row. Keep the unique index as the database invariant. A
rolled-back insert or audit leaves neither principal nor binding. A reply lost
after commit can be recovered by retrying the same ref and kind.

## 4. Authority, audit, and MCP parity

- Direct REST uses existing `accessPermission` / `manage_members` on both routes,
  with the existing recent-auth policy on POST. Members, guests, unauthorized
  operators, and direct agent requests fail before body/query processing or lookup.
  The ref-bearing POST rechecks authority before lookup and insert. The existing
  `--auth off` behavior applies with the `system` actor.
- `principal_created` keeps the actor from `auditActor`, subject `principal:<id>`,
  and detail `kind=<kind> external_ref_set=true` for a bound principal. For an
  unbound principal the detail stays `kind=<kind>`. Replays, conflicts, and reads
  emit no feature-specific audit rows. Existing `access_denied` behavior applies.
  Avoid recording the raw value in audit, app logs, or error text. Deployments
  that log query strings should omit this parameter from those logs.
- The admin door’s `buildCreateMember` still strictly accepts `{name}` and forces
  `kind: human`. `list_members` keeps its existing filter allowlist, and
  `handleListPrincipals` omits refs on a request marked by `dispatchedHere` before
  `dispatch` records its response. No MCP tool or action schema changes. This REST
  provisioning feature fits ADR-001 because MCP continues to use the canonical
  REST operations and the existing permission gates.
- Whoami, directory rows and documents, roster frames, channel member responses,
  rename, hide, and role responses carry no ref. Setting or clearing a ref on an
  existing principal, including a `PUT /v1/principals/{id}/external-ref`, is future work.

## 5. Implementation paths after sign-off

| File | Function or type to change |
| --- | --- |
| `pkg/schema/principal.go`, `pkg/schema/principal_admin.go` | `CreatePrincipalRequest`, its `Validate`, new `ValidateExternalRef` and `MaxExternalRefBytes`, `ErrorCodeExternalRefConflict`, and `PrincipalAdminV1` as in §2. |
| `pkg/schema/{principal,principal_admin,name}_test.go`, `pkg/schema/testdata/`, `web/src/schema/` | Extend `TestPrincipalGoldenFixtures`, `TestPrincipalAdminGoldenFixtures`, and `TestCreatePrincipalRequestValidate`. Add `create-principal-request-v0-external-ref.json` and `list-principals-response-v1-external-ref.json`. Pin the error code and body in the route test. Regenerate with `go generate ./pkg/schema` using the existing `pkg/schema/ts.go` families. |
| `internal/server/store/store.go`, `internal/server/store/migrations.lock` | Append `principal_external_ref` to `namedMigrations` and regenerate the lock as in §3. |
| `internal/server/store/queries.go` | Add audited `CreatePrincipalWithRefAs` returning a principal and `created` flag, and `ErrExternalRefConflict`. Extend shared `createPrincipal` to bind the nullable ref and carry the flag. Keep `CreatePrincipal` and `CreatePrincipalAs` signatures for existing callers. New `principalByExternalRefTx` looks up the ID and uses `principalByIDTx` for the current row. Use `requireActorPermissionTx` on the ref path before the lookup. |
| `internal/server/store/hide.go` | Extend `PrincipalFilter` and `Store.ListPrincipals` for exact match and state handling. Thread opt-in projection through `adminPrincipals` / `adminPrincipalsTx`, selecting the nullable ref only for that projection. `principalAdminTx` opts out so hide and role flows never populate the field. |
| `internal/server/principals.go` | `handleCreatePrincipal` branches on the validated optional ref, maps the conflict and `refuseLostPermission`, returns `200` or `201`, and calls `directoryPrincipalChanged` only after a new insert. Reuse `principalFromStore`. |
| `internal/server/principals_admin.go` | `principalFilterFrom` parses and validates the query key. `handleListPrincipals` opts into projection only for direct REST using `dispatchedHere` and keeps the existing envelope and pagination. |
| `internal/server/principals_guard_test.go`, `internal/server/authority_guard_test.go` | Register `principalByExternalRefTx` as `readOperatorOrMaker`. Remove the POST exemption from `routeNotReadInTx` because the route now reaches an in-transaction check, and test the ref path directly. The no-ref path’s standing recheck remains tracked by #2316. |
| `docs/manual.md` | Document the POST and list/filter contracts, permissions, retry procedure, build gate, and audit detail. |

Existing routes in `routes.go`, MCP builders in `admin_actions.go`, and CLI/TUI
and web operations already use the affected REST shapes. Provisioners call REST
directly in this slice. No client controls or flags are required.

## 6. Test plan

- **Schema** Extend the Go golden tests and TypeScript fixture coverage for the
  populated request and listing. Pin the conflict code and verify bounds, ASCII,
  omitted/null handling, and the unchanged legacy encodings.
- **Store** In `store_test.go` and `hide_test.go`, upgrade a pre-migration database,
  verify legacy `NULL` rows and case-sensitive uniqueness across kinds/states,
  and exercise fresh create, retry after state changes, same-ref/different-kind
  conflict, different-ref/same-name conflict, and two concurrent creates. Assert
  one principal and one audit row, rollback if audit fails, and refusal if the
  actor loses `manage_members` before the transaction.
- **REST** In `principals_test.go` and `principals_admin_test.go`, assert exact
  statuses/bodies, replay after rename/disable/hide (including a claimed old
  name), concurrent 201/200, legacy 409, and no replay notification or audit.
  Cover exact lookup, punctuation escaping, empty/repeated/invalid filter values,
  no match, hidden default and explicit state, pagination, and denied callers
  including members, guests, and operators without `manage_members`.
- **Exposure and MCP** In `directory_test.go`, `members_test.go`, and
  `events_ws_test.go`, verify a member’s directory, channel member list, and roster
  contain neither the key nor the seeded ref. Verify direct REST list carries it
  and hide/role omit it. In `admin_door_test.go`, test that MCP create still works
  by name, both actions reject a ref param, and the dispatched list omits refs.
- **Compatibility gates** Run `go test ./pkg/schema/...`,
  `go test -race ./internal/server/...`, and `make check` (including schema
  compatibility and generated TypeScript checks). Check old-client/new-server
  reads and new-client behavior when an old server rejects the body field or
  ignores the query filter.

## 7. Questions for Nick

1. Keep the create response shape for replay? Recommend yes. Return the live name
   and stable ID on `200` and use the operator lookup for disabled/hidden state.
2. Include hidden principals in exact lookup by default? Recommend yes. Explicit
   `state` still narrows, and a hidden binding remains recoverable by reference.
3. Treat JSON `null` as absent? Recommend yes. The optional Go field can stay a
   pointer, and an empty string still fails validation.
4. Make refs REST-only even in MCP `list_members` results? Recommend yes. It
   preserves the intended operator exposure and the existing action contracts.
5. Use the first supporting build tag as the rollout gate without a wire bump?
   Recommend yes. Document the actual shipping tag and use #2147 when it can
   explicitly advertise support.
