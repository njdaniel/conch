# Design: an external reference for principal creation

- **Status** Accepted by Nick on 2026-12-02 ("merge 2411 and 2412 with your recommendations"), [#2386](https://github.com/njdaniel/conch/issues/2386). The decisions are in §7.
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

### 2.1 Version rule and golden fixtures

Confirm the implementation scope on #2386 before editing `pkg/schema`. The
[schema-change skill](../../.claude/skills/schema-change/SKILL.md) classifies
optional fields as compatible. The new filter and replay statuses apply only
when the caller opts in with a ref. Keep REST v0/v1 and the existing schema
versions. Published schema versions and fixtures are immutable. Removing,
renaming, or retyping a field, adding a required field, or changing existing
semantics requires Nick's sign-off recorded on the issue before coding. For
such a change, add a new versioned type and fixture alongside the published
ones and update any version registry or dispatch table that selects the type.

Add two variant fixtures under `pkg/schema/testdata/` to the existing families:

| New fixture | Wire case |
| --- | --- |
| `create-principal-request-v0-external-ref.json` | A create request with a populated optional ref. |
| `list-principals-response-v1-external-ref.json` | An exact-lookup response with one `PrincipalAdminV1` carrying a ref and no `next_before`. |

Every existing fixture must remain byte-identical after regeneration, including
`create-principal-request-v0.json`, `create-principal-response-v0.json`,
`principal-admin-v1*.json`, and the existing list fixtures. The route test pins
the new `409 external_ref_conflict` body using the existing `schema.Error`
envelope. Both `./scripts/schema-compat.sh` and `go test ./pkg/schema/...` must
pass.

### 2.2 Client/server compatibility diff

| Pair | Create | List |
| --- | --- | --- |
| Old client → new server | The old body omits `external_ref`. A successful create still returns `201` with the v0 response. A taken or reserved name still returns `409 principal_exists`. | The old query gets the usual `200` with the same filters and pagination. Existing Conch HTTP response readers ignore the optional `principals[].external_ref` on bound rows. |
| New client → old server | A body without the key follows the legacy contract. If the key is present, even with JSON `null`, strict decoding rejects it before creation with HTTP `400` and body `{"code":"invalid_request","message":"request body must be valid JSON"}`. | The old server silently ignores `external_ref` and returns the same `200` ordinary page it would return with the other supplied filters alone, including ordinary pagination and no ref fields. A successful response therefore cannot establish an exact match. |

Provisioners check `/healthz` `version` against builds known to contain #2386,
starting with the first release that includes it, or an explicit support signal
from #2147 when available. Treat unknown builds as unsupported unless support is
known independently. Keep ref-dependent provisioning off on an unsupported
server. Retrying without the field or inferring identity from a name would lose
the retry guarantee.

### 2.3 Same-PR schema, storage, and approval gates

- Run `go generate ./pkg/schema` and include the generated TypeScript under
  `web/src/schema/`. The generator owns `generated.ts` and
  `generated.families.ts`. The existing fixture families cover both new examples.
  Run the web golden fixture tests and `./scripts/schema-ts-check.sh`.
- Review the MCP input and output tool definitions in `internal/server` in the
  same PR. The admin door still accepts only its existing action parameters and
  returns no ref, so its tool definitions stay byte-identical. Verify both
  contracts as in §6. Update the REST handler documentation and
  [API manual](../manual.md) in the same PR. The proposed change has no WS or
  approval-object wire delta. If an approval shape changes, sync
  [its design documentation](approval-object.md) in that PR as well.
- Ship the named SQLite migration and generated
  [migration lock](../../internal/server/store/migrations.lock) in the same PR
  as the wire change. Pre-migration rows must remain readable after the upgrade.
  §3 specifies the migration name, baseline lock entry, and upgrade behavior.
- Reference #2386 and label the implementation PR `area/schema`. The planned
  `internal/server/admin_door_test.go` change matches the process check's
  `internal/server/admin_*` rule, so also apply `approval-path`. The PR must
  exercise the full request → notify → resolve → audit chain with
  `go run ./e2e/dogfood`, including the AI-administrator scenario. Nick merges
  the PR once the required GitHub Actions `dogfood-check` passes on the PR head.
  The [dogfood-check skill](../../.claude/skills/dogfood-check/SKILL.md) also
  calls for a run after approval-path merges and as a release canary.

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
| `pkg/schema/{principal,principal_admin,name}_test.go`, `pkg/schema/testdata/`, `web/src/schema/` | Extend `TestPrincipalGoldenFixtures`, `TestPrincipalAdminGoldenFixtures`, and `TestCreatePrincipalRequestValidate`. Add the two fixtures in §2.1 and regenerate TypeScript as in §2.3. |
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
- **Compatibility gates** Run the checks in §2, `go test -race ./internal/server/...`,
  and `make check`. Test both rows of the compatibility diff using the
  pre-change client/server behavior. Assert the exact status and error body for
  strict decoding, and compare the old server's filtered-query response with
  its ordinary list response. Verify that the build gate prevents ref-dependent
  provisioning against that server.

## 7. Decisions (Nick, 2026-12-02: the recommendations adopted)

- **Q1:** a replayed create keeps the create response shape: the live name and stable ID on `200`, with the operator lookup for disabled or hidden state.
- **Q2:** exact lookup includes hidden principals by default; an explicit `state` still narrows.
- **Q3:** a JSON `null` reference is treated as absent; an empty string still fails validation.
- **Q4:** references are REST-only, including in MCP `list_members` results.
- **Q5:** the rollout gate is the first build tag that supports it, with no wire bump; record the shipping tag, and use #2147 once it can advertise support.

### The questions as asked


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
