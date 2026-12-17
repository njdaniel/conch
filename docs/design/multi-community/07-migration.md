# 7. Migration, consolidation, export and rollback

Part of [multi-community-instances.md](../multi-community-instances.md). Nothing here is
authorized to run. No live server is upgraded, consolidated or copied until Nick approves
it, in a separate approved environment first (#3017 workstream 7).

## 7.1 (a) Upgrading one instance in place

**Step 0: the binary upgrade.** It changes nothing visible. New binaries run single mode
with today's `<data>/conch.db`, paths and behaviour. Regression gate: I-25.

**Step 1: `conchd communities enable`** (offline host command, like `restore`; ADR-001's
exception list grows by one, in the ADR).
1. It refuses unless a fresh backup marker exists (the `conch-backup.sh` output, or a
   `--backup-taken` acknowledgement).
2. It creates `<data>/instance.db`.
3. It registers community `default`:
   - a random id and a slug chosen by the host;
   - `is_default = 1`;
   - `path = <data>/` (the existing file stays where it is; it is not moved);
   - the name taken from `CONCHD_SERVER_NAME`.
4. **For each human principal:**
   - It creates an account with the same username.
   - It **copies** the Argon2id hash (the same host, so no secret leaves the trust domain).
   - It re-seals any TOTP secret under the account id (`totp.go:82`, same host key).
   - It copies the recovery code hashes.
   - It creates a link to the principal and records the account id in `principals.external_ref`.
   - It does not change the community DB's own secret rows (rollback below).
5. **For each agent principal:** it creates an agent account and a link.
6. **Credentials:**
   - Existing bearer tokens stay valid, read from the community DB as legacy credentials
     with audience = default community.
   - Kept sign-ins keep working until their own expiry.
   - New sign-ins mint instance credentials.
   - Result: nobody is signed out by the upgrade.
7. Instance admins = the community's current owners (D4).
8. One `communities_enabled` row is written in both audits.

**Behaviour after step 1, with one community:**
- Root paths behave identically.
- The default community also answers at `/c/<slug>/`.
- New clients show no switcher until a second community exists.

**Rollback of step 1** (only while there is one community): `conchd communities disable`.
- It removes `instance.db` after checking that no second community and no instance-only
  state exists.
- `conch.db` was never schema-changed by step 1 except `external_ref`, which is cleared.
- **Lost on rollback:**
  - password, TOTP or recovery changes made after enable: the community DB still holds the
    old secrets, and the CLI prints that;
  - instance credentials: holders sign in again.

  This is the rehearsed path (§8.6).

**Binary rollback:** today's rule (the previous binary plus the pre-upgrade backup, ADR-013
Consequences). An older binary refuses a newer `conch.db`. It ignores `instance.db` but
cannot serve communities beyond the default; that is safe, because they are not reachable.

## 7.2 (b) Consolidating independent instances

The goal is to make Nick's six instances one instance. Each import is one command plus
per-person linking. Nothing is merged silently.

**Import:** `conchd community import --from <backup archive> --slug den` (offline, or with
the target online and the source offline).
1. **Verify the source.** Run `PRAGMA integrity_check`, check the schema version (older
   sources are migrated forward in a copy), and check `files/` against the hashes in the
   `files` rows.
2. **Copy, not move.** Write `<data>/communities/<id>/conch.db` and `files/`. The source
   stays untouched and is the rollback.
3. **IDs:**
   - No renumbering. Every local id stays valid because the file is the scope.
   - FTS, room rows and audit subjects all stay intact.
   - The source's `principals.external_ref` values are cleared (they named nothing here).
4. **Secrets are neutralized, not migrated:**
   - Every credential, sign-in link, setup token, pending login and recovery request in the
     copy is invalidated (as `InvalidateRestored` does, `restore.go:23-27`).
   - Password hashes, TOTP secrets and recovery codes in the copy are **never read into
     `instance.db`**. They stay only as proof material for linking (below), then are wiped
     when a link is made or the claim window closes.
   - The source host's `CONCHD_TOTP_KEY` is needed only if TOTP is used as a linking proof
     (D10).
5. **Principals become unlinked.**
   - They keep their names, roles, owner marks, memberships, manifests, history and
     authorship.
   - An unlinked principal cannot sign in or act. It is shown to the community's members as
     before.
6. **LiveKit rooms:**
   - Room names are rewritten to the cell's prefix.
   - Live rooms on the source's LiveKit are not carried over (the source is offline).
