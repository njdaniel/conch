# 7. Migration, consolidation, export and rollback

Part of [multi-community-instances.md](../multi-community-instances.md). Nothing here is
authorized to run. No live server is upgraded, consolidated or copied until Nick approves
it, in a separate approved environment first.

Revision 2 changes:
- the directory layout and the ops scripts (T-M6);
- one resolver at enable (S-M5);
- `external_ref` untouched (T-M3, S-M11);
- secrets on disable (T-M7, S-M13);
- binary rollback granularity (T-M6);
- claims (S-M12);
- the claim store and exports (S-M10);
- pending approvals at import (T-S4);
- untrusted import input (S-F2).

Revision 5 (2026-12-23): the community restore row follows 04 §4.5's amended order (the
outgoing file read first, a journal); a new §7.3.1 states what a full-instance restore must
do before it serves anyone (managed-host gap 5, decided by Nick on #3017).

## 7.1 (a) Upgrading one instance in place

**Step 0: binary upgrade.** Nothing changes. Single mode keeps `<data>/conch.db` and today's
layout byte for byte. Gate: I-25.

**Step 1: `conchd communities enable`**, an offline host command (an ADR-001 exception).

1. It refuses without a fresh, checked backup: the `conch-backup.sh` output for this
   instance.
2. **Layout.** It moves the community into the same structure every later community uses,
   so that "a community is a directory" holds for the default too:
   ```
   <data>/
     conch.db            ← guard stub (see below)
     instance/instance.db
     communities/<default id>/conch.db (+ -wal, -shm)
     communities/<default id>/files/
   ```
   - **A community's directory is named by its id, never by its slug** (#3323; T19, I-24).
     Three reasons:
     - a cell's open error and several store log lines hold the path, and logs carry ids
       only;
     - renaming a slug then moves no files;
     - no text a person chose ever becomes part of a path.
   - The move is a same-filesystem `rename(2)` of `conch.db` and `files/`, after a WAL
     checkpoint.
   - **Guard stub:** a tiny SQLite file left at `<data>/conch.db` with `user_version =
     2^30`. An older binary started on this directory refuses it with "database schema
     version … is newer than this binary" (`store.go:1792`). It does **not** create a
     fresh, empty `conch.db` and serve it.
3. **Accounts.** For each human principal, `enable` creates an account with the same
   username. It **moves** the Argon2id hash, the TOTP secret (re-sealed under the account
   id, same host key) and the recovery code hashes into `instance.db`. It is the same
   host and trust domain, so nothing leaves. The community copies are **wiped**, so
   `conch.db` holds no live secret afterwards. It writes the pairwise link (§4.2).
   `principals.external_ref` is not touched.
4. For each agent principal, it creates an agent account and link. Agent credentials stay
   community-bound.
5. **Credentials** (S-M5):
   - every credential's resolver data moves to `instance.db` with audience = default;
   - the `conch.db` rows become their shadows, with the same ids, so every foreign key holds;
   - kept sign-ins and agent tokens keep working; nobody is signed out;
   - `auth_generation` moves to the account.
6. The current owners become instance admins (D4). Each must have TOTP enrolled before using
   instance-admin routes (§3.2).
7. A `communities_enabled` row is written in both audits.

**Rollback of step 1: `conchd communities disable`** (T-M7, S-M13). It is allowed only
while there is exactly one community.
- It **writes the current secrets back** into the community DB: password hash, TOTP
  re-sealed under the principal id, recovery codes. It is the same host and key.
- It bumps every generation.
- It moves resolver data back, and the shadows become real credentials again.
- Superseded secrets therefore never return: a password changed after a leak stays changed.
- **Accounts created after enable:**
  - those linked to the default community have a principal there, so their secrets are
    written back;
  - those with no default link are listed, and `disable` refuses unless the host passes
    `--drop-unlinked-accounts`, which deletes them, audited.
- Then it moves the directory back to `<data>/`, removes the guard stub and archives
  `instance/`.
- Rehearsed in §8.6.

**Binary rollback in multi mode (T-M6).** It is **all-or-nothing** across the instance:
- one binary serves every cell;
- a community whose migration succeeded cannot run on the older binary;
- a quarantined community may not have migrated at all.

The procedure (I-41):
1. Stop.
2. Restore the pre-upgrade backup of `instance/` and of **every** community whose schema
   changed.
3. Repoint.
4. Start.

Writes since the upgrade are lost for those communities, exactly as `conch-upgrade.sh
--rollback` does per instance today (§1.16). **There is no per-community canary** inside one
instance. The workaround is to export a copy of one community to a separate canary instance
(A-mode) and upgrade that first. This is a real cost of C (§2.4).

**Ops scripts in multi mode** (T-M6; a new child issue):

| Script | Change |
| --- | --- |
| `conch-backup.sh` / `conch-backup@` | one archive for `instance/` (with the TOTP and VAPID keys' paths noted) plus one per community, made consistently: `instance.db` first, then the cells. The repair pass tolerates skew |
| `conch-restore.sh` | two modes: `--community <id>` (that directory only, §7.3) and whole instance |
| `conch-upgrade.sh` | the pre-upgrade backup covers `instance/` and every community; `--rollback` follows the all-or-nothing procedure above; per-cell migration status is printed |
| `add-instance.sh`, `list-instances.sh`, `remove-instance.sh` | unchanged (instances). New `conchd community create/list/suspend` for communities |
| Litestream (optional) | one entry per community DB plus `instance.db` (T-S8) |

## 7.2 (b) Consolidating independent instances

**Import:** `conchd community import --from <archive> --slug den` (offline).

1. **Treat input as untrusted (S-F2):**
   - extraction refuses absolute paths, `..` and symlinks;
   - the DB is opened with `trusted_schema=OFF` and defensive mode;
   - `PRAGMA integrity_check`;
   - `sqlite_master` is compared with the expected schema for its version, and extra
     triggers or views are refused;
   - older sources are migrated forward in a copy;
   - files are checked against their hashes.
2. **Copy, not move.** The source stays untouched as the rollback.
3. **IDs:** no renumbering, since every id is local to the file. `external_ref` is kept as
   the source had it.
4. **Secrets:**
   - Every credential, sign-in link, setup token, pending login, push registration and hook
     in the copy is revoked or dropped (hooks revoked, not just counted, `restore.go:223`).
   - Invite codes are dropped and **not indexed**.
   - Before the copy is neutralized, each principal's password hash, sealed TOTP and recovery
     code hashes are **moved into the instance claim store** (`CLAIM_MATERIAL`, §4.1). They
     never sit in the community directory, so community backups and exports never carry
     them (S-M10).
   - The source's `CONCHD_TOTP_KEY` is held **only** in the claim store, for as long as any
     material needs it.
   - The `InvalidateRestored` step runs after this move, which is why recovery codes are
     still available as a proof (S-M12).
   - Everything is wiped at claim or at window close.
5. **Principals become unlinked:** names, roles, owner marks, memberships, manifests and
   history are kept. Unlinked principals cannot sign in.
6. **Pending approvals (T-S4):** every approval still pending is **expired at import** with
   a reason `imported`. It is written to the community audit, and its requester and channel
   are notified when they next appear. Their deadlines passed during the downtime, and their
   agents' tokens are dead. Nothing is carried over half-alive. Break-glass principals never
   decide.
7. **Rooms:** names rewritten to the cell's prefix. Live rooms are not carried over.
8. **Settings:**
   - Join, DMs, the permissions document and translation enablement come over.
   - **ntfy:** only topics, and only after an instance admin maps them to an allowlisted
     server. Until then nothing is sent (S-M9).
   - The server name becomes the community name, after a confusable check.
9. **Audit:** the source log comes over unchanged, with an `imported_from` row (source last
   id and archive SHA-256).
10. **State:** `importing` until an owner is linked and the host activates it.

**Linking: claims (S-M12, D10).**

| Case | Flow |
| --- | --- |
| Person with an account | Signed in with fresh auth, they open the claim for "den" and prove control of the old principal by **one** of: (1) the old password, and the old TOTP if it had one, checked against the claim store; (2) an owner-issued one-time link code; (3) an old recovery code from the claim store |
| No account yet | Sign up (D18), or have an account provisioned, then claim |
| Same name, different people | Nothing links by name. Each claim needs proof |
| **Owner or operator principals** | Need their old TOTP if they had one. Otherwise an owner code **confirmed by an instance admin**. Until an owner is linked the community stays `importing`; the host may link the owner only through break-glass rules |
| **Agents** | Re-admitted by the community's owner with a new community-bound credential (old tokens are dead). The agent's human operator may link the agent principal to an existing agent account through a claim (§3.7) |
| Unclaimed after the window (30 days) | Stays unlinked; history kept; claim material wiped |

**Claim safeguards:**
- **Rate limits** per principal and per account use ADR-018's budgets, so online guessing of
  copied hashes is bounded. Five failures lock the password proof **for that (principal,
  account) pair only**, so no account can lock anyone else's proof, an owner's included
  (revision 3). Each account's overall budget still bounds guessing across principals.
- **Every claim and every failure** writes a community audit row visible to its owners.
- **Strength:** a claim made with an owner code is **superseded** within the window by a
  later password-plus-TOTP or recovery-code proof from another account. The superseded link
  is suspended, both accounts are notified, and the owners decide.
- Email and username are never proofs.

**Cutover per source:**
1. Announce.
2. Freeze and take a final backup.
3. Import.
4. The owner claims.
5. Spot-check counts and private reads after claims.
6. Activate.
7. The old origin serves a "moved" page and a machine-readable pointer (D12).
8. Agents are re-configured.

**Rollback:** suspend the imported community, restart the untouched source, and restore DNS.
Writes after cutover come back only through an export (§7.3). Keep the source until the
window closes.

## 7.3 Per-community backup, restore, export and deletion

| Operation | Behaviour | Peers |
| --- | --- | --- |
| **Backup** | the community directory (DB + files), which holds no account secrets; `instance/` separately | none |
| **Restore** | `restoring` (revision 5: with a journal row; the cell's jobs stopped and the outgoing file's revoked shadows read, 04 §4.5) → bump the restore generation and set `restore_generation_started_at` in `instance.db`, so only credentials issued after it mint shadows here, and copy the outgoing file's revoked shadows into `SHADOW_REVOCATION` (04 §4.5, revision 4) → swap the directory → bump every authority epoch → revoke all shadows → verify every link both ways (mismatches `suspended`, §4.2) → `active`. Instance accounts untouched | none |
| **Restore into a populated instance** | as import, keeping the id if the community still exists | none |
| **Export, owner-started** | a standalone data dir with **every secret table stripped**. On a standalone instance, accounts are recovered through owner-issued reset links. Plus files and a manifest | none |
| **Export, instance-admin-started** | as above. With `--with-account-secrets`, it includes the secrets **only of accounts whose only live link is this community** (S-M10). Never those of multi-community accounts | none |
| **Deletion** | hold (D5) → directory removed → links `removed` → code index rows dropped → instance audit kept | none |
| **Instance-wide DR** | `instance/`, the TOTP and VAPID keys, every community directory. The repair pass reconciles skew without rebinding (§4.5). Revision 5: held closed until access is rechecked (§7.3.1) | — |

### 7.3.1 Full-instance restore (revision 5, managed-host gap 5)

Decided 2026-12-23 (Nick) as a design requirement before the build. It matters for
self-hosters as much as for a managed host. A per-community restore is covered by 04 §4.5
(restore generation, issued-after rule, terminal records in `instance.db`). A restore of
`instance/` itself rolls back those records too, so a backup can bring back recovery
material and access that was revoked or used after it was taken. The standalone restore
already closes links and deletes recovery codes (`internal/server/store/restore.go`); the
instance restore must do at least as much.

**Requirements:**
1. **Held closed.** A restored instance serves no community and no account until access is
   rechecked: roles, grants, invitations, sign-in factors and enrollment settings. The
   recheck is audited, and is the only thing the instance admits while closed; whether an
   instance admin or the host performs it is for the implementing issue. Until it is done,
   sign-in, code redemption, webhook ingest and media admission are refused.
2. **Recovery codes invalidated.** Every recovery code in the restored files is void, as in
   today's standalone restore.
3. **Reset and enrollment links invalidated**, both instance-issued and any community-issued
   ones the restore brings back.
4. **Recovery email rechecked.** A verified recovery address (ADR-018 B-3) restored from the
   backup is treated as unverified: no reset link is sent to it until its holder verifies it
   again.
5. The rules of 04 §4.5 for each community (restore generation, issued-after, epochs, link
   checks both ways) still apply to every community directory restored with it.

The format of a versioned export and manifest, and the rest of gap 5, are deferred to a
managed-host phase.

**Isolation:** T36, I-53 (04).

## 7.4 Compatibility during migration

- Clients on the compat list keep working against the default community (§6.4).
- Consolidated origins serve a "moved" page. A new client follows the machine-readable
  pointer.
