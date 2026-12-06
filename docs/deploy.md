# Deploying Conch on one droplet

This runbook takes an empty Ubuntu 24.04 droplet to a public `conchd` instance with voice, nightly off-site backups, and the steps to upgrade, roll back, restore and add a second instance. It is the deployment of [ADR-008](adr/ADR-008-private-communications-alpha.md) and the plan in [docs/design/private-alpha.md](design/private-alpha.md) (decision O7).

One droplet runs three things:

- `conchd`, one instance per systemd unit `conchd@<name>`, each as its own user, on a loopback port;
- Caddy, which holds the public names, gets and renews their certificates, and proxies to `conchd` and to LiveKit's signalling port;
- LiveKit, in Docker from the digest-pinned image the manual uses, for the audio.

Choose the **environment** (`staging` or `production`) when provisioning the droplet. Each environment has its own SSH key, DNS zone and doctl context. See [workstation settings and credential custody](#workstation-settings-and-credential-custody).

Everything is parameterised by an **instance name** (`alpha` below) and a **domain** (`example.com` below, a placeholder: replace it everywhere). A second server is one command, [`conch-server --env production new`](#a-second-instance), not a new design, and [`conch-server --env production rm`](#removing-a-server) removes it.

**Status.** The scripts, the units and the backup, restore, upgrade and rollback paths are exercised by `scripts/deploy-scripts-test.sh` (run by `make deploy-test` and in CI) against a real `conchd`, with a stand-in for `systemctl`. That test runs as one ordinary user, so the split between root, the instance users and `conch-backup` described below (`runuser`, `setpriv`, the cleared environment) is not part of it; the parsing of the rollback record, the check of the archive path, the refusal of a symlinked archive, the stripping of control characters and `setsid` are. The Caddyfile, LiveKit's TURN/TLS settings, the firewall and the units under a real systemd were **not** run on a droplet when this was written: the first run on the real droplet (issues A15 and A16) is where they are proved, and this page should be corrected from what that finds. `add-instance.sh`, `remove-instance.sh`, `list-instances.sh` and `ops/conch-server` (#861) are exercised by the same test, against a real `conchd`, with stand-ins for `caddy`, `useradd`, `userdel`, `getent`, `ss`, `ssh` and `doctl`; their first run on the droplet is the check of the real ones.

**First real run (2026-10-27, `v0.1.0-alpha.1`, #567).** Steps 1–7 were followed on a real droplet (Ubuntu 24.04.5, Caddy 2.11.7, Docker 29.1.3, LiveKit 1.13.7) and are corrected below where they were wrong. Proved there:
- Caddy obtained and serves certificates for all three names;
- LiveKit runs from the pinned digest under the unit, finds its public IPv4 and IPv6, and serves TURN/TLS on 5349 with Caddy's certificate;
- `/healthz` reports the tag, `db: ok` and `voice: ok`;
- `ufw` and a matching Cloud Firewall leave only Caddy (80, 443), LiveKit (7881/tcp, 3478/udp, 5349/tcp, the UDP media range) and SSH listening publicly.

Not yet proved on the droplet: voice through TURN from a network that blocks UDP, steps 8 and 9 (off-site backup and the restore drill), and upgrade and rollback.

## The community people join

One server is one community. Members normally see the community's members and
agents. Public channels are in **Browse channels**, and members join them themselves.
The directory also lists their own private channels. It lists no other private
channels and gives members no counts of people. A holder of `manage_channels` can
list every channel and its member count; reading messages and files and joining voice still need membership.
See [channel privacy](#channel-privacy-and-default-channels) and
[operator access](#what-an-operator-can-and-cant-see).

Send newcomers a member link. The browser's links land them in the default channels,
with full history. With no default channels, they start in no channel. The bare
address is a sign-in page unless `open_signup` is on. It is off by default on a new server; an upgraded server keeps its old open-joining mode.
An owner can change it; a delegated operator needs `change_server_settings`.
Open sign-up needs a public default channel. It makes members with full history too.

A member link without an explicit expiry lasts seven days by default.
`member_link_default_expiry_seconds` sets that lifetime; `0` means no default expiry.
An explicit request for a link that never expires needs `manage_members`.
See [member links](#member-links-and-the-invite-brake) for the controls.

Voice is on for new members. A holder of `manage_members` can change a person's
`voice_allowed` switch at any time. Turning it off removes them from live voice
and ends their share; an owner is exempt, and only an owner may change an owner's switch. Turning it on lets them join again,
subject to role permissions. See [the per-person switches](#the-eleven-permissions).

There are **no guests for now**. Guests were removed on 2026-10-30 and return with
#1004. The community migration ends active visits and closes invites that admitted
guests. Their data and past message attribution are kept. The bare address admits
no guests.

Choose the [personal or group configuration](#running-a-personal-or-a-group-server)
before inviting people. Before upgrading, read the
[one-community upgrade notice](../CHANGELOG.md#upgrade-notice-one-community-issue-979)
and [member-link changes](../CHANGELOG.md#010-alpha11---2026-11-02).

## Users and who can read what

| User | Runs | Can read |
| --- | --- | --- |
| `conch-<instance>` (one per instance) | `conchd@<instance>`, and the snapshot step of that instance's backup | its own data directory, `/var/lib/conch/<instance>`, only. `conchd` keeps its database and uploads at mode 0600, and the unit hides `/etc/conch`, `/var/backups/conch`, Caddy's state and every other instance's directory from it. |
| `conch-backup` | the archive, retention and off-site steps of every backup | `/var/backups/conch`, and the off-site settings and credentials (`/etc/conch/backup.env`, `/etc/conch/rclone.conf`), which it alone owns. It cannot read any instance's live data. |
| `conch-drill` | the restore drill (step 9), in a scratch directory of its own | only what it is handed for one drill. It owns no other file and holds no credential. |
| root | the backup unit (reads the instance's mode, then hands the snapshot from the instance user to `conch-backup`), the upgrade script, the steps below | everything, but the scripts and the steps below never open a file `conch-backup` owns: the archives are checked and read as `conch-backup`, and handed on as a stream. The env files (`/etc/conch/<instance>.env`) and LiveKit's keys are root's, mode 0600. |

So a compromised `conchd` cannot read another instance, the backups or the off-site credentials, and a leaked off-site credential does not open the live data. Every step the scripts run as one of these users runs in its own session, so it never has root's terminal as its controlling terminal, with none of root's environment, and what it prints is stripped of control characters before it reaches root's terminal.

## What you need

- A DigitalOcean droplet, Ubuntu 24.04, **4 GB RAM / 2 vCPU to start** (decision O7; the final size follows the measurement in A15), with IPv4 (and IPv6 if you want it). Sizes differ by region and change over time: check with `doctl compute region list -o json` before choosing. On 2026-10-27, nyc3 offered no 4 GB size at all, and the alpha droplet is `s-2vcpu-4gb` in nyc1.
- A domain you control, and permission to add DNS records.
- A separate DigitalOcean Space (or other S3-compatible bucket) for each environment that uses off-site uploads, with **versioning** turned on (step 8). Keep the full-access key on the workstation. Give each droplet a separate key limited to its environment’s bucket.
- A workstation with `ssh`, and somewhere safe (a password manager, for example Bitwarden or KeePassXC) for the operator token, `CONCHD_TOTP_KEY` (step 5), your operator password, and the backup encryption passwords. If they are lost, the backups cannot be decrypted, so keep them somewhere that survives the workstation.
- An authenticator app on your phone (any TOTP app, for example 2FAS, Aegis or Google Authenticator) for the operator's browser sign-in (step 6).

## 1. DNS

Create `A` records (and `AAAA` if the droplet has IPv6) pointing at the droplet for:

| Name | Used for |
| --- | --- |
| `alpha.example.com` | the `alpha` instance: web client, API, WebSockets |
| `livekit.example.com` | LiveKit signalling (WebSocket over TLS) |
| `turn.example.com` | LiveKit's TURN/TLS fallback (UDP-blocked networks) |

Caddy cannot get a certificate for a name that does not resolve yet, so wait for the records before step 7. With the domain on DigitalOcean's nameservers:

```sh
for n in alpha livekit turn; do
  doctl --context conch-production compute domain records create your.domain --record-type A    --record-name $n --record-data <droplet IPv4> --record-ttl 300
  doctl --context conch-production compute domain records create your.domain --record-type AAAA --record-name $n --record-data <droplet IPv6> --record-ttl 300
done
```

**Don't look a name up before its record exists.** A resolver that has answered "no such name" keeps that answer for the zone's negative TTL (30 minutes on DigitalOcean), so a name you checked too early can stay missing on that resolver after the record is made. Check with a resolver you haven't asked yet, for example `https://cloudflare-dns.com/dns-query?name=alpha.your.domain&type=A` with `accept: application/dns-json`.

## 2. The host

As root on the droplet:

On a fresh droplet, cloud-init and the first unattended upgrade hold the package lock for a few minutes. Wait for them first, or `apt` fails with "Could not get lock":

```sh
cloud-init status --wait
while fuser /var/lib/dpkg/lock-frontend >/dev/null 2>&1; do sleep 5; done
```

```sh
apt update && apt install -y sqlite3 curl ufw docker.io
# Caddy: install it from its official apt repository,
# https://caddyserver.com/docs/install#debian-ubuntu-raspbian

useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin conch-backup
useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin conch-drill
install -d -m 0755 /opt/conch/releases /opt/conch/bin /etc/conch /var/lib/conch
install -d -m 0700 -o conch-backup -g conch-backup /var/backups/conch
```

`sqlite3` is a host prerequisite of the backup, restore and upgrade scripts (they use SQLite's online backup). `rclone` is the off-site tool (step 8); it is not a dependency of the repository. `conchd@.service` refuses to start if `/etc/conch` or `/var/backups/conch` is missing, because it hides both from the service.

Get the scripts and unit files at the tag you are installing. They are not in the release assets, so clone the repository (it is public) and copy them:

```sh
git clone --depth 1 --branch v0.1.0 https://github.com/njdaniel/conch.git "$HOME/conch-src"   # your tag
cd "$HOME/conch-src/ops/deploy"
install -m 0755 conch-backup.sh conch-restore.sh conch-upgrade.sh firewall.sh /opt/conch/bin/
install -m 0755 add-instance.sh remove-instance.sh list-instances.sh /opt/conch/bin/   # tags that have them
install -m 0755 set-environment.sh /opt/conch/bin/   # tags that have it
```

### Identify the droplet

From a reviewed checkout that includes `ops/deploy/set-environment.sh`, run this once as root **on the verified droplet** before running workstation deployment commands. Use `staging` on the staging droplet.

```sh
/opt/conch/bin/set-environment.sh production
```

For an existing droplet or an older tag, copy `ops/deploy/set-environment.sh` from the reviewed checkout to the droplet and install it at `/opt/conch/bin/set-environment.sh` first. It writes `/etc/conch/environment` as root with mode 0644 and refuses to overwrite a different marker. The workstation checks that file over pinned SSH before it syncs scripts or runs doctl.

Later, `conch-server` keeps `/opt/conch/bin` matched to the tag the droplet runs ([A second instance](#a-second-instance)).

## 3. Install conchd

Release assets are named `conchd_<tag>_<os>_<arch>` and have the web client built in. Before a first install, use `gh` and `jq` on the deployment workstation to verify the Linux executable for the droplet’s architecture. Authenticate to `github.com` with an account that can read the repository’s release assets and attestations. The repository, signer workflow and source tag match the pins used by the release workflow’s publish job. Check that the verified attestation contains a subject with both the expected asset filename and its SHA-256.

```sh
(
  set -euo pipefail
  tag=v0.1.0
  arch=amd64            # arm64 on an ARM droplet
  asset=conchd_${tag}_linux_$arch
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' EXIT
  cd "$work"
  export GH_HOST=github.com
  gh release download "$tag" --repo njdaniel/conch --pattern "$asset"
  digest=$(sha256sum <"$asset")
  digest=${digest%% *}
  gh attestation verify "$asset" --repo njdaniel/conch \
    --signer-workflow njdaniel/conch/.github/workflows/release.yml \
    --source-ref "refs/tags/$tag" --format json |
    jq -e --arg asset "$asset" --arg sha "$digest" '
      any(.[].verificationResult.statement.subject[]; .name == $asset and .digest.sha256 == $sha)
    ' >/dev/null
  printf '%s\n' "$digest"
)
```

On the droplet, enter the 64-character SHA-256 printed on the workstation. Both the verified digest and the entry in `checksums.txt` must match the droplet’s download before installation.

```sh
(
  set -euo pipefail
  tag=v0.1.0            # the release you are installing
  arch=amd64            # arm64 on an ARM droplet
  asset=conchd_${tag}_linux_$arch
  base=https://github.com/njdaniel/conch/releases/download/$tag
  read -r -p 'Attestation-verified SHA-256: ' verified_sha
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' EXIT
  cd "$work"
  curl -fsSLO "$base/$asset" -O "$base/checksums.txt"
  listed=$(awk -v a="./$asset" -v b="$asset" '$2 == a || $2 == b { print $1 }' checksums.txt)
  downloaded=$(sha256sum <"$asset")
  downloaded=${downloaded%% *}
  if [[ $downloaded != "$listed" || $downloaded != "$verified_sha" ]]; then
    echo 'The executable does not match both expected hashes.' >&2
    exit 1
  fi
  mkdir /opt/conch/releases/$tag             # a new tag directory only
  install -m 0755 "$asset" /opt/conch/releases/$tag/conchd
  install -d -m 0755 /opt/conch/instances/alpha
  ln -sT /opt/conch/releases/$tag /opt/conch/instances/alpha/current
  /opt/conch/instances/alpha/current/conchd version   # prints the tag and "web: embedded"
)
```

Release directories are immutable and shared. Each service starts `/opt/conch/instances/<name>/current/conchd`. An upgrade or rollback moves only the pointers of the selected instances.

### Convert an existing droplet to per-instance pointers

Use the scripts and unit from the same reviewed main commit or release tag. Finish any in-progress deployment first and pause instance creation, removal, upgrades and rollbacks until migration succeeds. Each active instance restarts once during a successful cutover.

1. From the workstation, run `conch-server --env production sync --scripts-ref <reviewed-ref>` (use `staging` on the staging droplet). Sync copies the deployment scripts and `conchd@.service` to `/opt/conch/bin`, verifies their SHA-256 against the selected Git ref, and records the unit's SHA-256 there.
2. On the droplet as root, run migration. With the deployment lock held, it verifies the synced unit's SHA-256 and exact per-instance `ExecStart`. It checks that any pointers already seeded name the same release as the legacy `/opt/conch/current`, then seeds the missing pointers. Once every pointer is ready, it installs the synced unit, runs `systemctl daemon-reload`, and restarts the active instances one at a time. It reports inactive instances and leaves them stopped. It checks that each restarted instance's `/healthz` reports the release in its pointer before continuing. It removes the legacy pointer after all checks pass.

   ```sh
   /opt/conch/bin/conch-upgrade.sh --migrate-pointers
   ```

3. If migration stops partway through, fix the reported problem and rerun the same command. If a seeded pointer disagrees with the legacy link, migration reports both releases for the operator to resolve. After it completes, check `systemctl cat conchd@conch` and `conch-server --env production list` before the first canary.

### Development artifacts

After a push to `main` passes CI and its `check` job, the **Dev artifacts**
workflow uploads `dev-<full-sha>` for 14 days. It contains `conchd` with the web
client embedded and `conch` for Linux amd64 and arm64. Use it for development
testing. Tagged alpha builds supply production promotion candidates.

Use the **Dev artifacts** run ID and the full commit SHA that passed CI. From
an empty directory, download the artifact and verify each file, including the
record of which commit and CI attempt produced it.

```bash
(
  set -euo pipefail
  run_id='DEV_ARTIFACTS_RUN_ID'
  sha='FULL_COMMIT_SHA'
  repo=njdaniel/conch
  gh run download "$run_id" --repo "$repo" --name "dev-$sha"
  for file in conch{,d}_"dev-${sha}"_linux_{amd64,arm64} checksums.txt provenance.json; do
    gh attestation verify "$file" --repo "$repo" \
      --signer-workflow njdaniel/conch/.github/workflows/dev-artifacts.yml \
      --source-ref refs/heads/main
  done
  sha256sum -c checksums.txt
  jq -e --arg sha "$sha" 'select(.sha == $sha)' provenance.json
)
```

The workflow identity is for the default branch. `provenance.json` records the
exact commit that was built, along with the CI run ID, attempt and link to its
passing `check` job. After verification, use `chmod +x` on the binaries you
want to run. Actions artifact downloads drop executable permissions.

## 4. LiveKit

LiveKit runs in Docker, from the image the manual pins by digest (`livekit/livekit-server:v1.13.7@sha256:...`). The version is named in `ops/deploy/livekit.service` and in the manual: change both together, after reading the release notes.

Each instance has its own LiveKit key pair ([manual](manual.md#run-livekit-beside-conchd): one key per server). Keys live in one file, one `<key>: <secret>` line per instance, mode 0600:

```sh
umask 077
key=alpha-$(openssl rand -hex 4)
secret=$(openssl rand -hex 32)
echo "$key: $secret" > /etc/conch/livekit-keys
umask 022
echo "key: $key"                     # the secret stays in the file; copy both values into /etc/conch/alpha.env (step 5)
```

Install LiveKit's settings (no secret in them) and its units, editing the domain:

```sh
cd "$HOME/conch-src/ops/deploy"
sed 's/example\.com/your.domain/g' livekit.yaml > /etc/conch/livekit.yaml
sed 's/example\.com/your.domain/g' livekit.service > /etc/systemd/system/livekit.service
sed 's/example\.com/your.domain/g' livekit-cert.path > /etc/systemd/system/livekit-cert.path
cp livekit-cert.service /etc/systemd/system/
```

What `livekit.yaml` and `livekit.service` set, and why:

- `room.auto_create: false` is required: `conchd` creates and deletes rooms itself, and with automatic creation on, a stale token would recreate a deleted room.
- Signalling (`7880`) listens on loopback; Caddy serves it as `wss://livekit.example.com`, and only its client path (`/rtc`): LiveKit's server API is for `conchd`, which calls it on loopback, and Caddy answers 404 for it. Media ports are open to the world: TCP `7881` and UDP `50000-60000`, plus `use_external_ip: true` so clients are told the droplet's public address.
- **TURN/TLS** (`turn:`) is the fallback for networks that block UDP: `3478/udp` and `5349/tcp`, on the name `turn.example.com`. It uses the certificate Caddy obtains for that name (the `turn.example.com` block in the Caddyfile does nothing else, and pins the ACME issuer so the certificate's directory cannot move to another CA's). `livekit.service` mounts Caddy's certificate directory for that name read-only at `/certs`. The mount is a `--mount`, which refuses to start when the directory does not exist yet; a `-v` would create it as root and break Caddy's first issuance.
- **What the container may do.** It runs as its root user with every capability dropped except `DAC_OVERRIDE`, which is what lets it read Caddy's key (mode 0600, owned by `caddy`) and the key file; `no-new-privileges`; and a read-only file system with an in-memory `/tmp`. Caddy's directory stays private to `caddy` on the host.
- **Who TURN relays for.** TURN relays only for a client holding a valid LiveKit token, which `conchd` issues for a voice channel the user may join. For such a user it relays to any public address (LiveKit refuses private and loopback peers by default), so a voice user could use the droplet as a relay. If that matters, `turn.deny_peer_cidrs` in `livekit.yaml` narrows the peers it relays to; it is not set here.
- **Renewal.** LiveKit reads the certificate once, at start. Caddy renews about 30 days before expiry, writing the same file; `livekit-cert.path` watches that file and runs `livekit-cert.service`, which restarts LiveKit (rooms are rebuilt by `conchd`; connected clients reconnect). Without this a renewed certificate would reach LiveKit only at the next restart.
- Port `443` is Caddy's, so TURN/TLS uses `5349`. Some networks block that port too; there is then no voice for them, which is a known limit of this setup.

## 5. conchd configuration and its user

Each instance runs as its own system user, `conch-<instance>`:

```sh
useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin conch-alpha
```

One env file per instance, mode 0600, root-owned (systemd reads it as root, before it hides `/etc/conch` from the service). The format is `KEY=value`, one per line, no quotes or trailing spaces. It holds the LiveKit secret, so never put its values in a unit file, a Caddyfile, a command line or the repository:

```sh
install -m 0600 -o root -g root "$HOME/conch-src/ops/deploy/instance.env.example" /etc/conch/alpha.env
editor /etc/conch/alpha.env
```

Set, for `alpha`:

- `CONCHD_DATA=/var/lib/conch/alpha` (the directory the unit creates and the only one it can see; the backup script expects exactly this);
- `CONCHD_LISTEN=127.0.0.1:8080` (loopback; one port per instance);
- `CONCHD_LIVEKIT_URL=wss://livekit.your.domain`, `CONCHD_LIVEKIT_API_URL=http://127.0.0.1:7880`;
- `CONCHD_LIVEKIT_ROOM_PREFIX=alpha-` (per instance);
- `CONCHD_LIVEKIT_API_KEY` and `CONCHD_LIVEKIT_API_SECRET`: the pair from step 4;
- `CONCHD_TRUSTED_PROXIES=127.0.0.1/32,::1/128` (Caddy, on loopback), as the example has it, so the invite routes' rate limits see each client's address rather than Caddy's;
- `CONCHD_TOTP_KEY`: the key operators' authenticator secrets are encrypted under, made with `openssl rand -base64 32`, one per instance. Copy it into your password manager now, beside the backup passwords of step 8: the database holds the secrets only encrypted, so a restored backup without this key signs no operator in with a password (see [Restoring for real](#10-restoring-for-real)). Without the key `conchd` starts and everything but operators' password sign-in works; a value that is not such a key stops it at start.
- `CONCHD_MODE`: leave it unset for a long-lived server such as `alpha`. `CONCHD_MODE=temporary` makes a short-lived one, where an operator may sign in with a password alone and everyone is told the server is temporary; anything other than `temporary` or `normal` stops `conchd` at start, and starting a temporary server again in normal mode signs its operators out only if password-only sign-in stops being allowed, that is in normal mode with `CONCHD_OPERATOR_TOTP=required` or unset: with `CONCHD_OPERATOR_TOTP=optional` kept, sessions and recent re-authentication survive on purpose, since a password still signs operators in ([ADR-012](adr/ADR-012-optional-operator-totp.md) item 4). Script credentials made on a temporary server, a password-only operator's included, keep working after either switch; if that matters, revoke them (`conch admin`) after it. See [ADR-011](adr/ADR-011-temporary-servers.md).
- `CONCHD_OPERATOR_TOTP`: whether an operator needs an authenticator app to sign in to the browser. `required` (the default on a normal server) asks every operator for a code. `optional` (the default with `CONCHD_MODE=temporary`) lets an operator with no authenticator sign in, re-authenticate and change their password with the password alone, without making the server temporary or telling anyone; an operator who has enrolled is still always asked for the code. `required` with `CONCHD_MODE=temporary`, or any other value, stops `conchd` at start. Going from `optional` back to `required` signs operators out of their browser sessions, ends recent re-authentication, pending sign-ins and unfinished setups, and logs how many operators are left with a password and no authenticator: give each a setup token (`conchd operator setup`, step 6) to enrol one. Script credentials keep working. See [ADR-012](adr/ADR-012-optional-operator-totp.md).

## 6. The first operator

Create the first operator **before** the first start, over SSH, with the token going to your terminal and nowhere on the droplet:

```sh
install -d -m 0700 -o conch-alpha -g conch-alpha /var/lib/conch/alpha
sudo -u conch-alpha /opt/conch/instances/alpha/current/conchd bootstrap-operator --data /var/lib/conch/alpha --name your-name
```

It prints the token once on stdout. Copy it into your password manager from the terminal; do not redirect it to a file on the droplet, and do not leave it in your scrollback on a shared machine. `bootstrap-operator` refuses to run a second time. From then on you administer the server with `conch admin` from your own machine, using this token (`CONCH_SERVER=https://alpha.your.domain`).

That token is a **script credential**: it is as powerful as you are, it has no second factor, and anyone who copies it can act as you until you revoke it. Keep it for `conch admin` and scripts. Signing in **in a browser** is with a password and an authenticator app (any app that does TOTP: six digits, every 30 seconds), set up once from the host after the first start (step 7):

```sh
sudo -u conch-alpha /opt/conch/instances/alpha/current/conchd operator setup --data /var/lib/conch/alpha 1
```

`1` is the operator's principal id (`conch admin principal list` shows ids). It prints a **setup token** once on stdout and revokes nothing. The token works once, within ten minutes, over HTTPS only: open the server's address, choose **Set up an operator account** under "Operators and scripts", and paste it there (or use `conch setup`, or `POST /v1/setup/redeem` with `{"token": "..."}`); the page takes the password, then shows the authenticator's key behind **Show the key**, and not while that tab shares its screen. What it answers is a setup credential that lives fifteen minutes and can do four things and nothing else: show who you are, set your password (`POST /v1/password/mine`), enrol the authenticator (`POST /v1/totp/enroll`, then `POST /v1/totp/confirm` with a code from the app), and sign itself out (**Skip**, `DELETE /v1/credentials/current`). Where operators may sign in with a password alone (`CONCHD_OPERATOR_TOTP=optional`, or a temporary server) the password completes the setup, and the credential then keeps only the authenticator step and Skip. **The enrolment shows the authenticator's secret once**, as text and as an `otpauth://` link: type it into the app (or let a QR code made from the link on your own machine be scanned), on a screen nobody else is watching and that you are not sharing, and do not keep a copy of it anywhere else. The server never shows it again, and keeps it only encrypted under `CONCHD_TOTP_KEY`. Confirming completes the setup and ends the setup credential. From then on the browser signs you in with your name, your password and a current code; that session lasts twelve hours at most and ends after an hour without use. Actions that create or grant access, or end someone's (making a credential, a link, a hook or a principal, membership, disabling, hiding), ask for your password and a code again if you last gave them more than ten minutes ago. Script credentials are not asked: that is why they must be guarded.

**Two different tokens.** `bootstrap-operator` prints the **operator token**, a lasting script credential: keep it. `conchd operator setup` prints a **setup token**, for one use within ten minutes: redeem it under **Set up an operator account**, never in the Credential box, which refuses it. Setup isn't finished until the authenticator is confirmed: with only a password set, browser sign-in is refused as incomplete.

**No QR code yet** (#862): the page shows the authenticator's key as text. To scan it instead of typing it, run this on your own workstation (not the droplet). It needs `qrencode` (`apt install qrencode`), runs in `bash` whatever your shell is, asks for the key without echoing it, and keeps the key out of your shell history. Paste the key at the `key:` prompt, then scan the code it draws:

```sh
bash -c 'command -v qrencode >/dev/null || { echo "install qrencode first" >&2; exit 1; }
read -rsp "key: " k || exit 1; echo
[ -n "$k" ] || { echo "no key given" >&2; exit 1; }
printf "otpauth://totp/Conch:your-name?secret=%s&issuer=Conch" "$(printf %s "$k" | tr -d " ")" | qrencode -t ansiutf8'
```

If it prints an error instead of a `key:` prompt, don't paste the key. Afterwards, `clear` the terminal.

`conchd operator bootstrap --data /var/lib/conch/alpha your-name` makes the first operator with a setup token instead of a script credential, if you want no script credential at all; it refuses when an operator exists, as `bootstrap-operator` does.

### Keeping an operator signed in on desktop

`CONCHD_OPERATOR_KEEP_SIGNIN` defaults to `on`. On a trusted desktop with
protected credential storage, an operator can select **Keep me signed in on
this computer** at sign-in. The operator's checkbox starts unchecked. The
operator must have an enrolled authenticator to keep a sign-in. The
saved sign-in expires after 14 days without use or 30 days after issuance,
whichever comes first. Reopening the app restores the session. Sensitive
actions still require a recent password and, when enrolled, authenticator
code. To end a saved session, go to **Settings → Your sign-ins** and end the
entry labelled **Kept on** followed by the device name.

To disable this option, set `CONCHD_OPERATOR_KEEP_SIGNIN=off` in the server's
environment file and restart `conchd`. It revokes any kept operator sign-ins
at startup. Changing the operator TOTP policy also revokes them.

### An AI administrator, from the host

An AI administrator is an agent that holds a few operator permissions (`manage_members`, `manage_channels`, `make_member_links` by default) and asks the people who decide its approval channel before anything gated; the design is [ai-administrators.md](design/ai-administrators.md). An owner makes one from `conch admin ai-admin create`; on the host, over SSH, with no one signed in, it is:

```sh
sudo -u conch-alpha /opt/conch/instances/alpha/current/conchd ai-admin create --data /var/lib/conch/alpha --origin https://alpha.example.org robo
```

`--origin` is the server's public address, which `conchd` is never told. It makes the agent, its approval channel (`admin`, private, unless `--channel` names one that exists), the seats of the people who decide there, its manifest and one renewable credential (`--credential-days`, default 90, renewed by use), and audits all of it as `system`. Without `--decider <principal id>` (repeatable) every owner who can sign in is seated as a decider; with it, exactly the people named. It **refuses when no owner is able to sign in** (finish `conchd operator setup` first): nobody could decide what the AI asks for. `--grant <permission,...>`, `--require-approval <action,...>`, `--ttl`, `--run-window`, `--quorum` and `--max-pending` are as in the design, and `--client claude-code` prints a `claude mcp add` line in place of the JSON.

It prints the MCP client entry **once, on stdout, and nowhere else**: the token is not written to stderr, the journal or the audit trail. Put it in the AI's client, with `--scope user` for Claude Code (a project `.mcp.json` is a file people commit), and do not run the command under `set -x`. The entry is named `conch-<server name>`, the name `GET /v1/join` reports (`--server-name`, or `CONCHD_SERVER_NAME`, as for `operator bootstrap`; `--name` overrides it), so one client can hold an entry per server.

A running server accepts the new credential at once, with no restart: it keeps no copy of credentials or manifests, and resolves every request's token against the database, the same file this command wrote.

```sh
sudo -u conch-alpha /opt/conch/instances/alpha/current/conchd ai-admin revoke --data /var/lib/conch/alpha <id>
```

`revoke` disables the agent: every credential of it ends, its sessions and sockets with them, and its grant is cleared, so enabling it again gives it nothing back. It audits `principal_disabled` and `ai_admin_revoked`. It refuses a principal that is not an agent, and an agent that holds no grant. Deleting the entry from the AI's client revokes nothing.

### An operator who lost their password or authenticator

An operator who still has their authenticator and a recovery code can use
[recovery codes](#recovery-codes). If either is unavailable, run this on the
host as the server's service user.

```sh
sudo -u conch-alpha /opt/conch/instances/alpha/current/conchd operator recover --data /var/lib/conch/alpha <id>
```

It revokes **every** credential of that operator, including kept sign-ins and script credentials. It also invalidates their recovery codes, removes their authenticator, ends their pending sign-ins, links and re-authentication, audits `operator_recovered`, and prints a setup token, used as above: the password you set through it replaces the old one, and you enrol the authenticator afresh. A running server stops accepting what it revoked at once on REST, and closes open sockets within its re-check interval. Reissue any script credentials the operator needs. The audit trail records `setup_token_issued`, `setup_token_redeemed`, `password_set`, `totp_enrolled` and the revocations, and never a secret, a code or a token.

## 7. Start it: services, Caddy, firewall

```sh
cd "$HOME/conch-src/ops/deploy"
cp 'conchd@.service' 'conch-backup@.service' 'conch-backup@.timer' /etc/systemd/system/
systemctl daemon-reload

# Firewall first: SSH (rate-limited), 80, 443/tcp, 7881/tcp, the UDP media
# range, and TURN. Everything else is closed; conchd (8080) and LiveKit's 7880
# are loopback only. SSH_PORT is the port sshd really uses. Read it before
# enabling:
/opt/conch/bin/firewall.sh --dry-run
/opt/conch/bin/firewall.sh

# Caddy: edit the domain and the email, then validate. The first time,
# restart rather than reload (below).
sed 's/example\.com/your.domain/g' Caddyfile > /etc/caddy/Caddyfile
caddy validate --config /etc/caddy/Caddyfile
systemctl restart caddy

systemctl enable --now conchd@alpha
curl -fsS https://alpha.your.domain/healthz     # {"status":"ok","version":"v0.1.0","db":"ok"}
```

Also put a **DigitalOcean Cloud Firewall** on the droplet with the same inbound rules, and SSH only from the addresses you administer from. It filters before traffic reaches the droplet, and it still holds if `ufw` is disabled or flushed by mistake.

**Caddy's admin API** listens on a unix socket in its own state directory (`admin unix//var/lib/caddy/admin.sock` in the Caddyfile), not on `localhost:2019`, so `conchd` and LiveKit cannot reach it; it has no authentication of its own. The packaged unit's reload runs `caddy reload --config /etc/caddy/Caddyfile --force`, which sends the new configuration to the admin address it reads from that file. (Checked with Caddy 2.10.2: once Caddy runs with this Caddyfile, the reload succeeds over the socket, and nothing answers on port 2019.) If you ever start Caddy from a Caddyfile without that line, it listens on 2019 again.

**Restart the first time, reload after.** The Caddy the package started runs its default configuration, with the admin API on `localhost:2019`. The first `systemctl reload caddy` after installing this Caddyfile looks for the socket the new file names, where nothing listens yet, and fails. `systemctl restart caddy` starts Caddy on the new file, which opens the socket. Every later change (a second instance, a new name) is a `systemctl reload caddy`, which then finds it and does not drop open connections.

The instance blocks send `Strict-Transport-Security` for a year: once a browser has seen it, it will not use plain HTTP for that name. Keep HTTPS working on every instance name.

**LiveKit starts once Caddy has the TURN certificate.** Caddy obtains it on its own after the reload, usually within a minute. Wait for the file, then start LiveKit and the renewal watch:

```sh
crt=/var/lib/caddy/.local/share/caddy/certificates/acme-v02.api.letsencrypt.org-directory/turn.your.domain/turn.your.domain.crt
timeout 300 sh -c 'until [ -f "$1" ]; do sleep 5; done' sh "$crt" &&
  systemctl enable --now livekit livekit-cert.path ||
  echo "no TURN certificate after five minutes: read journalctl -u caddy, fix it, and run this again"
```

`livekit.service` also refuses to start while that file is missing, rather than letting Docker create the directory.

Open `https://alpha.your.domain/app/` and sign in. There are two ways:

- **With the operator token** from step 6: under **Operators and scripts**, paste it into **Credential**. It works at once, needs no authenticator, and isn't asked to re-authenticate. But it never expires, and the page keeps it for that tab only, so you paste it again in a new tab.
- **With your name, password and a code**, once you've finished `conchd operator setup` (step 6). This is the everyday way: the session ends after twelve hours, or one hour unused.

Then create the first channel. Then check voice from a second device on a different network, and once from a network that blocks UDP if you have one.

## 8. Backups

`conch-backup.sh <instance>` makes one dated archive, `/var/backups/conch/<instance>/conch-<instance>-<UTC time>.tar.gz`, holding:

- `conch.db`, copied with SQLite's online backup (`sqlite3 .backup`), which is safe while `conchd` runs in WAL mode, and checked with `PRAGMA integrity_check` before it is archived;
- `files/`, the uploaded files (they are not in the database). They are taken after the database so every file a message names is in the archive.

A `.sha256` file sits beside it. `conch-backup@<instance>.timer` runs it nightly at about 03:15. The unit starts as root only to split the work: the snapshot runs as `conch-<instance>`, the only user that can read the data, and the archive, retention and off-site copy run as `conch-backup`, the only user that holds the off-site credentials (see [Users](#users-and-who-can-read-what)).

**Retention.** Nightly archives are kept locally for 14 days (`CONCH_BACKUP_KEEP_DAYS`). The upgrade script's backups are named `pre-upgrade-<tag>-<instance>-<time>.tar.gz`, which the nightly retention does not match, and are kept by count instead: the newest 3 per instance (`CONCH_BACKUP_KEEP_PRE_UPGRADE`), so the one a rollback needs is never aged out between upgrades. They stay on the droplet; the nightly ones are what go off-site.

**Off-site is not optional.** Without a destination the script still writes the local archive, then says `NO OFF-SITE COPY WAS MADE` and exits 3, so `systemctl --failed` and `systemctl status conch-backup@alpha` show it. Two ways off the droplet are documented: an encrypted rclone remote the droplet pushes to (below), and a workstation that pulls ([option B](#off-site-option-b-pull-to-a-workstation)), for which `CONCH_BACKUP_OFFSITE=pulled` ends the run with exit 0 only after finding a recent workstation login in sshd's journal.

### Off-site: an encrypted rclone remote on a versioned Space

The default, and the only path this runbook supports end to end, is `rclone` with a **`crypt` remote** wrapped around the Space: the archives are encrypted on the droplet before they leave it, so the storage provider, and anyone holding only the Space key, sees ciphertext and encrypted names.

1. **On your workstation, with the full-access key, turn on versioning and a lifecycle rule. This is required.** That key never goes on the droplet, so nothing on the droplet can turn versioning off or change the rule. Spaces turns versioning on only through its S3 API (the control panel shows the status), so use the AWS CLI with the full-access key:

   ```sh
   # On your workstation. The regional endpoint, not the bucket's own.
   ep=https://nyc3.digitaloceanspaces.com
   aws s3api put-bucket-versioning --endpoint-url "$ep" --bucket your-bucket --versioning-configuration Status=Enabled
   aws s3api get-bucket-versioning --endpoint-url "$ep" --bucket your-bucket     # "Status": "Enabled"
   cat > lifecycle.json <<'EOF'
   {"Rules": [{"ID": "expire-old-versions", "Status": "Enabled", "Filter": {"Prefix": ""},
               "NoncurrentVersionExpiration": {"NoncurrentDays": 90}}]}
   EOF
   aws s3api put-bucket-lifecycle-configuration --endpoint-url "$ep" --bucket your-bucket --lifecycle-configuration file://lifecycle.json
   aws s3api get-bucket-lifecycle-configuration --endpoint-url "$ep" --bucket your-bucket   # must show the rule
   ```

   The rule expires a version 90 days after it stopped being the current one; without one, old versions are kept forever. DigitalOcean's lifecycle documentation names only the expiry of objects and of unfinished uploads, not of old versions, so check that the rule reads back. If Spaces refuses it, old versions stay until you delete them, and the bucket grows by one archive per instance per night.

   **For each droplet, a limited key and a separate bucket.** Staging and production each get their own bucket and access key. A prefix inside a shared bucket does not limit the key’s authority.  In the control panel's Spaces access keys, create a key with **Limited access**, granting **Read/Write/Delete** on this bucket only. Spaces has no write-without-delete permission, so this is the narrowest key a backup can use; its documentation lists bucket configuration (versioning, lifecycle rules) under full access only.

   **What versioning gives.** An overwrite or a plain delete made with the droplet's key, by a mistake, a broken script or an intruder who does not look further, leaves the earlier version in place. It does **not** stop someone who holds that key and deletes the old versions by their version IDs: DigitalOcean does not document whether a limited key's Delete covers that, so assume it does. For a copy the droplet cannot touch at all, pull the bucket to another machine on a schedule with a third, **Read**-only limited key, for example weekly from your workstation: `rclone copy spaces-ro:your-bucket /path/to/conch-offsite` (the files stay encrypted; the crypt remote over that copy reads them).
2. **Make the two crypt passwords on your workstation**, not on the droplet (`openssl rand -base64 32`, twice), and store both in your password manager. That copy is the one that matters: the droplet's copy is lost with the droplet, and **if both are lost, the backups cannot be decrypted by anyone**. The droplet has to hold them too, to encrypt each night; `rclone` keeps them in `rclone.conf` obscured, which is not encryption, so that file is mode 0600 and owned by `conch-backup` alone. The crypt remote protects the off-site copies, not the droplet: root on the droplet can read the live data anyway.
3. Write the configuration, as root, entering the passwords at the prompts (they do not land in your shell history or on a command line):

```sh
apt install -y rclone
install -m 0600 -o conch-backup -g conch-backup /dev/null /etc/conch/rclone.conf
install -m 0600 -o conch-backup -g conch-backup /dev/null /etc/conch/backup.env
read -rsp 'crypt password: ' pw && echo
read -rsp 'crypt password2 (salt): ' pw2 && echo
cat > /etc/conch/rclone.conf <<EOF
[spaces]
type = s3
provider = DigitalOcean
access_key_id = YOUR_ACCESS_KEY
secret_access_key = YOUR_SECRET_KEY
endpoint = nyc3.digitaloceanspaces.com

[conch-crypt]
type = crypt
remote = spaces:your-bucket
password = $(printf '%s' "$pw" | rclone obscure -)
password2 = $(printf '%s' "$pw2" | rclone obscure -)
EOF
unset pw pw2
cat > /etc/conch/backup.env <<'EOF'
RCLONE_CONFIG=/etc/conch/rclone.conf
CONCH_BACKUP_RCLONE_DEST=conch-crypt:conch
EOF
```

Replace the placeholders; `YOUR_ACCESS_KEY` and `YOUR_SECRET_KEY` are the droplet's limited key. The files keep the owner and mode `install` gave them. The script refuses a `backup.env` that is not mode 0600, or that is owned by anyone but root or the user running it.

`s3cmd` also works (`CONCH_BACKUP_S3CMD_DEST=s3://your-bucket/conch`, with `S3CMD_CONFIG=/etc/conch/s3cfg` in `backup.env`, owned by `conch-backup`), but it uploads in the clear unless you set up its own GPG encryption, and the same versioning, key and lifecycle steps apply. Prefer the crypt remote.

Run it once by hand, as the timer would, and look:

```sh
systemctl start conch-backup@alpha; journalctl -u conch-backup@alpha -n 5 --no-pager   # "copied off-site"
systemctl enable --now conch-backup@alpha.timer
systemctl list-timers 'conch-backup@*'
```

### Off-site option B: pull to a workstation

Instead of, or as well as, the Space, the operator's own workstation can pull the archives every night. **Pull, not push:** the droplet holds no credential for the workstation, so someone who takes the droplet can neither reach nor delete these copies. It is built and **off**: nothing below is applied by the scripts, and the timer is installed disabled.

`ops/backup-pull.sh` runs on the workstation. Over SSH, with rsync, it pulls from `/var/backups/conch/<instance>/` only finished nightly archives: a `conch-<instance>-<time>.tar.gz` with its `.sha256` beside it, both more than a minute old (so a backup still being written is left for the next night). It checks each archive's SHA-256 against its `.sha256` before keeping it; an archive that does not match is deleted on the workstation, named in the log, and fails the run. It never deletes or writes anything on the droplet. It keeps 14 days (`--keep-days`) in `~/.local/share/conch/backups/<instance>/` (`--dest`, mode 0700), never removing an instance's newest archive, and writes `freshness` there: per instance, `ok` or `stale`, the newest archive and its age in hours. It checks freshness for every instance the droplet lists, every one already kept on the workstation and every one named with `--instances` (which limits only what is pulled), so it fails closed: it exits 1 when a copy or a hash check failed, when the droplet lists no instance and none is kept, when an instance vanished from the droplet, or when an archive is named more than a day in the future (it is refused, and never counts as the newest); and 3 when an instance's newest archive is more than 36 hours old (`--max-age-hours`), or it has none. An instance removed on purpose stays stale until its directory on the workstation is moved aside. `--dry-run` says what it would pull and remove and writes nothing.

Select the environment with `--env` and pass the dedicated read-only private key with `--key`. For production, the script reads the host from `server-production.env` and checks its SSH key against `known_hosts-production` in the [workstation configuration directory](#workstation-settings-and-credential-custody). It defaults to the `conch-pull` login on that host. A remote `--host` must match the host in the selected settings, and the selected deployment key is refused even if copied or linked. The restricted rsync login verifies the pinned host key without needing a shell.

The production destination stays at `~/.local/share/conch/backups`. Keep staging in a separate destination such as `~/.local/share/conch/backups-staging` and give it its own restricted pull key. Before pulling into a destination, the script requires its `.conch-environment` marker to match the selected environment. It creates the marker in an empty destination on the first real run. For a mounted source passed as `--host /path`, record its verified environment in the source’s `.conch-environment` as well.

**Migrate an existing production backup destination.** Pause the nightly workstation timer while migrating its client and settings. Verify that all archives already in the destination came from production and move any others aside before adding the marker. The pull refuses an unmarked nonempty directory, including on a dry run.

```sh
systemctl --user stop conch-backup-pull.timer conch-backup-pull.service
# Only after checking the existing archives and confirming the marker is absent.
( umask 077; set -C; printf '%s\n' production > "$HOME/.local/share/conch/backups/.conch-environment" )
```

**Switching it on is in this order, and the flag on the droplet comes last:** first the read-only user (1), then the workstation (2), then the timer and its first green run (3), and only then `CONCH_BACKUP_OFFSITE=pulled` (4). Until step 4 the droplet's nightly unit keeps failing with exit 3, which is right: until the workstation has pulled, nothing is off the droplet, and nothing watches for it.

**1. On the droplet, as root: a read-only user.** The pull logs in as `conch-pull`, whose key is restricted by a forced command to `rrsync -ro /var/backups/conch`: it can only read that directory with rsync, with no shell, no forwarding and no writes (`restrict`). The archives are `conch-backup`'s, mode 0600, so `conch-pull` is given read access with ACLs scoped to what the pull reads: the top directory (to list the instances, not recursively and with no default ACL), and each instance's archive directory, with a default ACL there for the archives later backups write. `removed/` and anything else under `/var/backups/conch` keep no entry for it.

```sh
apt install -y acl rsync    # rsync 3.2.4 and later install /usr/bin/rrsync
useradd --system --create-home --home-dir /var/lib/conch-pull --shell /bin/sh conch-pull
setfacl -m u:conch-pull:rx /var/backups/conch           # list the instances; not recursive
for i in alpha opctl; do                                 # each instance (list-instances.sh)
    d=/var/backups/conch/$i
    setfacl -m u:conch-pull:rx "$d"
    setfacl -d -m u:conch-pull:r "$d"                    # the archives later backups write
    setfacl -m u:conch-pull:r "$d"/conch-"$i"-*.tar.gz "$d"/conch-"$i"-*.tar.gz.sha256   # the ones there now
done
install -d -m 0700 -o conch-pull -g conch-pull /var/lib/conch-pull/.ssh
# The public half of the workstation's key (step 2), after the options:
cat > /var/lib/conch-pull/.ssh/authorized_keys <<'KEYS'
restrict,command="rrsync -ro /var/backups/conch" ssh-ed25519 AAAA...your-public-key... conch-backup-pull
KEYS
chown conch-pull:conch-pull /var/lib/conch-pull/.ssh/authorized_keys
chmod 0600 /var/lib/conch-pull/.ssh/authorized_keys
```

The pre-upgrade archives in the same directories inherit the default ACL too; they hold the same data and are not pulled. A new instance's directory appears with its first backup and has no entry until you run the loop's body for it, so the pull fails on it, and says it is stale, until you do (it fails closed). The user needs a real shell (`/bin/sh`) because sshd runs the forced command through it; the forced command is all the key can run. If `sshd_config` has `AllowUsers`, add `conch-pull`.

**2. On the workstation: the key, the script and the units, disabled.**

```sh
ssh-keygen -t ed25519 -N '' -C conch-backup-pull -f ~/.ssh/conch-backup-pull   # no passphrase: the timer runs unattended; it can only read
install -D -m 0755 ops/backup-pull.sh ~/.local/bin/conch-backup-pull
install -D -m 0644 ops/deploy/workstation-env.bash ~/.local/bin/conch-workstation-env.bash
install -D -m 0644 -t ~/.config/systemd/user ops/workstation/conch-backup-pull.service ops/workstation/conch-backup-pull.timer
systemctl --user daemon-reload
conch-backup-pull --env production --key ~/.ssh/conch-backup-pull \
    --dest ~/.local/share/conch/backups --dry-run
```

Install the verified `known_hosts-production` pin before the dry run. Use mode 0400 or 0600 for the dedicated pull key. When both environments are configured, the pull checks that their SSH hosts differ and refuses either environment’s deployment key. The unit uses the explicit production destination and read-only key and unsets `SSH_AUTH_SOCK`. It fails on a copy, hash or freshness problem as before.

**3. Switch the timer on, and wait for a green run.** The timer runs nightly at about 04:30 local time, after the droplet's 03:15 UTC backups, with `Persistent=true`, so a night the workstation was off runs at its next start. It runs while your user manager does (`loginctl enable-linger` for nights you are logged out).

```sh
systemctl --user enable --now conch-backup-pull.timer
systemctl --user start conch-backup-pull.service       # the first run now, rather than tonight
systemctl --user status conch-backup-pull.service      # must end "status=0/SUCCESS"
cat ~/.local/share/conch/backups/freshness             # every instance "ok"
systemctl --user list-timers conch-backup-pull.timer
```

This first green run is required on a new install: it creates the accepted-public-key login in sshd's journal before `pulled` mode is enabled. There is no missing-login grace period.

**4. Only then, on the droplet: the flag.** In `/etc/conch/backup.env` (made as in the section above, mode 0600, owned by `conch-backup`):

```sh
CONCH_BACKUP_OFFSITE=pulled
CONCH_BACKUP_PULL_USER=conch-pull          # optional; this is the default
CONCH_BACKUP_PULL_MAX_AGE_HOURS=48         # optional; 48 is the default
```

With it, `conch-backup.sh` writes the archive and exits **0** after finding the pull user's accepted public-key login within the configured window. With no push destination it also says `off-site copies are pulled by a workstation ... their freshness is checked there`; a push destination set too is still pushed to, and the same journal check applies afterwards. Without `pulled` mode, nothing changes: no destination is still exit 3. Keep the workstation's timer enabled and watch `systemctl --user --failed` there.

**Switching it off is the same steps backwards:** remove `CONCH_BACKUP_OFFSITE=pulled` from `backup.env` first (the droplet's unit then fails with exit 3 again, as it should with no off-site copy), then `systemctl --user disable --now conch-backup-pull.timer` (the copies stay), then delete the `authorized_keys` line on the droplet. Never disable the timer while the flag is set.

**Dead-man check on the droplet.** In `pulled` mode, after writing the local archive, `conch-backup.sh` searches both the `sshd` and `sshd-session` journals for `Accepted publickey for <CONCH_BACKUP_PULL_USER> ` within `CONCH_BACKUP_PULL_MAX_AGE_HOURS` (48 by default, a positive integer; the user defaults to `conch-pull`). It matches only entries from the real sshd process (`_COMM=sshd` or `_COMM=sshd-session`) running as root (`_UID=0`), so another local process cannot pass the check by setting its syslog identifier to `sshd`. No matching login, or a `journalctl` failure, exits **3** with `NO WORKSTATION PULL in the last N hours`, so the droplet's failed unit shows a stopped or unobservable pull as well as the workstation's own freshness check. This uses only the existing SSH login evidence: there is no marker file, no custom server mode and no writes by `conch-pull`, whose key stays restricted to the stock, read-only `rrsync -ro /var/backups/conch` forced command above.

**Encryption.** The archives are pulled as they are on the droplet, unencrypted: each one holds **every message and every uploaded file** of its instance. Keep them on an encrypted disk (full-disk encryption, or an encrypted home directory), or re-encrypt each archive with [age](https://age-encryption.org) for a recipient whose private key lives elsewhere: `--encrypt-to age1...` (refused when `age` is not installed) keeps `<archive>.tar.gz.age` in place of the archive, beside the plaintext's `.sha256`. With `--encrypt-to` and `XDG_RUNTIME_DIR` set, the script checks with `stat` that the runtime directory is on tmpfs or ramfs, then checks with `df` for the archive's listed size plus a margin, and stages the plaintext in a fresh mode-0700 directory under that runtime directory. If it is unset, is not on tmpfs or ramfs, or lacks space, plaintext falls back to `DIR/.incoming` and the run prints one clear warning. The plaintext is removed after encryption and all staged plaintext is removed on exit or on INT, TERM or HUP, whether the run succeeds or fails; rsync and the SHA-256 check before encryption are unchanged, as is staging without `--encrypt-to`. Decrypt with `age -d -i <key> -o archive.tar.gz archive.tar.gz.age`, then `sha256sum -c` before restoring from it.

## 9. The restore drill (before testers join)

A backup that has never been restored is a guess. Before anyone else is invited, restore the latest archive into a scratch directory, with the live instance left alone. Pass `--instance` to use its current release. Set `CONCHD` to rehearse with a different executable.

The drill runs as `conch-drill` (step 2), in a scratch directory of its own. It unpacks an archive and opens the database in it, so it does not run as root, nor as `conch-backup`, which holds every archive and `rclone.conf`. `conch-backup` only reads the archive out to it, and root opens neither file.

Paste these helpers into root's shell; step 10 uses them too:

```sh
clean() { LC_ALL=C tr -cd '\011\012\040-\176'; }
# as <user> <command>...: as that user, in its own session (so root's terminal
# is not its controlling terminal), with none of root's environment, and its
# error output stripped of control characters. Give it stdin from /dev/null or
# a pipe, and pipe what it prints to the terminal through clean.
as() {
  local -; set -o pipefail
  local u=$1; shift
  { setsid -w runuser -u "$u" -- env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin "$@" 2>&1 1>&3 3>&- | clean >&2; } 3>&1
}
# drill <directory> <archive name>: conch-backup copies the archive and its
# .sha256 into a fresh scratch directory owned by conch-drill, which runs the
# drill there. The scratch directory is removed afterwards.
drill() (
  set -euo pipefail
  cd /
  d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
  chown conch-drill: "$d"
  for f in "$2" "$2.sha256"; do
    as conch-backup cat -- "$1/$f" </dev/null | as conch-drill sh -c 'cat >"$1"' sh "$d/$f"
  done
  as conch-drill /opt/conch/bin/conch-restore.sh --instance alpha "$d/$2" "$d/out" </dev/null | clean
)
```

Then, from the local copy:

```sh
latest=$(as conch-backup sh -c 'ls -1t /var/backups/conch/alpha/conch-alpha-*.tar.gz | head -n 1' </dev/null | clean)
drill /var/backups/conch/alpha "${latest##*/}"
```

It checks the archive's SHA-256, unpacks it, runs `PRAGMA integrity_check`, checks that every uploaded file the database names is present with its stored SHA-256, runs `conchd restore` on the copy (as a real restore does, step 10: nothing in the backup signs anyone in afterwards, so the drill's `conchd` serves none of the backup's sign-ins), starts `conchd` on the copy (loopback, a spare port, no web client, no LiveKit) and requires `/healthz` to say `"status":"ok","db":"ok"`, then stops it and prints the schema version, the message count, the number of files and what `conchd restore` did, as counts. It prints no credential, code or secret. If any step fails, the copy keeps the `restore-pending` file it was unpacked with, so no `conchd` serves it.

Do it also from the **off-site** copy once, since that is the copy that would be needed. `conch-backup` downloads it, and `rclone` decrypts on the way down:

```sh
dl=$(as conch-backup mktemp -d </dev/null | clean)
as conch-backup env RCLONE_CONFIG=/etc/conch/rclone.conf rclone copy conch-crypt:conch/alpha/ "$dl" --include "${latest##*/}*" </dev/null | clean
drill "$dl" "${latest##*/}"
rm -rf "$dl"
```

Once, also check that the crypt passwords in your password manager are the right ones: on your workstation, with a `rclone.conf` made from them and the read-only key (step 8), list `conch-crypt:conch/alpha/`. Names that decrypt mean the passwords are right.

## 10. Restoring for real

Use this when the data is lost or corrupt or when a rollback requires the pre-upgrade backup. Before restoring, tell the instance's users that writes after the archive time will be lost and everyone will be signed out. The archive's `conch.db` and `files/` go back as the instance's data directory. Restoring onto a new host, check its clock first (`timedatectl` must say `System clock synchronized: yes`): a clock that runs behind lets an authenticator code someone saw before the restore be used again after the minute in which codes are refused (below). Use the release the instance will serve, and keep the same unit stopped until the database is safe. With the helpers from step 9 in root's shell:

```sh
(
  set -euo pipefail
  cd /
  a=conch-alpha-YYYYMMDDTHHMMSSZ.tar.gz    # the archive to restore
  as conch-backup sh -c 'cd /var/backups/conch/alpha && sha256sum -c -- "$1.sha256"' sh "$a" </dev/null | clean
  systemctl stop conchd@alpha
  mv /var/lib/conch/alpha "/var/lib/conch/alpha.broken-$(date -u +%Y%m%dT%H%M%SZ)"
  install -d -m 0700 -o conch-alpha -g conch-alpha /var/lib/conch/alpha
  # First, before anything is unpacked: conchd serve refuses the directory
  # until conchd restore has finished with it. (Archives made since #716
  # carry this file too; the touch covers older ones.)
  as conch-alpha touch /var/lib/conch/alpha/restore-pending </dev/null
  as conch-backup cat -- "/var/backups/conch/alpha/$a" </dev/null |
    as conch-alpha tar --no-same-owner --no-same-permissions -xzf - -C /var/lib/conch/alpha
  as conch-alpha /opt/conch/instances/alpha/current/conchd restore --data /var/lib/conch/alpha </dev/null | clean
  systemctl start conchd@alpha
  curl -fsS https://alpha.your.domain/healthz
)
```

`conch-backup` checks and reads the archive and the instance's user unpacks it from that stream, so root opens no file `conch-backup` owns, no owner or mode is taken from the archive, and nothing needs a `chown` afterwards. Run the drill on the archive first if there is any doubt about it. Keep the `.broken-*` directory until you are sure; the service cannot see it.

**Restoring signs everyone out.** The backup may be older than a sign-out, a revoked credential, a used or closed link, or the end of a guest's visit, and served as it is it would bring all of them back. So `conchd restore` (offline, as the instance's user, before the first start) makes everything in it that signs someone in stop working: every credential (browser sessions, script credentials and agents' credentials alike), every open sign-in, device, reset or enrollment link, every pending sign-in and recent re-authentication, and every setup token; and it ends every guest visit that was active in the backup, with reason `restore`. It also **pauses invites**, because an invite closed after the backup is open again in it (audited `invites_paused`), and **pauses guest joining** (`joining_paused`, audited `join_settings_changed`), because joining turned off since may be on again in it; whether guests are enabled at all is left as it was. It does it all in one transaction, prints how many principals it signed out, visits it ended and setup tokens it deleted and how many webhook hooks are live, and audits `restore_invalidated`, with one `auth_generation_bumped` (cause `restore`) per principal and one `guest_ended` per visit. Accounts, passwords, authenticators, roles, memberships and messages stay, and a guest's posts keep their guest name.

The `restore-pending` file is what keeps a half-done restore off the network: `conchd serve` refuses to start while it is there, naming the command to run, and so do `conchd bootstrap-operator` and the `conchd operator` commands; `conchd restore` removes it only once its transaction has committed. Every archive `conch-backup.sh` makes holds an empty `restore-pending`, so data unpacked from one, by this procedure or any other way, starts refused. If anything above fails, or the droplet restarts in the middle, the instance does not come up (`systemctl status conchd@alpha` says why); run `conchd restore` as above, which is safe to run again, then start it. Do not remove the file by hand to get past it. `conchd restore` refuses a directory without the file, which is most likely a live one where it would sign everyone out; `--force` runs it anyway.

**Voice.** LiveKit keeps its own rooms, and the people in them joined under sign-ins the restore ended. The first start on restored data deletes every LiveKit room named the way this instance names its rooms (its `CONCHD_LIVEKIT_ROOM_PREFIX` and then the 26-character random part, nothing else) before it accepts traffic, which disconnects everyone in them (they join again through `conchd`), and logs how many. Other instances' rooms on the same LiveKit are left alone, even when one prefix begins with another (`alpha-` and `alpha-2-`). If LiveKit does not answer, `conchd` starts anyway (voice is optional) and logs an error: then run `systemctl restart livekit`, which ends every room on it, before people sign in again. That clear is not the only defence. The same first start retires every room the restored database holds, whatever prefix it was made under, and `conchd`'s regular voice sweep deletes those rooms in LiveKit, along with any room of this instance's name shape that the database does not know, as soon as LiveKit answers (`restore_started` in the audit log counts them as `voice_rooms_retired`). Restarting LiveKit only gets it done sooner. People who join afterwards get new rooms.

Authenticator codes are refused for about a minute after the first start, whatever the code: the record of which codes were already used went back with the backup, and that is the whole time a code used before could be used again. The first start logs this and audits `restore_started`; later starts do nothing of the kind.

After the start:

- **Members** sign in again with their password, on each device. A member who joined before passwords and has none gets a reset link ([A member who forgot their password](#a-member-who-forgot-their-password)).
- **Operators** sign in with password and code, a minute or more after the start. One with no password or authenticator yet uses `conchd operator setup`, and one who lost either uses `conchd operator recover` (step 6).
- **Script and agent credentials** are gone: issue new ones (`conch admin credential issue`) and replace them where they are configured. Tokens given to `conchd` with `--mcp-token` are configuration, not data, and are not affected.
- **Recovery codes** from every account are invalidated. Generate a fresh set after signing in again. This prevents codes spent after the backup from working again.
- **Guests** do not come back: the restore ends every visit the backup held, and an ended visit never comes back. Guests are turned off for now, so nobody can join as a new guest either. A backup taken while guests were on is opened with them off: a bare address open to both is opened to accounts only.

**What a restore does not undo.** Apart from sign-ins, the restored data is the server as it was when the backup was taken, and every change made after it is lost, including ones made for safety. Nothing can reconstruct them: their record went with the data (if the database in `.broken-*` still opens, its audit log shows what happened). Before people return, check and redo what matters:

- invites closed since are open again: `conch admin invite list --state open`, and `conch admin invite pause` until you have looked;
- webhook hooks deleted since work again at their old URLs: `GET /v1/hooks`, and `DELETE /v1/hooks/{id}` for each that should be gone;
- passwords and authenticators are as the backup has them: a password reset, a password change or a `conchd operator recover` made since is undone, and the old password or authenticator works again. Do each again;
- approvals resolved since are pending again, and can be decided again;
- invites are paused by the restore: once you have closed the ones that should be closed, resume them with `conch admin invite resume`;
- joining from the bare address is paused by the restore: once the joining settings and open channels are as they should be (`GET /v1/join/settings`), resume it with `PUT /v1/join/settings` and `{"joining_paused": false}`;
- people disabled or hidden since are enabled again, and roles, invite and voice rights, channel memberships, agent manifests, open channels and the joining settings are as the backup has them, except that guests stay off.

**The TOTP key is not in the archive.** A backup holds the operators' authenticator secrets only encrypted under `CONCHD_TOTP_KEY`, which lives in `/etc/conch/alpha.env` and is never backed up with the data. Restoring onto the same droplet keeps the env file, and operators sign in as before. Restoring onto a new one, put the key back from your password manager into the new env file before the first start. If the key is lost, the data is not: start without it (or with a new one; `conchd` logs at start that the key does not open the stored secrets), and recover each operator with `conchd operator recover` (step 6), which removes the authenticator the old key protected and lets them enrol a new one. Members and messages do not depend on the key.

## 11. Upgrading and rolling back

Read the [one-community upgrade notice](../CHANGELOG.md#upgrade-notice-one-community-issue-979)
and [member-link changes](../CHANGELOG.md#010-alpha11---2026-11-02) before upgrading
an older server. The migration changes channel defaults, member history, voice
and link-making. Other existing channels stay private.

**DM message IDs (migration 58, #2236).** Upgrading renumbers existing direct
messages from 1 within each conversation, in their original order, and
translates read marks. Discard saved DM message IDs and history cursors, and
reload any open DM client after the upgrade. Use fresh history to identify
messages before editing or removing them. Rollback uses the pre-upgrade
backup described below, which restores the previous IDs. Reload DM clients
after rollback as well.

Run `conch-server --env production upgrade <tag> [<name>...] [--scripts-ref <reviewed-ref>] --candidate-sha256 <approved-digest>` from the deployment workstation. Production requires the digest from [`evidence-check`](#promotion-evidence) and Nick's approval for that digest. The `--candidate-sha256` flag is optional in staging. The command verifies the pinned droplet and its environment marker before reading the CPU architecture. With no names it selects every instance on the droplet. On a mixed-version host, both `sync` and `upgrade` require `--scripts-ref` and print each instance's release if you omit it. Use a reviewed main commit or tag. The scripts under `/opt/conch/bin` are shared by the host and use each instance's own pointer across supported releases. Before upgrading an existing droplet, [convert it to per-instance pointers](#convert-an-existing-droplet-to-per-instance-pointers).

1. The workstation uses its authenticated `gh` to download the exact Linux asset into a mode-0700 temporary directory. It verifies the attestation with the repository, signer workflow and tag pins from step 3, then uses `jq` to require a verified subject with the expected asset name and the downloaded file’s SHA-256. GitHub credentials and verification tools stay on the workstation.
2. The workstation syncs the shared deployment scripts and passes the verified digest to the droplet. The droplet downloads `conchd_<tag>_linux_<arch>` and `checksums.txt`. It requires the executable to match both the listed checksum and the attestation-verified digest before installing to `/opt/conch/releases/<tag>/`, taking backups or changing any service or pointer.
3. It takes a pre-upgrade backup for each instance and verifies **every** backup **before stopping anything**. The archive must be a regular file named `pre-upgrade-<tag>-<instance>-<time>.tar.gz` in `/var/backups/conch/<instance>/`. The `conch-backup` user verifies the archive against its `.sha256` and rejects symlinks for both files.
4. It records each instance’s schema version (`PRAGMA user_version`) and rollback information in `/opt/conch/state/<instance>.new` and validates every record before stopping any instance. For each selected instance, it stops `conchd@<instance>`, renames the rollback record into place, atomically moves `/opt/conch/instances/<instance>/current`, and starts that same unit. If writing the staged record fails, rerun the upgrade to replace it before using rollback. Rollback parses the per-instance record, validating each key and value before stopping services.
5. It checks that each `/healthz` answers `ok` and reports the tag. A failed health check prints the affected instance’s rollback command. Repeating an upgrade skips an instance already healthy on that tag and retains its rollback record.

Before running a direct upgrade on the droplet, verify the target asset’s attestation yourself on the workstation using step 3. Use the tag and Linux architecture you intend to deploy, then enter the SHA-256 printed by that verification. Name the instances you intend to change.

```sh
read -r -p 'Attestation-verified SHA-256: ' verified_sha
/opt/conch/bin/conch-upgrade.sh --verified-sha256 "$verified_sha" v0.2.0 alpha
```

The droplet appends one JSON line per instance to the root-owned, mode-0600 `/opt/conch/state/deploys.jsonl`. Each line includes the environment, instance, from and to tags, destination executable SHA-256, schema versions, backup filename and verified SHA-256, health status and version, operator login, and UTC timestamp. The `result` is `ok`, `failed` or `rolled_back`. Failures after the upgrade’s verification checks are recorded with `null` for measurements the attempt did not reach. A rejected download or attestation leaves installed releases, instance pointers and data unchanged.

`conch-server` supplies the workstation’s system login as the operator and passes `--verified-by workstation`. Direct commands use the sudo caller or current login, and direct upgrades accept `--operator <login>` and default to `verified_by: operator-supplied`. Rollback records the hash of the previously installed executable, uses `null` for `verified_by` and preserves earlier lines.

If the journal cannot be opened, rollback warns and proceeds without recording the attempt. If an append fails after an instance has restarted, the script warns, continues restarting and checking the remaining instances, and exits non-zero at the end.

### Promotion evidence

The candidate is the published tag and the SHA-256 of its exact `checksums.txt`
bytes. The release workflow attests `release-evidence.json`, `checksums.txt`
and the release files. The base evidence binds the tag and commit to the candidate
digest, the per-file digests and the required main CI run, attempt and jobs.
The workflow reads CI before the one release approval on `android-sign`.
Tag a new version if the release run fails. Hotfix tags without main CI wait
for the P2.8 waiver process.

1. Deploy the published tag to staging with the P2.2 workstation verification.
   Record the `/healthz` version and database check, desktop sign-in, message,
   voice and authenticated MCP smoke as fixed pass or fail values. Try the
   previous published desktop and record its exact-tag refusal as expected
   until #2147 step 3b.
2. Dispatch `compat-matrix.yml` on the tag after publication (`workflow_dispatch`).
   Use that tag for both the workflow ref and the `candidate` input and leave
   `previous` empty. The verifier reads the run and its `compat-evidence.json` and
   checks the run's tag and commit. It requires both CLI/server directions
   against the two most recent published predecessors, including prereleases.
   Cut the candidate tag from a commit containing the matrix cache fix (#2533).
   If the artifact expires, run the matrix again and append the new run ID.
3. Confirm the deployed release for each production target against the instance
   pointer. Reconcile the droplet with the [reviewed production instance list](#production-instance-list)
   and deployment records. For the first check, [seed any pre-evidence deployments](#seed-a-pre-evidence-deployment).
   A successful deployment or rollback establishes its destination tag. When
   rechecking a candidate already deployed, the verifier uses the recorded
   pre-upgrade tag. Resolve missing, failed or conflicting outcomes before
   seeking approval.
   For each deployed tag whose `internal/server/store/migrations.lock` differs
   from the candidate's, rehearse on a disposable copy of an off-site archive
   from that tag. Append a migration record with that tag as `previous_tag`
   and the rehearsal result. Use `schema-unchanged` only when the committed
   locks are byte-identical at the named tag and the candidate.
4. Merge the records through a reviewed PR. From a reviewed checkout on the
   workstation, run `conch-server --env production evidence-check <tag>` and
   send Nick the output, including the digest and fetched main commit. Obtain
   his production approval for that digest before the first production upgrade.
   On success, the output lists each active instance's baseline tag, record
   path and kind, followed by the retired instances.
   The check needs Go, Git and authenticated `gh` on the workstation. It
   fetches main from GitHub into a temporary repository and checks the
   first-parent history. It verifies the release evidence,
   checksum manifest, matching Linux desktop and candidate matrix binaries
   against the release workflow and tag.

Place records under `releases/evidence/<tag>/NN-<kind>.json`, starting at
`01`. Use the [v1 fixtures](../pkg/schema/testdata/) for the closed
`matrix`, `smoke`, `migration` and `deployment` shapes. Set
`candidate_sha256` to the SHA-256 of the published `checksums.txt`. Set
`prev` to the SHA-256 of the exact preceding file bytes, starting with the
published `release-evidence.json`. Add files at mode 100644 and keep each
within 16 KiB. Append a new record when a check is repeated. The promotion
check verifies the whole chain and uses the latest matrix and smoke records
and the latest migration result for each baseline tag.

As staging and production deploy, append a deployment record for each outcome
from `/opt/conch/state/deploys.jsonl`. Copy only the environment, instance,
from and to tags, executable SHA-256, result and timestamp (as `time`).
Use `workstation` in the public operator field. Keep the raw journal, login,
backup details, credentials and smoke output on the workstation or droplet.
A rollback record goes under the candidate it rolled back from. These records
are reviewed claims merged into main. Their chain and Git history establish
what was merged. The release attestation establishes the CI base and release
bytes. Appending records leaves the published assets byte-identical.

### Production instance list

Start the reviewed list by appending an `add` record for each active production
instance, currently `alpha`, `conch` and `opctl`. Use the
[instance fixture](../pkg/schema/testdata/release-evidence-instance.v1.json)
and write `releases/evidence/instances/NN-<name>-<add|retire>.json`. Number
the directory from `01` across all instances and actions. For example,
`01-alpha-add.json` records `alpha` in the `production` environment. The
PR check enforces append-only files, mode 100644, the size limit and the
closed schema for this directory too.

The verifier checks production instances named by either the list or
deployment records. Add an instance as part of onboarding and record its
deployed tag before the next promotion. An added instance with no baseline
blocks promotion. Once an instance has been removed from production, append
a `retire` record. Retirement removes its baseline from the check until a
reviewed `add` returns the instance to production. Record a fresh baseline
when it returns.

The order of main's first-parent commits determines which outcome is current.
Files added to the same directory in one commit follow their sequence numbers.
Conflicting outcomes for one instance in different directories in the same
commit leave its baseline unknown. Use UTC timestamps with second precision.
A record timed after main was fetched is refused. The verifier warns when a
record predates the committer timestamp of the previous first-parent commit
and still follows commit order.

A defect in the candidate directory or the instance list stops the check.
A historical release with `release-evidence.json` in its verified `checksums.txt`
attestation must start its reviewed chain at that base's SHA-256 and match its
candidate digest. The verifier checks the base with the same release workflow
and tag pins it uses for the candidate, and checks the base's commit against the
tag on main. An unavailable or unverifiable base makes the directory defective.
A defective historical tag directory leaves the production instances it names
unknown at that directory's latest change. Valid matrix, smoke and migration
records are exempt from instance naming. If any other file in any reviewed
snapshot yields no instance name, all instances active at that change have
unknown baselines. Keep the old files and review fresh records for the affected
instances in a valid tag directory. The check passes the baseline gate once every
active production instance has a confirmed baseline.

### Seed a pre-evidence deployment

Merge the evidence validator update before opening the seed PR. CI runs the
version of the validator already on the PR's base. Both the PR validator and
`evidence-check` allow only `baseline` records in directories for releases
whose verified checksum attestation has no `release-evidence.json` subject.

1. On the verified droplet, use the environment marker and each instance's
   release pointer to confirm the deployed tag. For a running service verify
   that `/healthz` reports that tag and hash its running executable
   (`sha256sum /proc/<MainPID>/exe`, with the PID from
   `systemctl show --property=MainPID --value conchd@<name>`). For a stopped
   service confirm the executable at its current pointer. Reconcile any
   disagreement before recording a baseline.
2. Download and verify the tag's own `checksums.txt` on the workstation.
   Require the attested checksum subject to match the filename and bytes,
   check that its statement has no `release-evidence.json` subject, and pin the
   signer to `njdaniel/conch/.github/workflows/release.yml` and the source to
   `refs/tags/<deployed-tag>`. A verifiable checksum attestation is required
   to seed the tag. The manifest must list each of the tag's Linux `conchd`
   assets, `amd64` and `arm64`, exactly once. Other assets may use legacy names.
3. Add one [baseline record](../pkg/schema/testdata/release-evidence-baseline.v1.json)
   per verified production instance under `releases/evidence/<deployed-tag>/`.
   Set `tag` to the deployed tag and `candidate_sha256` to the hash of its
   exact `checksums.txt` bytes. Set `executable_sha256` to the measured
   executable digest after matching it to the manifest entry for the
   deployed architecture. The first file, `01-baseline.json`, has an empty
   `prev` represented by an omitted field. Each later file sets `prev` to
   the SHA-256 of the exact preceding file bytes. Put the initial instance
   list and these records through PR review before running `evidence-check`.
   If a seeded instance's baseline later becomes unknown and the instance is
   still on the same tag, repeat the verification and append a fresh baseline to
   that tag's valid chain. Main's first-parent history determines when the new
   record takes effect.

For example, if `alpha`, `conch` and `opctl` are all on `v0.1.0-alpha.27`
on an amd64 droplet, this creates their three linked seed files from a clean
checkout on the workstation. Enter each digest measured in step 1.

```bash
(
  set -euo pipefail
  set -o noclobber
  umask 022
  export GH_HOST=github.com
  tag=v0.1.0-alpha.27
  repo=njdaniel/conch
  arch=amd64
  asset=conchd_${tag}_linux_$arch
  dir=releases/evidence/$tag
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' EXIT
  gh release view "$tag" --repo "$repo" --json tagName |
    jq -e --arg tag "$tag" '.tagName == $tag' >/dev/null
  gh release download "$tag" --repo "$repo" --dir "$work" --pattern checksums.txt
  manifest=$(sha256sum <"$work/checksums.txt")
  manifest=${manifest%% *}
  gh attestation verify "$work/checksums.txt" --repo "$repo" \
    --signer-workflow "$repo/.github/workflows/release.yml" \
    --source-ref "refs/tags/$tag" --format json |
    jq -e --arg sha "$manifest" '
      [.[].verificationResult.statement.subject
        | select(any(.[]; .name == "checksums.txt" and .digest.sha256 == $sha))]
      | length > 0 and all(.[][]; .name != "release-evidence.json")
    ' >/dev/null
  for linux_arch in amd64 arm64; do
    name=conchd_${tag}_linux_$linux_arch
    sum=$(awk -v name="$name" 'substr($0, 65) == "  " name { print tolower(substr($0, 1, 64)) }' "$work/checksums.txt")
    [[ $sum =~ ^[0-9a-f]{64}$ ]]
    if [[ $name == "$asset" ]]; then listed=$sum; fi
  done
  for instance in alpha conch opctl; do
    read -r -p "Measured SHA-256 for $instance: " measured
    [[ $measured == "$listed" ]]
  done
  mkdir -p "$dir"
  seq=0
  prev=
  for instance in alpha conch opctl; do
    printf -v file '%s/%02d-baseline.json' "$dir" "$((++seq))"
    jq -n --arg tag "$tag" --arg manifest "$manifest" --arg prev "$prev" \
      --arg instance "$instance" --arg sha "$listed" --arg time "$(date -u +%FT%TZ)" '
        {type:"release-evidence", version:1, kind:"baseline", tag:$tag,
         candidate_sha256:$manifest}
        + (if $prev == "" then {} else {prev:$prev} end)
        + {baseline:{instance:$instance, executable_sha256:$sha, time:$time}}
      ' >"$file"
    prev=$(sha256sum <"$file")
    prev=${prev%% *}
  done
)
```

`evidence-check` repeats the checksum attestation and the executable match
for each seed. It uses seeds only to establish the deployed tags for migration
verification. The promotion candidate still requires its own attested
`release-evidence.json` and reviewed promotion records.

### Production canary rollout

Use the same tag and approved candidate digest on `conch`, then `opctl`,
then `alpha`. Leave at least 24 hours between successful deployments and
stop the rollout if any check fails.

Before each deployment, confirm that backup timers are healthy and that a
fresh, successful off-site backup exists for each production instance (step 8).
Confirm the AI admin’s MCP client is current and can connect. Use the digest
Nick approved in the promotion check. The workstation verifies that the
attested `checksums.txt` still has that digest and that the target executable
matches both the manifest and its own attestation.

```sh
conch-server --env production upgrade <tag> conch --candidate-sha256 <approved-digest>
# Wait at least 24 hours after conch passes its checks.
conch-server --env production upgrade <tag> opctl --scripts-ref <reviewed-ref> --candidate-sha256 <approved-digest>
# Wait at least 24 hours after opctl passes its checks.
conch-server --env production upgrade <tag> alpha --scripts-ref <reviewed-ref> --candidate-sha256 <approved-digest>
```

After each deployment, append the public journal record through a reviewed PR.
Capture `/healthz` with the expected `version` and `db: ok`. Sign in with the
published desktop, send a message and join voice. Make one authenticated MCP
call as the AI admin and record the tool and outcome in the release issue.
Keep credentials out of the record. Review these results before promoting to
the next instance.

### Roll back one instance

**Schema unchanged.** Run `/opt/conch/bin/conch-upgrade.sh --rollback alpha` on the verified droplet as root. It repoints only `alpha` to the previous release and restarts its unit. Writes made since the upgrade are kept.

**Schema changed.** The old binary refuses a newer database (`database schema version N is newer than this binary`). Weigh the value of post-upgrade writes against the time to ship a fix. To keep those writes, fix forward with a new tag tested in staging and deploy it to the affected instance. If you choose to restore, announce that all writes since the pre-upgrade backup will be lost and everyone on that instance will be signed out, then run the same named rollback command. It checks the archive before stopping the service, unpacks it as the instance's user and prints the path of the replaced directory (`/var/lib/conch/alpha.rolled-back-<time>`).

A backup restored this way is made safe before the instance starts. The script unpacks it with `restore-pending` in place and runs the previous release's `conchd restore`. Follow [step 10](#10-restoring-for-real) to reissue script and agent credentials (including the AI admin’s), review restored access settings and deliberately resume paused invites and joining. If `conchd restore` fails, the instance stays stopped and its data refuses to start. Fix the cause and rerun the same rollback to finish the restore. After either rollback, check that `/healthz` reports the previous tag and `db: ok`.

A previous release from before `conchd restore` cannot make restored data safe, and its `conchd serve` does not know `restore-pending`, so on restored data it would serve every sign-in the backup holds. When a rollback would need the pre-upgrade backup, the script checks first that the previous release's usage names `conchd restore`. If it does not, the instance keeps running the new release. To restore by hand, choose a release that can open the archive and run `conchd restore`, then follow [step 10](#10-restoring-for-real) with that release. Stop only the affected unit and repoint only its instance pointer. If the old release is required, keep that instance off the network while you restore it. Every sign-in in the backup works and the authenticator record (`totp.last_step`) is rolled back, so a code used since the backup can be used again for about a minute. Revoke every principal’s credentials with `POST /v1/principals/{id}/credentials/revoke-all` (which also ends guest visits), pause invites and joining, and follow the rest of step 10 before reopening access. Remove `restore-pending` only after those steps on this legacy path.

A release you install stays in `/opt/conch/releases/`. When pruning by hand, keep every release named by an instance pointer or recorded for rollback in `/opt/conch/state/<instance>`.

## Running a personal or a group server

Steps 1 to 11 get a server running. This part is about what the people on it may do. It follows [ADR-014](adr/ADR-014-fixed-roles-configurable-permissions.md) (the reasons are in [the design](design/admin-roles.md)). The examples use `alpha.your.domain` for a **personal server**, one person with family and friends in separate private conversations, and `chat.your.domain` for a **group server**, where everyone sees everyone.

Each task below gives the browser path first and the `conch admin` command after. In the browser, **Settings** (in the lobby) opens **Server administration**, which has the sections **Server**, **Roles and permissions**, **Members**, **Channels** and **Reports**. Operators and owners see it; members don't. **Channels** appears only for someone who holds `manage_channels`. The commands need your operator token (`CONCH_SERVER` and `CONCH_TOKEN`, as in step 6). Changing permissions from the browser asks an operator for their password and authenticator code again if you last gave them more than ten minutes ago.

### The roles and the owner mark

There are three roles on the server and one inside a channel. They are fixed: you can't add, rename or remove one.

| Role | What it is |
| --- | --- |
| **Owner** | You, the person who set the server up. An owner is an operator with the owner mark. Owners hold every permission, are never held back by a switch, and are the only ones who change roles and the operators' column. `bootstrap-operator` makes the first owner. |
| **Operator** | Someone you trust to help run the server. What an operator may do is set per permission, below. |
| **Member** | Everyone else. |
| **Channel manager** | A member who manages one channel: adds and removes its people, renames it, moderates. Whoever creates a channel manages it. |

Agents are not a role. What an agent can do stays in its manifest.

In the browser, **Members** lists everyone. Open a person's **⋯** menu (or right-click, or long press on a phone) and choose **Change role…**: Member, Operator, or **Make an owner, who holds every permission**. Only an owner sees it. With the CLI:

```sh
conch admin principal list
conch admin principal role 5 operator             # make person 5 an operator
conch admin principal role 5 operator --owner     # ...and an owner
conch admin principal role 5 operator --no-owner  # take the owner mark away
conch admin principal role 5 member               # back to a member
```

<a id="the-eleven-permissions"></a>

### The twelve permissions

A permission is a switch with one cell for members and one for operators. Owners have no cell: they hold all twelve.

| Permission | Members (default) | Operators (default) |
| --- | --- | --- |
| `create_public_channels`, `create_private_channels` | on | on |
| `make_member_links` | on | on |
| `see_member_directory` | on | on, and fixed on |
| `use_voice`, `share_screen` | on | on |
| `use_camera` | off | off |
| `manage_members` | fixed off | on |
| `act_as_members` | fixed off | on |
| `manage_channels` | fixed off | on |
| `change_server_settings` | fixed off | off |
| `read_audit_log` | fixed off | off |

Two of them need a sentence:

- **`act_as_members`** "can sign in as, and post as, any member who isn't an owner": it covers making a credential, a sign-in link or a hook for someone else. It needs `manage_members`. It does not reach a member's direct messages or calls directly: every credential records whether its person made it themselves (a password sign-in, their own invite, or a device link they made) or someone else did, and the DM and call routes refuse one made by someone else with `403 own_sign_in_required`, telling the member to sign in themselves. Credentials from before this check are treated as made by someone else, so after the upgrade each member signs in once more before their DMs and calls open; nothing else changes. This is not end-to-end secrecy. A password set or reset through an enrolment or reset link someone else made is recorded in the audit log (`password_set`, `password_reset`), and the member is told on their next sign-in of their own, in the web client and in `conch notices`, until they dismiss it. An operator with `act_as_members` who makes such a link can still choose a member's password and then sign in as them; the audit entry and the notice are what make that visible. And on a self-hosted server without end-to-end encryption, the server's operator can still reach messages through the database.
- **`read_audit_log`** "sees every member and every private channel's name in the audit trail".

A member's cell can't be on while the operators' is off, `share_screen` and `use_camera` need `use_voice`, and the "fixed" cells can't be changed. The server refuses a change that breaks one of these and says which.

**Turning the camera on for members takes two cells.** `use_camera` is off for members and for operators, and owners always hold it, so an owner can try it at once. For members to have it, the operators' cell must be on first, or in the same save as the members' (**Save changes** applies both together; `conch admin permissions set use_camera --operators on --members on` does the same in one command; `--operators` is for owners). This is the rule stated above: a member's cell can't be on while the operators' is off, and a change that turns the operators' cell off while the members' is on is refused. Turning either cell off ends every affected camera at once. The camera is off for everyone but owners until you do this, and nothing about the camera changes for a server that never does. **What viewers see is not a permission:** anyone in the room receives the cameras in it, as they receive its voice.

Who changes them: an owner changes both columns. An operator holding `change_server_settings` changes the members' column only, and can only turn a cell on if it holds that permission itself. Give that permission only to someone you would trust with opening the server.

Beside the cells, two **switches per person** can only take something away: the voice switch (`use_voice`, `share_screen` and `use_camera`: there is no camera-only switch, so "voice yes, camera no" for one person has no answer short of turning the role's cell off) and the member-link switch (`make_member_links`, for members only; operators' links follow the operators' cell). They are in each person's **⋯** menu in **Members** (**Turn voice off**, **Stop member links**) and in `conch admin principal voice <id> on|off` and `conch admin principal invite-permission <id> on|off`. An owner is never held back by either: if a switch was ever stored on an owner, it no longer counts.

### Choosing and applying a preset

A preset sets the **members' column** and nothing else. It does not touch the operators' column, joining, default channels or anyone's switches. It is applied once; the server doesn't remember a "mode", it only reports which preset the column matches now.

| Members' cell | Personal server | Group server (the defaults) |
| --- | --- | --- |
| `create_public_channels` | off | on |
| `create_private_channels` | off | on |
| `make_member_links` | off | on |
| `see_member_directory` | off | on |
| `use_voice` | on | on |
| `share_screen` | on | on |
| `use_camera` | off | off |

Both presets leave the camera off for members, so applying either one turns it off for them if it was on (and ends the cameras then running). It leaves the operators' cell alone. A server that has turned the camera on for members therefore matches neither preset: neither card in **Roles and permissions** is marked as matching the members' column.

A new server is already on the group column. While nothing has been changed, **Settings → Server** shows a card, "How will this server be used?", with **Personal server**, **Group server** and **Decide later**. Choosing one shows what members would gain and lose, and **Apply Personal server** (or **Apply Group server**) does it. Later, **Settings → Roles and permissions** has the two preset cards (**Use Personal preset**, **Use Group preset**) at the top, each listing what it would turn on or off, with the matching one marked. Below them is the matrix, where **Save changes** applies cell edits and **Discard changes** drops them.

With the CLI:

```sh
conch admin permissions show                   # the table, the matching preset, warnings
conch admin permissions preset personal        # shows the changes, asks first (--yes skips the question)
conch admin permissions set make_member_links --members on
```

`set` takes `--members on|off` and `--operators on|off`; `--operators` is for owners. If someone else changed the permissions while you were looking, nothing is written and you are told to look again.

Warnings come back with `show` and with every change. They are never refusals:

- **`open_signup_on`**: members can't make member links, but open sign-up is on, so the server's address still lets anyone make an account. In the browser it is shown in **Server** and in **Roles and permissions**. On a personal server, turn open sign-up off.
- **`default_channel_exposes_members`**: members can't see the directory, but a default channel still shows its people to each other. This is the reason a default channel defeats a personal server: everyone who starts in it can see everyone else in it. The server raises it whenever members lack `see_member_directory` and at least one default channel exists. The browser shows it in **Settings → Server** and in **Roles and permissions**; the CLI prints it with `permissions show` and after every `permissions set` and `permissions preset`. It is also in the answer to marking a channel default, and `conch admin channel settings --default on <channel>` prints it then; the browser's **Make default channel** does not show it at that moment, so look in **Server**.

Applying a preset has live effects. Turning `use_voice` off removes everyone it now withholds from voice at once, turning `share_screen` off ends their shares, and turning `use_camera` off ends their cameras. Turning `make_member_links` off doesn't close the links members already made: they stop working while the maker lacks the permission, and work again when it comes back. Nobody's sign-in changes.

### A personal server

You hold the conversations; the people on the server shouldn't see each other. Do this once, in this order.

1. **Apply the personal preset** (above). Do it before anyone joins.
2. **Make sure no channel is a default channel.** A default channel is where every new person starts, and the people in it see each other. In the browser, **Settings → Channels** marks default channels; for one, open its **⋯** menu and choose **Stop being a default channel**. With the CLI, `conch admin join status` lists "default channels", and `conch admin channel settings --default off <channel>` removes one. A fresh server has none. With no default channel, `conch admin join status` and **Settings → Server → Joining** warn that a member link lands nobody anywhere: on a personal server that is what you want, step 5 puts people in. Also keep **open sign-up** off (**Settings → Server → Joining**; `conch admin join set --open-signup off`).
3. **Create one private channel for each conversation.** Browser: **Settings → Channels → New channel**, private. CLI: `conch admin channel create alice-chat` (you are its only member, and it is private). Do this first: the browser's **Add a person** button (next step) is offered only once you are in at least one channel.
4. **Make a member link for each person.** A member link names no channel: whoever opens it picks a name and a password, becomes a member and lands in the server's default channels, which on a personal server are none. As the owner you are never held back by `make_member_links`. In the browser, **Settings → Members → Add a person** opens the **Invite someone** panel; choose how long the link lasts and how many people may use it (one, for a personal server), then **Make link**. It shows the link once. With the CLI:

   ```sh
   conch admin invite create --uses 1
   ```

   It prints the link once. Send it to Alice. She opens it and lands in no channel: her list is empty until step 5.
5. **Add each person to their channel.** Browser: **Settings → Channels**, the channel's **⋯** menu, **Add person…**, then their name; or **Settings → Members**, the person's **⋯** menu, **Add to a channel…**. CLI: `conch admin member add alice-chat --name alice` (or `conch admin member add alice-chat <id>`). On a personal server **Add person…** is the first item in the menu. The browser and `--name` add the person without the right to decide the channel's approvals; adding by id from the CLI gives that right unless you add `--no-decide`.

   To bring Alice into another conversation later, add her to that channel the same way.

What a member sees now: themself and the people in the channels they are in. They can't create channels, make links, or list the directory. To check, sign in as a member and run `conch admin directory members`. It lists the member and whoever shares a channel with them (you, in a one-to-one channel). A second member who isn't in the channel isn't listed.

Three things to keep in mind.

- Two people in the same channel see each other, so keep one channel per conversation.
- The owner and every operator see everyone, in **Members**.
- **The preset does not turn off the channel directory.** There is no permission for it. A member's **Browse channels** (REST: `GET /v1/directory/channels`) still lists every public channel on the server, and any member may join one, after which they see its people. Members can't create channels under this preset, so this only matters if you or an operator make a public channel. On a personal server, keep every channel private.

### A group server

The defaults are the group server: members create public and private channels, make member links and see the directory, and use voice. Apply **Group server** if it was ever changed (`conch admin permissions preset group`).

1. **Make one or more public default channels.** New people start in them. Browser: **Channels → New channel** (public), then its **⋯** menu, **Make default channel**. CLI: `conch admin channel create lobby`, then `conch admin channel settings lobby --public --default on`. A default channel must be public, and a private channel can't be one.
2. **Decide how people get in.** With **member links** (the default) anyone allowed to make one can bring someone in; **Settings → Server → Joining** has **Default link expiry (hours, 0 for none)**, and `conch admin join set --link-expiry <duration|0>` sets it. With **open sign-up** ("anyone who asks at the server's address can make an account") nobody needs a link; turn it on only if you mean it. It needs a default channel. `conch admin join set --open-signup on`.
3. **Promote helpers** to operator (above). An operator manages people and channels but can't change server settings or read the audit log unless you give it those. If you want a helper to adjust what members may do, give that operator `change_server_settings` in **Roles and permissions** (`conch admin permissions set change_server_settings --operators on`).
4. **Members** make their own channels (each becomes its manager), join public channels from the channel directory, and bring in friends with member links.

### Member links and the invite brake

A member link is how a person joins. It names no one: whoever opens it picks a name and a password and becomes a full member, in the server's default channels. The browser's link always lands people there: the **Invite someone** panel says "A link lands the people who use it in the server's default channels." and offers no channel. A member can make one only while `make_member_links` is on for members and the member-link switch on them is on. An operator can make one while the operators' cell is on. From the CLI (and the API), a holder of `manage_channels` can name other channels with `--landing-channel`, repeated for each one, in place of the default channels; that is not offered in the browser.

```sh
conch admin invite create --expires 24h --uses 5 --landing-channel alice-chat
conch admin invite list [--state open|used|expired|closed] [--created-by <id>]
conch admin invite joiners <id>        # who came in through link <id>
conch admin invite close <id>
```

The browser has two views of the same links. **Settings → Server → Joining → Invites** lists them: "Link #N · made by <name>", its uses, how many joiners, when it expires or closed, the channels it lands in, **Show joiners of link N** (who came in) and **Close link N**. Someone without `manage_members` sees only the links they made. The **Invite someone** panel (the lobby for a member; **Settings → Members → Add a person** for an owner or operator; a channel's **⋯** menu has **Invite people**) lists your own links with **Joiners (N)** and **Close**. **Disable joiners**, which signs out and disables the people a link brought in (and closes the link), is in that panel and needs `manage_members`; the Settings list doesn't have it.

Three brakes:

- **Pause everything.** **Settings → Server → Joining → Pause all invites**, or `conch admin invite pause` (`resume`, `status`). While paused, no one can make, preview or use an invite, including links already sent. Restoring a backup pauses them on purpose.
- **One person.** **Stop member links** in their **⋯** menu, or `conch admin principal invite-permission <id> off`. It closes their open links. It doesn't bind operators.
- **Everyone.** Turn `make_member_links` off for members (the personal preset does).

Members who join through **open sign-up** hold the member-link switch on, so, while members hold `make_member_links`, they can make links straight away. They **keep it after open sign-up is switched off**. If that isn't what you want, close their links (`conch admin invite close <id>`), switch their link-making off (`conch admin principal invite-permission <id> off`), or remove the people a link brought in (`conch admin invite disable-joiners <id>`, which asks first; **Disable joiners** in the panel). `conch admin directory members` shows `may-invite on` and no inviter for open sign-up accounts.

### Channel privacy and default channels

A **private** channel is omitted from other members' channel directory. Its messages, files and voice need membership. Holders of `manage_channels` can still list and administer it, as [operator access](#what-an-operator-can-and-cant-see) explains. A **public** channel is listed in the channel directory for every member, who can join and leave it. A **default** channel is public, and every new person starts in it. Making a channel public or private keeps everyone who is already in it.

**Settings → Channels** (for a holder of `manage_channels`, which includes every owner) lists every channel with a lock for private, a default mark, how many people are in it and who manages it. **New channel** makes a public or private channel with no daily cap. Each row's **⋯** menu has **Add person…**, **Rename channel…**, **People and managers…** (remove a person, **Make manager** or **Stop managing**), **Make public** or **Make private**, and **Make default channel** or **Stop being a default channel**.

```sh
conch channels list --all                         # every channel, with member counts (manage_channels)
conch admin channel create <name>                 # private, you are its only member
conch admin channel settings <channel> --public|--private [--default on|off]
conch admin member add|remove <channel> <id>
conch admin member manage [--off] <channel> <id>  # make or stop being a channel manager
conch channels create [--private] <name>          # what a person with the create permission does
```

A channel manager who isn't an operator manages their own channels from the channel itself, not from here.

### Hiding members from each other

The design called this `hide_members`. Shipped servers use the members'
`see_member_directory` permission instead; the old setting is mapped to its
opposite on upgrade.

The switch is `see_member_directory` for members. With it off, a member sees three kinds of people: themself, the people in the channels they are in, and the people who joined through a member link they made. Everything else about anyone else (that they exist, their name) is not shown. Owners and operators always see everyone, whatever the cell says.

A member sees each person's id, name, role and join time and nothing else. Who invited whom is shown only to holders of `manage_members` (**Members** shows "invited by <name>" to them), so a member can't see who invited them, or who invited anyone else. Someone who holds a link's code sees the name of the person who made it when they open it, as before.

Browser: **Settings → Server** has the line "Members see: only people they share a channel with" (or "everyone"), which links to the cell in **Roles and permissions**. CLI: `conch admin permissions set see_member_directory --members off`, or apply the personal preset.

What it doesn't hide: the people in a channel you are both in (a default channel included), and the people who joined through a link the viewer **made**. The server records who made the link a person joined through when they join, and never clears it, so turning link-making off later does not end it. On a server where the personal preset was applied before anyone joined, there are none. On one that ran the defaults first, each member who made a link still sees the people it brought in, and that stays so. **Members** (or `conch admin principal list`) shows "invited by" to holders of `manage_members`, so you can find them. Hiding members is only as strong as your channels.

Everyone in a channel sees everyone else in it. A default channel, or a public
channel two people both join, shows them to each other. Hiding members cannot keep
apart private conversations whose people also share such a channel. It hides people
in Conch's answers; it does not make anyone anonymous or separate processes on the
server. A message's author stays named in its channel's history.

While members are hidden, use **no default channels** and **one private channel per
space** whose people should not see each other. Follow the [personal server steps](#a-personal-server).
Zero default channels is allowed: a member-link joiner starts in no channel until
added, or until they join a public channel. A default channel draws the
`default_channel_exposes_members` warning; it is not refused.

### What an operator can and can't see

An operator never reads a channel it isn't a member of: membership is the boundary for messages, and operators get no exemption. What operators can do beyond that is what you grant:

- **With `manage_channels`** (on for operators by default) an operator sees every channel's name, adds and removes members, and so can add itself to a private channel. With `act_as_members` (also on by default) it can sign in as any member who isn't an owner. Treat an operator with these as someone you trust with the content. The way to hold an operator back is to turn these permissions off for the operators' column, not to rely on the title.
- **Without `manage_channels`** an operator sees only the channels it is in, with a count of the rest: invites, hooks and the joining settings show "and N other channels" (`other_channels`, `other_hooks`, `other_open_channels`), and a request for a channel it isn't in answers as if it didn't exist. Three things remain. The first two show it a channel's name, the third only that channels exist:
  - **The audit export.** The trail names every member and every private channel. That is why `read_audit_log` is off for operators by default and needs a recent sign-in from anyone but an owner. Turning it on for operators shows them everything.
  - **A problem report's own text.** The server stores a report as written and only attaches a `redact` list of names at read time. The diagnostics it adds carry no names. The three free-text answers are the reporter's own words and may name a channel or a person, and every operator can read reports.
  - **The counts**, which say that channels exist but not which. This one gives no name.
- Whoever has the host can read the database. See [Trust and scope](manual.md#trust-and-scope).

### Taking `act_as_members` away

Turning `act_as_members` off for operators stops new credentials, sign-in links and hooks for someone else, and suspends the sign-in, reset and enrolment links they already made but nobody has used (they work again if you turn it back on). It **does not end** credentials and hooks an operator already issued to other people: those belong to their target and stay live.

The change tells you what it left. In the browser the list "Still working after this change" appears under the matrix, with **Sign out everywhere** and **Revoke** beside each item. On the CLI, `conch admin permissions set act_as_members --operators off` prints each one:

```
  credential 12 (principal 4, issued by 2): conch admin credential revoke 12
  hook 3 (principal 4, issued by 2): conch admin hook revoke 3
```

Revoke what you don't want. The list is only in the answer to that change; it isn't kept, so revoke from it before you leave the page or the terminal. It comes from the audit trail: a credential or hook issued before the trail recorded who issued it (before 2026-10-08) isn't on it, and neither are an owner's own, since owners keep `act_as_members`. The same gap exists when you **demote or disable an operator**: what they issued stays live until you revoke it. The audit trail names the issuer of every credential and hook (`credential_created`, `credential_rotated`, `hook_created`), so `conch audit export` finds them. Recording the issuer on the credential itself, and listing these on demotion and disable, is [#1024](https://github.com/njdaniel/conch/issues/1024), not built yet.

### Camera video and bandwidth

Cameras use the droplet's bandwidth and CPU, and **how much a droplet carries is not yet measured**. Nothing here is a capacity.

What there is is the browser's presets, which are the SDK's figures and not measurements ([manual, Camera](manual.md#camera)):

- A computer sends a top layer of at most 1.2 Mbps, with smaller layers of 450 kbps and 150 kbps; a phone sends at most 450 kbps, with one smaller layer of 150 kbps.
- For scale: in a one-to-one call each side sends at most about 1.8 Mbps across all its layers and receives one layer. In a call with 9 cameras each person receives 8 small layers, and LiveKit sends roughly 9 × 8 streams.
- LiveKit sends only the layers viewers ask for, so a 3 × 3 grid of small tiles receives the 180p or 360p layers, and a sender stops encoding a layer nobody receives. `conchd` limits no bitrate or resolution.
- The cap of 9 cameras per room is a constant in `conchd`, not a setting, and it stays what it is until the measurement says what a droplet carries.

To find out for your own droplet, watch **What to watch** (below) while people use cameras: the droplet's bandwidth graph, and `htop` and `docker stats livekit` for CPU. The method for measuring one-to-one and 9-camera calls, with and without a share, is the template [docs/reports/TEMPLATE-camera-bandwidth.md](reports/TEMPLATE-camera-bandwidth.md). On a load generator, `scripts/alpha-loadtest.sh --channel general --viewers 9 --publishers 9 --camera-publishers 9 --duration 5m -- --layout 3x3` simulates nine principals that each claim a camera before publishing it (add the server and credential options from its `--help`). Turn `use_camera` on for operators and members first, and back off afterwards; the script checks the member cell and never changes it. A 9-camera run using this command is not partial. The report still states how many cameras were simulated and real, and no number is a capacity claim.

## A second instance

Every further server on the droplet (plan §3) is one command on your workstation, `ops/conch-server` in a checkout of this repository, with `beta` as the name:

```sh
ops/conch-server --env production new beta                 # a normal, long-lived server
ops/conch-server --env staging new demo --temporary     # a short-lived one (Temporary servers, below)
```

### Workstation settings and credential custody

Run deployments on Nick’s workstation or under his recorded authorization. The client needs OpenSSH, doctl, curl and the repository’s release tags (`git fetch --tags`). Its production settings are in `~/.config/conch/server-production.env`. Use a mode-0700 configuration directory, a mode-0600 settings file and an absolute path to a private key with mode 0400 or 0600.

```sh
CONCH_SERVER_ENV=production
CONCH_SERVER_HOST=root@203.0.113.7
CONCH_SERVER_DOMAIN=example.test
CONCH_SERVER_SSH_KEY=/home/your-name/.ssh/conch-production
CONCH_SERVER_DOCTL_CONTEXT=conch-production
# Optional first operator name
CONCH_SERVER_OPERATOR=your-name
```

Use `server-staging.env` with `CONCH_SERVER_ENV=staging`, a different droplet, private key and doctl context, and a zone with a `staging` DNS label, for example `staging.example.test`. Production’s zone cannot contain that label. Use separate scoped DigitalOcean tokens when running `doctl auth init --context conch-production` and `doctl auth init --context conch-staging`. The settings accept literal values and whole-line comments. Set `CONCH_SERVER_CONFIG_DIR` to use a different private directory with the same filenames. The former `CONCH_SERVER_CONFIG` file override is retired.

**Migrate from `server.env`.** On the workstation, set the configuration directory to mode 0700. Rename `server.env` to `server-production.env`, set mode 0600, and add `CONCH_SERVER_ENV=production`. Replace a relative or tilde key path with the full absolute path and use a named production doctl context. From a trusted droplet console, verify the host key and record it in `known_hosts-production`. A pin line has the configured host without the SSH login, followed by the key type and public key from the console’s `/etc/ssh/ssh_host_ed25519_key.pub`. For staging, create `known_hosts-staging` from that droplet’s own verified host key. Make each pin file mode 0600. Run [the marker initialization command](#identify-the-droplet) on each existing droplet and verify from the workstation with `ops/conch-server --env production list`. A droplet still running a tag from before the environment split (v0.1.0-alpha.27 or older) needs updated scripts for `--verified-sha256`. Follow [the per-instance pointer migration](#convert-an-existing-droplet-to-per-instance-pointers) before upgrading. If using the nightly backup pull, [migrate its destination](#off-site-option-b-pull-to-a-workstation) and restart its timer after a successful production pull.

When both settings files exist, the workstation checks both for distinct hosts, DNS zones, doctl contexts and SSH key fingerprints. If staging has been torn down, you can remove its workstation settings. The production domain rule, host pin and droplet marker still apply. SSH ignores workstation SSH configuration and agent identities, and doctl receives no `DIGITALOCEAN_*` environment variables.

Before enabling staging and production deployments:

- Install each deployment public key only on its environment’s droplet in `authorized_keys`. Keep the dedicated read-only production pull key under the `conch-pull` account. Give each environment its own Spaces bucket and limited key as in [Backups](#8-backups). The local `--env` checks guard against mistakes on a shared workstation account. The droplet and provider enforce credential authority.
- DigitalOcean scopes such as `domain:update` cover a resource type and action. A second doctl context within the same team does not confine its token to the staging zone. Before enabling both deploy paths, delegate `staging.<domain>` to a separate DigitalOcean team or record Nick’s acceptance of shared DNS authority. [DigitalOcean API token scopes](https://docs.digitalocean.com/reference/api/scopes/)
- Keep SSH keys, doctl tokens and Spaces deploy credentials out of GitHub Actions secrets and runner accounts. Run `make ci-no-droplet-creds`. Compare `gh secret list --app actions` and `gh secret list --env release` with the allowlist in `scripts/ci-no-droplet-creds.sh`. Only the three Android signing secrets belong in the release environment. Check organization-level Actions secrets visible to the repository where applicable, and review the unreferenced repository secret with Nick for removal. [GitHub CLI secret listing](https://cli.github.com/manual/gh_secret_list)
- Compare the registered Actions runners in the repository and organization settings with the same credential policy. The repository list is also available via `gh api --paginate 'repos/{owner}/{repo}/actions/runners'`. With `HEAVY_RUNNER=local`, some same-repository PR jobs can use self-hosted runners. Check which OS accounts own those runners and any other project’s runner on the deploy workstation. Move them to an account without deployment credentials or record Nick’s decision about that runner custody before enabling local runners.
- The independent `security-reviewer` assessment for [#2513](https://github.com/njdaniel/conch/issues/2513) returned **Plan needs changes** on 2026-12-05. It found no droplet credential references in the workflows and required the environment checks and credential custody above. Record the independent implementation review pass before merging.

`conch-server --env production new <name> [--release <tag>] [--candidate-sha256 <sha256>]` does this, in order:

1. **The release and scripts.** After verifying the droplet marker, the workstation checks every production-class instance's pointer. If they all name the same release, `new` defaults to that release and syncs the shared scripts from its tag. On a mixed-version host, `new` requires `--release <tag>` and lists installed releases if you omit it. It uses the host's existing shared scripts unless you give `--scripts-ref <reviewed-ref>`. The seed release must already exist in `/opt/conch/releases/`. Use the attestation-verified upgrade path to install another release after creation. `conch-server --env production sync [--scripts-ref <reviewed-ref>]` installs the scripts (0755) and the migration unit and its SHA-256 (0644) into `/opt/conch/bin` as root. It compares SHA-256 before copying. Supply an existing release tag or the SHA of a commit on the freshly fetched `origin/main` when the inferred tag predates per-instance pointers.
2. **DNS.** It reads the droplet's public IPv4 and IPv6 from DigitalOcean's metadata service and creates the `A` and `AAAA` records for `beta.your.domain` (TTL 300) with `doctl`. A record that already points at the droplet is kept, and one that points anywhere else stops it before anything is made. Then it waits, up to 15 minutes, until Cloudflare's and Google's resolvers (over HTTPS) both return them; [DNS](#1-dns) explains why a name is not looked up before its record exists.
3. **`add-instance.sh`** on the droplet, over `ssh -t`, so its question and the setup link reach your terminal only. It checks everything first and changes nothing until every check passes:
   - the name: lower-case letters, digits and `-`, starting with a letter, not ending in `-`, at most 26 characters (so `conch-<name>` is a valid user name and `<name>-` a valid room prefix), and none of the names the droplet's shared parts use: `livekit`, `turn`, `backup`, `drill`, `www`, `removed`, `staging`;
   - that nothing of that name exists: no `conch-<name>` user, env file, data or backup directory, release pointer directory, rollback record, LiveKit key or Caddy block;
   - a free port: the first from 8081 that no env file names and nothing listens on (`--port` chooses one);
   - that the name resolves to the droplet's addresses, and only to them. If not, it prints the records to create.

   Then it makes, each step undone if a later one fails: the `conch-<name>` user and `/var/lib/conch/<name>` (0700); `/opt/conch/instances/<name>/current` pointing to the selected release; `/etc/conch/<name>.env` (0600, root), with every setting of step 5, `CONCHD_TRUSTED_PROXIES` and a fresh `CONCHD_TOTP_KEY` included; a new LiveKit key pair (`<name>-<8 hex>: <secret>`, as in step 4), appended to `/etc/conch/livekit-keys`; the systemd-tmpfiles rule for [removed servers](#removing-a-server); and a Caddy block for `beta.your.domain` between `# conch-instance beta begin` and `# conch-instance beta end` lines, checked with `caddy validate` before it replaces the Caddyfile, then `systemctl reload caddy`. Then it restarts LiveKit, makes the first operator, starts `conchd@beta` and `conch-backup@beta.timer`, and waits for `/healthz` to answer `ok` on loopback and then through Caddy. If a step fails, it undoes what this run made, newest first, and says what it undid, and `conch-server` deletes the DNS records it made. The undo first stops `conchd@beta` and its backup timer and unit, and deletes nothing while anything of `conch-beta` may still run: if that cannot be shown, or an undo step itself fails, it names what is left and exits 5, and the records are kept. Once `conchd` answers on loopback the server is kept: if only the check through Caddy fails (a certificate not issued yet, say), or the run is interrupted then, the server is left running, nothing is undone, the records are kept, and both commands exit 4. An interrupted run, or a lost connection, also keeps the records, since what the droplet holds is then not known. `add-instance.sh` needs a terminal for its output, since the setup link is printed there (`ssh -t` gives it one).
4. It prints the server's address.

**No secret leaves the droplet.** The LiveKit secret and the TOTP key are made on the droplet from `/dev/urandom` and written into the env file (and the secret into LiveKit's key file) only: never printed, logged or put on a command line. Keep a copy of `CONCHD_TOTP_KEY` as step 5 says, if the server is one you will keep.

**Restarting LiveKit drops every server's voice calls** for a few seconds, since LiveKit reads its keys only at start. `add-instance.sh` names the servers whose calls drop and asks first. `--yes` answers for it, and with no terminal and no `--yes` it refuses.

**The release and first operator.** `add-instance.sh` points `/opt/conch/instances/beta/current` at the selected installed release. It uses that instance pointer for `conchd operator bootstrap --link` (step 6) and the unit uses it to serve. The script runs bootstrap as `conch-beta` and prints a **setup link** once, on your terminal. Open it in a browser within ten minutes, press the button, and choose a password. The operator is named by `--operator`, else `CONCH_SERVER_OPERATOR`, else `operator`. Make a script credential in the browser afterwards if you want `conch admin` from your workstation.

**The authenticator.** A normal server asks every operator for an authenticator code (`CONCHD_OPERATOR_TOTP` unset, which is `required`; step 5). `conch-server --env production new beta --operator-totp optional` makes one whose operators may sign in with a password alone, as alpha's do, without the temporary banner and with off-site backups still required ([ADR-012](adr/ADR-012-optional-operator-totp.md)). A temporary server is `optional` already, and `--temporary --operator-totp required` is refused, since `conchd` would not start it.

**Then, for a normal server,** set up its off-site backup and do the restore drill before anyone joins (steps 8 and 9). Its timer is enabled already, and fails loudly until there is an off-site copy.

The other commands:

- `conch-server --env production list`: every server's name, port, mode, operator setting, whether `conchd@<name>` is active, and what its `/healthz` answers.
- `conch-server --env production upgrade <tag> [<name>...] [--scripts-ref <reviewed-ref>]` verifies the release attestation on the workstation and upgrades the named instances. Omit names to upgrade every instance (step 11).
- `conch-server --env production rm <name>`: [Removing a server](#removing-a-server).

On the droplet, as root, once the records resolve, the same is:

```sh
/opt/conch/bin/add-instance.sh beta your.domain [--port N] [--temporary] [--operator-totp optional|required] [--operator <name>] [--yes] [--dry-run]
/opt/conch/bin/list-instances.sh
```

`--dry-run` runs every check, prints what it would do, and changes nothing.

## Removing a server

```sh
ops/conch-server --env staging rm demo                    # a temporary server
ops/conch-server --env production rm beta --force-normal     # a normal one, and everything its people keep there
```

It runs `remove-instance.sh` on the droplet over `ssh -t`, then deletes the server's `A` and `AAAA` records that point at the droplet (one that points elsewhere is left, and named). `remove-instance.sh <name> [--force-normal] [--no-backup] [--purge-backups]` follows [ADR-011](adr/ADR-011-temporary-servers.md) item 2.4:

- `conch-server --env production rm` refuses a name the droplet does not list, unless `--force-normal` is given (a half-removed server may have lost its env file), and `remove-instance.sh` refuses a name of which nothing is on the droplet, with exit 2, so a typo never deletes the DNS records of that name.
- Before anything changes, it checks the name against the rule above and refuses a data directory, env file, backup directory or rollback record that is a symlink. It reads the mode from the env file only: it is a temporary server only if every line that names `CONCHD_MODE` is exactly `CONCHD_MODE=temporary`. Any other form systemd might read, such as an indented line, spaces around `=` or quotes, and a missing or unreadable file, make it a normal one. A normal server is refused without `--force-normal`. It works out the Caddyfile and LiveKit's key file without the server and checks the Caddyfile with `caddy validate`.
- It lists what it will delete and asks you to **type the name** back, every time. There is no `--yes`, and with no terminal it refuses.
- It stops and disables `conchd@<name>` and its backup timer, and checks that nothing of that server still runs, before it deletes anything.
- It takes a final local archive (`conch-backup.sh <name> --local-only`) unless `--no-backup`. If that fails, it stops there, with the server stopped and nothing deleted.
- It removes the server's Caddy block and reloads Caddy, then its LiveKit key and restarts LiveKit (the other servers' calls drop for a few seconds). Either file is put back, and reloaded or restarted again, if that fails, so no other server is taken down.
- It deletes the env file, the data directory (and any `<data>.rolled-back-*` beside it), the instance’s release pointer, the rollback record and the user `conch-<name>`. The shared releases and other instances’ pointers, as well as the `conch-backup` and `conch-drill` users, stay in place.
- It moves `/var/backups/conch/<name>`, holding the final archive and the pre-upgrade ones, to `/var/backups/conch/removed/<name>-<time>/`, as `conch-backup`. There the rule `add-instance.sh` installed, `/etc/tmpfiles.d/conch-removed.conf`, has systemd-tmpfiles delete it after 14 days. `--purge-backups` deletes it at once. Until then it can be restored as in [Restoring for real](#10-restoring-for-real), with the server's `CONCHD_TOTP_KEY` if you kept one.
- Last, it prints the DNS records to delete (`conch-server --env production rm` deletes them).

**alpha, and any server set up by hand,** has a Caddy block without the `# conch-instance <name> begin` and `end` lines. `remove-instance.sh` does not guess where such a block ends. If any line that is not a comment still names `<name>.` after the marked block is taken out, it refuses before changing anything and says so. Remove that block by hand (or put the two marker lines around it), run `caddy validate` and `systemctl reload caddy`, and run the removal again.

## Temporary servers

For a short-lived server holding nothing anyone needs to keep, `conch-server --env production new <name> --temporary` ([A second instance](#a-second-instance)) makes one: its env file says `CONCHD_MODE=temporary`, and it gets no backup timer ([ADR-011](adr/ADR-011-temporary-servers.md), items 2 and 4). To make an existing server temporary, set `CONCHD_MODE=temporary` in its env file, restart `conchd@<name>`, and disable `conch-backup@<name>.timer`. Operators without an enrolled authenticator may sign in with a password alone; those who enrolled still need a code. The sign-in page and lobby show "Temporary server: no backups, and it may be removed. Don't keep anything here you need." If run, backups make a local archive only, even with an off-site destination configured; pre-upgrade backups are unchanged. No restore drill is needed before testers join. `conch-server --env production rm <name>` removes it ([Removing a server](#removing-a-server)). Guest policy, invites, channel isolation, approvals, rate limits, password rules, script credentials and auditing keep their usual rules; members sign in as usual. There are no guests for now.

For password-only operators on a normal server, use `CONCHD_OPERATOR_TOTP=optional` instead ([ADR-012](adr/ADR-012-optional-operator-totp.md)). It adds no temporary banner and **keeps off-site backups required**.

To switch back, set `CONCHD_MODE=normal` and restart; configure off-site backups and complete the restore drill (steps 8 and 9), then enable the backup timer. Under [ADR-012 item 4](adr/ADR-012-optional-operator-totp.md#decision), revocation happens only when password-only operator sign-in stops being allowed: normal mode with `CONCHD_OPERATOR_TOTP=required` (or unset). At that start, every operator browser session is revoked, all recent-authentication proofs are cleared, and every pending login and unfinished setup credential is spent. Operators without authenticators must finish setup with a host-issued token. Switching to normal with `optional` keeps sessions and proofs. Script credentials survive either switch.

## Same-host staging

Run staging at `staging.gankbears.com` on the production droplet after Nick
approves the infrastructure change. The droplet keeps its `production` marker.
Staging has its own database, credentials, service and release pointer. It uses
the shared LiveKit with its own key. Schedule creation and removal for a quiet
time because applying the LiveKit key change briefly interrupts voice calls.

In `server-staging.env`, set `CONCH_SERVER_TOPOLOGY=same-host`, use the same SSH
host as production, and set `CONCH_SERVER_DOMAIN=staging.gankbears.com`. Use a
distinct, pinned staging SSH key and a staging doctl context with domain-only
scopes for reading, creating and deleting DNS records. This context has write
access to the production zone. Record Nick's acceptance of shared DNS
authority before enabling it, as required under
[credential custody](#workstation-settings-and-credential-custody).
Sync the reviewed deployment scripts using
`conch-server --env production sync --scripts-ref <reviewed-ref>` before enabling
the staging key. While production runs an older release, pass that reviewed ref
to production operations that sync the shared scripts. Restrict the staging
key's `authorized_keys` entry to
`restrict,pty,command="/opt/conch/bin/staging-dispatch.sh"` so it can show setup
and removal prompts on a terminal. Keep both environments' credentials on the
deployment workstation.

```sh
conch-server --env staging new staging --release <installed-tag>
conch-server --env staging upgrade <candidate-tag> staging
conch-server --env staging smoke staging
conch-server --env staging stop staging
conch-server --env staging start staging
conch-server --env staging rollback staging
conch-server --env staging rm staging
```

Use synthetic accounts and data for the smoke and migration rehearsal. Use the
reviewed smoke and rehearsal records from [promotion evidence](#promotion-evidence)
to approve the candidate before promoting it. Creation and start report CPU
count, load, available memory and production RSS. Staging is capped at 512 MiB
of memory, zero swap, 512 tasks and half a CPU, with CPU weight 50. Stop it
while idle. Rollback backups stay on the droplet. Removal deletes the staging
instance and its matching A and AAAA records, and revokes its LiveKit key. If a
failed creation left staging files without `staging.env`, run the same `rm staging`
command. It stops if a Caddy block, LiveKit key or other remnant needs manual
verification. Staging confirmations expire after five minutes.

To use a release installed by staging for a new production instance, run
`conch-server --env production evidence-check <tag>`, obtain approval for the
checksums digest and pass it to `new --release <tag> --candidate-sha256 <digest>`.

The [Staging runbook below](#staging) describes the future separate-droplet mode,
which remains the default when the topology setting is omitted.

## Staging

Bring up one droplet to smoke-test a published alpha, then tear it down. Get Nick's authorization before starting the billable walkthrough and record it. Use a dedicated staging DNS zone. If both doctl contexts use the same DigitalOcean team, record Nick's acceptance of shared DNS authority as described in [workstation settings](#workstation-settings-and-credential-custody). Use synthetic accounts, messages, files and screen content. Never copy a production archive to staging. Keep production archives on the [approved drill path](#9-the-restore-drill-before-testers-join), including any separate migration rehearsal under [§11](#promotion-evidence).

Run the cloud and release commands on the deployment workstation. Keep droplet SSH keys, doctl tokens and Space keys out of CI and runner accounts. LiveKit is needed for this smoke test's voice and share checks. The `conchd` core still runs without an external process.

### Staging prerequisites and bootstrap

- On the workstation, use `conch`, [doctl 2.0.0 or later](https://github.com/digitalocean/doctl/releases/tag/v2.0.0) for `spaces keys create --show`, AWS CLI v2, OpenSSH, Git, GitHub CLI, curl, jq, OpenSSL, rclone and GNU coreutils.
- On the desktop, use an amd64 Ubuntu 24.04-class Linux system with AppArmor 4 and a working Wayland ScreenCast portal. See [Desktop requirements](desktop/linux.md#before-you-start).

On the workstation, use already authenticated, run-specific scoped API tokens. The ordinary doctl config holds `conch-staging` for Compute and `conch-production` for production reads. A separate mode-0600 doctl config at `$config_dir/doctl-staging-spaces.yaml` holds its own `conch-staging` context for the dedicated Spaces team, even when Compute is shared. Load these contexts from the workstation credential store before starting. Each needs `account:read` and the scopes for its calls. Keep the same contexts until teardown finishes.

Start a dedicated Bash session from the repository root. Choose `provision`, `teardown-fresh` or `teardown-resume` at the prompt. Both teardown modes load the same record and go directly to [Tear down staging](#tear-down-staging). Keep shell tracing off and run one session at a time. On any provisioning or verification failure, including a draft or missing release, leave the failed session and start teardown with this bootstrap. Keep the private work directory and create receipts.

```bash
set +ax
set -euo pipefail
umask 077
shopt -s inherit_errexit
for var in "${!DIGITALOCEAN_@}"; do unset "$var"; done
die() { printf '%s\n' "$1" >&2; exit 1; }
source ops/deploy/workstation-env.bash

doctl_version=$(doctl version)
[[ ${doctl_version%%$'\n'*} =~ ^doctl\ version\ v?([1-9][0-9]*)\.[0-9]+\.[0-9]+(-release)?$ &&
   ${BASH_REMATCH[1]} -ge 2 ]] || die 'Install a released doctl version 2.0.0 or later'

read -r -p 'Mode (provision, teardown-fresh, or teardown-resume): ' mode
check_config_dir
record=$config_dir/staging-provision.json
spaces_config=$config_dir/doctl-staging-spaces.yaml
stages='["snapshot","droplet","firewall","dns","space","keys","install","credentials","smoke"]'
private_file() {
  check_config_file "$1"
  [[ $(stat -c %a -- "$1") == 600 ]] || die "$1 must be mode 0600"
}
case "$mode" in
  provision)
    [[ ! -e $record && ! -L $record ]] || die "An earlier provision record is at $record"
    work=$(mktemp -d "$config_dir/staging-work.XXXXXXXX")
    ;;
  teardown-fresh|teardown-resume)
    private_file "$record"
    work=$(jq -er '.work | strings' "$record")
    [[ ${work%/*} == "$config_dir" && ${work##*/} =~ ^staging-work\.[[:alnum:]]{8}$ ]]
    [[ -d $work && ! -L $work && $(stat -c '%u:%a' -- "$work") == "$(id -u):700" ]]
    jq -e --argjson stages "$stages" '
      (.stages | type == "array") and .stages == $stages[:(.stages | length)]
    ' "$record" >/dev/null
    ;;
  *) die 'Choose a mode explicitly' ;;
esac

record_update() {
  local next
  private_file "$record"
  next=$(mktemp "$config_dir/.staging-provision.XXXXXXXX")
  jq -e "$@" "$record" >"$next"
  mv -fT -- "$next" "$record"
}
has_stage() { jq -e --arg stage "$1" '.stages | index($stage) != null' "$record" >/dev/null; }
complete_stage() {
  record_update --arg stage "$1" --argjson order "$stages" '
    select($order[.stages | length] == $stage) | .stages += [$stage]
  '
}
recorded() { jq -e "$1 != null" "$record" >/dev/null; }

record_receipt() {
  local field=$1 file=$2 filter=$3 identity
  shift 3
  if recorded "$field" || [[ ! -s $file ]]; then return 0; fi
  private_file "$file"
  identity=$(jq -ce "$@" "select(type == \"array\" and length == 1) | .[0] | $filter" "$file")
  record_update --argjson identity "$identity" "$field = \$identity"
}
record_compute_receipts() {
  local name ipv4 ssh_key=$work/droplet-key
  local run_name
  run_name=$(jq -er '.run_name | select(test("^conch-staging-[a-f0-9]{12}$"))' "$record")
  record_receipt .ssh_key "$work/created-ssh-key.json" '
    select(.name == $name and (.id | type == "number" and . > 0) and .fingerprint == $fp) |
    {id, name, fingerprint, path: $path}
  ' --arg name "$run_name" --arg path "$ssh_key" --arg fp "$(
    if [[ -s $work/created-ssh-key.json ]]; then
      ssh-keygen -E md5 -lf "$ssh_key.pub" | awk '{sub(/^MD5:/, "", $2); print $2}'
    fi
  )"
  record_receipt .droplet "$work/created-droplet.json" '
    select(.name == $name and (.id | type == "number" and . > 0) and
           (.tags | type == "array" and index("conch-staging") != null)) |
    [.networks.v4[] | select(.type == "public") | .ip_address] as $ips |
    select(($ips | length) == 1 and ($ips[0] | test("^[0-9]+(\\.[0-9]+){3}$"))) |
    {id, name, ipv4: $ips[0]}
  ' --arg name "$run_name"
  record_receipt .firewall "$work/created-firewall.json" '
    select(.name == $name and (.id | test("^[0-9a-f-]{36}$")) and
           .droplet_ids == [$id] and ((.tags // []) == [])) | {id, name}
  ' --arg name "$run_name" --argjson id "$(jq -c '.droplet.id' "$record")"
  ipv4=$(jq -r '.droplet.ipv4 // ""' "$record")
  for name in alpha livekit turn; do
    record_receipt ".dns.$name" "$work/created-dns-$name.json" '
      select(.name == $name and .type == "A" and .data == $ip) |
      .id | select(type == "number" and . > 0 and floor == .)
    ' --arg name "$name" --arg ip "$ipv4"
  done
}

do_staging() { doctl --context conch-staging "$@"; }
do_production() { doctl --context conch-production "$@"; }
do_spaces() { doctl --config "$spaces_config" --context conch-staging "$@"; }
team_uuid() {
  "$1" account get -o json |
    jq -er 'select(type == "array" and length == 1) | .[0].team.uuid |
      select(type == "string" and test("^[A-Za-z0-9-]+$"))'
}
check_team() {
  local live expected
  live=$(team_uuid "$1") || return 1
  expected=$(jq -er ".teams.$2 | strings | select(length > 0)" "$record") || return 1
  [[ $live == "$expected" ]]
}
production_settings() {
  local -A production=()
  read_server_env production production
  [[ ${production[CONCH_SERVER_DOCTL_CONTEXT]} == conch-production ]]
  production_zone=${production[CONCH_SERVER_DOMAIN]}
  production_host=${production[CONCH_SERVER_HOST]}
  production_key=${production[CONCH_SERVER_SSH_KEY]}
  production_fingerprint=${production[key_fingerprint]}
}
check_zones() {
  local -A staging=()
  production_settings
  read_server_env staging staging
  staging_zone=${staging[CONCH_SERVER_DOMAIN]}
  [[ ${staging[CONCH_SERVER_DOCTL_CONTEXT]} == conch-staging ]]
  [[ ${staging[CONCH_SERVER_HOST]} == "root@$(jq -er '.droplet.ipv4' "$record")" ]]
  [[ ${staging[CONCH_SERVER_SSH_KEY]} == "$(jq -er '.ssh_key.path' "$record")" ]]
  [[ ${staging[CONCH_SERVER_HOST]##*@} != "${production_host##*@}" ]]
  [[ ${staging[key_fingerprint]} != "$production_fingerprint" ]]
  if recorded '.zone'; then
    [[ $staging_zone == "$(jq -er '.zone' "$record")" ]]
  fi
  [[ $production_zone == "$(jq -er '.production_zone' "$record")" ]]
}
staging_ssh() {
  local ip key
  local -a ssh_options
  check_zones
  ip=$(jq -er '.droplet.ipv4' "$record")
  key=$(jq -er '.ssh_key.path' "$record")
  set_ssh_options staging "$ip"
  ssh "${ssh_options[@]}" -i "$key" "$1" "root@$ip" "$2"
}
staging_shell() {
  staging_ssh -t \
    "bash -euo pipefail -c '[[ \$(cat /etc/conch/environment) == staging ]] || exit 1; exec bash -euo pipefail'"
}
production_space() {
  local -a ssh_options
  set_ssh_options production "$production_host"
  ssh "${ssh_options[@]}" -i "$production_key" -T "$production_host" 'bash -euo pipefail -s' <<'REMOTE'
[[ $(cat /etc/conch/environment) == production ]]
awk '
  /^\[/ { section = $0 }
  section == "[spaces]" && /^endpoint = / { print "https://" $3 }
  section == "[conch-crypt]" && /^remote = spaces:/ {
    sub(/^remote = spaces:/, ""); split($0, path, "/"); print path[1]
  }
' /etc/conch/rclone.conf
REMOTE
}
snapshot_production() {
  local inventory=$1
  mkdir -- "$inventory"
  do_production compute domain records list "$production_zone" -o json |
    jq -eS 'select(type == "array") | sort_by(.id)' >"$inventory/dns.json"
  do_production compute droplet list -o json |
    jq -eS 'select(type == "array") | sort_by(.id)' >"$inventory/droplets.json"
}
seal_snapshot() (
  cd "$1"
  sha256sum dns.json droplets.json > SHA256SUMS
  chmod 0400 dns.json droplets.json SHA256SUMS
)
check_snapshot() (
  [[ -d $1 && ! -L $1 ]]
  cd "$1"
  for file in dns.json droplets.json SHA256SUMS; do check_config_file "$file"; done
  sha256sum --check --strict SHA256SUMS
)

# The exact HTTP lookup also distinguishes a structured 404 from a CLI failure.
lookup_do() {
  local cli=$1 path=$2 filter=$3 token reply status body
  shift 3
  token=$("$cli" auth token) || die 'Could not load the named doctl context token'
  [[ $token =~ ^[A-Za-z0-9_]+$ ]] || die 'Missing named doctl context token'
  reply=$(printf 'Authorization: Bearer %s\n' "$token" |
    curl -q -sS --header @- --write-out $'\n%{http_code}' "https://api.digitalocean.com/v2$path") ||
    die "Could not look up $path"
  status=${reply##*$'\n'}
  body=${reply%$'\n'*}
  case "$status" in
    200) jq -ce --slurpfile provision "$record" "$@" "$filter" <<<"$body" ;;
    404) jq -e '.id == "not_found"' <<<"$body" >/dev/null && printf 'gone\n' ;;
    *) die "Lookup for $path failed with HTTP $status" ;;
  esac
}
check_api_team() {
  check_team "$1" "$2" || return 1
  [[ $(lookup_do "$1" /account '.account.team.uuid' | jq -er 'strings') == \
     "$(jq -er ".teams.$2" "$record")" ]]
}

load_space() {
  staging_bucket=$(jq -er '
    select(.production_space.bucket | strings | length > 0) |
    select(.space.bucket == .run_name and .space.bucket != .production_space.bucket) |
    .space.bucket | select(test("^conch-staging-[a-f0-9]{12}$"))
  ' "$record") || return 1
  ep=$(jq -er '.space.endpoint | select(test("^https://[a-z0-9-]+\\.digitaloceanspaces\\.com$"))' "$record")
}
spaces_key_receipt() {
  local role=$1 file=$work/spaces-$1.json
  private_file "$file" || return 1
  jq -ce --arg name "$staging_bucket-$role" '
    select(type == "array" and length == 1) | .[0] |
    select(.name == $name and (.access_key | test("^[A-Za-z0-9]+$")) and
           (.secret_key | test("^[A-Za-z0-9+/=_-]+$"))) | {name, access_key}
  ' "$file"
}
record_spaces_key() {
  local role=$1 identity
  identity=$(spaces_key_receipt "$role")
  record_update --arg role "$role" --argjson key "$identity" '
    select(.spaces_keys[$role] == null) | .spaces_keys[$role] = $key
  '
}
create_spaces_key() {
  local role=$1 grant=$2
  check_team do_spaces spaces
  (set -o noclobber
   do_spaces spaces keys create "$staging_bucket-$role" --grants "$grant" --show -o json \
     >"$work/spaces-$role.json")
  record_spaces_key "$role"
}
lookup_spaces_key() {
  local role=$1 expected id reply
  expected=$(jq -ce --arg role "$role" '.spaces_keys[$role] | objects' "$record") || return 1
  [[ $(spaces_key_receipt "$role") == "$expected" ]] || die "Credential file mismatch for $role"
  id=$(jq -er '.access_key' <<<"$expected") || return 1
  check_team do_spaces spaces || die 'Spaces team mismatch'
  if reply=$(do_spaces spaces keys get "$id" -o json); then
    jq -ce --argjson key "$expected" '
      select(type == "array" and length == 1) | .[0] |
      select({name, access_key} == $key) | (.grants // [])
    ' <<<"$reply"
  else
    check_api_team do_spaces spaces || die 'Spaces API team mismatch'
    [[ $(lookup_do do_spaces "/spaces/keys/$id" '.key') == gone ]] ||
      die "Could not verify Spaces key $role as gone"
    printf 'gone\n'
  fi
}
load_spaces_key() {
  local role=$1 grants
  grants=$(lookup_spaces_key "$role") || return 1
  case "$role" in
    backup)
      jq -e --arg bucket "$staging_bucket" '. == [{bucket: $bucket, permission: "readwrite"}]' \
        <<<"$grants" >/dev/null ;;
    setup|probe)
      jq -e 'length == 1 and .[0].permission == "fullaccess" and (.[0].bucket // "") == ""' \
        <<<"$grants" >/dev/null ;;
    *) die 'Unknown Spaces key role' ;;
  esac || return 1
  spaces_access=$(jq -er --arg role "$role" '.spaces_keys[$role].access_key' "$record") || return 1
  spaces_secret=$(jq -er '.[0].secret_key' "$work/spaces-$role.json")
}
aws_staging() (
  local role=$1 operation=$2 ep staging_bucket spaces_access spaces_secret
  local -a target=()
  shift 2
  load_space && load_spaces_key "$role" || die "Could not verify the staging bucket and $role key"
  if [[ $operation != list-buckets ]]; then target=(--bucket "$staging_bucket"); fi
  for var in "${!AWS_@}"; do unset "$var"; done
  export AWS_ACCESS_KEY_ID="$spaces_access" AWS_SECRET_ACCESS_KEY="$spaces_secret"
  export AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null
  aws --region us-east-1 --endpoint-url "$ep" --output json --no-cli-pager \
    s3api "$operation" "${target[@]}" "$@"
)
revoke_spaces_key() {
  local role=$1 state id
  state=$(lookup_spaces_key "$role") || die "Identity check failed for $role"
  if [[ $state != gone ]]; then
    id=$(jq -er --arg role "$role" '.spaces_keys[$role].access_key' "$record")
    do_spaces spaces keys delete "$id"
    [[ $(lookup_spaces_key "$role") == gone ]]
  elif [[ $mode != teardown-resume ]]; then
    jq -e --arg role "$role" '.spaces_revoked[$role] == true' "$record" >/dev/null
  fi
  record_update --arg role "$role" '.spaces_revoked[$role] = true'
}
staging_conch() {
  local zone
  zone=$(jq -er '.zone' "$record")
  env -u CONCH_TOKEN CONCH_CONFIG_DIR="$work/staging-conch" \
    CONCH_SERVER="https://alpha.$zone" conch "$@"
}
```

### Provision the droplet and DNS

1. Capture the production baseline before creating resources. This walkthrough uses the production §8 rclone layout with `[spaces]` and `[conch-crypt]` in `/etc/conch/rclone.conf`. The pinned production SSH check reads only the bucket name and regional endpoint. Confirm that pair in the production control panel. Inspect the region and image listings before creating the IPv4-only droplet.

   ```bash
   [[ $mode == provision ]]
   private_file "$spaces_config"
   compute_team=$(team_uuid do_staging)
   production_team=$(team_uuid do_production)
   spaces_team=$(team_uuid do_spaces)
   [[ $spaces_team != "$production_team" && $spaces_team != "$compute_team" ]]
   team_layout=separate
   if [[ $compute_team == "$production_team" ]]; then
     read -r -p 'Shared DNS authority authorized (yes or no): ' accepted
     [[ $accepted == yes ]]
     team_layout=shared
   fi
   production_settings
   space_identity=$(production_space)
   production_ep=${space_identity%%$'\n'*}
   production_bucket=${space_identity#*$'\n'}
   [[ $production_ep =~ ^https://[a-z0-9-]+\.digitaloceanspaces\.com$ &&
      $production_bucket =~ ^[a-z0-9][a-z0-9.-]+[a-z0-9]$ ]]
   (set -o noclobber; jq -n --arg work "$work" --arg layout "$team_layout" \
     --arg compute "$compute_team" --arg production "$production_team" --arg spaces "$spaces_team" \
     --arg zone "$production_zone" --arg bucket "$production_bucket" --arg ep "$production_ep" '
       {work: $work, team_layout: $layout, stages: [], dns: {}, spaces_keys: {},
        teams: {compute: $compute, production: $production, spaces: $spaces},
        production_zone: $zone, production_space: {bucket: $bucket, endpoint: $ep}}
     ' >"$record")
   snapshot_production "$work/production-baseline"
   seal_snapshot "$work/production-baseline"
   complete_stage snapshot
   do_staging compute region list -o json
   do_staging compute image list-distribution --format Distribution,Slug
   ```

2. Record each returned identity as soon as its create succeeds. Use the production starting size `s-2vcpu-4gb` for LiveKit and the actual workstation or VPN IPv4 CIDR in the Cloud Firewall's SSH rule. The remaining rules match [§7](#7-start-it-services-caddy-firewall).

   ```bash
   [[ $mode == provision ]]
   region=nyc1                       # Confirm the size and image in the listings
   image=ubuntu-24-04-x64
   read -r -p 'Trusted workstation or VPN IPv4 CIDR for SSH: ' ssh_cidr
   [[ $ssh_cidr =~ ^[0-9]+(\.[0-9]+){3}/([1-9]|[12][0-9]|3[0-2])$ ]]
   droplet_name=conch-staging-$(openssl rand -hex 6)
   ssh_key=$work/droplet-key
   record_update --arg name "$droplet_name" '.run_name = $name'
   ssh-keygen -t ed25519 -f "$ssh_key"
   do_staging compute ssh-key import "$droplet_name" --public-key-file "$ssh_key.pub" -o json \
     >"$work/created-ssh-key.json"
   record_compute_receipts
   ssh_key_id=$(jq -er '.ssh_key.id' "$record")

   cat >"$work/staging-cloud-init.yml" <<'EOF'
   #cloud-config
   write_files:
     - path: /etc/conch/environment
       owner: root:root
       permissions: '0644'
       content: |
         staging
   EOF
   do_staging compute droplet create "$droplet_name" --region "$region" \
     --size s-2vcpu-4gb --image "$image" --ssh-keys "$ssh_key_id" \
     --tag-names conch-staging --user-data-file "$work/staging-cloud-init.yml" --wait -o json \
     >"$work/created-droplet.json"
   record_compute_receipts
   recorded '.droplet'
   complete_stage droplet
   droplet_id=$(jq -er '.droplet.id' "$record")
   ipv4=$(jq -er '.droplet.ipv4' "$record")

   public=0.0.0.0/0
   inbound="protocol:tcp,ports:22,address:$ssh_cidr"
   for port in 80 443 7881 5349; do inbound+=" protocol:tcp,ports:$port,address:$public"; done
   for port in 3478 50000-60000; do inbound+=" protocol:udp,ports:$port,address:$public"; done
   outbound="protocol:tcp,ports:all,address:$public protocol:udp,ports:all,address:$public protocol:icmp,address:$public"
   do_staging compute firewall create --name "$droplet_name" --droplet-ids "$droplet_id" \
     --inbound-rules "$inbound" --outbound-rules "$outbound" -o json >"$work/created-firewall.json"
   record_compute_receipts
   recorded '.firewall'
   complete_stage firewall
   printf 'Configure staging SSH for root@%s with %s\n' "$ipv4" "$ssh_key"
   ```

3. From the trusted droplet console, verify the SSH host key and pin it in `known_hosts-staging` as in [workstation settings](#workstation-settings-and-credential-custody). Set the dedicated zone as `CONCH_SERVER_DOMAIN` in the new `server-staging.env`. Append the host and key path from the record using the block below. The literal `staging` label must appear in the staging zone and be absent from the production zone in `server-production.env`. The checks use the same settings reader as `ops/conch-server`.

   ```bash
   set -euo pipefail
   [[ $mode == provision ]]
   private_file "$config_dir/server-staging.env"
   jq -er '
     "CONCH_SERVER_ENV=staging\nCONCH_SERVER_DOCTL_CONTEXT=conch-staging",
     "CONCH_SERVER_HOST=root@\(.droplet.ipv4)",
     "CONCH_SERVER_SSH_KEY=\(.ssh_key.path)"
   ' "$record" >>"$config_dir/server-staging.env"
   check_zones
   do_staging compute domain records list "$staging_zone" -o json >"$work/staging-dns-original.json"
   jq -e 'type == "array" and
     all(.[]; .name != "alpha" and .name != "livekit" and .name != "turn")
   ' "$work/staging-dns-original.json" >/dev/null
   record_update --arg zone "$staging_zone" --arg production_zone "$production_zone" \
     '.zone = $zone | .production_zone = $production_zone'
   for name in alpha livekit turn; do
     do_staging compute domain records create "$staging_zone" --record-type A \
       --record-name "$name" --record-data "$ipv4" --record-ttl 300 -o json \
       >"$work/created-dns-$name.json"
     record_compute_receipts
     recorded ".dns.$name"
   done
   ```

   Follow [§1](#1-dns) to check that all three names resolve to the recorded IPv4 before requesting certificates, then run `complete_stage dns` on the workstation. Use `staging_shell` for host work. It opens a Bash session only after SSH verifies `known_hosts-staging` and the remote marker reads `staging`. Wait for cloud-init from the trusted console if the marker is missing during initial boot.

4. Create the Space with a fresh setup key. Bucket creation and versioning require full access in the dedicated staging Spaces team. Each `doctl` create writes its JSON response to a private mode-0600 staging credential file. The record takes the key name and ID from that file and leaves the secret there. [Spaces permissions](https://docs.digitalocean.com/reference/api/spaces/#permissions-and-access-levels)

   ```bash
   [[ $mode == provision ]]
   record_update --arg ep https://nyc3.digitaloceanspaces.com '
     .space = {bucket: .run_name, endpoint: $ep}
   '
   load_space
   create_spaces_key setup 'bucket=;permission=fullaccess'
   aws_staging setup list-buckets | jq -e --arg bucket "$staging_bucket" '
     .Buckets | type == "array" and all(.[]; .Name != $bucket)
   ' >/dev/null
   record_update '.space.create_started = true'
   aws_staging setup create-bucket --acl private >"$work/created-space.json"
   # A successful create can return an empty body. Check Location when supplied.
   jq -es --arg bucket "$staging_bucket" --arg ep "$ep" '
     (.[0].Location // "") as $location | ($ep | sub("^https://"; "")) as $host |
     length <= 1 and ($location == "" or $location == ("/" + $bucket) or
       $location == ("https://" + $bucket + "." + $host) or
       $location == ("https://" + $bucket + "." + $host + "/"))
   ' "$work/created-space.json" >/dev/null
   record_update '.space.created = true'
   aws_staging setup put-bucket-versioning --versioning-configuration Status=Enabled
   complete_stage space

   create_spaces_key backup "bucket=$staging_bucket;permission=readwrite"
   aws_staging backup get-bucket-versioning |
     jq -e '.Status == "Enabled"' >/dev/null
   revoke_spaces_key setup
   complete_stage keys
   ```

### Verify, install and smoke-test the candidate

1. Download the four files for the exact published alpha and verify them in the workstation Bash session. The pins match [§3](#3-install-conchd), [§11](#promotion-evidence) and [the release workflow](../.github/workflows/release.yml). Install inputs are printed only after GitHub confirms the exact tag is published and all four attestations, both install file checksums and the release evidence pass.

   ```bash
   set -euo pipefail
   export GH_HOST=github.com
   download=$(mktemp -d "$work/candidate.XXXXXXXX")
   read -r -p 'Published alpha tag: ' tag
   [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+-alpha\.[0-9]+$ ]]
   repo=njdaniel/conch
   gh release view "$tag" --repo "$repo" --json isDraft,isPrerelease,tagName |
     jq -es --arg tag "$tag" '
       length == 1 and (.[0] |
         .tagName == $tag and .isDraft == false and (.isPrerelease | type == "boolean"))
     ' >/dev/null
   server=conchd_${tag}_linux_amd64
   version=${tag#v}
   desktop=conch-desktop_${version/-/.}_amd64.deb
   gh release download "$tag" --repo "$repo" --dir "$download" --pattern "$server" \
     --pattern "$desktop" --pattern checksums.txt --pattern release-evidence.json
   declare -A verified=()
   for file in checksums.txt release-evidence.json "$server" "$desktop"; do
     sha=$(sha256sum <"$download/$file")
     sha=${sha%% *}
     gh attestation verify "$download/$file" --repo "$repo" \
       --signer-workflow "$repo/.github/workflows/release.yml" \
       --source-ref "refs/tags/$tag" --format json |
       jq -e --arg asset "$file" --arg sha "$sha" '
         any(.[].verificationResult.statement.subject[];
             .name == $asset and .digest.sha256 == $sha)
       ' >/dev/null
     verified[$file]=$sha
   done
   candidate_sha=${verified[checksums.txt]}
   jq -e --arg tag "$tag" --arg sha "$candidate_sha" \
     '.tag == $tag and .candidate_sha256 == $sha' "$download/release-evidence.json" >/dev/null
   for file in "$server" "$desktop"; do
     # Require exactly one entry for this file in the manifest.
     listed=$(awk -v name="$file" '$2 == name { print $1 }' "$download/checksums.txt")
     [[ $listed == "${verified[$file]}" ]]
     jq -e --arg asset "$file" --arg sha "$listed" \
       '.base.assets[$asset] == $sha' "$download/release-evidence.json" >/dev/null
   done
   jq -n --arg tag "$tag" --arg sha "$candidate_sha" \
     '{tag: $tag, candidate_sha256: $sha}' >"$download/verified-candidate.json"
   printf 'Verified tag: %s\nDirectory: %s\n' "$tag" "$download"
   printf '%s  %s\n' "${verified[$server]}" "$server" "${verified[$desktop]}" "$desktop" \
     "$candidate_sha" checksums.txt
   ```

2. Open `staging_shell` and follow [§2](#2-the-host) with the verified tag. The marker was initialized by cloud-init at creation. Follow the droplet half of [§3](#3-install-conchd) with that tag, `amd64` and the verified **server** digest. Use the recorded staging zone everywhere §§4–7 substitute the domain, including the Caddy names, LiveKit signalling URL and TURN certificate paths. Generate the LiveKit key pair and `CONCHD_TOTP_KEY` fresh with [§4](#4-livekit) and [§5](#5-conchd-configuration-and-its-user). Keep the normal mode and required operator TOTP defaults. Bootstrap the synthetic owner before [§7](#7-start-it-services-caddy-firewall). Capture its initial [operator credential](#6-the-first-operator) over pinned SSH in the workstation's private run directory.

   ```bash
   staging_ssh -T 'bash -euo pipefail -s' >"$work/staging-operator.token" <<'REMOTE'
   [[ $(cat /etc/conch/environment) == staging ]]
   install -d -m 0700 -o conch-alpha -g conch-alpha /var/lib/conch/alpha
   sudo -u conch-alpha /opt/conch/instances/alpha/current/conchd bootstrap-operator \
     --data /var/lib/conch/alpha --name staging-owner
   REMOTE
   record_update '.install_started = true'
   ```

   Start the instance per §7 and leave the backup timer disabled. From the workstation, authenticate the staging CLI from the saved token and open the generated setup link in the staging browser profile.

   ```bash
   private_file "$work/staging-operator.token"
   staging_conch login <"$work/staging-operator.token"
   owner=$(staging_conch whoami)
   [[ $owner == *$'\nname: staging-owner\n'* && $owner == *$'\nowner: true\n'* ]]
   owner_id=$(sed -nE 's/^id: ([1-9][0-9]*)$/\1/p' <<<"$owner")
   [[ $owner_id =~ ^[1-9][0-9]*$ ]]
   staging_ssh -T "test \"\$(cat /etc/conch/environment)\" = staging &&
     sudo -u conch-alpha /opt/conch/instances/alpha/current/conchd operator setup \
       --data /var/lib/conch/alpha --link --origin https://alpha.$staging_zone $owner_id"
   ```

   Finish the owner's password and authenticator setup in that browser. Use separate passwords, browser profiles and authenticator entries for staging. Back on the workstation, mark the install complete.

   ```bash
   complete_stage install
   ```

3. Provision the backup remote and the [AI administrator](#an-ai-administrator-from-the-host). Keep the staging CLI login through teardown. The backup configuration is streamed over pinned SSH. Its two crypt passwords are generated on the workstation and kept in the private run directory until cleanup.

   ```bash
   load_space
   load_spaces_key backup
   crypt_password=$(openssl rand -hex 32 | rclone obscure -)
   crypt_salt=$(openssl rand -hex 32 | rclone obscure -)
   cat >"$work/staging-rclone.conf" <<EOF_CONFIG
   [spaces]
   type = s3
   provider = DigitalOcean
   access_key_id = $spaces_access
   secret_access_key = $spaces_secret
   endpoint = ${ep#https://}

   [conch-crypt]
   type = crypt
   remote = spaces:$staging_bucket/staging
   password = $crypt_password
   password2 = $crypt_salt
   EOF_CONFIG
   unset spaces_access spaces_secret crypt_password crypt_salt
   staging_ssh -T 'test "$(cat /etc/conch/environment)" = staging &&
     apt-get install -y rclone </dev/null &&
     install -m 0600 -o conch-backup -g conch-backup /dev/stdin /etc/conch/rclone.conf' \
     <"$work/staging-rclone.conf"
   staging_ssh -T 'test "$(cat /etc/conch/environment)" = staging &&
     install -m 0600 -o conch-backup -g conch-backup /dev/stdin /etc/conch/backup.env' <<'EOF_CONFIG'
   RCLONE_CONFIG=/etc/conch/rclone.conf
   CONCH_BACKUP_RCLONE_DEST=conch-crypt:conch
   EOF_CONFIG

   ai_name=staging-admin
   staging_conch admin ai-admin create --entry-name conch-staging "$ai_name" \
     >"$work/staging-mcp.json" 2>"$work/created-ai-admin.log"
   ai_id=$(sed -nE "s/^created agent $ai_name \\(id ([1-9][0-9]*)\\)$/\\1/p" "$work/created-ai-admin.log")
   [[ $ai_id =~ ^[1-9][0-9]*$ ]]
   record_update --arg name "$ai_name" --argjson id "$ai_id" '
     .ai_admin = {name: $name, principal_id: $id} | .script_credentials = []
   '
   ```

   Import `staging-mcp.json` as a separate staging-scoped client entry. For any additional Conch script credential, use `staging_conch admin credential issue --json` with the principal ID from the staging create response. Save stdout in a new private file and append its `.credential | {id, principal_id, label}` object to `.script_credentials` using `record_update`. Load that file directly in the client that needs the token. The workstation login is separate from this list.

   ```bash
   complete_stage credentials
   ```

4. Copy the verified `.deb`, `checksums.txt` and `verified-candidate.json` to one private directory on the desktop from [Staging prerequisites](#staging-prerequisites-and-bootstrap). Start a dedicated Bash shell there. This checks the transferred manifest and the exact package that goes to apt. See [Install](desktop/linux.md#install) for what apt installs.

   ```bash
   set -euo pipefail
   tag=$(jq -er '.tag' verified-candidate.json)
   candidate_sha=$(jq -er '.candidate_sha256' verified-candidate.json)
   [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+-alpha\.[0-9]+$ && $candidate_sha =~ ^[0-9a-f]{64}$ ]]
   printf '%s  checksums.txt\n' "$candidate_sha" | sha256sum --check --strict
   version=${tag#v}
   desktop=conch-desktop_${version/-/.}_amd64.deb
   listed=$(awk -v name="$desktop" '$2 == name { print $1 }' checksums.txt)
   [[ $listed =~ ^[0-9a-f]{64}$ ]]
   printf '%s  %s\n' "$listed" "$desktop" | sha256sum --check --strict
   sudo apt install "./$desktop"
   ```

5. Sign in as the staging owner and create a public smoke channel. On a second client, use a [member link](#member-links-and-the-invite-brake) to sign in as a synthetic member and join that channel. Record each result below.

   - Check `curl -fsS "https://alpha.$staging_zone/healthz"` from the workstation for the verified tag, `db: ok` and `voice: ok`. Sign in to the staging URL with the packaged app.
   - Send a channel message and a DM. Confirm the second account receives each, then reply from it.
   - Join voice from both accounts and check audio in both directions. Share a synthetic window from the desktop and confirm moving content reaches the second client.
   - In the staging MCP client, call `submit_admin_action` with `{"action":"list_channels"}`. Check for `status: ran`, `http_status: 200` and the synthetic channel.
   - With the desktop open, restart the service from `staging_shell`, then check `/healthz` again. Confirm the existing desktop session reconnects and receives a new message, both accounts rejoin voice, and a new screen share reaches the second client.

     ```bash
     set -euo pipefail
     [[ $(cat /etc/conch/environment) == staging ]] || exit 1
     systemctl restart conchd@alpha
     ```

   - For the [§11 promotion check](#promotion-evidence), [verify the previous published desktop](desktop/linux.md#download-and-verify) against its own tag and try it against this staging server from a separate test machine or VM. Record the observed exact-tag refusal.
   - Run the synthetic backup from the workstation after checking the backup key. Check the journal for `copied off-site`, then mark the stage complete once all smoke checks pass.

   ```bash
   load_space
   load_spaces_key backup
   unset spaces_access spaces_secret
   staging_ssh -T 'test "$(cat /etc/conch/environment)" = staging &&
     systemctl start conch-backup@alpha && journalctl -u conch-backup@alpha -n 5 --no-pager' |
     grep 'copied off-site'
   complete_stage smoke
   ```

### Tear down staging

Use a new workstation Bash session with the [bootstrap above](#staging-prerequisites-and-bootstrap). Choose `teardown-fresh` for the first attempt and `teardown-resume` once the original pre-teardown snapshot is saved. A failed release check uses the same teardown. The record's completed stages run in reverse order. Each absent stage prints a skip note. A failed in-progress stage can also have create receipts. Reconcile those effects using their exact identities before moving to the earlier stages.

Keep the record, pinned SSH settings and private credential files until the cloud checks and production comparison pass. After an interruption rerun from step 1. A known resource is gone only on a structured not-found for its exact target in the verified team. A mismatched identity, permissions error or ambiguous response stops the run. [DigitalOcean domain records API](https://docs.digitalocean.com/reference/api/reference/domain-records/)

1. Verify the recorded teams and load the identities available so far. Save the original pre-teardown production DNS and droplet inventories. If creating that snapshot fails before publishing it, use `teardown-fresh` again. On resume, use the original snapshot and its saved hashes.

   ```bash
   [[ $mode == teardown-fresh || $mode == teardown-resume ]]
   private_file "$spaces_config"
   check_api_team do_staging compute
   check_api_team do_spaces spaces
   check_team do_production production
   jq -e '.teams.spaces != .teams.production and .teams.spaces != .teams.compute and
     (.team_layout == (if .teams.compute == .teams.production then "shared" else "separate" end))' \
     "$record" >/dev/null
   production_settings
   [[ $production_zone == "$(jq -er '.production_zone' "$record")" ]]
   before=$work/production-before
   attempt=$(mktemp -d "$work/teardown.XXXXXXXX")

   if recorded '.run_name'; then record_compute_receipts; fi
   if recorded '.space'; then
     load_space
     for role in setup backup probe; do
       if [[ -s $work/spaces-$role.json ]] && ! recorded ".spaces_keys.$role"; then
         record_spaces_key "$role"
       fi
     done
   fi

   droplet_id=$(jq -er '
     if .droplet == null then 0 else
       select(.droplet.ipv4 | test("^[0-9]+(\\.[0-9]+){3}$")) |
       .droplet.id | select(type == "number" and . > 0 and floor == .)
     end
   ' "$record")
   lookup_droplet() {
     lookup_do do_staging "/droplets/$droplet_id" '
       $provision[0].droplet as $d | .droplet |
       select(.id == $d.id and .name == $d.name and (.name | startswith("conch-staging-")) and
              (.tags | type == "array" and index("conch-staging") != null) and
              [.networks.v4[] | select(.type == "public") | .ip_address] == [$d.ipv4])
     '
   }
   lookup_firewall() {
     local id
     id=$(jq -er '.firewall.id | select(test("^[0-9a-f-]{36}$"))' "$record")
     lookup_do do_staging "/firewalls/$id" '
       $provision[0] as $p | .firewall |
       select(.id == $p.firewall.id and .name == $p.firewall.name and
              (.name | startswith("conch-staging-")) and .droplet_ids == [$p.droplet.id] and
              ((.tags // []) == []) and ((.pending_changes // []) == [])) | true
     '
   }
   lookup_ssh_key() {
     local id
     id=$(jq -er '.ssh_key.id | select(type == "number" and . > 0 and floor == .)' "$record")
     lookup_do do_staging "/account/keys/$id" '
       $provision[0].ssh_key as $k | .ssh_key |
       select(.id == $k.id and .name == $k.name and (.name | startswith("conch-staging-")) and
              .fingerprint == $k.fingerprint) | true
     '
   }
   lookup_dns() {
     local name=$1 id
     id=$(jq -er --arg name "$name" '.dns[$name] | select(type == "number" and . > 0 and floor == .)' "$record")
     lookup_do do_staging "/domains/$zone/records/$id" '
       $provision[0] as $p | .domain_record |
       select(.id == $p.dns[$name] and .name == $name and
              .type == "A" and .data == $p.droplet.ipv4) | true
     ' --arg name "$name"
   }
   if recorded '.zone'; then
     check_zones
     zone=$staging_zone
     jq -e '(.dns | keys - ["alpha","livekit","turn"]) == [] and
       ([.dns[]] | length == (unique | length)) and
       (if (.stages | index("dns")) != null then (.dns | length) == 3 else true end)' \
       "$record" >/dev/null
   fi
   present_or_resume() {
     [[ $1 != gone || $mode == teardown-resume ]] ||
       die 'A recorded resource is missing before the first teardown'
   }
   live_droplet=gone
   if ((droplet_id)); then
     live_droplet=$(lookup_droplet)
     present_or_resume "$live_droplet"
   fi
   if recorded '.firewall'; then live=$(lookup_firewall); present_or_resume "$live"; fi
   if recorded '.ssh_key'; then live=$(lookup_ssh_key); present_or_resume "$live"; fi
   for name in alpha livekit turn; do
     if recorded ".dns.$name"; then live=$(lookup_dns "$name"); present_or_resume "$live"; fi
   done

   if [[ $mode == teardown-fresh ]]; then
     [[ ! -e $before && ! -L $before ]] || die 'Original snapshot exists. Select teardown-resume.'
     snapshot_production "$attempt/production-before"
     jq -e --arg live "$live_droplet" --argjson id "$droplet_id" --slurpfile p "$record" '
       def identity: {id, name, tags: (.tags | sort),
         ipv4: [.networks.v4[] | select(.type == "public") | .ip_address]};
       map(select(.id == $id) | identity) ==
         (if $p[0].team_layout == "shared" and $live != "gone" then [$live | fromjson | identity] else [] end)
     ' "$attempt/production-before/droplets.json" >/dev/null
     seal_snapshot "$attempt/production-before"
     mv -nT -- "$attempt/production-before" "$before"
     [[ ! -e $attempt/production-before ]]
   fi
   check_snapshot "$before"
   if has_stage snapshot; then check_snapshot "$work/production-baseline"; fi
   ```

   If the provider accepted a create but no response or recorded identity survived, resolve that uncertain create through the provider's original operation evidence before declaring teardown complete. An empty response file alone is insufficient to establish ownership. Keep the original snapshot if it already exists.

2. Define the cleanup actions, then run the reverse stage loop. The credential checkpoint lets a retry proceed after Conch has stopped. The bucket-scoped key drains the Space while it still has its original grant. The full-access probe key is created in the same dedicated Spaces team for exact bucket checks and empty-bucket deletion. Every S3 command goes through the same recorded-key check. Both storage inventories must fit on one page and contain only the staging prefix. If either inventory is incomplete, stop before deleting anything.

   ```bash
   undo_credentials() {
     local entries entry principal_id credential_id state ai_id ai_name active disabled ai_state
     local checkpoint=$work/staging-credentials-revoked.json targets
     [[ $live_droplet != gone ]] || return 0
     targets=$(jq -ce '
       def id: type == "number" and . > 0 and floor == .;
       select((.ai_admin.principal_id | id) and (.ai_admin.name | type == "string" and length > 0) and
              (.script_credentials | type == "array" and
               all(.[]; (.id | id) and (.principal_id | id) and (.label | type == "string" and length > 0)) and
               (map(.id) | length == (unique | length)))) |
       {droplet_id: .droplet.id, ai_admin, script_credentials}
     ' "$record")
     if [[ -e $checkpoint || -L $checkpoint ]]; then
       [[ $mode == teardown-resume ]]
       private_file "$checkpoint"
       [[ $(cat "$checkpoint") == "$targets" ]]
       return
     fi
     staging_ssh -T 'test "$(cat /etc/conch/environment)" = staging' </dev/null
     [[ $(lookup_dns alpha) == true ]]
     credential_state() {
       staging_conch admin credential list --json "$principal_id" |
         jq -er --argjson expected "$entry" '
           .credentials | select(type == "array") |
           map(select(.id == $expected.id)) | select(length == 1) | .[0] |
           select(.principal_id == $expected.principal_id and .label == $expected.label) |
           if .revoked_at == null then "active"
           elif (.revoked_at | type == "string" and length > 0) then "revoked"
           else error("Invalid revocation timestamp") end
         '
     }
     entries=$(jq -c '.script_credentials[]' <<<"$targets")
     if [[ -n $entries ]]; then
       while IFS= read -r -u 3 entry; do
         principal_id=$(jq -er '.principal_id' <<<"$entry")
         credential_id=$(jq -er '.id' <<<"$entry")
         state=$(credential_state)
         if [[ $state == active ]]; then
           staging_conch admin credential revoke "$credential_id"
           [[ $(credential_state) == revoked ]]
         fi
       done 3<<<"$entries"
     fi

     ai_id=$(jq -er '.ai_admin.principal_id' <<<"$targets")
     ai_name=$(jq -er '.ai_admin.name' <<<"$targets")
     ai_admin_state() {
       active=$(staging_conch admin principal list --json --kind agent --state active)
       disabled=$(staging_conch admin principal list --json --kind agent --state disabled)
       jq -ers --argjson id "$ai_id" --arg name "$ai_name" '
         select(length == 2 and all(.[]; .principals | type == "array")) |
         [.[].principals[] | select(.id == $id)] | select(length == 1) | .[0] |
         select(.kind == "agent" and .name == $name) |
         if .disabled_at == null then "active"
         elif .live_credentials == 0 then "disabled"
         else error("Disabled agent still has live credentials") end
       ' <<<"$active"$'\n'"$disabled"
     }
     ai_state=$(ai_admin_state)
     if [[ $ai_state == active ]]; then
       staging_ssh -T "bash -euo pipefail -s -- $ai_id" <<'REMOTE'
   [[ $(cat /etc/conch/environment) == staging ]]
   sudo -u conch-alpha /opt/conch/instances/alpha/current/conchd ai-admin revoke --data /var/lib/conch/alpha "$1"
   REMOTE
       [[ $(ai_admin_state) == disabled ]]
     fi
     (set -o noclobber; printf '%s\n' "$targets" >"$checkpoint")
   }
   undo_install() {
     [[ $live_droplet != gone ]] || return 0
     staging_ssh -T 'bash -euo pipefail -s' <<'REMOTE'
   [[ $(cat /etc/conch/environment) == staging ]]
   for unit in conch-backup@alpha.timer conch-backup@alpha.service conchd@alpha.service; do
     state=$(systemctl show --property=LoadState --value "$unit")
     case "$state" in
       loaded) systemctl stop "$unit" ;;
       not-found) ;;
       *) exit 1 ;;
     esac
     [[ $(systemctl show --property=ActiveState --value "$unit") == inactive ]]
   done
   if [[ $(systemctl show --property=LoadState --value conch-backup@alpha.timer) == loaded ]]; then
     systemctl disable conch-backup@alpha.timer
   fi
   REMOTE
   }

   probe_bucket() {
     local reply
     if reply=$(aws_staging probe list-object-versions --max-keys 1 --no-paginate 2>&1); then
       jq -e --arg bucket "$staging_bucket" '.Name == $bucket' <<<"$reply" >/dev/null ||
         die "Bucket response did not identify $staging_bucket"
       printf 'present\n'
     elif [[ $reply == 'An error occurred (NoSuchBucket) when calling the ListObjectVersions operation: '* &&
             $reply != *$'\n'* ]]; then
       printf 'gone\n'
     else
       die "Bucket lookup failed for $staging_bucket at $ep: $reply"
     fi
   }
   ensure_probe() {
     load_space
     if ! recorded '.spaces_keys.probe'; then
       create_spaces_key probe 'bucket=;permission=fullaccess'
     fi
   }
   list_space_entries() {
     local role=$1
     aws_staging "$role" list-object-versions --no-paginate |
       jq -ce --arg bucket "$staging_bucket" '
         def clean: type == "string" and length > 0 and all(explode[]; . >= 32 and . != 127);
         select(type == "object" and .Name == $bucket and .IsTruncated == false and
                (.CommonPrefixes // []) == [] and
                ((.Versions // []) | type == "array") and ((.DeleteMarkers // []) | type == "array")) |
         ((.Versions // []) + (.DeleteMarkers // [])) |
         select(all(.[]; (.Key | clean and startswith("staging/")) and (.VersionId | clean)))
       ' >"$attempt/space-versions.json"
     aws_staging "$role" list-multipart-uploads --no-paginate |
       jq -ce --arg bucket "$staging_bucket" '
         def clean: type == "string" and length > 0 and all(explode[]; . >= 32 and . != 127);
         select(type == "object" and .Bucket == $bucket and .IsTruncated == false and
                (.CommonPrefixes // []) == [] and ((.Uploads // []) | type == "array")) |
         (.Uploads // []) |
         select(all(.[]; (.Key | clean and startswith("staging/")) and (.UploadId | clean)))
       ' >"$attempt/space-uploads.json"
   }
   require_empty_space() {
     list_space_entries "$1"
     jq -es 'length == 2 and all(.[]; . == [])' \
       "$attempt/space-versions.json" "$attempt/space-uploads.json" >/dev/null
   }
   drain_space() {
     local entry key version upload entries
     list_space_entries backup
     entries=$(jq -c '.[]' "$attempt/space-versions.json")
     if [[ -n $entries ]]; then
       while IFS= read -r -u 3 entry; do
         key=$(jq -er '.Key' <<<"$entry")
         version=$(jq -er '.VersionId' <<<"$entry")
         aws_staging backup delete-object --key="$key" --version-id="$version"
       done 3<<<"$entries"
     fi
     entries=$(jq -c '.[]' "$attempt/space-uploads.json")
     if [[ -n $entries ]]; then
       while IFS= read -r -u 3 entry; do
         key=$(jq -er '.Key' <<<"$entry")
         upload=$(jq -er '.UploadId' <<<"$entry")
         aws_staging backup abort-multipart-upload --key="$key" --upload-id="$upload"
       done 3<<<"$entries"
     fi
     require_empty_space backup
     record_update '.space.drained = true'
   }
   undo_keys() {
     local state bucket_state
     load_space
     state=$(lookup_spaces_key backup)
     if [[ $state == gone ]]; then
       [[ $mode == teardown-resume ]]
       jq -e '.space.drained == true or .space.removed == true' "$record" >/dev/null
     else
       ensure_probe
       bucket_state=$(probe_bucket)
       present_or_resume "$bucket_state"
       if [[ $bucket_state == present ]]; then
         drain_space
       else
         record_update '.space.removed = true'
       fi
     fi
     revoke_spaces_key backup
   }
   undo_space() {
     local state role
     load_space
     if jq -e '.space.create_started == true and .space.removed != true' "$record" >/dev/null; then
       ensure_probe
       state=$(probe_bucket)
       if [[ $state == present ]]; then
         jq -e '.space.created == true' "$record" >/dev/null ||
           die "Confirm the successful create receipt for $staging_bucket before deleting it"
         require_empty_space probe
         aws_staging probe delete-bucket
         [[ $(probe_bucket) == gone ]]
       elif jq -e '.space.created == true' "$record" >/dev/null; then
         present_or_resume "$state"
       fi
       record_update '.space.removed = true'
     elif recorded '.spaces_keys.probe'; then
       state=$(lookup_spaces_key probe)
       if [[ $state != gone ]]; then [[ $(probe_bucket) == gone ]]; fi
     fi
     for role in setup probe; do
       if recorded ".spaces_keys.$role"; then revoke_spaces_key "$role"; fi
     done
   }
   undo_dns() {
     local name live id
     check_zones
     do_staging compute domain records list "$zone" -o json >"$attempt/staging-dns-before.json"
     jq -e 'type == "array"' "$attempt/staging-dns-before.json" >/dev/null
     for name in turn livekit alpha; do
       recorded ".dns.$name" || continue
       live=$(lookup_dns "$name")
       present_or_resume "$live"
       if [[ $live != gone ]]; then
         id=$(jq -er --arg name "$name" '.dns[$name]' "$record")
         do_staging compute domain records delete "$zone" "$id"
         [[ $(lookup_dns "$name") == gone ]]
       fi
     done
     do_staging compute domain records list "$zone" -o json |
       jq -eS 'select(type == "array") | sort_by(.id)' >"$attempt/staging-dns-after.json"
     jq -eS --slurpfile p "$record" '
       ($p[0].dns | [.[]]) as $ids |
       map(select(.id as $id | $ids | index($id) == null)) | sort_by(.id)
     ' "$attempt/staging-dns-before.json" >"$attempt/staging-dns-expected.json"
     diff -u "$attempt/staging-dns-expected.json" "$attempt/staging-dns-after.json"
   }
   delete_compute() {
     local lookup=$1 id=$2 resource=$3 live
     live=$("$lookup")
     present_or_resume "$live"
     if [[ $live != gone ]]; then
       do_staging compute "$resource" delete "$id"
       [[ $("$lookup") == gone ]]
     fi
   }
   undo_firewall() {
     delete_compute lookup_firewall "$(jq -er '.firewall.id' "$record")" firewall
   }
   undo_droplet() {
     if ((droplet_id)); then delete_compute lookup_droplet "$droplet_id" droplet; fi
     if recorded '.ssh_key'; then
       delete_compute lookup_ssh_key "$(jq -er '.ssh_key.id' "$record")" ssh-key
     fi
   }

   reverse_stages=$(jq -nr --argjson stages "$stages" '$stages | reverse[]')
   while IFS= read -r -u 3 stage; do
     if has_stage "$stage"; then
       printf 'Teardown: %s\n' "$stage"
       case "$stage" in
         smoke) printf 'Smoke results preserved for the walkthrough.\n' ;;
         snapshot) check_snapshot "$work/production-baseline" ;;
         *) "undo_$stage" ;;
       esac
     else
       printf 'Skipping %s: stage never completed.\n' "$stage"
       # Compensate only for recorded effects of the interrupted stage.
       case "$stage" in
         credentials) if recorded '.ai_admin'; then undo_credentials; fi ;;
         install) if recorded '.install_started'; then undo_install; fi ;;
         keys) if recorded '.spaces_keys.backup'; then undo_keys; fi ;;
         space) if recorded '.space'; then undo_space; fi ;;
         dns) if jq -e '.dns | length > 0' "$record" >/dev/null; then undo_dns; fi ;;
         firewall) if recorded '.firewall'; then undo_firewall; fi ;;
         droplet) if recorded '.ssh_key' || ((droplet_id)); then undo_droplet; fi ;;
       esac
     fi
   done 3<<<"$reverse_stages"
   ```

3. Compare production with the original pre-teardown snapshot. In a shared Compute team the expected droplet inventory removes exactly the recorded staging ID, if one was created. A separate production team must have an identical inventory. Preserve both raw diffs and the earlier pre-provision baseline.

   ```bash
   check_team do_production production
   check_snapshot "$before"
   after=$attempt/production-after
   snapshot_production "$after"
   for inventory in dns droplets; do
     diff -u "$before/$inventory.json" "$after/$inventory.json" |
       tee "$attempt/production-$inventory.diff" || [[ ${PIPESTATUS[*]} == '1 0' ]]
   done
   [[ ! -s $attempt/production-dns.diff ]]
   jq -eS --argjson id "$droplet_id" --slurpfile p "$record" '
     if $id != 0 and $p[0].team_layout == "shared" then
       select(([.[] | select(.id == $id)] | length) == 1) | map(select(.id != $id))
     else
       select(all(.[]; .id != $id))
     end
   ' "$before/droplets.json" >"$attempt/production-droplets-expected.json"
   diff -u "$attempt/production-droplets-expected.json" "$after/droplets.json"
   ```

   Verify production `/healthz` and the latest successful off-site backup as in [§8](#8-backups). Match the production Space in its control panel to the bucket and endpoint already saved under `.production_space`. Sign out of the staging clients and remove the staging MCP entry and synthetic archives. Revoke the two run-specific staging API tokens after matching them to their configurations. Remove the staging Compute context, the staging Spaces doctl config, recorded staging SSH key pair, `known_hosts-staging`, `server-staging.env` and the private staging credential files and logins. Archive the provision record, snapshots and walkthrough evidence before another run. If interrupted during workstation cleanup, use the completed cloud checks and production diffs from the saved attempt to identify the remaining local files and tokens.

### Staging walkthrough evidence

Fill this in on the workstation during the authorized run. Keep secrets, setup links, authenticator material and raw client output out of the record.

```text
Authorization, shared DNS acceptance if applicable, operator and UTC run window:
Droplet name, ID, region, size and addresses:
SSH key ID, Cloud Firewall ID, staging DNS zone and record IDs:
Space name, regional endpoint, prefix, and bucket key name and ID:
Candidate tag, checksums.txt SHA-256, server and desktop filenames and SHA-256s:
Pinned attestation checks (server, desktop, checksums, release evidence):
Healthz (version, db, voice):
Packaged desktop sign-in, channel message and DM (pass/fail each):
Two-way voice and screen share (pass/fail each):
MCP tool, action and result (pass/fail):
Restart and desktop reconnect, message delivery and voice rejoin (pass/fail):
Screen share after restart (pass/fail):
Previous desktop tag and exact-tag refusal:
Synthetic off-site backup result:
Staging DNS IDs absent and production DNS and droplet before/after diffs:
Droplet, firewall, storage and credential removal checks:
Production health and backup checks:
```

For promotion, append a reviewed [v1 smoke record](../pkg/schema/testdata/release-evidence-smoke.v1.json) under `releases/evidence/<tag>/NN-smoke.json` using [§11's digest and chain rules](#promotion-evidence). Keep the DM, share, reconnect and teardown outcomes in the walkthrough. If this run used the upgrade path, record the deployment journal outcome as in §11. The first-install commands in §3 create no upgrade journal entry.

## A member who forgot their password

Recovery email is unavailable. Run `conchd` without a mail service.
Operator-assisted requests and recovery codes work on their own. Eligible
operators receive an in-app notice when a new request arrives, and ntfy can
also notify them if configured.

1. Ask the member to choose **Forgot password?** on the sign-in screen and
   submit their account name. An operator with `change_server_settings` can
   set the public **Recovery instructions** in **Settings → Server
   administration → Server**.
2. With `act_as_members`, open **Settings → Server administration → Recovery
   requests**. Find the member's request and verify their identity through a
   channel you already trust, such as a call to a known number. The request
   shows a name, time and network address. Verify the person before
   authorizing a reset.
3. Choose **Issue reset link**, complete the recent sign-in proof if prompted,
   and give the link to the member through that trusted channel. The queue
   closes the request when it issues the link. Use **Dismiss** to close a
   request without issuing a link. A queue-issued link works once for ten
   minutes. If it leaks before use, close it with
   `conch admin sign-in-link close <link id>`.
4. Have the member open the link, choose a new password, then sign in with it.
   The reset revokes every sign-in, ends open sockets and voice sessions,
   invalidates other outstanding sign-in links and recovery codes, and
   clears pending sign-ins and recent-auth proofs.

For an older account that still has a working session and needs its first
password, an operator can issue an enrollment link by sending
`{"purpose":"enrollment"}` to `POST /v1/principals/{id}/sign-in-links`. The
member uses its code as the proof on `POST /v1/password/mine` on their own
session. If they have lost that session, use the reset flow above. The audit
log records link issuance, password changes and credential revocations
without the passwords or codes.

### Recovery codes

In **Settings → Password → Recovery codes**, use a recent sign-in proof to
generate ten one-time codes. Save them somewhere you can reach while signed
out. Conch shows the codes once and later displays only the number remaining.
Generating a new set invalidates the previous set.

At **Forgot password? → Use a recovery code**, enter the account name, one
code and a new password. An operator must also enter a current authenticator
code, even on a server that allows password-only operator sign-in. The reset
invalidates the entire set and revokes existing sign-ins. Sign in with the
new password and generate fresh codes.

Recovery codes survive **Sign out everywhere** and an ordinary password
change. A password reset, host operator recovery, disabling the account,
regenerating codes or restoring a backup invalidates the set.
[ADR-018, decision 6](adr/ADR-018-account-recovery.md#decision).

## What to watch

- `systemctl --failed`, and `systemctl list-timers 'conch-backup@*'`: a failed backup unit means no off-site copy last night.
- With off-site option B, both ends: `systemctl --user --failed` and `~/.local/share/conch/backups/freshness` on the workstation (a `stale` line, or a unit that failed with exit 3, means no copy newer than 36 hours), and `systemctl --failed` on the droplet (a backup unit that failed with exit 3 can mean no accepted pull login within 48 hours, or an unreadable journal).
- `journalctl -u conchd@alpha -u livekit -u caddy --since today`.
- Memory and CPU while people are on voice (`htop`, `docker stats livekit`): the 4 GB / 2 vCPU start is a guess until A15 measures it. The droplet's graphs in the DigitalOcean console show bandwidth, which is what a screen share spends.
- Disk: `df -h /var/lib/conch /var/backups/conch`; the data directory grows with uploads.
- Certificates: Caddy renews on its own; `curl -vI https://alpha.your.domain 2>&1 | grep expire`.
- `/healthz` from outside (an uptime check): `status` and `db` must be `ok`.
- Voice failing for some people only: that is usually UDP blocked and TURN/TLS not reachable. Test TURN on `5349`.

## Files in this directory

| File | Role |
| --- | --- |
| `ops/deploy/conchd@.service` | the `conchd` unit template; `%i` is the instance |
| `ops/deploy/instance.env.example` | one env file per instance (placeholders only) |
| `ops/deploy/Caddyfile` | public TLS and the reverse proxies |
| `ops/deploy/livekit.yaml`, `livekit.service` | LiveKit's settings and its Docker unit |
| `ops/deploy/livekit-cert.path`, `livekit-cert.service` | restart LiveKit when Caddy renews the TURN certificate |
| `ops/deploy/firewall.sh` | the `ufw` rules |
| `ops/deploy/conch-backup.sh`, `conch-backup@.service`, `conch-backup@.timer` | the nightly backup |
| `ops/deploy/conch-restore.sh` | the restore drill |
| `ops/deploy/conch-upgrade.sh` | upgrade and rollback |
| `ops/deploy/add-instance.sh`, `remove-instance.sh`, `list-instances.sh` | add, remove and list the servers on the droplet |
| `ops/conch-server` | the workstation command: `new`, `rm`, `list`, `upgrade`, `sync` |
| `ops/backup-pull.sh`, `ops/workstation/conch-backup-pull.service`, `.timer` | the workstation's nightly pull of the backups (off-site option B), installed disabled |
| `scripts/deploy-scripts-test.sh` | the test of all of the above that needs no droplet |
| `scripts/backup-pull-test.sh` | the test of `backup-pull.sh`, against a stand-in droplet |