7. **Settings** come over as community settings:
   - join, DMs, permissions document, translation;
   - ntfy topic, which the admin must re-confirm because it was instance config;
   - server name, which becomes the community name.
8. **Audit:** the source's audit log comes over unchanged. An `imported_from` row records
   the source's last audit id and the archive's SHA-256.
9. **State:** the community starts `importing`, and becomes `active` when the host says so.

**Linking (per person, no silent merges):**

| Case | Flow |
| --- | --- |
| Person already has an account on the target | Signed in (fresh auth), they open the link-claim invitation for "den" and prove control of the old principal by **one** of: (1) the old password, checked against the copied hash, and TOTP if the old principal had it; (2) a one-time **link code** the community's owner issues for that principal (`act_as_members` in that community, audited); (3) an old recovery code. Success links the account to the old principal |
| Person has no account | Signs up at the instance (or the owner provisions one, sign-in-friction C2) and then claims as above |
| Two old principals, same name, different people (`sam` on den and on bunker) | Nothing links by name. Each claim needs proof. Both can link to different accounts. Names inside communities are per community, so there is no collision |
| One person, different names on different instances | They link each to the same account. Member names stay as they were in each community |
| Owner of the imported instance | Must claim first. Until an owner is linked, the community stays `importing`. The host can link the owner by break-glass (audited) |
| Agents | The instance admin, or the community owner after linking, re-admits each agent principal by issuing a **new community-bound credential** (D10: rotate; old agent tokens are dead). Manifests, approvals history and sessions history stay |
| Unclaimed after the window (for example 30 days) | Stays an unlinked principal: history kept, cannot sign in. The owner may disable it |

Email is never a linking proof (#24). A matching username or email never authorizes
anything.

**Moving files and history:** they come over byte for byte with the DB copy. Private-channel
membership and history bounds are as they were. No content is re-audienced.

**Backups:** the source's own backups remain valid backups of the source instance. New
backups of the imported community are per community (§7.3).

**Cutover per source instance:**
1. Announce downtime.
2. Freeze the source: `conchd` stop, final backup.
3. Import with the community in `importing` state.
4. The owner claims.
5. Spot-check: counts of messages, files and members; a few private-channel reads by
   members after they claim; voice in a fresh room.
6. Set the community `active`.
7. Point the old DNS name to a redirect page with "this community moved"; agents are
   re-configured.

**Rollback:** until the source host is decommissioned, set the imported community
`suspended`, restart the source from its untouched data, and restore its DNS. Messages
written in the imported community after cutover are lost to the source unless exported
back with §7.3 (which produces a standalone data dir). Keep the source for at least the
claim window.

## 7.3 Per-community backup, restore, export and deletion

| Operation | What it does | Peers affected |
| --- | --- | --- |
| **Backup** | `sqlite3 .backup` of that community's DB plus its `files/` (today's script, per directory); `instance.db` backed up separately with the TOTP key | none |
| **Restore** | `conchd community restore <id> <archive>`: sets the community `restoring`; swaps its directory; invalidates its legacy credentials and links-in-flight; ends its live rooms (prefix sweep); re-checks `MEMBERSHIP_LINK` rows against principals (a link to a principal absent from the restored file is set `removed` and logged); then `active` | none. Instance accounts untouched; other cells keep running |
| **Restore into a populated instance** | As import, with the old id kept if the community still exists, else a new id | none (I-20) |
| **Export** | Produces a standalone data dir: the community DB with secrets of **linked** accounts written back only if the host passes `--with-account-secrets` (moving to a host the person trusts equally), otherwise accounts must reset on the standalone (recovery links issued by the owner); files; a manifest | none |
| **Deletion** | `deleting` state with a hold (D5); after the hold, the directory is removed, links set `removed`, invite index rows dropped, instance audit row kept | none |
| **Instance-wide DR** | Back up `instance.db`, the TOTP key, the VAPID key and every community directory in one run (script loops; consistency per file, plus the repair pass at start for cross-file links) | — |

A restored or rolled-back community is consistent with itself. The instance and the
community are reconciled by the repair pass, which fails closed: a link whose principal
is missing gives no access.

## 7.4 Compatibility during migration

- Old clients keep working against the default community throughout (§6.4).
- During consolidation, old clients pointed at a decommissioned origin see the redirect
  page. The desktop shows the profile as unreachable. A new client follows a
  machine-readable "moved to `<origin>/c/<slug>`" document, if Nick wants that (D12).
