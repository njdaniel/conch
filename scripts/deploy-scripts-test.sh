#!/usr/bin/env bash
# deploy-scripts-test.sh — the test of the files in ops/deploy (issue #435).
#
# It needs no droplet, no domain and no account. It builds conchd, runs it on
# loopback against a temporary data directory with a message and an uploaded
# file in it, and then runs the real scripts:
#
#   conch-backup.sh   an archive with a SHA-256; exit 3 and a plain message
#                     without an off-site destination; the off-site path with a
#                     stand-in rclone; --local-only and temporary mode (only
#                     an exact env-file line, no secrets exposed); a backup.env
#                     that is not 0600 is refused; retention by age for nightly archives
#                     and by count for pre-upgrade ones; CONCH_BACKUP_OFFSITE=pulled
#                     exits 0 with a recent pull login and 3 without one or when
#                     the journal fails (ops/backup-pull.sh has its own test,
#                     scripts/backup-pull-test.sh); a file deleted between the
#                     database snapshot and tar makes one retry, while a really
#                     missing file stops at three tries and is left for the drill
#   conch-restore.sh  the drill: the message and the file are back and /healthz
#                     answers ok; a missing or changed file of a channel or
#                     a direct message fails it, a removed one does not; the
#                     backup's operator token is refused by
#                     the restored data (conchd restore, issue #716); a second
#                     start does nothing more; a tampered archive is refused;
#                     a conchd that cannot run conchd restore fails the drill
#                     and leaves data that serve refuses
#   conch-upgrade.sh  upgrade, rollback without a migration (data kept) and
#                     rollback with one (pre-upgrade backup restored, the kept
#                     directory named, the backup's token refused; a previous
#                     release without conchd restore is refused before
#                     anything is stopped; one whose conchd restore fails
#                     leaves the instance stopped, and the rollback run again
#                     finishes it), with a stand-in systemctl that runs the
#                     instance as a child; a missing, corrupt or symlinked
#                     pre-upgrade backup stops the upgrade, and the rollback,
#                     before any instance is stopped; a crafted archive path
#                     from the backup step, and a rollback record with an
#                     injected line, are refused and nothing in them runs;
#                     two instances upgraded and rolled back together, and a
#                     canary upgrade and both rollback branches with a live peer
#                     with their verified hashes and outcomes in deploys.jsonl
#   add-instance.sh   (issue #861) every refusal (bad, reserved or taken name,
#                     taken port, unresolved or wrong DNS, a wrong domain,
#                     --temporary with --operator-totp required, no terminal
#                     and no --yes) changes nothing; --dry-run changes
#                     nothing; a failure partway is undone to the same bytes;
#                     success makes exactly the user, data, key, env file,
#                     marked Caddy block and tmpfiles rule, starts a real
#                     conchd, prints the setup link once, and no generated
#                     secret is printed, logged or written elsewhere
#   remove-instance.sh  refuses a normal server without --force-normal, a
#                     wrongly typed name, no terminal, a symlinked data
#                     directory or env file, and an unmarked (hand-made)
#                     Caddy block; removal leaves the droplet as it was
#                     before the add, apart from the archive in removed/
#   list-instances.sh, ops/conch-server  against stand-ins for ssh (which
#                     runs the remote side here, so the quoting is real),
#                     doctl, DNS-over-HTTPS and gh: new, list, upgrade, rm,
#                     sync; pinned attestation and fail-closed upgrades;
#                     no secret in their logs
#   ops/conch-staging  against provider, SSH and Conch fixtures in
#                     conch-staging-test.sh, with no cloud credentials
#
# It runs as one user, so the split between root, conch-<instance> and
# conch-backup (docs/deploy.md) is not exercised here: run as a user other
# than root, the scripts do every step as that user.
#
# It also runs shellcheck on every script and systemd-analyze verify on the
# units. sqlite3 is a host prerequisite and jq parses the test's deployment
# records. The test fails if either is missing. shellcheck and systemd-analyze
# are skipped with a line when absent, and are a failure when CI is set.
# When it fails it prints the end of each stand-in instance's own output, with
# links, tokens and keys removed, and says so when an instance's port was taken.
# The ls calls name files this test made; "A && B || fail" is the test idiom.
# shellcheck disable=SC2012,SC2015
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
deploy=$PWD/ops/deploy

./scripts/conch-staging-test.sh

# What a failure prints goes to a CI log that others read. redact_links drops
# setup links and conch_ tokens, which add-instance's output holds. redact also
# drops anything else shaped like a key or a secret, for an instance's log.
redact_links() {
    sed -E -e 's@(#/[A-Za-z0-9_-]+/)[^[:space:]"]+@\1[redacted]@g' -e 's/conch_[A-Za-z0-9_-]{8,}/[redacted]/g'
}
redact() {
    redact_links | sed -E -e 's/((_key|secret|token|password)[a-z_]*"?[=:] *)[^[:space:]]+/\1[redacted]/gI' \
        -e 's@[A-Za-z0-9+/]{43}=@[redacted]@g' -e 's/[A-Za-z0-9_+=-]{32,}/[redacted]/g'
}
fail() { printf 'deploy-scripts-test: FAIL: %s\n' "$*" | redact_links >&2; exit 1; }
ok() { echo "deploy-scripts-test: ok: $*"; }
skip() {
    if [ -n "${CI:-}" ]; then fail "$1 is not installed (CI is set, so this is not a skip)"; fi
    echo "deploy-scripts-test: skipped: $1 is not installed"
}

for tool in sqlite3 curl tar sha256sum script setsid ssh-keygen jq ss; do
    command -v "$tool" >/dev/null || fail "$tool is required"
done

work=$(mktemp -d)
# The sourcing canaries below name $work unquoted, so it must be a plain path.
case "$work" in *[[:space:]*?[]*) fail "the test's work directory must be a plain path: $work" ;; esac
pids=()
# shellcheck disable=SC2317,SC2329 # invoked by the EXIT trap
cleanup() {
    local status=$? p
    [ "$status" -eq 0 ] || report_instances >&2 || true
    for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
    for p in "$work"/pids/*; do
        [ -f "$p" ] || continue
        kill "$(cat "$p")" 2>/dev/null || true
    done
    rm -rf "${work:?}"
}
trap cleanup EXIT

# report_instances: for each instance the stand-in systemctl started, the most
# recently started last: its port, what the stand-in noted, and the end of the
# instance's own output. An undone add-instance removes the env file, so the
# port is the one the stand-in wrote down.
report_instances() {
    local inst port
    [ -f "$work/started" ] || return 0
    echo "deploy-scripts-test: the instances the stand-in systemctl started:"
    while read -r inst port; do
        echo "--- conchd@$inst on port $port"
        if grep -q "127\.0\.0\.1:$port: bind: address already in use" "$work/$inst.log" 2>/dev/null; then
            echo "PORT TAKEN: conchd@$inst could not bind port $port, something else held it"
        fi
        { tail -n 12 "$work/$inst.notes" || true; } 2>/dev/null | redact
        echo "last lines of its output:"
        { tail -n 20 "$work/$inst.log" || true; } 2>/dev/null | redact
    done < <(tac "$work/started" | awk '!seen[$1]++' | tac)
}

# --- static checks ---------------------------------------------------------

if command -v shellcheck >/dev/null; then
    shellcheck -x "$deploy"/*.sh "$deploy"/*.bash ops/conch-server ops/conch-staging ops/backup-pull.sh scripts/deploy-scripts-test.sh scripts/conch-staging-test.sh scripts/backup-pull-test.sh scripts/ci-no-droplet-creds.sh scripts/dev-stack.sh || fail "shellcheck"
    ok "shellcheck"
else
    skip shellcheck
fi

if command -v systemd-analyze >/dev/null; then
    units=$work/units
    mkdir "$units"
    for f in 'conchd@.service' 'conch-backup@.service' 'conch-backup@.timer'; do
        cp "$deploy/$f" "$units/${f/@/@alpha}"
    done
    cp "$deploy"/livekit.service "$deploy"/livekit-cert.service "$deploy"/livekit-cert.path "$units/"
    # verify loads the units ours name (livekit.service Requires=docker.service,
    # and orders after caddy.service). Loaded from this host, they bring the
    # host's own drop-ins with them: a workstation whose docker.service.d adds
    # RequiresMountsFor=/home fails here with "Unit home.mount not found",
    # which says nothing about Conch's units (#870). So verify reads only this
    # directory, which holds stand-ins for docker.service and caddy.service,
    # then the distribution's own units (for sysinit.target and the like),
    # never /etc/systemd/system, where a host's drop-ins live. (A drop-in the
    # distribution itself shipped for docker.service would still apply: stock
    # packages ship none.)
    printf '[Unit]\nDescription=stand-in for verify\n[Service]\nType=oneshot\nExecStart=/bin/true\n' >"$units/docker.service"
    cp "$units/docker.service" "$units/caddy.service"
    vendor=/usr/lib/systemd/system
    [ -d "$vendor" ] || vendor=/lib/systemd/system
    verify() {
        # The units name binaries that exist only on the droplet; that is the
        # one complaint allowed.
        SYSTEMD_UNIT_PATH="$1:$vendor" systemd-analyze verify "$1"/conch* "$1"/livekit* 2>&1 | grep -v 'is not executable' || true
    }
    out=$(verify "$units")
    [ -z "$out" ] || fail "systemd-analyze verify:
$out"
    # And it still sees a real error in one of ours: a misspelt key.
    cp -r "$units" "$work/units-broken"
    sed -i 's/^ExecStart=/ExecStrat=/' "$work/units-broken/conchd@alpha.service"
    out=$(verify "$work/units-broken")
    printf '%s\n' "$out" | grep -q 'conchd@alpha.service' || fail "systemd-analyze verify did not see a misspelt key in conchd@alpha.service"
    ok "systemd-analyze verify (and it sees a misspelt key)"
else
    skip systemd-analyze
fi

# No secret-looking value and no real host in the committed files.
if grep -rEn 'CONCHD_LIVEKIT_API_SECRET=[^r]|LIVEKIT_KEYS=' "$deploy"; then
    fail "a secret-looking value is in ops/deploy"
fi
ok "no secret in ops/deploy"

./scripts/instance-class-test.sh

# --- helpers ---------------------------------------------------------------

# A link, a token and keys as a log could hold them: none is printed.
canary=c4n4ryc4n4ryc4n4ryc4n4ryc4n4ryc4n4ry
for line in "https://a.example.test/app/#/setup/short-$canary" "token conch_setup_$canary" \
    "CONCHD_LIVEKIT_API_SECRET=short-c4n4ry" 'level=INFO totp_key=c4n4ry' "a bare $canary" \
    "base64 c4n4ry/c4n4ry+c4n4ryc4n4ryc4n4ryc4n4ryc4n4ry="; do
    case "$(printf '%s\n' "$line" | redact)" in *c4n4ry*) fail "redact left a secret in: ${line%%c4n4ry*}..." ;; esac
done
kept='conchd v0.0.1 listening on 127.0.0.1:20000 (data /tmp/tmp.AbCdEfGhIj/updata/gamma)'
[ "$(printf '%s\n' "$kept" | redact)" = "$kept" ] || fail "redact changed a line with no secret"
kept='level=INFO msg="passkeys: off: no passkey RP ID is set (CONCHD_PASSKEY_RP_ID)"'
[ "$(printf '%s\n' "$kept" | redact)" = "$kept" ] || fail "redact changed a line about passkeys"
ok "a failure's report drops links, tokens and keys"

# Two copies of this test can run at once (two worktrees, two workers), so no
# port is picked by looking for a free one and binding it later: another run can
# take it in between, and the curl then reaches that run's conchd, which does not
# know our token. conchd binds port 0 and prints the address it holds
# ("listening on 127.0.0.1:PORT"). That line is written by the process we
# started, after it bound, so the port read from it is ours.

# An instance that the upgrade or add-instance starts needs its port named
# before it starts. Such a port comes from below the kernel's ephemeral range
# (32768 and up by default): there, an outgoing connection, one of this test's
# own curls included, can hold the port by the time conchd binds it, and conchd
# then exits. ss -l, which add-instance asks, does not show such a connection.
ephemeral_low=32768
if [ -r /proc/sys/net/ipv4/ip_local_port_range ]; then
    read -r ephemeral_low _ </proc/sys/net/ipv4/ip_local_port_range
fi
port_end=$ephemeral_low
if [ "$port_end" -lt 21000 ] || [ "$port_end" -gt 40000 ]; then port_end=40000; fi

# port_sockets <port>: every TCP socket on the local port, listening or not.
port_sockets() { ss -Htan "sport = :$1"; }

# pick_port <count> [port to leave alone]...: set picked to the first of <count>
# ports in a row that no socket holds. It sets a variable rather than printing,
# so RANDOM advances in this shell.
pick_port() {
    local count=$1 base i p
    shift
    for _ in $(seq 1 100); do
        base=$((20000 + RANDOM % (port_end - 20000 - count + 1)))
        for ((i = 0; i < count; i++)); do
            p=$((base + i))
            [[ " $* " != *" $p "* ]] && [ -z "$(port_sockets "$p")" ] || continue 2
        done
        picked=$base
        return 0
    done
    fail "found no $count free ports in a row from 20000 to $port_end"
}

# Both waits are bounded by the clock, not by a count of polls: a poll count
# is only as long as the machine is fast, and under load (a dozen builds at
# once) 10 or 20 seconds of polls was not enough for a conchd to come up
# (issue #1104). Each says how long it waited when it gives up.
listen_wait=${DEPLOY_TEST_LISTEN_WAIT:-60}
health_wait=${DEPLOY_TEST_HEALTH_WAIT:-120}

# wait_listening <pid> <log>: print the port the conchd <pid> bound, read from
# its log. Return 1 if it exits first (a bind failure, a bad flag) or says
# nothing in $listen_wait seconds.
wait_listening() {
    local pid=$1 log=$2 addr start=$SECONDS
    while [ $((SECONDS - start)) -lt "$listen_wait" ]; do
        addr=$(sed -n 's/.* listening on \([^ ]*\) (data .*/\1/p' "$log" 2>/dev/null | sed -n '1p')
        if [ -n "$addr" ]; then echo "${addr##*:}"; return 0; fi
        kill -0 "$pid" 2>/dev/null || return 1
        sleep 0.1
    done
    echo "wait_listening: pid $pid said nothing in $((SECONDS - start))s ($log)" >&2
    return 1
}

# listen_or_fail <pid> <log>: wait_listening, or fail saying the bind failed and
# where the log is.
listen_or_fail() {
    wait_listening "$1" "$2" || { cat "$2" >&2; fail "conchd did not bind a port; see $2"; }
}

# wait_health <port>: return 0 once /healthz answers; 1 after $health_wait
# seconds, saying how long it waited.
wait_health() {
    local start=$SECONDS
    while [ $((SECONDS - start)) -lt "$health_wait" ]; do
        if curl -fsS --max-time 5 "http://127.0.0.1:$1/healthz" >/dev/null 2>&1; then return 0; fi
        sleep 0.2
    done
    echo "wait_health: port $1 did not answer /healthz in $((SECONDS - start))s" >&2
    return 1
}

arch=amd64
case "$(uname -m)" in aarch64 | arm64) arch=arm64 ;; esac

build() { # <version> <out>
    go build -ldflags "-X main.version=$1" -o "$2" ./cmd/conchd
}
mkdir -p "$work/bin"
build v0.0.1 "$work/bin/conchd-v0.0.1"
build v0.0.2 "$work/bin/conchd-v0.0.2"
ok "built conchd v0.0.1 and v0.0.2"

api() { # <port> <token> <method> <path> [curl args...]
    local port=$1 token=$2 method=$3 path=$4
    shift 4
    curl -fsS -X "$method" -H "Authorization: Bearer $token" "$@" "http://127.0.0.1:$port$path"
}

# --- an instance with a message and a file ----------------------------------

data_root=$work/var
backups=$work/backups
mkdir -p "$data_root/alpha" "$backups"
umask 077
token=$("$work/bin/conchd-v0.0.1" bootstrap-operator --data "$data_root/alpha" --name tester)
[ -n "$token" ] || fail "no operator token"
"$work/bin/conchd-v0.0.1" serve --data "$data_root/alpha" --listen 127.0.0.1:0 --no-web >"$work/serve.log" 2>&1 &
pids+=($!)
port=$(listen_or_fail "${pids[0]}" "$work/serve.log")
wait_health "$port" || { cat "$work/serve.log" >&2; fail "conchd did not start"; }

api "$port" "$token" POST /v0/channels -H 'Content-Type: application/json' -d '{"name":"ops"}' >/dev/null
api "$port" "$token" POST /v2/channels/ops/messages -H 'Content-Type: application/json' \
    -d '{"body":"hello before the backup"}' >/dev/null
head -c 3000 /dev/urandom >"$work/upload.bin"
file_id=$(api "$port" "$token" POST '/v2/channels/ops/files?filename=upload.bin' \
    -H 'Content-Type: application/octet-stream' --data-binary @"$work/upload.bin" |
    sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
[ -n "$file_id" ] || fail "the upload returned no id"
ok "instance running with a message and file $file_id"

# A file of a direct message, which the database names in dm_files. A direct
# message needs a person's own sign-in, which this test has none of, so the
# rows conchd would write are written here, and the bytes put where it puts
# them. The table's triggers still apply.
for name in alice bob; do
    api "$port" "$token" POST /v0/principals -H 'Content-Type: application/json' \
        -d "{\"kind\":\"human\",\"name\":\"$name\"}" >/dev/null
done
head -c 4000 /dev/urandom >"$work/dm-upload.bin"
dm_sum=$(sha256sum "$work/dm-upload.bin" | cut -d' ' -f1)
mkdir -p "$data_root/alpha/files/${dm_sum:0:2}"
cp "$work/dm-upload.bin" "$data_root/alpha/files/${dm_sum:0:2}/$dm_sum"
sqlite3 -cmd '.timeout 10000' "$data_root/alpha/conch.db" >/dev/null <<SQL
INSERT INTO dm_conversations (id, lo, hi, created_at)
    SELECT 1, a.id, b.id, 0 FROM principals a, principals b WHERE a.name = 'alice' AND b.name = 'bob';
INSERT INTO dm_files (conversation_id, uploader_id, filename, media_type, size, sha256, created_at)
    SELECT 1, id, 'private.bin', 'application/octet-stream', 4000, '$dm_sum', $(date +%s)000
    FROM principals WHERE name = 'alice';
SQL
[ "$(sqlite3 "$data_root/alpha/conch.db" "SELECT count(*) FROM dm_files WHERE sha256 = '$dm_sum'")" = 1 ] ||
    fail "the direct message's file is not in dm_files"
ok "instance holds a file of a direct message"

# --- backup -----------------------------------------------------------------

export CONCH_DATA_ROOT=$data_root CONCH_BACKUP_DIR=$backups CONCH_BACKUP_ENV=$work/absent.env
export CONCH_ETC=$work/instance-env
mkdir "$CONCH_ETC"
printf 'CONCHD_MODE=normal\n' >"$CONCH_ETC/alpha.env"

status=0
out=$("$deploy/conch-backup.sh" alpha 2>&1) || status=$?
[ "$status" -eq 3 ] || fail "backup without an off-site destination exited $status, want 3: $out"
case "$out" in *"NO OFF-SITE COPY WAS MADE"*) ;; *) fail "backup did not say there is no off-site copy: $out" ;; esac
archive=$(ls -1 "$backups"/alpha/conch-alpha-*.tar.gz | head -n 1)
[ -f "$archive" ] && [ -f "$archive.sha256" ] || fail "no archive and checksum after the first backup"
(cd "$backups/alpha" && sha256sum -c "$(basename "$archive").sha256" >/dev/null) || fail "the checksum file does not verify"
ok "normal instance, no off-site destination: said so, exit 3, archive still written"
# Every archive carries an empty restore-pending (issue #716), so whatever
# unpacks it gets data conchd serve refuses until conchd restore has run.
# Drain the listing so tar can finish under pipefail.
tar -tzf "$archive" | grep -x restore-pending >/dev/null || fail "the archive holds no restore-pending"
[ ! -e "$data_root/alpha/restore-pending" ] || fail "the backup left restore-pending in the live data directory"
ok "the archive carries restore-pending; the live data directory does not"
# The running server's lock file is in the live data directory, and stays out
# of the archive (issue #3167).
[ -f "$data_root/alpha/conchd.lock" ] || fail "the running server left no conchd.lock in its data directory"
if tar -tzf "$archive" | grep conchd.lock >/dev/null; then fail "the archive holds conchd.lock"; fi
ok "the archive does not carry the data directory's lock file"

sleep 1 # the archive name carries the second
"$deploy/conch-backup.sh" alpha --local-only >"$work/b2.out" 2>&1 || { cat "$work/b2.out" >&2; fail "--local-only exited non-zero"; }
grep -q 'no off-site copy was made' "$work/b2.out" || fail "--local-only did not say what it did"
ok "--local-only exits 0"

# Only an exact mode assignment enables temporary backups, read by the same
# conservative rule as remove-instance.sh (#885): a later or indented
# CONCHD_MODE line, one with blanks around '=', export, a quoted value over
# several lines, or a continued line all mean normal. Each row gets a
# fresh archive directory, so an earlier backup cannot hide a missing one.
# The secret canaries and shell expression must never be printed or sourced.
for mode_line in 'CONCHD_MODE=temporary' missing unreadable \
    'CONCHD_MODE=normal' 'CONCHD_MODE=Temporary' 'CONCHD_MODE=temporary # comment' \
    'CONCHD_MODE="temporary"' 'CONCHD_MODE=temporary ' $'CONCHD_MODE=temporary\r' \
    '# CONCHD_MODE=temporary' 'OTHER_CONCHD_MODE=temporary' 'CONCHD_OPERATOR_TOTP=optional' \
    $'CONCHD_MODE=temporary\nCONCHD_MODE=normal' $'CONCHD_MODE=temporary\n CONCHD_MODE=normal' \
    $'CONCHD_MODE=temporary\n\tCONCHD_MODE=normal' $'CONCHD_MODE=temporary\nCONCHD_MODE = normal' \
    $'CONCHD_MODE=temporary\nexport CONCHD_MODE=normal' $'OTHER=\'\nCONCHD_MODE=temporary\n\'' \
    $'OTHER="\nCONCHD_MODE=temporary\n"' $'CONCHD_LISTEN=127.0.0.1:1 \\\nCONCHD_MODE=temporary'; do
    printf '%s\n' "$mode_line" \
        'CONCHD_LIVEKIT_API_SECRET=instance-env-secret-livekit' \
        'CONCHD_TOTP_KEY=instance-env-secret-totp' \
        "UNUSED=\$(touch $work/env-sourced)" >"$CONCH_ETC/alpha.env"
    want=3
    case "$mode_line" in
        CONCHD_MODE=temporary) want=0 ;;
        missing) rm "$CONCH_ETC/alpha.env" ;;
        unreadable)
            printf 'CONCHD_MODE=temporary\n' >>"$CONCH_ETC/alpha.env"
            chmod 000 "$CONCH_ETC/alpha.env" ;;
    esac
    status=0
    out=$(CONCH_BACKUP_DIR=$work/mode-backups "$deploy/conch-backup.sh" alpha 2>&1) || status=$?
    chmod 0600 "$CONCH_ETC/alpha.env" 2>/dev/null || true
    case "$out" in *instance-env-secret-*) fail "instance env secret appeared in backup output" ;; esac
    [ ! -e "$work/env-sourced" ] || fail "the instance env file was sourced"
    if [ "$mode_line" = unreadable ]; then
        [ "$status" -eq 1 ] && grep -q 'could not determine the instance class' <<<"$out" ||
            fail "an unreadable env file did not fail closed: $out"
        [ ! -e "$work/mode-backups/alpha" ] || fail "backup wrote an archive without verifying the instance class"
        continue
    fi
    [ "$status" -eq "$want" ] || fail "$mode_line backup exited $status, want $want: $out"
    mode_archive=$(ls -1 "$work/mode-backups/alpha"/conch-alpha-*.tar.gz | head -n 1)
    [ -f "$mode_archive" ] && [ -f "$mode_archive.sha256" ] || fail "$mode_line backup wrote no archive and checksum"
    if [ "$want" -eq 0 ]; then
        [ "$(printf '%s\n' "$out" | grep -Fc 'temporary instance: local-only backup, by ADR-011 item 2.2')" -eq 1 ] ||
            fail "temporary backup did not explain its mode exactly once: $out"
    else
        case "$out" in *'NO OFF-SITE COPY WAS MADE'*) ;; *) fail "$mode_line backup lost the off-site warning: $out" ;; esac
        case "$out" in *'temporary instance:'*) fail "$mode_line was treated as temporary: $out" ;; esac
    fi
    ok "${mode_line//$'\n'/\\n}: archive and checksum written, exit $want, no env secrets printed or sourced"
    rm -rf "$work/mode-backups"
done
rm "$CONCH_ETC/alpha.env"

# The three scripts that read the mode share one rule: their env_mode
# functions are the same, comments aside, so they cannot drift apart.
mode_reader() { sed -n '/^env_mode() {$/,/^}$/p' "$1" | grep -v '^[[:space:]]*#'; }
mode_reader "$deploy/remove-instance.sh" >"$work/env_mode.remove"
[ -s "$work/env_mode.remove" ] || fail "remove-instance.sh has no env_mode function"
for f in conch-backup.sh list-instances.sh; do
    mode_reader "$deploy/$f" | cmp -s - "$work/env_mode.remove" || fail "$f's env_mode differs from remove-instance.sh's"
done
ok "conch-backup.sh, list-instances.sh and remove-instance.sh read the mode by one rule"

printf 'CONCH_BACKUP_KEEP_DAYS=14\n' >"$work/loose.env"
chmod 0644 "$work/loose.env"
status=0
out=$(CONCH_BACKUP_ENV=$work/loose.env "$deploy/conch-backup.sh" alpha --local-only 2>&1) || status=$?
[ "$status" -eq 2 ] || fail "a backup.env of mode 0644 was accepted (exit $status): $out"
case "$out" in *"make it 0600"*) ;; *) fail "loose backup.env: wrong reason: $out" ;; esac
ok "a backup.env that is not 0600 is refused"

# CONCH_BACKUP_OFFSITE=pulled (issue #2366): the archive is written, the log
# says a workstation pulls the copies and checks their freshness, exit 0 when
# sshd's journal holds a recent pull login. Any other value is refused before
# anything is written; unset is still exit 3.
cat >"$work/journalctl" <<'STANDIN'
#!/bin/sh
# stand-in for journalctl: record the query and answer as the test asks
printf '%s\n' "$*" >"${JOURNAL_ARGS:?}"
case "${JOURNAL_MODE:-match}" in
    match) printf 'Accepted publickey for %s from 192.0.2.1 port 12345 ssh2\n' "${JOURNAL_USER:-conch-pull}" ;;
    none) ;;
    fail) echo 'journalctl: stand-in failure' >&2; exit 1 ;;
    *) exit 2 ;;
esac
STANDIN
chmod +x "$work/journalctl"
for offsite in pulled unset bogus; do
    if [ "$offsite" = unset ]; then
        printf 'CONCH_BACKUP_KEEP_DAYS=14\n' >"$work/offsite.env"
    else
        printf 'CONCH_BACKUP_OFFSITE=%s\n' "$offsite" >"$work/offsite.env"
        [ "$offsite" != pulled ] || printf 'CONCH_JOURNALCTL=%s\n' "$work/journalctl" >>"$work/offsite.env"
    fi
    chmod 0600 "$work/offsite.env"
    status=0
    out=$(JOURNAL_MODE=match JOURNAL_ARGS=$work/journal.args CONCH_BACKUP_DIR=$work/offsite-backups CONCH_BACKUP_ENV=$work/offsite.env "$deploy/conch-backup.sh" alpha 2>&1) || status=$?
    case "$offsite" in
        pulled)
            [ "$status" -eq 0 ] || fail "CONCH_BACKUP_OFFSITE=pulled exited $status, want 0: $out"
            case "$out" in *"off-site copies are pulled by a workstation"*"freshness is checked there"*) ;; *) fail "pulled mode did not say so: $out" ;; esac
            case "$out" in *'NO OFF-SITE COPY'*) fail "pulled mode still warned: $out" ;; esac
            [ "$(cat "$work/journal.args")" = '--since -48h -q -o cat -t sshd -t sshd-session _COMM=sshd _COMM=sshd-session _UID=0 -g ^Accepted publickey for conch-pull ' ] ||
                fail "pulled mode made the wrong journal query: $(cat "$work/journal.args")"
            ls "$work/offsite-backups/alpha"/conch-alpha-*.tar.gz.sha256 >/dev/null 2>&1 || fail "pulled mode wrote no archive" ;;
        unset)
            [ "$status" -eq 3 ] || fail "CONCH_BACKUP_OFFSITE unset exited $status, want 3: $out"
            case "$out" in *'NO OFF-SITE COPY WAS MADE'*) ;; *) fail "unset: the warning is gone: $out" ;; esac ;;
        bogus)
            [ "$status" -eq 2 ] || fail "CONCH_BACKUP_OFFSITE=bogus exited $status, want 2: $out"
            [ ! -e "$work/offsite-backups" ] || fail "CONCH_BACKUP_OFFSITE=bogus still wrote an archive" ;;
    esac
    rm -rf "$work/offsite-backups"
done
ok "CONCH_BACKUP_OFFSITE=pulled exits 0 with a recent login and the right journal query; unset exits 3; another value is refused"

for journal_case in none fail; do
    printf 'CONCH_BACKUP_OFFSITE=pulled\nCONCH_JOURNALCTL=%s\nCONCH_BACKUP_PULL_USER=workstation_pull\nCONCH_BACKUP_PULL_MAX_AGE_HOURS=12\n' \
        "$work/journalctl" >"$work/offsite.env"
    chmod 0600 "$work/offsite.env"
    status=0
    out=$(JOURNAL_MODE=$journal_case JOURNAL_ARGS=$work/journal.args CONCH_BACKUP_DIR=$work/offsite-backups CONCH_BACKUP_ENV=$work/offsite.env "$deploy/conch-backup.sh" alpha 2>&1) || status=$?
    [ "$status" -eq 3 ] || fail "pulled mode with journal $journal_case exited $status, want 3: $out"
    case "$out" in *'NO WORKSTATION PULL in the last 12 hours'*) ;; *) fail "journal $journal_case: wrong reason: $out" ;; esac
    [ "$(cat "$work/journal.args")" = '--since -12h -q -o cat -t sshd -t sshd-session _COMM=sshd _COMM=sshd-session _UID=0 -g ^Accepted publickey for workstation_pull ' ] ||
        fail "journal $journal_case: wrong custom query: $(cat "$work/journal.args")"
    ls "$work/offsite-backups/alpha"/conch-alpha-*.tar.gz.sha256 >/dev/null 2>&1 || fail "journal $journal_case: no local archive was written"
    rm -rf "$work/offsite-backups"
done
ok "pulled mode: no matching login or a journal failure exits 3 and says NO WORKSTATION PULL; the local archive is still written"

for bad_hours in 0 00 -1 nope 1.5; do
    printf 'CONCH_BACKUP_OFFSITE=pulled\nCONCH_BACKUP_PULL_MAX_AGE_HOURS=%s\n' "$bad_hours" >"$work/offsite.env"
    chmod 0600 "$work/offsite.env"
    status=0
    out=$(CONCH_BACKUP_DIR=$work/offsite-backups CONCH_BACKUP_ENV=$work/offsite.env "$deploy/conch-backup.sh" alpha 2>&1) || status=$?
    [ "$status" -eq 2 ] && [ ! -e "$work/offsite-backups" ] || fail "bad pull hours '$bad_hours' were accepted (exit $status): $out"
    case "$out" in *'CONCH_BACKUP_PULL_MAX_AGE_HOURS must be a positive integer'*) ;; *) fail "bad pull hours '$bad_hours': wrong reason: $out" ;; esac
done
for bad_user in 'bad.user' 'bad user' 'conch-pull;id' '-pull'; do
    printf 'CONCH_BACKUP_OFFSITE=pulled\nCONCH_BACKUP_PULL_USER=%q\n' "$bad_user" >"$work/offsite.env"
    chmod 0600 "$work/offsite.env"
    status=0
    out=$(CONCH_BACKUP_DIR=$work/offsite-backups CONCH_BACKUP_ENV=$work/offsite.env "$deploy/conch-backup.sh" alpha 2>&1) || status=$?
    [ "$status" -eq 2 ] && [ ! -e "$work/offsite-backups" ] || fail "bad pull user '$bad_user' was accepted (exit $status): $out"
    case "$out" in *'CONCH_BACKUP_PULL_USER must be a plain username'*) ;; *) fail "bad pull user '$bad_user': wrong reason: $out" ;; esac
done
ok "pulled mode refuses non-positive or non-numeric hours and usernames that are not plain, before writing"

mkdir "$work/fakebin" "$work/offsite"
cat >"$work/fakebin/rclone" <<EOF
#!/bin/sh
# stand-in: rclone copy <src> <dest>; dest is a directory path here
[ "\$1" = copy ] || exit 2
mkdir -p "\$3" && cp "\$2" "\$3"
EOF
chmod +x "$work/fakebin/rclone"
sleep 1
PATH=$work/fakebin:$PATH CONCH_BACKUP_RCLONE_DEST=$work/offsite "$deploy/conch-backup.sh" alpha >"$work/b3.out" 2>&1 ||
    { cat "$work/b3.out" >&2; fail "backup with an off-site destination exited non-zero"; }
[ "$(ls "$work/offsite/alpha" | wc -l)" -eq 2 ] || fail "off-site copy did not receive the archive and its checksum"
ok "off-site destination: archive and checksum copied, exit 0"

printf 'CONCH_BACKUP_OFFSITE=pulled\nCONCH_BACKUP_RCLONE_DEST=%s\nCONCH_JOURNALCTL=%s\n' \
    "$work/offsite-both" "$work/journalctl" >"$work/offsite.env"
chmod 0600 "$work/offsite.env"
status=0
out=$(PATH=$work/fakebin:$PATH JOURNAL_MODE=fail JOURNAL_ARGS=$work/journal.args CONCH_BACKUP_DIR=$work/offsite-both-backups CONCH_BACKUP_ENV=$work/offsite.env "$deploy/conch-backup.sh" alpha 2>&1) || status=$?
[ "$status" -eq 3 ] || fail "pulled mode with a push destination skipped a journal failure (exit $status): $out"
case "$out" in *'copied off-site with rclone'*'NO WORKSTATION PULL in the last 48 hours'*) ;; *) fail "push plus pulled mode: wrong result: $out" ;; esac
[ "$(ls "$work/offsite-both/alpha" | wc -l)" -eq 2 ] || fail "push plus pulled mode did not push the archive and checksum"
ok "a push destination does not bypass the pulled-mode journal check"

# Local-only must skip even configured destinations, including the shared
# backup.env used by normal instances. Neither off-site tool may be called.
cat >"$work/fakebin/s3cmd" <<EOF
#!/bin/sh
touch "$work/s3cmd-called"
exit 1
EOF
chmod +x "$work/fakebin/s3cmd"
printf 'CONCH_BACKUP_RCLONE_DEST=%s\nCONCH_BACKUP_S3CMD_DEST=%s\n' \
    "$work/local-only-offsite" s3://unused >"$work/local-only.env"
for backup_kind in explicit temporary; do
    backup_args=(alpha)
    if [ "$backup_kind" = temporary ]; then
        printf 'CONCHD_MODE=temporary\n' >"$CONCH_ETC/alpha.env"
    else
        backup_args+=(--local-only)
    fi
    status=0
    out=$(PATH=$work/fakebin:$PATH CONCH_BACKUP_ENV=$work/local-only.env \
        "$deploy/conch-backup.sh" "${backup_args[@]}" 2>&1) || status=$?
    [ "$status" -eq 0 ] || fail "$backup_kind local-only with configured destinations exited $status: $out"
    [ ! -e "$work/local-only-offsite" ] && [ ! -e "$work/s3cmd-called" ] ||
        fail "$backup_kind local-only backup called an off-site tool"
    ok "$backup_kind local-only skips configured off-site destinations, exit 0"
done
rm "$CONCH_ETC/alpha.env"

# Retention removes only old archives of this instance.
old=$backups/alpha/conch-alpha-19990101T000000Z.tar.gz
other=$backups/alpha/conch-other-19990101T000000Z.tar.gz
touch -d '2000-01-01' "$old" "$other"
sleep 1
"$deploy/conch-backup.sh" alpha --local-only >/dev/null 2>&1
[ ! -e "$old" ] || fail "an archive older than the retention was kept"
[ -e "$other" ] || fail "retention removed another instance's archive"
ok "retention"

# --- restore drill -----------------------------------------------------------

latest=$(ls -1t "$backups"/alpha/conch-alpha-2*.tar.gz | sed -n '1p')
mkdir -p "$work/drill-opt/instances/alpha" "$work/drill-opt/releases/v0.0.1"
install -m 0755 "$work/bin/conchd-v0.0.1" "$work/drill-opt/releases/v0.0.1/conchd"
ln -s "$work/drill-opt/releases/v0.0.1" "$work/drill-opt/instances/alpha/current"
CONCH_OPT=$work/drill-opt "$deploy/conch-restore.sh" --instance alpha "$latest" "$work/scratch" >"$work/restore.out" 2>&1 ||
    { cat "$work/restore.out" >&2; fail "the restore drill failed"; }
grep -q 'conch-restore: OK' "$work/restore.out" || fail "the drill did not report OK"
grep -q '"db":"ok"' "$work/restore.out" || fail "the drill did not report /healthz db ok"
grep -q '^restore: signed out [1-9][0-9]* principal' "$work/restore.out" || fail "the drill did not run conchd restore: $(cat "$work/restore.out")"
if grep -qF "$token" "$work/restore.out" "$work/scratch/conchd.log"; then fail "the drill printed the operator's token"; fi
[ ! -e "$work/scratch/data/restore-pending" ] || fail "the drill left restore-pending behind"
ok "restore drill, conchd restore included"
# The drill restores a copy: the live instance and its sign-ins are as they were.
api "$port" "$token" GET /v2/channels/ops/messages | grep 'hello before the backup' >/dev/null || fail "the drill touched the live instance's sign-ins"
ok "the drill leaves the live instance alone"

# Served again, the restored data refuses the token the backup holds, and a
# second start finds no restore to finish.
"$work/bin/conchd-v0.0.1" serve --data "$work/scratch/data" --listen 127.0.0.1:0 --no-web >"$work/restored.log" 2>&1 &
pids+=($!)
rport=$(listen_or_fail "${pids[1]}" "$work/restored.log")
wait_health "$rport" || fail "the restored data did not start"
code=$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $token" "http://127.0.0.1:$rport/v2/channels/ops/messages")
[ "$code" = 401 ] || fail "the backup's operator token = $code on the restored data, want 401"
if grep -q 'first start on restored data' "$work/restored.log"; then fail "a second start on restored data acted as the first"; fi
ok "restored data refuses the backup's token; a second start does nothing more"
kill "${pids[1]}" 2>/dev/null || true
wait "${pids[1]}" 2>/dev/null || true

# It holds the message and the file. Nothing in the backup signs anyone in
# any more, so the message is read from a conchd with authentication off,
# and the file, which no route serves without authentication, is compared
# where the database says it is stored.
"$work/bin/conchd-v0.0.1" serve --data "$work/scratch/data" --listen 127.0.0.1:0 --no-web --auth off >"$work/restored-open.log" 2>&1 &
pids+=($!)
rport=$(listen_or_fail "${pids[2]}" "$work/restored-open.log")
wait_health "$rport" || fail "the restored data did not start with authentication off"
curl -fsS "http://127.0.0.1:$rport/v2/channels/ops/messages" | grep 'hello before the backup' >/dev/null || fail "the message is not in the restored server"
sum=$(sqlite3 "$work/scratch/data/conch.db" "SELECT sha256 FROM files WHERE id = $file_id")
[ -n "$sum" ] || fail "file $file_id is not in the restored database"
cmp "$work/upload.bin" "$work/scratch/data/files/${sum:0:2}/$sum" || fail "the restored file differs from the upload"
ok "restored server holds the message and the file"
kill "${pids[2]}" 2>/dev/null || true
wait "${pids[2]}" 2>/dev/null || true

# serve refuses data that holds restore-pending: a restore that conchd
# restore has not finished.
: >"$work/scratch/data/restore-pending"
if timeout 20 "$work/bin/conchd-v0.0.1" serve --data "$work/scratch/data" --listen 127.0.0.1:0 --no-web >"$work/pending.log" 2>&1; then
    fail "serve started on data with restore-pending"
fi
grep -q 'run: conchd restore --data' "$work/pending.log" || fail "serve on restore-pending: wrong reason: $(cat "$work/pending.log")"
rm -f "$work/scratch/data/restore-pending"
ok "serve refuses data whose restore is unfinished"

# A conchd that cannot run conchd restore (one from before it, say) fails the
# drill before anything serves the data, and the data stays unservable.
norestore() { # <real conchd> <out>: a stand-in for a conchd from before conchd restore
    # shellcheck disable=SC2016 # expanded by the stand-in, not here
    printf '#!/bin/sh\nif [ "$1" = restore ]; then echo %s >&2; exit 1; fi\nexec %s "$@"\n' \
        "'conchd: unknown command \"restore\"'" "'$1'" >"$2"
    chmod 0755 "$2"
}
norestore "$work/bin/conchd-v0.0.1" "$work/bin/conchd-norestore"
if CONCHD=$work/bin/conchd-norestore "$deploy/conch-restore.sh" "$latest" "$work/scratch3" >"$work/norestore.out" 2>&1; then
    fail "the drill passed with a conchd that cannot run conchd restore"
fi
grep -q 'conchd restore failed' "$work/norestore.out" || fail "drill without conchd restore: wrong reason: $(cat "$work/norestore.out")"
[ -e "$work/scratch3/data/restore-pending" ] && [ ! -e "$work/scratch3/conchd.log" ] ||
    fail "a drill whose conchd restore failed served the data or removed restore-pending"
if timeout 20 "$work/bin/conchd-v0.0.1" serve --data "$work/scratch3/data" --listen 127.0.0.1:0 --no-web >"$work/pending3.log" 2>&1; then
    fail "serve started on the data of a failed drill"
fi
ok "a drill whose conchd restore fails serves nothing and leaves data that serve refuses"

# Every file the database names, of a channel or of a direct message, is
# checked (issue #3803). Each case is the latest archive, unpacked, changed and
# packed again with its own checksum. A case that must fail does so before
# conchd restore. A removed file has no row: conchd deletes the row and then
# the bytes, as the sweep of pending uploads does, here by hand.
channel_sum=$(sha256sum "$work/upload.bin" | cut -d' ' -f1)
dm_blob=files/${dm_sum:0:2}/$dm_sum
channel_blob=files/${channel_sum:0:2}/$channel_sum
tar -tzf "$latest" | grep -x "$dm_blob" >/dev/null || fail "the backup holds no file of a direct message"
drill_case() { # <name> <conchd> <shell to change the unpacked data, run in it>
    local dir=$work/case-$1
    mkdir -p "$dir/data"
    tar -xzf "$latest" -C "$dir/data"
    (cd "$dir/data" && eval "$3")
    tar -czf "$dir/a.tar.gz" -C "$dir/data" .
    sha256sum "$dir/a.tar.gz" >"$dir/a.tar.gz.sha256"
    status=0
    CONCHD=$2 "$deploy/conch-restore.sh" "$dir/a.tar.gz" "$dir/scratch" >"$dir/out" 2>&1 || status=$?
}
# name | what is done to the data | what the drill says
while IFS='|' read -r name change want; do
    drill_case "$name" "$work/bin/conchd-v0.0.1" "$change"
    [ "$status" -ne 0 ] || fail "drill with $name passed"
    grep -qF "conch-restore: FAIL: $want" "$work/case-$name/out" ||
        fail "drill with $name: wrong reason: $(cat "$work/case-$name/out")"
done <<CASES
dm-missing|rm $dm_blob|1 of 2 files are bad: 1 missing, 0 with the wrong size or SHA-256
dm-truncated|truncate -s 100 $dm_blob|1 of 2 files are bad: 0 missing, 1 with the wrong size or SHA-256
dm-changed|head -c 4000 /dev/zero >$dm_blob|1 of 2 files are bad: 0 missing, 1 with the wrong size or SHA-256
channel-missing|rm $channel_blob|1 of 2 files are bad: 1 missing, 0 with the wrong size or SHA-256
both-bad|rm $dm_blob && truncate -s 100 $channel_blob|2 of 2 files are bad: 1 missing, 1 with the wrong size or SHA-256
CASES
drill_case removed "$work/bin/conchd-v0.0.1" \
    "sqlite3 conch.db 'DELETE FROM dm_files; DELETE FROM files' && rm $dm_blob $channel_blob"
[ "$status" -eq 0 ] && grep -q '^files:  *0, ' "$work/case-removed/out" ||
    fail "the drill asked for removed files: $(cat "$work/case-removed/out")"
# A database from before direct messages. The rest of the drill would need a
# whole database of that age, so this case stops at conchd restore.
drill_case old-database "$work/bin/conchd-norestore" "sqlite3 conch.db 'DROP TABLE dm_files'"
grep -q '^files:  *1, ' "$work/case-old-database/out" && grep -q 'conchd restore failed' "$work/case-old-database/out" ||
    fail "the drill did not check a database without dm_files: $(cat "$work/case-old-database/out")"
ok "a missing or changed file of a channel or a direct message fails the drill; a removed one does not"

# A file can disappear after the database snapshot when its pending upload
# expires or its room is purged (issue #3808). The tar stand-in deletes the
# channel file and its live row once, between the snapshot and the archive.
# A new snapshot no longer has the row, so the second archive passes the drill.
# A clean backup takes one snapshot; a file whose row remains takes three and
# is kept with a warning, but the drill still refuses it.
mkdir "$work/backup-race-bin"
cat >"$work/backup-race-bin/tar" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" = -czf ]; then
    printf 'create\n' >>"$CONCH_TEST_TAR_CALLS"
    if [ -n "${CONCH_TEST_DELETE_ONCE:-}" ] && [ ! -e "$CONCH_TEST_DELETE_ONCE" ]; then
        : >"$CONCH_TEST_DELETE_ONCE"
        rm -- "$CONCH_TEST_DELETE_BLOB"
        sqlite3 -cmd '.timeout 10000' "$CONCH_TEST_DELETE_DB" \
            "DELETE FROM files WHERE sha256 = '$CONCH_TEST_DELETE_SUM'"
    fi
fi
exec "$CONCH_TEST_REAL_TAR" "$@"
STANDIN
chmod +x "$work/backup-race-bin/tar"
real_tar=$(command -v tar)
PATH="$work/backup-race-bin:$PATH" CONCH_TEST_REAL_TAR="$real_tar" \
    CONCH_TEST_TAR_CALLS="$work/clean-tar.calls" CONCH_BACKUP_DIR="$work/clean-backups" \
    "$deploy/conch-backup.sh" alpha --local-only >"$work/clean-backup.out" 2>&1 ||
    { cat "$work/clean-backup.out" >&2; fail "a clean backup with the tar stand-in failed"; }
[ "$(wc -l <"$work/clean-tar.calls")" -eq 1 ] || fail "a clean backup did not take exactly one snapshot"
ok "a backup with nothing missing takes one snapshot"

PATH="$work/backup-race-bin:$PATH" CONCH_TEST_REAL_TAR="$real_tar" \
    CONCH_TEST_TAR_CALLS="$work/race-tar.calls" CONCH_BACKUP_DIR="$work/race-backups" \
    CONCH_TEST_DELETE_ONCE="$work/delete-once" CONCH_TEST_DELETE_BLOB="$data_root/alpha/$channel_blob" \
    CONCH_TEST_DELETE_DB="$data_root/alpha/conch.db" CONCH_TEST_DELETE_SUM="$channel_sum" \
    "$deploy/conch-backup.sh" alpha --local-only >"$work/race-backup.out" 2>&1 ||
    { cat "$work/race-backup.out" >&2; fail "a backup with a file deleted during it failed"; }
race_archive=$(ls -1 "$work/race-backups"/alpha/conch-alpha-*.tar.gz | head -n 1)
CONCHD="$work/bin/conchd-v0.0.1" "$deploy/conch-restore.sh" "$race_archive" "$work/race-scratch" >"$work/race-restore.out" 2>&1 ||
    { cat "$work/race-restore.out" >&2; fail "the drill refused an archive retried after a file was deleted"; }
[ "$(wc -l <"$work/race-tar.calls")" -eq 2 ] || fail "a file deleted during backup did not cause exactly one retry"
ok "a file and its row deleted between the database snapshot and tar: one retry, drill passes"

rm "$data_root/alpha/$dm_blob"
PATH="$work/backup-race-bin:$PATH" CONCH_TEST_REAL_TAR="$real_tar" \
    CONCH_TEST_TAR_CALLS="$work/missing-tar.calls" CONCH_BACKUP_DIR="$work/missing-backups" \
    "$deploy/conch-backup.sh" alpha --local-only >"$work/missing-backup.out" 2>"$work/missing-backup.err" ||
    { cat "$work/missing-backup.out" "$work/missing-backup.err" >&2; fail "a backup with a really missing file failed"; }
[ "$(wc -l <"$work/missing-tar.calls")" -eq 3 ] || fail "a really missing file did not stop after three snapshots"
grep -q '1 file named by the database is missing from the archive' "$work/missing-backup.err" ||
    fail "the backup did not name the number of missing files on stderr: $(cat "$work/missing-backup.err")"
grep -q 'keeping the archive after 3 tries' "$work/missing-backup.err" ||
    fail "the backup did not say it kept the archive after three tries: $(cat "$work/missing-backup.err")"
missing_archive=$(ls -1 "$work/missing-backups"/alpha/conch-alpha-*.tar.gz | head -n 1)
[ -f "$missing_archive" ] && [ -f "$missing_archive.sha256" ] || fail "a really missing file left no archive and checksum"
if CONCHD="$work/bin/conchd-v0.0.1" "$deploy/conch-restore.sh" "$missing_archive" "$work/missing-scratch" >"$work/missing-restore.out" 2>&1; then
    fail "the drill accepted an archive with a really missing file"
fi
grep -q '1 of 1 files are bad: 1 missing, 0 with the wrong size or SHA-256' "$work/missing-restore.out" ||
    fail "the drill refused the really missing file for the wrong reason: $(cat "$work/missing-restore.out")"
ok "a really missing file: three snapshots, archive kept with a warning, drill refuses it"

# A tampered archive, a missing checksum and a used scratch directory are refused.
cp "$latest" "$work/tampered.tar.gz"
cp "$latest.sha256" "$work/tampered.tar.gz.sha256"
printf 'x' >>"$work/tampered.tar.gz"
if CONCHD=$work/bin/conchd-v0.0.1 "$deploy/conch-restore.sh" "$work/tampered.tar.gz" "$work/scratch2" >"$work/t.out" 2>&1; then
    fail "a tampered archive was restored"
fi
grep -q 'SHA-256 mismatch' "$work/t.out" || fail "tampered archive: wrong reason: $(cat "$work/t.out")"
if CONCHD=$work/bin/conchd-v0.0.1 "$deploy/conch-restore.sh" "$latest" "$work/scratch" >"$work/u.out" 2>&1; then
    fail "a non-empty scratch directory was accepted"
fi
ok "tampered archive and used scratch directory refused"

kill "${pids[@]}" 2>/dev/null || true
wait "${pids[@]}" 2>/dev/null || true
pids=()

# --- upgrade and rollback -----------------------------------------------------

opt=$work/opt etc=$work/etc rel=$work/release up_data=$work/updata
mkdir -p "$opt/releases/v0.0.1" "$etc" "$rel/v0.0.2" "$work/pids" "$up_data/beta" "$work/systemd"
synced_bin=$opt/bin
mkdir "$synced_bin"
cp "$deploy"/{conch-upgrade,conch-backup,list-instances,instance-class,staging-resources}.sh "$synced_bin"
unit=$synced_bin/conchd@.service
install -m 0644 "$deploy/conchd@.service" "$unit"
sha256sum <"$unit" | cut -d' ' -f1 >"$unit.sha256"
chmod 0644 "$unit.sha256"
printf 'production\n' >"$etc/environment"
chmod 0644 "$etc/environment"
mkdir "$work/marker-tools"
# The fixture is unprivileged; only its marker's owner stands in for root.
cat >"$work/marker-tools/stat" <<'STANDIN'
#!/usr/bin/env bash
if [ "$*" = "-c %u:%a -- $CONCH_ETC/environment" ]; then
    mode=$(/usr/bin/stat -c %a -- "$CONCH_ETC/environment") || exit 1
    printf '0:%s\n' "$mode"
else
    exec /usr/bin/stat "$@"
fi
STANDIN
chmod +x "$work/marker-tools/stat"
install -m 0755 "$work/bin/conchd-v0.0.1" "$opt/releases/v0.0.1/conchd"
ln -s "$opt/releases/v0.0.1" "$opt/current"
# Start on the legacy unit, then switch the stand-in to the real unit's path.
printf '%s\n' '/opt/conch/current/conchd' >"$work/exec-start"
cp "$work/bin/conchd-v0.0.2" "$rel/v0.0.2/conchd_v0.0.2_linux_$arch"
(cd "$rel/v0.0.2" && sha256sum "./conchd_v0.0.2_linux_$arch" >checksums.txt)
upgrade_sha=$(cut -d' ' -f1 "$rel/v0.0.2/checksums.txt")
journal=$opt/state/deploys.jsonl

# A stand-in for systemctl that runs the instance as a child of this test.
# Every call except the read-only ExecStart query is logged, so a test can
# say nothing was stopped. Units other
# than conchd@<instance> are only logged; reload or restart of one fails
# once if $work/fail-reload-<unit> or $work/fail-restart-<unit> exists. Once
# each: $work/fail-start-conchd@<i> starts a process that never answers, and
# $work/fail-stop-conchd@<i> makes a stop fail and leave it running. Starting
# conch-backup@<i>.timer makes $work/upbackups/<i>, as a backup at once would.
cat >"$work/systemctl" <<EOF
#!/usr/bin/env bash
set -euo pipefail
[ "\$1" = show ] || echo "\$*" >>"$work/systemctl.calls"
verb=\$1
shift
quiet=0
if [ "\${1:-}" = --quiet ]; then quiet=1; shift; fi
unit=\${1:-}
inst=""
case "\$unit" in conchd@*) inst=\${unit#conchd@} ;; esac
pidfile=$work/pids/\$inst
case "\$verb" in
stop)
    if [ -e "$work/fail-stop-\$unit" ]; then rm -f "$work/fail-stop-\$unit"; exit 1; fi
    if [ -n "\$inst" ] && [ -f "\$pidfile" ]; then
        pid=\$(cat "\$pidfile")
        if kill "\$pid" 2>/dev/null; then was="was still running"; else was="had already exited"; fi
        echo "stand-in systemctl stop: conchd@\$inst \$was" >>"$work/\$inst.notes"
        for _ in \$(seq 1 100); do kill -0 "\$pid" 2>/dev/null || break; sleep 0.1; done
        rm -f "\$pidfile"
    fi ;;
start)
    if [ -n "\$inst" ] && [ -e "$work/fail-start-\$unit" ]; then
        rm -f "$work/fail-start-\$unit"
        nohup sleep 300 </dev/null >/dev/null 2>&1 &
        echo \$! >"\$pidfile"
    elif [ -n "\$inst" ]; then
        if [ -f "\$pidfile" ] && kill -0 "\$(cat "\$pidfile")" 2>/dev/null; then
            echo "conchd@\$inst was started a second time" >&2
            exit 1
        fi
        set -a; . "$etc/\$inst.env"; set +a
        # For report_instances: the port, and who was on it before the start.
        port=\${CONCHD_LISTEN:-}
        port=\${port##*:}
        echo "\$inst \$port" >>"$work/started"
        held=\$(ss -Htanp "sport = :\$port" 2>&1) || true
        if [ -n "\$held" ]; then
            printf 'sockets on port %s when conchd@%s was started (a TIME-WAIT of its own last run is harmless):\n%s\n' \
                "\$port" "\$inst" "\$held" >>"$work/\$inst.notes"
        fi
        exec_start=\$(cat "$work/exec-start")
        exec_start=\${exec_start//%i/\$inst}
        # nohup: a stand-in for a unit, so the end of a test terminal (script) does not hang it up
        nohup "$opt/\${exec_start#/opt/conch/}" serve --no-web </dev/null >>"$work/\$inst.log" 2>&1 &
        echo \$! >"\$pidfile"
    else
        case "\$unit" in
        conch-backup@*.timer)
            b=\${unit#conch-backup@}
            mkdir -p "$work/upbackups/\${b%.timer}" ;;
        esac
    fi ;;
is-active)
    if [ -n "\$inst" ] && [ -f "\$pidfile" ] && kill -0 "\$(cat "\$pidfile")" 2>/dev/null; then
        if [ "\$quiet" = 0 ]; then echo active; fi
    else
        if [ "\$quiet" = 0 ]; then echo inactive; fi
        exit 3
    fi ;;
daemon-reload)
    [ -L "$opt/current" ] && [ -L "$opt/instances/beta/current" ] && [ -L "$opt/instances/peer/current" ] ||
        { echo "migration reloaded before seeding both pointers or removed the legacy link too early" >&2; exit 1; }
    sed -n 's/^ExecStart=\([^ ]*\) serve$/\1/p' "$work/systemd/conchd@.service" >"$work/exec-start" ;;
show)
    exec_start=\$(cat "$work/exec-start")
    inst=\${3#conchd@}
    exec_start=\${exec_start//%i/\$inst}
    printf '{ path=%s ; argv[]=%s serve ; }\n' "\$exec_start" "\$exec_start" ;;
reload) if [ -e "$work/fail-reload-\$unit" ]; then rm -f "$work/fail-reload-\$unit"; exit 1; fi ;;
restart)
    if [ -e "$work/fail-restart-\$unit" ]; then rm -f "$work/fail-restart-\$unit"; exit 1; fi
    if [ -n "\$inst" ]; then
        "\$0" stop "\$unit"
        "\$0" start "\$unit"
    fi ;;
enable) mkdir -p "$work/enabled" && touch "$work/enabled/\$unit" ;;
disable)
    if [ -e "$work/fail-disable-\$unit" ]; then rm -f "$work/fail-disable-\$unit"; exit 1; fi
    rm -f "$work/enabled/\$unit" ;;
is-enabled)
    case "\$unit" in conch-backup@*.service) echo static; exit 0 ;; esac
    if [ -e "$work/enabled/\$unit" ]; then echo enabled; else echo disabled; exit 1; fi ;;
*) exit 2 ;;
esac
EOF
chmod +x "$work/systemctl"

btoken=$("$opt/current/conchd" bootstrap-operator --data "$up_data/beta" --name tester)
# The instance's port is in its env file, because the upgrade restarts it on the
# same address, so it cannot be port 0. Try a port from a range each run picks
# at random. A conchd that fails to bind exits without printing its address and
# the next port is tried; the port is ours once our own conchd printed it.
bport=""
for _ in 1 2 3 4 5 6 7 8; do
    pick_port 1
    cand=$picked
    printf 'CONCHD_DATA=%s\nCONCHD_LISTEN=127.0.0.1:%s\n' "$up_data/beta" "$cand" >"$etc/beta.env"
    : >"$work/beta.log"
    "$work/systemctl" start conchd@beta
    if wait_listening "$(cat "$work/pids/beta")" "$work/beta.log" >/dev/null; then bport=$cand; break; fi
    "$work/systemctl" stop conchd@beta
done
[ -n "$bport" ] || { cat "$work/beta.log" >&2; fail "beta did not bind a port in 8 tries; see $work/beta.log"; }
wait_health "$bport" || fail "beta did not start; see $work/beta.log"
api "$bport" "$btoken" POST /v0/channels -H 'Content-Type: application/json' -d '{"name":"ops"}' >/dev/null
post() { api "$bport" "$btoken" POST /v2/channels/ops/messages -H 'Content-Type: application/json' -d "{\"body\":\"$1\"}" >/dev/null; }
has() { api "$bport" "$btoken" GET /v2/channels/ops/messages | grep -- "$1" >/dev/null; }
version() { curl -fsS "http://127.0.0.1:$bport/healthz" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p'; }
post "before upgrade"

upgrade_script() { # args to conch-upgrade.sh
    SYSTEMCTL=$work/systemctl CONCH_OPT=$opt CONCH_ETC=$etc CONCH_DATA_ROOT=$up_data CONCH_BACKUP_DIR=$work/upbackups \
        PATH=$work/marker-tools:$PATH CONCH_RELEASE_URL=file://$rel CONCH_SYSTEMD_DIR=$work/systemd "$synced_bin/conch-upgrade.sh" "$@"
}

up() {
    if [[ $1 = --rollback || $1 = --migrate-pointers ]]; then upgrade_script "$@"
    else upgrade_script --verified-sha256 "$upgrade_sha" --operator deploy.tester "$@"
    fi
}

deployment_snapshot() {
    find "$opt" "$work/systemd" "$work/pids" -printf '%p\t%y\t%l\n' | sort
    for f in "$opt/state/beta" "$journal" "$work/systemd/conchd@.service" "$work/systemctl.calls"; do
        if [ -f "$f" ]; then sha256sum -- "$f"; fi
    done
    if [ -d "$work/upbackups" ]; then
        find "$work/upbackups" -printf '%p\t%y\t%l\t%s\n' | sort
    fi
}
refuses_deployment() { # <error fragment> <up arguments>...
    local reason=$1 before running
    shift
    before=$(deployment_snapshot)
    running=$(version)
    if up "$@" >"$work/refused.out" 2>&1; then fail "$* accepted an unsafe deployment"; fi
    grep -qF -- "$reason" "$work/refused.out" || fail "$*: expected $reason: $(cat "$work/refused.out")"
    [ "$(deployment_snapshot)" = "$before" ] && [ "$(version)" = "$running" ] ||
        fail "$* changed the droplet before refusing: $(cat "$work/refused.out")"
}

# A second instance starts on the shared pointer. Resume a partially seeded
# host, then reload the unit and check each restarted instance.
mkdir -m 0700 "$up_data/peer"
peer_token=$("$opt/current/conchd" bootstrap-operator --data "$up_data/peer" --name tester)
peer_port=""
for _ in 1 2 3 4 5 6 7 8; do
    pick_port 1 "$bport"
    cand=$picked
    printf 'CONCHD_DATA=%s\nCONCHD_LISTEN=127.0.0.1:%s\n' "$up_data/peer" "$cand" >"$etc/peer.env"
    : >"$work/peer.log"
    "$work/systemctl" start conchd@peer
    if wait_listening "$(cat "$work/pids/peer")" "$work/peer.log" >/dev/null; then peer_port=$cand; break; fi
    "$work/systemctl" stop conchd@peer
done
[ -n "$peer_port" ] && wait_health "$peer_port" || fail "peer could not start"
api "$peer_port" "$peer_token" POST /v0/channels -H 'Content-Type: application/json' -d '{"name":"ops"}' >/dev/null
peer_post() { api "$peer_port" "$peer_token" POST /v2/channels/ops/messages -H 'Content-Type: application/json' -d "{\"body\":\"$1\"}" >/dev/null; }
peer_post "before pointer migration"
beta_pointer=$opt/instances/beta/current
peer_pointer=$opt/instances/peer/current
# Simulate interruption before the second pointer was published.
mkdir -p "${beta_pointer%/*}" "${peer_pointer%/*}"
ln -s "$opt/releases/v0.0.1" "$beta_pointer"
ln -s "$opt/releases/v0.0.1" "$peer_pointer.new"
refuses_deployment "$peer_pointer is missing or invalid" v0.0.2 beta
refuses_deployment "$peer_pointer is missing or invalid" --rollback beta

# A resumed cutover refuses a different seed and names both releases.
mkdir "$opt/releases/other"
ln "$opt/releases/v0.0.1/conchd" "$opt/releases/other/conchd"
ln -sfnT "$opt/releases/other" "$beta_pointer"
refuses_deployment "names other, but $opt/current names v0.0.1" --migrate-pointers
ln -sfnT "$opt/releases/v0.0.1" "$beta_pointer"
rm -r "$opt/releases/other"

# The reviewed copy includes the unprivileged user and the sandbox settings.
cp "$unit.sha256" "$work/unit.sha256"
sed -i '/^User=/d; /^ProtectSystem=/d' "$unit"
refuses_deployment 'does not match the SHA-256 recorded by conch-server sync' --migrate-pointers
{
    cat "$deploy/conchd@.service"
    printf '%s\n' 'ExecStart=/opt/conch/current/conchd serve'
} >"$unit"
sha256sum <"$unit" | cut -d' ' -f1 >"$unit.sha256"
refuses_deployment 'does not have exactly the per-instance ExecStart' --migrate-pointers
cp "$deploy/conchd@.service" "$unit"
cp "$work/unit.sha256" "$unit.sha256"
refuses_deployment 'usage:' --migrate-pointers "$deploy/conchd@.service"

# A configured instance whose service was deliberately stopped still gets
# a pointer, but the cutover never starts it or probes its health.
sed '/^CONCHD_LISTEN=/d' "$etc/peer.env" >"$etc/idle.env"
beta_inode=$(stat -c %i "$beta_pointer")
old_peer_pid=$(cat "$work/pids/peer")
touch "$work/fail-restart-conchd@peer"
if up --migrate-pointers >"$work/migrate.out" 2>&1; then fail "migration accepted a failed restart"; fi
[ -L "$opt/current" ] && [ "$(readlink "$peer_pointer")" = "$opt/releases/v0.0.1" ] &&
    [ "$(cat "$work/pids/peer")" = "$old_peer_pid" ] || fail "migration lost its seed or did not reach the second restart"
up --migrate-pointers >>"$work/migrate.out" 2>&1 || fail "pointer migration did not resume: $(cat "$work/migrate.out")"
[ "$(stat -c %i "$beta_pointer")" = "$beta_inode" ] && [ "$(readlink "$peer_pointer")" = "$opt/releases/v0.0.1" ] &&
    [ "$(cat "$work/pids/peer")" != "$old_peer_pid" ] && [ ! -L "$opt/current" ] ||
    fail "migration rewrote a seeded pointer, did not restart the peer or retained the legacy pointer"
grep -q 'beta is healthy on v0.0.1 after the pointer migration' "$work/migrate.out" &&
    grep -q 'peer is healthy on v0.0.1 after the pointer migration' "$work/migrate.out" ||
    fail "migration did not check both instance health endpoints"
cmp -s "$unit" "$work/systemd/conchd@.service" || fail "migration installed a different unit"
grep -q 'conchd@idle is inactive; skipping restart' "$work/migrate.out" &&
    [ "$(readlink "$opt/instances/idle/current")" = "$opt/releases/v0.0.1" ] &&
    ! grep -Eq '^(start|restart) conchd@idle$' "$work/systemctl.calls" ||
    fail "migration did not leave the inactive instance stopped"
rm "$etc/idle.env" "$opt/instances/idle/current"
rmdir "$opt/instances/idle"
calls=$(wc -l <"$work/systemctl.calls")
up --migrate-pointers >>"$work/migrate.out" 2>&1 || fail "completed pointer migration was not repeatable"
[ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] || fail "a completed migration restarted a service"
peer_calls=$calls
peer_pid=$(cat "$work/pids/peer")
peer_unchanged() {
    [ "$(readlink "$peer_pointer")" = "$opt/releases/v0.0.1" ] && [ "$(cat "$work/pids/peer")" = "$peer_pid" ] ||
        fail "a beta deployment changed the peer's pointer or process"
    curl -fsS "http://127.0.0.1:$peer_port/healthz" | jq -e '.version == "v0.0.1" and .db == "ok"' >/dev/null ||
        fail "the peer is no longer serving its original release"
    peer_post "$1"
    [ "$(sqlite3 "$up_data/peer/conch.db" "SELECT count(*) FROM messages WHERE body = '$1'")" = 1 ] ||
        fail "the peer lost a write: $1"
}
peer_unchanged "after pointer migration"
ok "pointer migration: mismatched seeds and unsafe units are refused unchanged; active instances resume healthy, the inactive instance stays stopped, and the legacy link is removed"

# A release that does not match checksums.txt is refused before anything changes.
mkdir -p "$rel/v0.0.9"
printf 'not a binary' >"$rel/v0.0.9/conchd_v0.0.9_linux_$arch"
(cd "$rel/v0.0.9" && printf '%s  ./conchd_v0.0.9_linux_%s\n' "$(printf 'something else' | sha256sum | cut -d' ' -f1)" "$arch" >checksums.txt)
calls=$(wc -l <"$work/systemctl.calls")
if up v0.0.9 beta >"$work/bad.out" 2>&1; then fail "a release that fails its checksum was installed"; fi
grep -q 'does not match checksums.txt' "$work/bad.out" || fail "bad checksum: wrong reason: $(cat "$work/bad.out")"
[ ! -e "$opt/releases/v0.0.9" ] && [ ! -e "$opt/state" ] && [ ! -e "$work/upbackups" ] &&
    [ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] || fail "a refused checksum attempted to deploy"
[ "$(readlink "$beta_pointer")" = "$opt/releases/v0.0.1" ] && [ "$(version)" = v0.0.1 ] || fail "a refused upgrade changed the install"
ok "upgrade: checksum mismatch refused, nothing changed"

if upgrade_script v0.0.2 beta >"$work/bad.out" 2>&1; then fail "the upgrade went ahead without a verified digest"; fi
if upgrade_script --verified-sha256 aabb v0.0.2 beta >"$work/bad.out" 2>&1; then fail "the upgrade accepted a malformed digest"; fi
grep -q '64 hexadecimal characters' "$work/bad.out" || fail "malformed digest: wrong reason: $(cat "$work/bad.out")"
if upgrade_script --verified-sha256 "$upgrade_sha" --operator 'bad"name' v0.0.2 beta >"$work/bad.out" 2>&1; then
    fail "the upgrade accepted an operator who could inject JSON"
fi
grep -q 'invalid deploying operator' "$work/bad.out" || fail "bad operator: wrong reason: $(cat "$work/bad.out")"
if upgrade_script --verified-sha256 "$upgrade_sha" --verified-by 'other"verifier' v0.0.2 beta >"$work/bad.out" 2>&1; then
    fail "the upgrade accepted an unknown verifier"
fi
grep -q -- '--verified-by must be workstation or operator-supplied' "$work/bad.out" ||
    fail "bad verifier: wrong reason: $(cat "$work/bad.out")"
[ ! -e "$opt/releases/v0.0.2" ] && [ ! -e "$opt/state" ] && [ ! -e "$work/upbackups" ] &&
    [ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] || fail "unverified upgrade arguments changed the droplet"
ok "upgrade: missing or malformed attestation digest, unsafe operator and unknown verifier refused before deployment"

# A pre-upgrade backup that is missing, or does not match its .sha256, stops
# the upgrade before any instance is stopped, and the error says what to do.
cat >"$work/nobackup.sh" <<'STANDIN'
#!/bin/sh
# stand-in for conch-backup.sh that says it backed up and wrote nothing
echo "conch-backup: pre-upgrade backup, kept on this host only"
STANDIN
badsum_archive=$work/upbackups/beta/pre-upgrade-v0.0.2-beta-20000101T000000Z.tar.gz
cat >"$work/badsum.sh" <<STANDIN
#!/bin/sh
# stand-in for conch-backup.sh whose archive does not match its .sha256
mkdir -p "$work/upbackups/beta"
printf 'not an archive' >"$badsum_archive"
printf '%s  %s\n' "\${CONCH_TEST_BACKUP_DIGEST:-0000000000000000000000000000000000000000000000000000000000000000}" "\$(basename "$badsum_archive")" >"$badsum_archive.sha256"
echo "conch-backup: wrote $badsum_archive (14 bytes)"
STANDIN
chmod +x "$work/nobackup.sh" "$work/badsum.sh"
# Simulate the unprivileged backup check returning a successful but malformed digest.
mkdir "$work/bad-digest-tools"
cat >"$work/bad-digest-tools/sha256sum" <<'STANDIN'
#!/usr/bin/env bash
if [ /proc/$$/fd/0 -ef "$CONCH_TEST_BAD_DIGEST_ARCHIVE" ]; then
    printf '%s  -\n' "$CONCH_TEST_BACKUP_DIGEST"
else
    exec "$CONCH_TEST_REAL_SHA256SUM" "$@"
fi
STANDIN
chmod +x "$work/bad-digest-tools/sha256sum"
bpid=$(cat "$work/pids/beta")
for stand_in in nobackup badsum malformed; do
    calls=$(wc -l <"$work/systemctl.calls")
    case $stand_in in
        nobackup) backup_fixture=nobackup; reason='named no archive, which is not' ;;
        badsum) backup_fixture=badsum; reason='does not match its .sha256' ;;
        malformed) backup_fixture=badsum; reason='returned an invalid SHA-256' ;;
    esac
    backup_path=$PATH backup_digest=""
    if [ "$stand_in" = malformed ]; then
        backup_path=$work/bad-digest-tools:$PATH
        backup_digest='bad"digest'
    fi
    if CONCH_TEST_REAL_SHA256SUM=$(command -v sha256sum) CONCH_TEST_BAD_DIGEST_ARCHIVE=$badsum_archive \
        CONCH_TEST_BACKUP_DIGEST=$backup_digest PATH=$backup_path CONCH_BACKUP_SCRIPT=$work/$backup_fixture.sh \
        up v0.0.2 beta >"$work/$stand_in.out" 2>&1; then
        fail "$stand_in: an upgrade without a good pre-upgrade backup went ahead"
    fi
    grep -q "$reason" "$work/$stand_in.out" || fail "$stand_in: wrong reason: $(cat "$work/$stand_in.out")"
    grep -q 'Nothing was stopped' "$work/$stand_in.out" && grep -q 'run this upgrade again' "$work/$stand_in.out" ||
        fail "$stand_in: the error does not say what to do: $(cat "$work/$stand_in.out")"
    [ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] || fail "$stand_in: systemctl was called: $(tail -n 2 "$work/systemctl.calls")"
    [ "$(cat "$work/pids/beta")" = "$bpid" ] && kill -0 "$bpid" || fail "$stand_in: the instance was stopped"
    [ "$(readlink "$beta_pointer")" = "$opt/releases/v0.0.1" ] && [ "$(version)" = v0.0.1 ] || fail "$stand_in: the install changed"
    [ ! -e "$opt/state/beta" ] || fail "$stand_in: a rollback state was written"
done
rm -f "$badsum_archive" "$badsum_archive.sha256"
jq -es --arg sha "$upgrade_sha" --arg bad "${badsum_archive##*/}" '
    length == 3 and all(.[]; .result == "failed" and .instance == "beta" and .environment == "production"
        and .from_tag == "v0.0.1" and .to_tag == "v0.0.2" and .executable_sha256 == $sha
        and .operator == "deploy.tester" and .verified_by == "operator-supplied"
        and .backup_sha256 == null and .schema_after == null and .healthz == null)
    and map(.backup_filename) == [null, $bad, $bad]
' "$journal" >/dev/null || fail "the failed backup attempts were not recorded correctly: $(cat "$journal")"
ok "upgrade: missing and corrupt pre-upgrade backups and malformed backup digests record failures before anything is stopped"

# The archive path comes from the conch-backup user, who can write anything
# there and a matching .sha256 beside it. A path that is not exactly this
# instance's pre-upgrade archive for this tag, in the backup directory, stops
# the upgrade before anything is stopped, and nothing in it ever runs: the
# rollback record was once sourced by root, so a name holding $(...) or ';'
# ran as root. So does a symlink in place of the archive. PWN is a file the
# payloads would create.
export PWN=$work/pwned
cat >"$work/crafted.sh" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for conch-backup.sh: writes CRAFTED (a symlink to a real file when
# CRAFTED_TARGET is set) with a matching .sha256, and says it wrote it.
set -eu
dir=$(dirname "$CRAFTED") name=$(basename "$CRAFTED")
mkdir -p "$dir"
if [ -n "${CRAFTED_TARGET:-}" ]; then
    mkdir -p "$(dirname "$CRAFTED_TARGET")"
    printf 'an archive' >"$CRAFTED_TARGET"
    ln -sfn "$CRAFTED_TARGET" "$CRAFTED"
else
    printf 'an archive' >"$CRAFTED"
fi
(cd "$dir" && printf '%s  %s\n' "$(sha256sum <"$name" | cut -d' ' -f1)" "$name" >"$name.sha256")
# Escape sequences (clear the screen, set the title), which must not reach
# root's terminal.
printf 'conch-backup: \033[2J\033]0;title\007 on the terminal\n'
echo "conch-backup: wrote $CRAFTED (10 bytes)"
STANDIN
chmod +x "$work/crafted.sh"
good_name="pre-upgrade-v0.0.2-beta-20260101T000000Z.tar.gz"
crafted_cases=(
    "subst|$work/upbackups/beta/pre-upgrade-v0.0.2-beta-x\$(touch \"\$PWN\").tar.gz|"
    "semicolon|$work/upbackups/beta/$good_name;touch \"\$PWN\"|"
    "outside|$work/elsewhere/$good_name|"
    "symlink|$work/upbackups/beta/$good_name|$work/elsewhere/real.tar.gz"
)
for c in "${crafted_cases[@]}"; do
    IFS='|' read -r name path target <<<"$c"
    calls=$(wc -l <"$work/systemctl.calls")
    if CRAFTED=$path CRAFTED_TARGET=$target CONCH_BACKUP_SCRIPT=$work/crafted.sh up v0.0.2 beta >"$work/crafted-$name.out" 2>&1; then
        fail "crafted $name: the upgrade accepted $path"
    fi
    case $name in
        symlink) reason='is a symlink' ;;
        *) reason='which is not' ;;
    esac
    grep -q "$reason" "$work/crafted-$name.out" || fail "crafted $name: wrong reason: $(cat "$work/crafted-$name.out")"
    [ ! -e "$PWN" ] || fail "crafted $name: the payload in the archive name ran"
    grep -q 'on the terminal' "$work/crafted-$name.out" || fail "crafted $name: the backup step's output was not shown"
    if LC_ALL=C grep -q $'[\x01-\x08\x0b-\x1f\x7f]' "$work/crafted-$name.out"; then
        fail "crafted $name: a control character from the backup step reached the terminal"
    fi
    [ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] || fail "crafted $name: systemctl was called"
    [ "$(cat "$work/pids/beta")" = "$bpid" ] && kill -0 "$bpid" || fail "crafted $name: the instance was stopped"
    [ ! -e "$opt/state/beta" ] || fail "crafted $name: a rollback state was written"
    rm -f "$path" "$path.sha256"
done
rm -rf "${work:?}/elsewhere"
for f in "$work"/upbackups/beta/* "$work"/upbackups/beta/.[!.]*; do
    [ ! -e "$f" ] && [ ! -L "$f" ] || fail "the crafted cases left $f behind"
done
ok "upgrade: a crafted archive path (\$(...), ';', outside the backup directory) or a symlinked archive is refused, nothing in it runs, and the step's escape sequences are stripped"

# Pre-upgrade backups are kept by count (3), whatever their age, and the
# nightly retention by age does not touch them.
mkdir -p "$work/upbackups/beta"
for d in 1 2 3; do
    f=$work/upbackups/beta/pre-upgrade-v0.0.0-beta-1999010${d}T000000Z.tar.gz
    touch -d "2000-01-0$d" "$f" "$f.sha256"
done
up v0.0.2 beta >"$work/up1.out" 2>&1 || { cat "$work/up1.out" >&2; fail "upgrade failed"; }
[ "$(version)" = v0.0.2 ] || fail "after the upgrade /healthz says $(version)"
has 'before upgrade' || fail "the upgrade lost a message"
peer_unchanged "during beta canary"
if [ -e "$work/upbackups/peer" ] || [ -e "$opt/state/peer" ]; then fail "a named upgrade backed up or recorded its peer"; fi
cp "$opt/state/beta" "$work/first-upgrade.state"
cp "$journal" "$work/first-upgrade.journal"
calls=$(wc -l <"$work/systemctl.calls")
up v0.0.2 beta >"$work/up-repeat.out" 2>&1 || fail "repeated upgrade failed: $(cat "$work/up-repeat.out")"
cmp -s "$opt/state/beta" "$work/first-upgrade.state" && cmp -s "$journal" "$work/first-upgrade.journal" &&
    [ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] || fail "an upgrade to the current version changed rollback state, journal or service"
ok "upgrade: /healthz reports v0.0.2, data intact and the peer keeps serving; repeating the tag keeps rollback state"

# Upgrade and rollback both refuse unsafe pointers, directories, names,
# or a legacy unit even after the migration link has been removed.
refuses_upgrade_and_rollback() { # <error fragment> [instance]
    refuses_deployment "$1" v0.0.2 "${2:-beta}"
    refuses_deployment "$1" --rollback "${2:-beta}"
}
printf '%s\n' '/opt/conch/current/conchd' >"$work/exec-start"
refuses_upgrade_and_rollback 'does not use its own release pointer'
printf '%s\n' '/opt/conch/instances/%i/current/conchd' >"$work/exec-start"
refuses_upgrade_and_rollback 'bad instance name' '../beta'

ln -s "$opt/releases/v0.0.2" "$opt/releases/alias"
mkdir "$work/non-release"
ln "$opt/releases/v0.0.2/conchd" "$work/non-release/conchd"
for invalid_target in "$opt/releases/alias" "$work/non-release"; do
    ln -sfnT "$invalid_target" "$beta_pointer"
    refuses_upgrade_and_rollback "$beta_pointer does not point directly at an installed release"
    ln -sfnT "$opt/releases/v0.0.2" "$beta_pointer"
    ln -s "$invalid_target" "$opt/current"
    refuses_upgrade_and_rollback "$opt/current does not point directly at an installed release"
    refuses_deployment "$opt/current does not point directly at an installed release" --migrate-pointers
    rm "$opt/current"
done
rm "$opt/releases/alias"

for invalid_dir in "${beta_pointer%/*}" "$opt/instances"; do
    mv "$invalid_dir" "$invalid_dir.saved"
    ln -s "$invalid_dir.saved" "$invalid_dir"
    refuses_upgrade_and_rollback "$invalid_dir"
    refuses_deployment "$invalid_dir" --migrate-pointers
    rm "$invalid_dir"
    mv "$invalid_dir.saved" "$invalid_dir"
done
ok "upgrade and rollback: traversal names, unsafe pointers and directories, and a legacy unit without the legacy link are refused before changes"

# A successful upgrade cleans up a leftover legacy link once the converted
# unit is loaded and every env file has a pointer. A half-migrated host is
# refused even when the selected instance has a valid rollback record.
ln -s "$opt/releases/v0.0.1" "$opt/current"
mv "$peer_pointer" "$peer_pointer.saved"
refuses_upgrade_and_rollback "$peer_pointer is missing or invalid"
mv "$peer_pointer.saved" "$peer_pointer"
up v0.0.2 beta >"$work/up-legacy.out" 2>&1 || fail "upgrade could not clean up the legacy pointer: $(cat "$work/up-legacy.out")"
[ ! -L "$opt/current" ] || fail "upgrade left the legacy link after every instance had a pointer"
mv "$peer_pointer" "$peer_pointer.saved"
refuses_upgrade_and_rollback "$peer_pointer is missing or invalid"
mv "$peer_pointer.saved" "$peer_pointer"
ok "upgrade and rollback: a half-migrated host is refused unchanged; upgrade cleans up a valid leftover legacy link after all instances are converted"

pre=$(ls -1 "$work"/upbackups/beta/pre-upgrade-v0.0.2-beta-*.tar.gz)
[ -f "$pre" ] && [ -f "$pre.sha256" ] || fail "no pre-upgrade-v0.0.2-beta-* archive"
grep -qx "backup_before=$pre" "$opt/state/beta" || fail "the rollback state does not name $pre"
[ ! -e "$work/upbackups/beta/pre-upgrade-v0.0.0-beta-19990101T000000Z.tar.gz" ] || fail "the oldest of four pre-upgrade backups was kept"
[ -e "$work/upbackups/beta/pre-upgrade-v0.0.0-beta-19990102T000000Z.tar.gz" ] || fail "a pre-upgrade backup within the newest three was removed"
CONCH_DATA_ROOT=$up_data CONCH_BACKUP_DIR=$work/upbackups "$deploy/conch-backup.sh" beta --local-only >/dev/null 2>&1 ||
    fail "a nightly backup of beta failed"
[ -e "$work/upbackups/beta/pre-upgrade-v0.0.0-beta-19990102T000000Z.tar.gz" ] || fail "the nightly retention removed a pre-upgrade backup"
ok "pre-upgrade backup: its own name, kept by count, untouched by the nightly retention"

cp "$pre.sha256" "$work/valid-pre-upgrade.sha256"
printf '%s  %s\n' 'bad"digest' "${pre##*/}" >"$pre.sha256"
calls=$(wc -l <"$work/systemctl.calls")
if CONCH_TEST_REAL_SHA256SUM=$(command -v sha256sum) CONCH_TEST_BAD_DIGEST_ARCHIVE=$pre \
    CONCH_TEST_BACKUP_DIGEST='bad"digest' PATH=$work/bad-digest-tools:$PATH \
    up --rollback beta >"$work/rb-bad-digest.out" 2>&1; then
    fail "a rollback went ahead with a malformed backup digest"
fi
mv "$work/valid-pre-upgrade.sha256" "$pre.sha256"
grep -q 'returned an invalid SHA-256. Nothing was stopped' "$work/rb-bad-digest.out" ||
    fail "rollback with a malformed digest: $(cat "$work/rb-bad-digest.out")"
[ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] && [ "$(version)" = v0.0.2 ] || fail "the malformed digest interrupted service"
tail -n 1 "$journal" | jq -e '.instance == "beta" and .result == "failed" and .backup_sha256 == null' >/dev/null ||
    fail "the rollback did not record a failure for the malformed digest"
ok "rollback: a malformed backup digest records a failure before anything is stopped"

# The rollback record is parsed, never sourced: a line it does not write, a
# value that is not what the upgrade wrote, or a key twice is refused before
# anything is stopped, and nothing in it runs.
cp "$opt/state/beta" "$work/state.good"
grep -qx 'upgrade_tag=v0.0.2' "$work/state.good" || fail "the rollback state does not name the tag: $(cat "$work/state.good")"
# shellcheck disable=SC2016 # the payloads are literal
inject() { # <case>: write an altered rollback record for beta
    case $1 in
        extra-line) { cat "$work/state.good"; printf '%s\n' 'x=$(touch "$PWN")'; } ;;
        bare-command) { cat "$work/state.good"; printf '%s\n' 'touch "$PWN"'; } ;;
        value-subst) sed 's/^backup_before=\(.*\)$/backup_before=\1$(touch "$PWN")/' "$work/state.good" ;;
        value-semicolon) sed 's/^previous_tag=\(.*\)$/previous_tag=\1;touch "$PWN"/' "$work/state.good" ;;
        other-archive) sed "s|^backup_before=.*|backup_before=$work/elsewhere/pre-upgrade-v0.0.2-beta-20260101T000000Z.tar.gz|" "$work/state.good" ;;
        twice) { cat "$work/state.good"; grep '^previous_tag=' "$work/state.good"; } ;;
    esac >"$opt/state/beta"
}
for c in extra-line bare-command value-subst value-semicolon other-archive twice; do
    inject "$c"
    calls=$(wc -l <"$work/systemctl.calls")
    if up --rollback beta >"$work/inject-$c.out" 2>&1; then fail "injected state ($c): the rollback went ahead"; fi
    grep -q 'refusing it. Nothing was stopped.' "$work/inject-$c.out" || fail "injected state ($c): wrong reason: $(cat "$work/inject-$c.out")"
    [ ! -e "$PWN" ] || fail "injected state ($c): a command in the rollback record ran"
    [ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] && [ "$(version)" = v0.0.2 ] || fail "injected state ($c): the instance was stopped or changed"
done
cp "$work/state.good" "$opt/state/beta"
ok "rollback: a rollback record with an injected line or value is refused, and nothing in it runs"

# The existing record would otherwise let rollback take v0.0.2 back to
# v0.0.1. Make the state directory read-only during an attempt at v0.0.3.
mkdir "$rel/v0.0.3"
cp "$rel/v0.0.2/conchd_v0.0.2_linux_$arch" "$rel/v0.0.3/conchd_v0.0.3_linux_$arch"
(cd "$rel/v0.0.3" && sha256sum "./conchd_v0.0.3_linux_$arch" >checksums.txt)
calls=$(wc -l <"$work/systemctl.calls")
bpid=$(cat "$work/pids/beta")
chmod 0500 "$opt/state"
status=0
up v0.0.3 beta >"$work/state-write-failed.out" 2>&1 || status=$?
chmod 0700 "$opt/state"
[ "$status" -ne 0 ] && grep -qF "could not write $opt/state/beta.new. Nothing was stopped." "$work/state-write-failed.out" ||
    fail "upgrade with a read-only state directory: $(cat "$work/state-write-failed.out")"
cmp -s "$work/state.good" "$opt/state/beta" && [ "$(readlink "$beta_pointer")" = "$opt/releases/v0.0.2" ] &&
    [ "$(version)" = v0.0.2 ] && [ "$(cat "$work/pids/beta")" = "$bpid" ] &&
    [ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] ||
    fail "a failed record write changed the running instance, its pointer, or its old rollback record"
refuses_deployment 'has an unfinished upgrade record' --rollback beta
# Restore the fixture for the successful rollback cases below.
rm "$opt/instances/beta/rollback-pending"
ok "upgrade: a failed rollback record write leaves the instance running, preserves the pointer and record, and refuses a stale rollback"

post "after upgrade, no migration"
up --rollback beta >"$work/rb1.out" 2>&1 || { cat "$work/rb1.out" >&2; fail "rollback failed"; }
[ "$(version)" = v0.0.1 ] || fail "after the rollback /healthz says $(version)"
grep -q 'schema version unchanged' "$work/rb1.out" || fail "rollback did not say the data was kept"
has 'after upgrade, no migration' || fail "a rollback without a migration lost data"
peer_unchanged "after beta repoint rollback"
ok "rollback without a migration: v0.0.1 again, data kept"

up v0.0.2 beta >"$work/up2.out" 2>&1 || { cat "$work/up2.out" >&2; fail "second upgrade failed"; }
# Stand in for a migration: the new binary raised the schema version.
sqlite3 "$up_data/beta/conch.db" 'PRAGMA user_version = 999' >/dev/null
post "after upgrade, with migration"

# The rollback that needs the pre-upgrade backup checks it before stopping
# anything.
pre=$(sed -n 's/^backup_before=//p' "$opt/state/beta")
mv "$pre" "$work/held.tar.gz"
calls=$(wc -l <"$work/systemctl.calls")
if up --rollback beta >"$work/rb-missing.out" 2>&1; then fail "a rollback went ahead without the backup it needs"; fi
grep -q 'Nothing was stopped' "$work/rb-missing.out" || fail "rollback without its backup: wrong reason: $(cat "$work/rb-missing.out")"
[ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] && [ "$(version)" = v0.0.2 ] || fail "a refused rollback stopped or changed the instance"
# A symlink in place of the archive, even to the archive itself, is refused.
ln -s "$work/held.tar.gz" "$pre"
calls=$(wc -l <"$work/systemctl.calls")
if up --rollback beta >"$work/rb-symlink.out" 2>&1; then fail "a rollback went ahead from a symlinked archive"; fi
grep -q 'is a symlink' "$work/rb-symlink.out" && grep -q 'Nothing was stopped' "$work/rb-symlink.out" ||
    fail "rollback from a symlinked archive: wrong reason: $(cat "$work/rb-symlink.out")"
[ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] && [ "$(version)" = v0.0.2 ] || fail "a refused rollback stopped or changed the instance"
rm -f "$pre"
mv "$work/held.tar.gz" "$pre"
ok "rollback: a missing or symlinked pre-upgrade backup is found before anything is stopped"

up --rollback beta >"$work/rb2.out" 2>&1 || { cat "$work/rb2.out" >&2; fail "rollback after a migration failed"; }
[ "$(version)" = v0.0.1 ] || fail "after the second rollback /healthz says $(version)"
grep -q 'restoring the pre-upgrade backup' "$work/rb2.out" || fail "rollback did not restore the backup"
# The restored backup is made safe before it is served (issue #716): the
# token it holds is refused, so its messages are read from the database.
grep -q '^restore: signed out [1-9][0-9]* principal' "$work/rb2.out" || fail "the rollback did not run conchd restore: $(cat "$work/rb2.out")"
code=$(curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $btoken" "http://127.0.0.1:$bport/v2/channels/ops/messages")
[ "$code" = 401 ] || fail "the pre-upgrade backup's token = $code after the rollback restored it, want 401"
db_has() { [ "$(sqlite3 "$up_data/beta/conch.db" "SELECT count(*) FROM messages WHERE body = '$1'")" = 1 ]; }
db_has 'after upgrade, no migration' || fail "the pre-upgrade backup lost an older message"
if db_has 'after upgrade, with migration'; then fail "a message written after the migration survived the restore"; fi
kept=$(sed -n 's/.*the replaced data directory is kept at //p' "$work/rb2.out")
case "$kept" in "$up_data"/beta.rolled-back-*) ;; *) fail "the rollback did not print the kept directory: $(cat "$work/rb2.out")" ;; esac
[ -f "$kept/conch.db" ] || fail "the kept directory $kept does not hold the replaced data"
peer_unchanged "after beta restore rollback"
ok "rollback with a migration: pre-upgrade backup restored and made safe, old binary starts, kept directory named"

# A previous release from before conchd restore: its usage does not name
# the command, the command does not exist, and its serve does not know
# restore-pending, so it would serve the backup's sign-ins if it were ever
# started on them. The rollback that would need it is refused before
# anything is stopped.
up v0.0.2 beta >"$work/up3.out" 2>&1 || { cat "$work/up3.out" >&2; fail "third upgrade failed"; }
sqlite3 "$up_data/beta/conch.db" 'PRAGMA user_version = 999' >/dev/null
mv "$opt/releases/v0.0.1/conchd" "$work/real-v0.0.1"
# shellcheck disable=SC2016 # expanded by the stand-in, not here
printf '#!/bin/sh\n# stand-in for a conchd from before conchd restore\ncase "$1" in\nrestore) echo %s >&2; exit 1 ;;\nhelp | -h | --help) echo %s; exit 0 ;;\nserve) [ -z "$CONCHD_DATA" ] || rm -f "$CONCHD_DATA/restore-pending" ;;\nesac\nexec %s "$@"\n' \
    "'conchd: unknown command \"restore\"'" "'conchd - the Conch server (no restore command)'" "'$work/real-v0.0.1'" >"$opt/releases/v0.0.1/conchd"
chmod 0755 "$opt/releases/v0.0.1/conchd"
calls=$(wc -l <"$work/systemctl.calls")
bpid=$(cat "$work/pids/beta")
rolled=$(ls -d "$up_data"/beta.rolled-back-* | wc -l)
if up --rollback beta >"$work/rb-old.out" 2>&1; then fail "a rollback to a release without conchd restore went ahead"; fi
grep -q 'has no conchd restore' "$work/rb-old.out" && grep -q 'Nothing was stopped' "$work/rb-old.out" ||
    fail "rollback to a release without conchd restore: wrong reason: $(cat "$work/rb-old.out")"
[ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] || fail "rollback to a release without conchd restore: systemctl was called: $(tail -n 2 "$work/systemctl.calls")"
[ "$(cat "$work/pids/beta")" = "$bpid" ] && kill -0 "$bpid" && [ "$(version)" = v0.0.2 ] ||
    fail "rollback to a release without conchd restore: beta was stopped or changed"
[ "$(readlink "$beta_pointer")" = "$opt/releases/v0.0.2" ] || fail "rollback to a release without conchd restore: current moved"
[ "$(ls -d "$up_data"/beta.rolled-back-* | wc -l)" = "$rolled" ] && [ ! -e "$up_data/beta/restore-pending" ] ||
    fail "rollback to a release without conchd restore: beta's data was replaced"
ok "rollback: a previous release without conchd restore is refused before anything is stopped"

# A previous release that has conchd restore, which fails: the rollback
# restores the backup and stops there, with the instance stopped and its
# data unservable. Run again once conchd restore works, it finishes.
norestore "$work/real-v0.0.1" "$opt/releases/v0.0.1/conchd"
if up --rollback beta >"$work/rb3.out" 2>&1; then fail "a rollback finished although conchd restore failed"; fi
grep -q 'conchd restore failed on the restored backup' "$work/rb3.out" && grep -q 'run this rollback again' "$work/rb3.out" ||
    fail "rollback whose conchd restore fails: wrong reason: $(cat "$work/rb3.out")"
[ -e "$up_data/beta/restore-pending" ] || fail "a rollback whose conchd restore failed removed restore-pending"
if curl -fsS "http://127.0.0.1:$bport/healthz" >/dev/null 2>&1; then fail "beta serves after a rollback whose conchd restore failed"; fi
if timeout 20 "$work/real-v0.0.1" serve --data "$up_data/beta" --listen 127.0.0.1:0 --no-web >"$work/pending-beta.log" 2>&1; then
    fail "serve started on beta's unfinished restore"
fi
install -m 0755 "$work/real-v0.0.1" "$opt/releases/v0.0.1/conchd"
up --rollback beta >"$work/rb4.out" 2>&1 || { cat "$work/rb4.out" >&2; fail "the rollback run again failed"; }
grep -q '^restore: signed out' "$work/rb4.out" || fail "the rollback run again did not finish the restore: $(cat "$work/rb4.out")"
[ "$(version)" = v0.0.1 ] && [ ! -e "$up_data/beta/restore-pending" ] || fail "the rollback run again did not bring beta back on v0.0.1"
ok "rollback: a conchd restore that fails leaves beta stopped and unservable; run again, the rollback finishes"

peer_unchanged "after retrying beta restore rollback"
[ ! -L "$opt/current" ] || fail "a named deployment recreated the legacy pointer"
if tail -n +"$((peer_calls + 1))" "$work/systemctl.calls" | grep -E '^(start|stop) conchd@peer$' >/dev/null; then
    fail "a beta deployment started or stopped its peer"
fi

# v0.0.3 contains the v0.0.2 binary, so beta restarts but fails the version
# check. The peer's record is staged before beta stops, and then discarded.
if up v0.0.3 beta peer >"$work/up-first-unhealthy.out" 2>&1; then
    fail "two-instance upgrade succeeded despite beta reporting the wrong version"
fi
grep -Fq 'beta did not report v0.0.3 as healthy (reported v0.0.2)' "$work/up-first-unhealthy.out" ||
    fail "two-instance upgrade failed for the wrong reason: $(cat "$work/up-first-unhealthy.out")"
refuses_deployment 'no upgrade recorded for peer' --rollback peer
for f in "$opt/state/peer.new" "$opt/instances/peer/rollback-pending"; do
    [[ ! -e $f && ! -L $f ]] || fail "the unstopped peer still has $f"
done
peer_unchanged "after beta failed health in a two-instance upgrade"
up --rollback beta >"$work/rb-first-unhealthy.out" 2>&1 ||
    fail "beta lost its rollback record after failing health: $(cat "$work/rb-first-unhealthy.out")"
[ "$(version)" = v0.0.1 ] || fail "beta did not return to v0.0.1 after failing health"
ok "upgrade: an unhealthy first instance can roll back, and the unstopped peer has no staged rollback files"

"$work/systemctl" stop conchd@peer
rm "$etc/peer.env" "$peer_pointer"
rmdir "$opt/instances/peer"

# --- add-instance, remove-instance, list-instances (issue #861) --------------
#
# The droplet as #567 left it, in miniature, beside beta from the upgrade test:
# a hand-made alpha whose Caddy block has no markers, LiveKit's key file, a
# stray alpha.env.bak-alpha2 and a backup.env (neither is an instance), and
# the shared users. The stand-ins below log every call. They find this test's
# directory in CONCH_TEST_WORK, so their bodies need no escaping.

export CONCH_TEST_WORK=$work
sb=$work/standins
mkdir -p "$sb" "$work/caddy" "$work/tmpfiles" "$work/metadata/interfaces/public/0/ipv4" \
    "$work/metadata/interfaces/public/0/ipv6"
caddyfile=$work/caddy/Caddyfile
sed -e 's/example\.com/example.test/g' -e '/^\temail /d' "$deploy/Caddyfile" >"$caddyfile"
cp -p "$caddyfile" "$work/Caddyfile.as-deployed"
# The metadata service, its IPv6 written out in full and upper case, as the
# resolver will not write it.
printf '203.0.113.7' >"$work/metadata/interfaces/public/0/ipv4/address"
printf '2001:0DB8:0000:0000:0000:0000:0000:0007' >"$work/metadata/interfaces/public/0/ipv6/address"
# DNS for example.test: "<id> <type> <name> <data>", kept by the doctl stand-in.
printf '1 A alpha 203.0.113.7\n2 AAAA alpha 2001:db8::7\n' >"$work/dns-records"
printf '%s\n' 'conch-alpha:x:990:990::/nonexistent:/usr/sbin/nologin' 'conch-beta:x:991:991::/nonexistent:/usr/sbin/nologin' \
    'conch-backup:x:992:992::/nonexistent:/usr/sbin/nologin' 'conch-drill:x:993:993::/nonexistent:/usr/sbin/nologin' >"$work/passwd"
printf 'alpha-a9ea7ac7: %s\nbeta-0123abcd: %s\n' "$(printf '%064d' 1)" "$(printf '%064d' 2)" >"$etc/livekit-keys"
chmod 0600 "$etc/livekit-keys"
mkdir -m 0700 "$up_data/alpha"
printf 'CONCHD_DATA=%s\nCONCHD_LISTEN=127.0.0.1:8080\nCONCHD_LIVEKIT_URL=wss://livekit.example.test\nCONCHD_LIVEKIT_API_KEY=alpha-a9ea7ac7\nCONCHD_OPERATOR_TOTP=optional\n' \
    "$up_data/alpha" >"$etc/alpha.env"
mkdir -p "$opt/instances/alpha"
ln -s "$opt/releases/v0.0.1" "$opt/instances/alpha/current"
# If *.env matched these, port 8082 would look taken and "backup" would be an
# instance.
printf 'CONCHD_LISTEN=127.0.0.1:8082\n' >"$etc/alpha.env.bak-alpha2"
printf 'CONCH_BACKUP_KEEP_DAYS=14\nCONCHD_LISTEN=127.0.0.1:8082\n' >"$etc/backup.env"
chmod 0600 "$etc"/*.env "$etc/alpha.env.bak-alpha2"
: >"$work/ss-taken"
echo 8081 >>"$work/ss-taken"

cat >"$sb/caddy" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for caddy validate: fails while fail-caddy exists, and on unbalanced braces
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/caddy.calls"
[ "$1" = validate ] && [ "$2" = --config ] && [ "$4 $5" = "--adapter caddyfile" ] || exit 2
if [ -e "$w/lose-keys-orig" ]; then rm -f "$CONCH_ETC"/.livekit-keys.orig.*; fi
if [ -e "$w/fail-caddy" ]; then echo "Error: adapting config using caddyfile: stand-in failure" >&2; exit 1; fi
o=$(grep -v '^[[:space:]]*#' "$3" | tr -cd '{' | wc -c) c=$(grep -v '^[[:space:]]*#' "$3" | tr -cd '}' | wc -c)
[ "$o" = "$c" ] || { echo "Error: unbalanced braces" >&2; exit 1; }
echo "Valid configuration"
STANDIN
cat >"$sb/useradd" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for useradd, on the test's passwd
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/useradd.calls"
[ "$*" = "--system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin ${!#}" ] || exit 2
! grep -q "^${!#}:" "$w/passwd" || exit 9
echo "${!#}:x:999:999::/nonexistent:/usr/sbin/nologin" >>"$w/passwd"
STANDIN
cat >"$sb/userdel" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for userdel, on the test's passwd; the shared users must never be named
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/useradd.calls"
case "$1" in conch-backup | conch-drill) touch "$w/shared-user-touched"; exit 9 ;; esac
[ ! -e "$w/fail-userdel" ] || { echo "userdel: stand-in failure" >&2; exit 1; }
grep -q "^$1:" "$w/passwd" || exit 6
sed -i "/^$1:/d" "$w/passwd"
STANDIN
cat >"$sb/getent" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for getent: passwd from the test's file; ahostsv4/ahostsv6 from the
# test's DNS records, an A-only name answering ahostsv6 with mapped addresses
# as glibc does
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/getent.calls"
case "$1" in
    passwd) grep "^$2:" "$w/passwd" ;;
    ahostsv4 | ahostsv6)
        n=${2%."${FIXTURE_ZONE:-example.test}"}
        [ "$n" != "$2" ] || exit 2
        t=A
        [ "$1" = ahostsv4 ] || t=AAAA
        out=$(awk -v t="$t" -v n="$n" '$2 == t && $3 == n { print $4 }' "$w/dns-records")
        if [ "$t" = AAAA ]; then out+=$(awk -v n="$n" '$2 == "A" && $3 == n { printf "\n::ffff:%s", $4 }' "$w/dns-records"); fi
        [ -n "$(printf '%s' "$out" | tr -d '[:space:]')" ] || exit 2
        printf '%s\n' "$out" | sed '/^$/d' | while read -r a; do printf '%s STREAM %s\n%s DGRAM\n' "$a" "$2" "$a"; done ;;
    *) exit 1 ;;
esac
STANDIN
cat >"$sb/ss" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for ss -Hltn 'sport = :N': a port in ss-taken listens; otherwise the real ss answers
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/ss.calls"
p=${!#}
p=${p##*:}
if grep -qx "$p" "$w/ss-taken"; then echo "LISTEN 0 4096 127.0.0.1:$p 0.0.0.0:*"; exit 0; fi
# The ports this test picks at random (20000 and up) may really be taken.
if [ "$p" -ge 20000 ] && command -v ss >/dev/null; then exec ss "$@"; fi
STANDIN
cat >"$sb/public-curl" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for the check through Caddy: https://<name>.example.test/healthz is
# asked of that instance's loopback port; fails while fail-public exists
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/public-curl.calls"
[ ! -e "$w/fail-public" ] || exit 7
u=${!#}
h=${u#https://}
h=${h%%/*}
l=$(sed -n 's/^CONCHD_LISTEN=//p' "$w/etc/${h%%.*}.env" | tail -n 1)
exec curl -fsS --max-time 5 "http://$l/healthz"
STANDIN
chmod 0755 "$sb"/*

# The droplet's locations and commands, for add-instance, remove-instance and
# list-instances here, and for the ssh stand-in below.
cat >"$work/droplet.env" <<EOF
export CONCH_OPT=$opt CONCH_ETC=$etc CONCH_DATA_ROOT=$up_data CONCH_BACKUP_DIR=$work/upbackups
export CONCH_CADDYFILE=$caddyfile CONCH_TMPFILES_DIR=$work/tmpfiles CONCH_METADATA_URL=file://$work/metadata
export SYSTEMCTL=$work/systemctl CADDY=$sb/caddy USERADD=$sb/useradd USERDEL=$sb/userdel GETENT=$sb/getent SS=$sb/ss
export CONCH_PUBLIC_CURL=$sb/public-curl CONCH_RELEASE_URL=file://$rel
export PATH=$work/marker-tools:\$PATH
export CONCH_HEALTH_TIMEOUT=\${CONCH_HEALTH_TIMEOUT:-10} CONCH_LOOPBACK_TIMEOUT=\${CONCH_LOOPBACK_TIMEOUT:-120}
EOF
for s in add-instance remove-instance list-instances; do
    printf '#!/usr/bin/env bash\n. %q\nexec %q "$@"\n' "$work/droplet.env" "$deploy/$s.sh" >"$work/$s"
    chmod 0755 "$work/$s"
done
ai() { "$work/add-instance" "$@"; }
# onpty <command>...: run it on a terminal (script(1)), as ssh -t would,
# carriage returns dropped from what it prints. With ONPTY_ERR=<file> its
# standard error goes to that file instead, so the two can be told apart.
onpty() {
    local cmd
    cmd=$(printf '%q ' "$@")
    [ -z "${ONPTY_ERR:-}" ] || cmd+=" 2>$(printf '%q' "$ONPTY_ERR")"
    SHELL=/bin/bash script -qec "$cmd" /dev/null </dev/null | tr -d '\r'
}
# typed <answer> <command>...: run it on a terminal, typing answer.
typed() {
    local a=$1
    shift
    printf '%s\n' "$a" | SHELL=/bin/bash script -qec "$(printf '%q ' "$@")" /dev/null | tr -d '\r'
}

# tree: every path under the droplet's locations with its type, mode and
# symlink target, and the SHA-256 of every file; of the data root only the
# entries (beta's running conchd changes what is inside its directory).
tree() {
    {
        local r
        for r in "$etc" "$work/caddy" "$work/tmpfiles" "$opt" "$work/upbackups" "$work/passwd"; do
            [ -e "$r" ] || continue
            find "$r" -printf '%p %y %m %l\n'
            find "$r" -type f -exec sha256sum {} +
        done
        find "$up_data" -mindepth 1 -maxdepth 1 -printf '%p %y %m\n'
    } | sort
}
# unchanged <snapshot> <what>: the tree is as the snapshot has it.
unchanged() {
    local d
    d=$(diff "$1" <(tree) || true)
    [ -z "$d" ] || fail "$2: the droplet changed:
$d"
}
calls() { { cat "$work"/systemctl.calls "$work"/caddy.calls "$work"/useradd.calls 2>/dev/null || true; } | wc -l; }

tree >"$work/t0"
c0=$(calls)

# Each refusal changes nothing and runs nothing.
refuse() { # <expected exit> <reason> <args to add-instance.sh>...
    local want=$1 reason=$2 status=0
    shift 2
    ai "$@" >"$work/refuse.out" 2>&1 || status=$?
    [ "$status" = "$want" ] || fail "add-instance $*: exit $status, want $want: $(cat "$work/refuse.out")"
    grep -qF -- "$reason" "$work/refuse.out" || fail "add-instance $*: wrong reason: $(cat "$work/refuse.out")"
    unchanged "$work/t0" "add-instance $*"
    [ "$(calls)" = "$c0" ] || fail "add-instance $*: called systemctl, caddy or useradd"
}
for bad in Gamma 1gamma gamma- g_amma 'gamma;id' a2345678901234567890123456z; do
    refuse 2 'bad name' "$bad" example.test --yes
done
for r in livekit turn backup drill www removed; do refuse 2 'is reserved' "$r" example.test --yes; done
refuse 2 'bad domain' gamma 'example.test;id' --yes
refuse 2 '--temporary with --operator-totp required is refused' gamma example.test --temporary --operator-totp required --yes
# shellcheck disable=SC2016 # the payload is literal
refuse 2 'bad operator name' gamma example.test --operator '$(id)' --yes
refuse 1 'already exists' beta example.test --yes
refuse 1 'already exists' alpha example.test --yes
echo 'conch-epsilon:x:994:994::/nonexistent:/usr/sbin/nologin' >>"$work/passwd"
tree >"$work/t0"
refuse 1 'the user conch-epsilon already exists' epsilon example.test --yes
sed -i '/^conch-epsilon:/d' "$work/passwd"
tree >"$work/t0"
printf '3 A gamma 203.0.113.7\n4 AAAA gamma 2001:db8::7\n' >>"$work/dns-records"
refuse 1 'port 8081 is taken' gamma example.test --port 8081 --yes
bport_env=$(sed -n 's/^CONCHD_LISTEN=127.0.0.1://p' "$etc/beta.env")
refuse 1 "port $bport_env is taken" gamma example.test --port "$bport_env" --yes
refuse 2 'bad port' gamma example.test --port 80 --yes
refuse 1 'does not resolve to this droplet' zeta example.test --yes
grep -qF 'doctl compute domain records create example.test --record-type AAAA --record-name zeta --record-data 2001:db8::7' "$work/refuse.out" ||
    fail "an unresolved name: the records to create are not printed: $(cat "$work/refuse.out")"
printf '5 A eta 198.51.100.9\n6 AAAA eta 2001:db8::7\n' >>"$work/dns-records"
refuse 1 'does not resolve to this droplet' eta example.test --yes
printf '7 A theta 203.0.113.7\n' >>"$work/dns-records"
refuse 1 'does not resolve to this droplet' theta example.test --yes
refuse 1 'uses CONCHD_LIVEKIT_URL=wss://livekit.example.test' gamma example.org --yes
ok "add-instance: bad, reserved and taken names, taken ports, unresolved or wrong DNS, a wrong domain and --temporary with --operator-totp required are refused before any change"

printf '%s\n' '/opt/conch/current/conchd' >"$work/exec-start"
refuse 1 'does not use its own release pointer' gamma example.test --release v0.0.1 --yes
printf '%s\n' '/opt/conch/instances/%i/current/conchd' >"$work/exec-start"
alpha_pointer=$opt/instances/alpha/current
mv "$alpha_pointer" "$alpha_pointer.saved"
tree >"$work/t0"
refuse 1 "$alpha_pointer does not point at an installed release" gamma example.test --release v0.0.1 --yes
mv "$alpha_pointer.saved" "$alpha_pointer"
tree >"$work/t0"
ok "add-instance: a legacy loaded unit and a half-migrated host are refused before any change"

# --dry-run: every check, the plan, and nothing else. The default port skips
# 8081 (listening) and is not pushed past 8082 by the stray backup files.
ai gamma example.test --temporary --dry-run >"$work/dry.out" 2>&1 || fail "dry run failed: $(cat "$work/dry.out")"
grep -q 'CONCHD_LISTEN=127.0.0.1:8082' "$work/dry.out" || fail "dry run: not port 8082: $(cat "$work/dry.out")"
grep -q 'calls drop for a few seconds on: alpha, beta$' "$work/dry.out" || fail "dry run: does not name the instances whose calls drop: $(cat "$work/dry.out")"
grep -q 'nothing was changed' "$work/dry.out" || fail "dry run: does not say nothing changed"
unchanged "$work/t0" "dry run"
[ "$(calls)" = "$c0" ] || fail "dry run: called systemctl, caddy or useradd"
ok "add-instance --dry-run: prints the plan, changes nothing, runs nothing"

# The setup link is printed to standard output: a file there is refused
# before any change, so the link can never land in one.
status=0
ai gamma example.test --temporary --yes >"$work/nostdout.out" 2>&1 || status=$?
[ "$status" = 1 ] && grep -q 'standard output is not a terminal' "$work/nostdout.out" ||
    fail "standard output not a terminal: exit $status: $(cat "$work/nostdout.out")"
unchanged "$work/t0" "standard output not a terminal"
[ "$(calls)" = "$c0" ] || fail "standard output not a terminal: called systemctl, caddy or useradd"
ok "add-instance: standard output that is not a terminal is refused before any change"

# No terminal to ask on and no --yes: LiveKit's restart is not agreed to.
# (setsid on the pty: its standard output is a terminal, but it has none to
# open as /dev/tty.)
status=0
onpty setsid -w "$work/add-instance" gamma example.test --temporary >"$work/notty.out" 2>&1 || status=$?
[ "$status" = 1 ] && grep -q 'no terminal to ask on' "$work/notty.out" || fail "no terminal, no --yes: $(cat "$work/notty.out")"
unchanged "$work/t0" "no terminal, no --yes"
ok "add-instance: with no terminal and no --yes it refuses, before any change"

# A failure partway is undone, newest first, back to the same bytes: the
# data directory, Caddy's validation and reload, LiveKit's restart, and the
# operator bootstrap (conchd refuses an operator named as the server).
# gport and the three after it are used below (dport, kport and theirs).
pick_port 4 "$bport"
gport=$picked
up_mode=$(stat -c %a "$up_data")
for f in datadir caddy reload-caddy restart-livekit bootstrap; do
    extra=()
    case $f in
        datadir) chmod 0500 "$up_data" ;;
        caddy) touch "$work/fail-caddy" ;;
        bootstrap) extra=(--operator conch) ;;
        *) touch "$work/fail-$f" ;;
    esac
    status=0
    onpty "$work/add-instance" gamma example.test --temporary --port "$gport" --yes "${extra[@]}" >"$work/undo-$f.out" 2>&1 || status=$?
    rm -f "$work/fail-caddy" "$work/fail-reload-caddy" "$work/fail-restart-livekit"
    chmod "$up_mode" "$up_data"
    [ "$status" = 1 ] || fail "$f failure: add-instance exited $status, want 1 (undone): $(cat "$work/undo-$f.out")"
    unchanged "$work/t0" "$f failure"
    cmp -s "$caddyfile" "$work/Caddyfile.as-deployed" || fail "$f failure: the Caddyfile is not as it was"
    for t in "$work"/caddy/.[!.]* "$etc"/.[!.]*; do
        [ ! -e "$t" ] || fail "$f failure: a temporary file was left: $t"
    done
    case $f in
        caddy) grep -q 'caddy validate refused' "$work/undo-$f.out" ;;
        reload-caddy) grep -q 'undone: restored .*Caddyfile and reloaded Caddy' "$work/undo-$f.out" ;;
        restart-livekit | bootstrap) grep -q 'undone: restarted LiveKit without that key' "$work/undo-$f.out" ;;
        datadir) grep -q 'undone: removed the user conch-gamma' "$work/undo-$f.out" ;;
    esac || fail "$f failure: wrong account: $(cat "$work/undo-$f.out")"
    grep -q 'undone: removed the user conch-gamma' "$work/undo-$f.out" ||
        fail "$f failure: does not say what it undid: $(cat "$work/undo-$f.out")"
done
ok "add-instance: a failure making the data directory, in caddy validate, Caddy's reload, LiveKit's restart or the operator bootstrap is undone back to the same bytes, and says what it undid"

# An undo step that itself fails (here userdel, after caddy validate failed)
# is exit 5, not 1, so conch-server keeps the DNS records of what is left.
touch "$work/fail-caddy" "$work/fail-userdel"
status=0
onpty "$work/add-instance" gamma example.test --temporary --port "$gport" --yes >"$work/undo-fail.out" 2>&1 || status=$?
rm -f "$work/fail-caddy" "$work/fail-userdel"
[ "$status" = 5 ] || fail "a failed undo step: add-instance exited $status, want 5: $(cat "$work/undo-fail.out")"
grep -q "could not undo 'user'" "$work/undo-fail.out" && grep -q 'ROLLBACK INCOMPLETE' "$work/undo-fail.out" ||
    fail "a failed undo step: does not say what is left: $(cat "$work/undo-fail.out")"
grep -q '^conch-gamma:' "$work/passwd" || fail "a failed undo step: the user should be left in place"
sed -i '/^conch-gamma:/d' "$work/passwd"
unchanged "$work/t0" "a failed undo step, once its user is removed by hand"
ok "add-instance: an undo step that fails is exit 5 and names what is left, so the DNS records are kept"

# The same when the LiveKit key file cannot be put back (its saved copy is
# gone): exit 5 and the new key named as left, not exit 1.
touch "$work/fail-caddy" "$work/lose-keys-orig"
status=0
onpty "$work/add-instance" gamma example.test --temporary --port "$gport" --yes >"$work/undo-keys.out" 2>&1 || status=$?
rm -f "$work/fail-caddy" "$work/lose-keys-orig"
[ "$status" = 5 ] && grep -q "could not undo 'key'" "$work/undo-keys.out" ||
    fail "a key file that cannot be put back: add-instance exited $status, want 5: $(cat "$work/undo-keys.out")"
grep -q '^gamma-' "$etc/livekit-keys" || fail "a key file that cannot be put back: the test proves nothing, gamma's key is not there"
sed -i '/^gamma-/d' "$etc/livekit-keys"
unchanged "$work/t0" "a key file that cannot be put back, once the key line is removed by hand"
ok "add-instance: a LiveKit key file that cannot be put back is exit 5, so the DNS records are kept"

# A failure after conchd started (it never answers): the undo stops conchd,
# the backup timer and the backup unit, removes the backup directory a backup
# made during the run, and then the rest, back to the same bytes.
printf '10 A pi 203.0.113.7\n11 AAAA pi 2001:db8::7\n' >>"$work/dns-records"
touch "$work/fail-start-conchd@pi"
: >"$work/systemctl.calls"
status=0
onpty env CONCH_LOOPBACK_TIMEOUT=2 "$work/add-instance" pi example.test --port "$gport" --yes >"$work/undo-pi.out" 2>&1 || status=$?
[ "$status" = 1 ] || fail "a normal server whose conchd never answers: exit $status, want 1: $(cat "$work/undo-pi.out")"
grep -qx 'start conch-backup@pi.timer' "$work/systemctl.calls" && grep -qx 'stop conch-backup@pi.timer' "$work/systemctl.calls" &&
    grep -qx 'stop conch-backup@pi.service' "$work/systemctl.calls" && grep -qx 'stop conchd@pi' "$work/systemctl.calls" ||
    fail "the undo did not stop conchd, the backup timer and the backup unit: $(cat "$work/systemctl.calls")"
grep -q "undone: removed $work/upbackups/pi, which a backup made during this run" "$work/undo-pi.out" ||
    fail "the undo does not say it removed the backup directory: $(cat "$work/undo-pi.out")"
[ ! -e "$work/upbackups/pi" ] && [ ! -e "$work/pids/pi" ] || fail "the undo left pi's backup directory or its process"
unchanged "$work/t0" "a failure after conchd started"
ok "add-instance: a failure after start stops conchd, the backup timer and unit, removes the backup directory the run made, and undoes the rest to the same bytes"

# The same, but conchd will not stop: nothing more is deleted while it may
# run, what is left is named, exit 5; remove-instance takes it all once it
# stops.
printf '12 A sigma 203.0.113.7\n13 AAAA sigma 2001:db8::7\n' >>"$work/dns-records"
touch "$work/fail-start-conchd@sigma" "$work/fail-stop-conchd@sigma"
status=0
onpty env CONCH_LOOPBACK_TIMEOUT=2 "$work/add-instance" sigma example.test --temporary --port "$gport" --yes >"$work/undo-sigma.out" 2>&1 || status=$?
[ "$status" = 5 ] && grep -q 'ROLLBACK INCOMPLETE' "$work/undo-sigma.out" && grep -q "Left in place.*$etc/sigma.env" "$work/undo-sigma.out" ||
    fail "a conchd that will not stop: exit $status, want 5 and what is left: $(cat "$work/undo-sigma.out")"
[ -f "$etc/sigma.env" ] && [ -d "$up_data/sigma" ] && grep -q '^conch-sigma:' "$work/passwd" && grep -q '^sigma-' "$etc/livekit-keys" ||
    fail "the undo deleted sigma's files while its conchd may still run"
kill -0 "$(cat "$work/pids/sigma")" || fail "sigma's process is gone, so the test proves nothing"
typed sigma "$work/remove-instance" sigma >"$work/rm-sigma.out" 2>&1 || fail "removing what the incomplete undo left failed: $(cat "$work/rm-sigma.out")"
d=$(diff <(grep -vF -e "$work/upbackups/removed" -e "$work/tmpfiles/conch-removed.conf" "$work/t0") \
    <(tree | grep -vF -e "$work/upbackups/removed" -e "$work/tmpfiles/conch-removed.conf") || true)
[ -z "$d" ] || fail "remove-instance did not clear what the incomplete undo left:
$d"
ok "add-instance: when conchd will not stop, the undo deletes nothing more, names what is left and exits 5; remove-instance then clears it"

# The same when stopping the backup timer fails, though conchd stops: a
# failed stop blocks every delete too, exit 5; remove-instance then clears it.
printf '14 A tau 203.0.113.7\n15 AAAA tau 2001:db8::7\n' >>"$work/dns-records"
touch "$work/fail-start-conchd@tau" "$work/fail-stop-conch-backup@tau.timer"
status=0
onpty env CONCH_LOOPBACK_TIMEOUT=2 "$work/add-instance" tau example.test --temporary --port "$gport" --yes >"$work/undo-tau.out" 2>&1 || status=$?
rm -f "$work/fail-stop-conch-backup@tau.timer"
[ "$status" = 5 ] && grep -q 'ROLLBACK INCOMPLETE' "$work/undo-tau.out" && grep -q 'systemctl stop conch-backup@tau.timer failed' "$work/undo-tau.out" ||
    fail "a backup timer that will not stop: exit $status, want 5: $(cat "$work/undo-tau.out")"
[ -f "$etc/tau.env" ] && [ -d "$up_data/tau" ] && grep -q '^conch-tau:' "$work/passwd" ||
    fail "the undo deleted tau's files though its backup timer would not stop"
typed tau "$work/remove-instance" tau >"$work/rm-tau.out" 2>&1 || fail "removing what tau's incomplete undo left failed: $(cat "$work/rm-tau.out")"
d=$(diff <(grep -vF -e "$work/upbackups/removed" -e "$work/tmpfiles/conch-removed.conf" "$work/t0") \
    <(tree | grep -vF -e "$work/upbackups/removed" -e "$work/tmpfiles/conch-removed.conf") || true)
[ -z "$d" ] || fail "remove-instance did not clear what tau's incomplete undo left:
$d"
ok "add-instance: when the backup timer will not stop, the undo deletes nothing more and exits 5; remove-instance then clears it"

# A unit that stays enabled after its disable failed would start again at
# boot: add's undo deletes nothing and exits 5, and remove refuses before
# deleting anything; a second remove, once disabling works, clears it.
printf '16 A phi 203.0.113.7\n17 AAAA phi 2001:db8::7\n' >>"$work/dns-records"
touch "$work/fail-start-conchd@phi" "$work/fail-disable-conchd@phi"
status=0
onpty env CONCH_LOOPBACK_TIMEOUT=2 "$work/add-instance" phi example.test --temporary --port "$gport" --yes >"$work/undo-phi.out" 2>&1 || status=$?
rm -f "$work/fail-disable-conchd@phi"
[ "$status" = 5 ] && grep -q 'systemctl disable conchd@phi failed: it is still enabled' "$work/undo-phi.out" ||
    fail "a unit that stays enabled: add-instance exited $status, want 5: $(cat "$work/undo-phi.out")"
[ -f "$etc/phi.env" ] && [ -d "$up_data/phi" ] && [ -e "$work/enabled/conchd@phi" ] ||
    fail "the undo deleted phi's files though conchd@phi is still enabled"
touch "$work/fail-disable-conchd@phi"
status=0
typed phi "$work/remove-instance" phi >"$work/rm-phi.out" 2>&1 || status=$?
rm -f "$work/fail-disable-conchd@phi"
[ "$status" != 0 ] && grep -q 'still enabled, so it would start again at boot. Nothing was deleted' "$work/rm-phi.out" ||
    fail "remove-instance went ahead with conchd@phi still enabled: exit $status: $(cat "$work/rm-phi.out")"
[ -f "$etc/phi.env" ] && [ -d "$up_data/phi" ] || fail "remove-instance deleted phi's files though conchd@phi is still enabled"
typed phi "$work/remove-instance" phi >"$work/rm-phi2.out" 2>&1 || fail "removing phi once disabling works failed: $(cat "$work/rm-phi2.out")"
[ ! -e "$work/enabled/conchd@phi" ] || fail "conchd@phi is still enabled after its removal"
d=$(diff <(grep -vF -e "$work/upbackups/removed" -e "$work/tmpfiles/conch-removed.conf" "$work/t0") \
    <(tree | grep -vF -e "$work/upbackups/removed" -e "$work/tmpfiles/conch-removed.conf") || true)
[ -z "$d" ] || fail "remove-instance did not clear phi:
$d"
ok "add-instance and remove-instance: a unit still enabled after a failed disable stops the undo (exit 5) and the removal before any delete"

# Success: a temporary server with password-only operators.
: >"$work/systemctl.calls"
ONPTY_ERR=$work/add.err onpty "$work/add-instance" gamma example.test --temporary --operator-totp optional --operator "Nick O'Brien" \
    --port "$gport" --yes >"$work/add.out" || fail "add-instance gamma failed: $(cat "$work/add.out" "$work/add.err")"
genv=$etc/gamma.env
[ "$(stat -c %a "$genv")" = 600 ] || fail "gamma.env is mode $(stat -c %a "$genv")"
while read -r k; do
    grep -q "^$k=." "$genv" || fail "gamma.env has no $k"
done < <(sed -n 's/^\(CONCHD_[A-Z_]*\)=.*/\1/p' "$deploy/instance.env.example")
grep -qx 'CONCHD_MODE=temporary' "$genv" && grep -qx 'CONCHD_OPERATOR_TOTP=optional' "$genv" &&
    grep -qx 'CONCHD_LIVEKIT_ROOM_PREFIX=gamma-' "$genv" && grep -qx "CONCHD_LISTEN=127.0.0.1:$gport" "$genv" &&
    grep -qx 'CONCHD_LIVEKIT_URL=wss://livekit.example.test' "$genv" || fail "gamma.env: $(grep -v SECRET "$genv" | grep -v TOTP_KEY)"
gkey=$(sed -n 's/^CONCHD_LIVEKIT_API_KEY=//p' "$genv")
gsecret=$(sed -n 's/^CONCHD_LIVEKIT_API_SECRET=//p' "$genv")
gtotp=$(sed -n 's/^CONCHD_TOTP_KEY=//p' "$genv")
[[ $gkey =~ ^gamma-[0-9a-f]{8}$ ]] && [[ $gsecret =~ ^[0-9a-f]{64}$ ]] && [ "$(printf '%s' "$gtotp" | base64 -d | wc -c)" = 32 ] ||
    fail "gamma's key, secret or TOTP key is not in the runbook's format"
grep -qxF "$gkey: $gsecret" "$etc/livekit-keys" || fail "the key pair is not in livekit-keys"
[ "$(stat -c %a "$etc/livekit-keys")" = 600 ] || fail "livekit-keys lost its mode"
[ "$(stat -c %a "$up_data/gamma")" = 700 ] || fail "gamma's data directory is mode $(stat -c %a "$up_data/gamma")"
grep -q '^conch-gamma:' "$work/passwd" || fail "no user conch-gamma"
grep -qx '# conch-instance gamma begin' "$caddyfile" && grep -qx 'gamma.example.test {' "$caddyfile" &&
    grep -qx $'\treverse_proxy 127.0.0.1:'"$gport" "$caddyfile" || fail "no marked Caddy block for gamma: $(cat "$caddyfile")"
grep -qx 'd '"$work/upbackups"'/removed 0700 conch-backup conch-backup 14d' "$work/tmpfiles/conch-removed.conf" ||
    fail "the tmpfiles rule is not right: $(cat "$work/tmpfiles/conch-removed.conf")"
grep -qx 'reload caddy' "$work/systemctl.calls" && grep -qx 'restart livekit' "$work/systemctl.calls" &&
    grep -qx 'start conchd@gamma' "$work/systemctl.calls" || fail "gamma: systemctl calls: $(cat "$work/systemctl.calls")"
if grep -q 'conch-backup@gamma.timer' "$work/systemctl.calls"; then fail "a temporary server got a backup timer"; fi
curl -fsS "http://127.0.0.1:$gport/healthz" | grep '"server_mode":"temporary"' >/dev/null || fail "gamma's /healthz does not say temporary"
[ "$(grep -c '^https://gamma.example.test/app/#/setup/' "$work/add.out")" = 1 ] || fail "the setup link is not on stdout once: $(cat "$work/add.out")"
grep -q "setup link for operator \"Nick O'Brien\"" "$work/add.err" || fail "the operator's name did not reach conchd whole: $(cat "$work/add.err")"
link=$(grep '^https://gamma.example.test/app/#/setup/' "$work/add.out")
# No secret is printed, logged by a stand-in, or written outside the env file
# (and, for the LiveKit secret, the key file).
for s in "$gsecret" "$gtotp" "$link"; do
    if grep -rqF -- "$s" "$work/add.err" "$work"/*.calls "$work/gamma.log"; then fail "a secret was printed or logged"; fi
done
if grep -qF -- "$gsecret" "$work/add.out" || grep -qF -- "$gtotp" "$work/add.out"; then fail "a secret is on stdout"; fi
for s in "$gsecret" "$gtotp"; do
    where=$(grep -rlF -- "$s" "$etc" "$work/caddy" "$work/tmpfiles" "$work/upbackups" "$up_data" "$opt" "$work/passwd" | sort)
    want=$genv
    [ "$s" != "$gsecret" ] || want=$(printf '%s\n' "$genv" "$etc/livekit-keys" | sort)
    [ "$where" = "$want" ] || fail "a secret is in $where"
done
ok "add-instance gamma --temporary: user, data, key, env (every key, temporary, optional), Caddy block, tmpfiles rule, LiveKit restarted, no timer; /healthz ok and temporary; the setup link once on stdout; no secret printed, logged or written elsewhere"

# The same name again: refused, nothing changed.
tree >"$work/t1"
status=0
ai gamma example.test --temporary --yes >"$work/again.out" 2>&1 || status=$?
[ "$status" = 1 ] && grep -q 'already exists' "$work/again.out" || fail "a second add of gamma: $(cat "$work/again.out")"
unchanged "$work/t1" "a second add of gamma"
ok "add-instance: a second run for the same name is refused and changes nothing"

# list-instances: every instance, its mode and health; not the stray files.
cp -p "$etc/alpha.env" "$etc/staging.env"
"$work/list-instances" >"$work/list.out" 2>&1 || fail "list-instances failed: $(cat "$work/list.out")"
grep -Eq '^gamma +[0-9]+ +temporary +optional +active +ok v0\.0\.1$' "$work/list.out" &&
    grep -Eq '^beta +[0-9]+ +normal +optional +active +ok v0\.0\.1$' "$work/list.out" &&
    grep -Eq '^alpha +8080 +normal +optional +inactive +no answer$' "$work/list.out" || fail "list-instances: $(cat "$work/list.out")"
[ "$(grep -c '^[a-z]' "$work/list.out")" = 3 ] || fail "list-instances lists something that is not an instance: $(cat "$work/list.out")"
[ "$("$work/list-instances" --names | tr '\n' ' ')" = 'alpha beta gamma ' ] || fail "list-instances --names: $("$work/list-instances" --names)"
[ "$("$work/list-instances" --addresses | tr '\n' ' ')" = 'ipv4 203.0.113.7 ipv6 2001:db8::7 ' ] ||
    fail "list-instances --addresses: $("$work/list-instances" --addresses)"
rm "$etc/staging.env"
ok "list-instances: each instance with port, mode, TOTP setting, unit and /healthz; excludes backup.env, staging.env and alpha.env.bak-alpha2"

# remove-instance refusals, each before any change.
ri_refuse() { # <reason> <command>...
    local reason=$1 status=0
    shift
    "$@" >"$work/ri.out" 2>&1 || status=$?
    [ "$status" != 0 ] && grep -qF -- "$reason" "$work/ri.out" || fail "remove-instance ($*): $(cat "$work/ri.out")"
    unchanged "$work/t1" "remove-instance $*"
}
ri_refuse 'is a normal server' typed beta "$work/remove-instance" beta
ri_refuse 'bad name' "$work/remove-instance" '../gamma'
ri_refuse 'shared names' "$work/remove-instance" backup --force-normal
ri_refuse 'without' typed alpha "$work/remove-instance" alpha --force-normal
grep -q 'remove that block by hand' "$work/ri.out" || fail "alpha's unmarked block: does not say to edit by hand"
ri_refuse 'on a terminal, and there is none' setsid -w "$work/remove-instance" gamma
ri_refuse "you typed 'gamm', not 'gamma'" typed gamm "$work/remove-instance" gamma
mkdir -m 0700 "$work/elsewhere-data"
ln -s "$work/elsewhere-data" "$up_data/iota"
tree >"$work/t1"
ri_refuse 'is a symlink' typed iota "$work/remove-instance" iota --force-normal
rm "$up_data/iota"
ln -s "$genv" "$etc/iota.env"
tree >"$work/t1"
ri_refuse 'is a symlink' typed iota "$work/remove-instance" iota --force-normal
rm "$etc/iota.env"
[ -d "$work/elsewhere-data" ] && [ -f "$genv" ] || fail "a refused removal followed a symlink"
rm -rf "${work:?}/elsewhere-data"
kill -0 "$(cat "$work/pids/gamma")" || fail "a refused removal stopped gamma"
ok "remove-instance: a normal server without --force-normal, a bad or shared name, alpha's unmarked Caddy block, no terminal, a wrongly typed name and a symlinked data directory or env file are refused before any change"

# The mode: temporary only when every line naming CONCHD_MODE is exactly
# CONCHD_MODE=temporary. systemd also reads an indented line, blanks around
# '=', export and quotes, so each of these is a normal server, refused
# without --force-normal; so is a continued line that may swallow the
# assignment, and a carriage return; and a quoted value running over
# several lines, inside which CONCHD_MODE=temporary is no assignment at all.
mode_cases=(
    $'CONCHD_MODE=temporary\n CONCHD_MODE=normal'
    $'CONCHD_MODE=temporary\n\tCONCHD_MODE=normal'
    $'CONCHD_MODE=temporary\nCONCHD_MODE = normal'
    $'CONCHD_MODE=temporary\nexport CONCHD_MODE=normal'
    $'CONCHD_MODE="temporary"'
    $'CONCHD_LISTEN=127.0.0.1:1 \\\nCONCHD_MODE=temporary'
    $'CONCHD_MODE=temporary\r'
    $' # CONCHD_MODE=temporary'
    $'OTHER=\'\nCONCHD_MODE=temporary\n\''
    $'OTHER="\nCONCHD_MODE=temporary\n"'
)
for m in "${mode_cases[@]}"; do
    printf '%s\n' "$m" >"$etc/omicron.env"
    tree >"$work/t1"
    ri_refuse 'is a normal server' typed omicron "$work/remove-instance" omicron
    "$work/list-instances" | grep -E '^omicron +\? +normal ' >/dev/null || fail "list-instances shows omicron as temporary for: $m"
done
printf '# a comment that names CONCHD_MODE=normal\nCONCHD_MODE=temporary\nCONCHD_MODE=temporary\n' >"$etc/omicron.env"
"$work/list-instances" | grep -E '^omicron +\? +temporary ' >/dev/null || fail "list-instances: a plain temporary env file is not temporary"
rm "$etc/omicron.env"
ok "remove-instance and list-instances: CONCHD_MODE is temporary only when every line naming it is exactly CONCHD_MODE=temporary"

# A name of which nothing is on this droplet is refused, exit 2.
tree >"$work/t1"
for n in zz ssh; do
    status=0
    typed "$n" "$work/remove-instance" "$n" --force-normal >"$work/ri.out" 2>&1 || status=$?
    [ "$status" = 2 ] && grep -q "nothing of $n is on this droplet" "$work/ri.out" || fail "remove-instance $n: exit $status: $(cat "$work/ri.out")"
    unchanged "$work/t1" "remove-instance $n"
done
ok "remove-instance: a name with nothing on the droplet is refused with exit 2"

# Removal: exactly what add-instance made goes, after a final archive, which
# waits in removed/ for the tmpfiles rule.
gpid=$(cat "$work/pids/gamma")
: >"$work/systemctl.calls"
typed gamma "$work/remove-instance" gamma >"$work/rm.out" 2>&1 || fail "remove-instance gamma failed: $(cat "$work/rm.out")"
! kill -0 "$gpid" 2>/dev/null || fail "gamma's conchd still runs"
grep -qx 'stop conchd@gamma' "$work/systemctl.calls" && grep -qx 'disable conchd@gamma' "$work/systemctl.calls" &&
    grep -qx 'stop conch-backup@gamma.timer' "$work/systemctl.calls" && grep -qx 'reload caddy' "$work/systemctl.calls" &&
    grep -qx 'restart livekit' "$work/systemctl.calls" || fail "removal: systemctl calls: $(cat "$work/systemctl.calls")"
# (sha256sum's lines start with the hash, so the paths are matched anywhere.)
d=$(diff <(grep -vF -e "$work/upbackups/removed" -e "$work/tmpfiles/conch-removed.conf" "$work/t0") \
    <(tree | grep -vF -e "$work/upbackups/removed" -e "$work/tmpfiles/conch-removed.conf") || true)
[ -z "$d" ] || fail "removal did not leave the droplet as it was before gamma was added:
$d"
cmp -s "$caddyfile" "$work/Caddyfile.as-deployed" || fail "the Caddyfile after removal differs from before the add"
final=$(ls "$work"/upbackups/removed/gamma-*/conch-gamma-*.tar.gz)
tar -tzf "$final" | grep -x conch.db >/dev/null || fail "the final archive holds no conch.db"
[ ! -e "$work/shared-user-touched" ] || fail "userdel was asked for a shared user"
grep -q 'A and AAAA for gamma.example.test' "$work/rm.out" || fail "removal does not print the DNS records to delete: $(cat "$work/rm.out")"
ok "remove-instance gamma: typed confirmation, stopped, final archive moved to removed/, and exactly what add-instance made is gone (the Caddyfile byte for byte)"

# Add delta while beta is on the canary release, then take both instances
# through an upgrade and a rollback. Delta uses password-only operators and
# a backup timer.
dport=$((gport + 1))
up v0.0.2 beta >"$work/up-before-add.out" 2>&1 || fail "could not set up mixed releases: $(cat "$work/up-before-add.out")"
: >"$work/systemctl.calls"
printf '8 A delta 203.0.113.7\n9 AAAA delta 2001:db8::7\n' >>"$work/dns-records"
# The conchd the instance's steps run (the bootstrap) must not hold the
# descriptor of the lock on the env directory: this one refuses to run if it does.
# (Swapped by rename: beta runs from that file, which cannot be written.)
lock_release=$opt/releases/v0.0.1
mv "$lock_release/conchd" "$work/conchd-unwrapped"
# shellcheck disable=SC2016 # expanded by the wrapper
printf '#!/bin/sh\nif [ -e /proc/$$/fd/9 ]; then echo "conchd: started holding the lock descriptor 9" >&2; exit 9; fi\nexec %s "$@"\n' \
    "'$work/conchd-unwrapped'" >"$work/conchd-wrapper"
chmod 0755 "$work/conchd-wrapper"
mv "$work/conchd-wrapper" "$lock_release/conchd"
status=0
if "$work/add-instance" delta example.test --operator-totp optional --port "$dport" --yes >"$work/add-delta.out" 2>&1; then
    fail "add-instance picked a release on a mixed host"
fi
grep -q 'give --release <tag>. Installed releases: v0.0.1 v0.0.2' "$work/add-delta.out" &&
    [ ! -e "$opt/instances/delta" ] && [ ! -s "$work/systemctl.calls" ] ||
    fail "add-instance mixed-release refusal did not list installed releases or changed the droplet: $(cat "$work/add-delta.out")"
if "$work/add-instance" delta example.test --release v0.0.9 --port "$dport" --yes >"$work/add-delta.out" 2>&1; then
    fail "add-instance accepted a release available for download but absent from the release store"
fi
grep -q 'v0.0.9 is not installed' "$work/add-delta.out" && [ ! -e "$opt/releases/v0.0.9" ] ||
    fail "add-instance failed to reject an uninstalled release: $(cat "$work/add-delta.out")"
onpty "$work/add-instance" delta example.test --operator-totp optional --port "$dport" --release v0.0.1 --yes >"$work/add-delta.out" 2>&1 || status=$?
mv -f "$work/conchd-unwrapped" "$lock_release/conchd"
[ "$status" = 0 ] || fail "add-instance delta failed: $(cat "$work/add-delta.out")"
[ "$(readlink "$opt/instances/delta/current")" = "$opt/releases/v0.0.1" ] || fail "delta was not seeded from the requested release"
if grep -q 'holding the lock descriptor' "$work/add-delta.out"; then fail "the bootstrap ran holding the lock's descriptor"; fi
grep -qx 'enable conch-backup@delta.timer' "$work/systemctl.calls" || fail "a normal server got no backup timer"
if grep -q '^CONCHD_MODE=' "$etc/delta.env"; then fail "a normal server's env file sets CONCHD_MODE"; fi
dversion() { curl -fsS "http://127.0.0.1:$dport/healthz" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p'; }
[ "$(version)" = v0.0.2 ] && [ "$(dversion)" = v0.0.1 ] || fail "delta did not start on the requested release during a mixed rollout"
up --rollback beta >"$work/rb-after-add.out" 2>&1 || fail "beta rollback after adding delta failed: $(cat "$work/rb-after-add.out")"
ok "add-instance: a mixed host requires an installed release; delta boots on the selected release while beta serves the canary release"
cp "$journal" "$work/deploys-before-two"
history_lines=$(wc -l <"$journal")
beta_schema=$(sqlite3 "$up_data/beta/conch.db" 'PRAGMA user_version')
delta_schema=$(sqlite3 "$up_data/delta/conch.db" 'PRAGMA user_version')
previous_sha=$(sha256sum <"$opt/releases/v0.0.1/conchd")
previous_sha=${previous_sha%% *}
up --verified-by workstation v0.0.2 beta delta >"$work/up-two.out" 2>&1 || fail "the upgrade of beta and delta failed: $(cat "$work/up-two.out")"
[ "$(version)" = v0.0.2 ] && [ "$(dversion)" = v0.0.2 ] || fail "after the upgrade of two: beta $(version), delta $(dversion)"
[ "$(wc -l <"$journal")" = "$((history_lines + 2))" ] || fail "upgrading two instances did not append two records"
for i in beta delta; do
    schema_before=$beta_schema
    [ "$i" != delta ] || schema_before=$delta_schema
    schema_after=$(sqlite3 "$up_data/$i/conch.db" 'PRAGMA user_version')
    archive=$(sed -n 's/^backup_before=//p' "$opt/state/$i")
    digest=$(sha256sum <"$archive")
    tail -n 2 "$journal" | jq -es --arg instance "$i" --arg sha "$upgrade_sha" --arg backup "${archive##*/}" \
        --arg backup_sha "${digest%% *}" --argjson before "$schema_before" --argjson after "$schema_after" '
        map(select(.instance == $instance)) | length == 1 and (.[0] |
            .environment == "production" and .from_tag == "v0.0.1" and .to_tag == "v0.0.2"
            and .result == "ok" and .verified_by == "workstation" and .operator == "deploy.tester"
            and .executable_sha256 == $sha and .schema_before == $before and .schema_after == $after
            and .backup_filename == $backup and .backup_sha256 == $backup_sha
            and .healthz == {status: "ok", version: "v0.0.2"}
            and (.timestamp | fromdateiso8601 > 0))
    ' >/dev/null || fail "bad deployment record for $i: $(tail -n 2 "$journal")"
done
cp "$journal" "$work/deploys-after-two"
up --rollback beta delta >"$work/rb-two.out" 2>&1 || fail "the rollback of beta and delta failed: $(cat "$work/rb-two.out")"
[ "$(version)" = v0.0.1 ] && [ "$(dversion)" = v0.0.1 ] || fail "after the rollback of two: beta $(version), delta $(dversion)"
[ "$(wc -l <"$journal")" = "$((history_lines + 4))" ] || fail "rolling back two instances did not append two records"
head -n "$history_lines" "$journal" | cmp -s "$work/deploys-before-two" - || fail "the upgrade changed earlier records"
head -n "$((history_lines + 2))" "$journal" | cmp -s "$work/deploys-after-two" - || fail "the rollback changed earlier records"
tail -n 2 "$journal" | jq -es --arg sha "$previous_sha" '
    map(.instance) == ["beta", "delta"] and all(.[]; .result == "rolled_back" and .verified_by == null
        and .from_tag == "v0.0.2" and .to_tag == "v0.0.1" and .executable_sha256 == $sha
        and .healthz == {status: "ok", version: "v0.0.1"})
' >/dev/null || fail "bad rollback records: $(tail -n 2 "$journal")"
ok "conch-upgrade: two instances upgraded and rolled back together, with measured deployment records appended"

# Fail the first append after all instances have stopped. The next instance
# must still restart, pass its health check and record its own outcome.
mkdir "$work/fail-append-tools"
cat >"$work/fail-append-tools/dd" <<'STANDIN'
#!/usr/bin/env bash
if [ -e "$CONCH_TEST_FAIL_APPEND" ]; then
    rm -- "$CONCH_TEST_FAIL_APPEND"
    exit 1
fi
exec "$CONCH_TEST_REAL_DD" "$@"
STANDIN
chmod +x "$work/fail-append-tools/dd"
touch "$work/fail-next-append"
status=0
CONCH_TEST_REAL_DD=$(command -v dd) CONCH_TEST_FAIL_APPEND=$work/fail-next-append PATH=$work/fail-append-tools:$PATH \
    up --verified-by operator-supplied v0.0.2 beta delta >"$work/up-append-fail.out" 2>&1 || status=$?
[ "$status" -eq 1 ] || fail "append failure: expected exit 1, got $status: $(cat "$work/up-append-fail.out")"
grep -q 'WARNING: could not record ok for beta' "$work/up-append-fail.out" || fail "the failed append did not warn"
[ "$(version)" = v0.0.2 ] && [ "$(dversion)" = v0.0.2 ] || fail "the failed append interrupted the restarts"
[ "$(wc -l <"$journal")" = "$((history_lines + 5))" ] && tail -n 1 "$journal" | jq -e '
    .instance == "delta" and .result == "ok" and .verified_by == "operator-supplied"
    and .healthz == {status: "ok", version: "v0.0.2"}
' >/dev/null || fail "the failed append interrupted later health checks or recorded the wrong outcome"
ok "conch-upgrade: a failed journal append warns and exits non-zero after both instances are healthy"

# Rollback must work when the journal cannot be opened safely.
mv "$journal" "$work/saved-journal"
cp "$work/saved-journal" "$work/deploys-before-unavailable"
ln -s "$work/saved-journal" "$journal"
up --rollback beta delta >"$work/rb-no-journal.out" 2>&1 || fail "rollback with an unavailable journal failed: $(cat "$work/rb-no-journal.out")"
grep -q 'WARNING: deployment journal unavailable' "$work/rb-no-journal.out" || fail "rollback did not warn about the unavailable journal"
[ "$(version)" = v0.0.1 ] && [ "$(dversion)" = v0.0.1 ] || fail "rollback with an unavailable journal did not restart both instances"
cmp -s "$work/saved-journal" "$work/deploys-before-unavailable" || fail "rollback appended through the journal symlink"
rm "$journal"
mv "$work/saved-journal" "$journal"
ok "conch-upgrade: an unavailable journal warns and both instances roll back"

CONCH_DATA_ROOT=$up_data CONCH_BACKUP_DIR=$work/upbackups "$deploy/conch-backup.sh" delta --local-only >/dev/null 2>&1 ||
    fail "a backup of delta failed"
releases_before=$(sha256sum "$opt"/releases/*/conchd)
beta_before=$(stat -c '%i %N' "$beta_pointer")
touch "$opt/state/delta.new"
ln -s "$opt/releases/v0.0.2" "$opt/instances/delta/rollback-pending"
typed delta "$work/remove-instance" delta >"$work/rm-delta-normal.out" 2>&1 && fail "delta, a normal server, was removed without --force-normal"
typed delta "$work/remove-instance" delta --force-normal --purge-backups >"$work/rm-delta.out" 2>&1 ||
    fail "remove-instance delta failed: $(cat "$work/rm-delta.out")"
[ ! -e "$work/upbackups/delta" ] && [ ! -e "$opt/state/delta" ] && [ ! -e "$etc/delta.env" ] && [ ! -e "$up_data/delta" ] ||
    fail "delta's backups, rollback record, env file or data were left"
[ ! -e "$opt/state/delta.new" ] || fail "delta's staged rollback record was left"
[ ! -e "$opt/instances/delta" ] && [ "$(stat -c '%i %N' "$beta_pointer")" = "$beta_before" ] &&
    [ "$(sha256sum "$opt"/releases/*/conchd)" = "$releases_before" ] || fail "delta removal left a pointer or changed another pointer or release"
for t in "$work"/upbackups/removed/delta-*; do
    [ ! -e "$t" ] || fail "--purge-backups moved delta's archives instead of deleting them"
done
grep -qx 'stop conch-backup@delta.timer' "$work/systemctl.calls" || fail "delta's timer was not stopped"
ok "remove-instance delta --force-normal --purge-backups: a normal server with a timer, a rollback record and pre-upgrade archives is gone entirely"

# Interrupted once conchd answers (here while the check through Caddy is
# still failing): the server is kept, running, exit 4.
printf '14 A rho 203.0.113.7\n15 AAAA rho 2001:db8::7\n' >>"$work/dns-records"
touch "$work/fail-public"
: >"$work/public-curl.calls"
onpty env CONCH_HEALTH_TIMEOUT=180 "$work/add-instance" rho example.test --temporary --port "$((gport + 3))" --yes >"$work/rho.out" 2>&1 &
rpid=$!
wait_started=$SECONDS
while [ $((SECONDS - wait_started)) -lt "$health_wait" ]; do
    if grep -q 'rho.example.test' "$work/public-curl.calls"; then break; fi
    sleep 0.2
done
grep -q 'rho.example.test' "$work/public-curl.calls" || fail "add-instance rho never reached the check through Caddy: $(cat "$work/rho.out")"
pkill -TERM -f "^bash $deploy/add-instance.sh rho " || fail "no add-instance rho to interrupt"
status=0
wait "$rpid" || status=$?
rm -f "$work/fail-public"
[ "$status" = 4 ] && grep -q 'the server is kept and runs' "$work/rho.out" || fail "an interrupted add after commit: exit $status, want 4: $(cat "$work/rho.out")"
[ -f "$etc/rho.env" ] && kill -0 "$(cat "$work/pids/rho")" || fail "an interruption after commit undid rho"
typed rho "$work/remove-instance" rho >"$work/rm-rho.out" 2>&1 || fail "removing rho failed: $(cat "$work/rm-rho.out")"
sed -i '/ rho /d' "$work/dns-records"
ok "add-instance: interrupted after conchd answered, the server is kept and it exits 4"

# --- conch-server, against an ssh that runs the droplet's side here ---------
#
# A checkout with ops/deploy at the tag the "droplet" runs (v0.0.1), the
# droplet's /opt/conch/bin empty, a doctl that keeps the DNS records above,
# and DNS-over-HTTPS answered from them. The ssh stand-in runs the remote
# command with bash, as sshd hands it to root's shell, so the quoting is
# exercised for real. A doctl or ssh found on PATH instead of the stand-ins
# fails the test: the real ones are never run.

repo=$work/repo
mkdir -p "$repo/ops/deploy" "$work/remote-bin" "$sb/never"
cp "$deploy"/*.sh "$repo/ops/deploy/"
# A fixture repository of its own, untouched by global signing or hooks.
# Build the older layouts from fixture content, regardless of the checkout's
# HEAD, so these checks still cover legacy layouts after the change lands.
fixture_git() { git -C "$repo" -c user.name=test -c user.email=test@example.test -c commit.gpgsign=false \
    -c tag.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
fixture_git init -q -b fixture
rm "$repo/ops/deploy/set-environment.sh"
fixture_git add ops
fixture_git commit -q --no-verify -m pre-environment-fixture
fixture_git tag v0.0.0
cp "$deploy"/*.sh "$repo/ops/deploy/"
sed 's|^ExecStart=.*|ExecStart=/opt/conch/current/conchd serve|' "$deploy/conchd@.service" >"$repo/ops/deploy/conchd@.service"
fixture_git add ops
fixture_git commit -q --no-verify -m shared-pointer-fixture
fixture_git tag shared-pointer
fixture_git tag v0.0.0-alpha.1
cp "$deploy/conchd@.service" "$repo/ops/deploy/"
fixture_git add ops
fixture_git commit -q --no-verify -m per-instance-fixture
fixture_git tag v0.0.1
main_ancestor=$(fixture_git rev-parse HEAD)
fixture_git commit -q --no-verify --allow-empty -m main-tip
fixture_git branch -f main HEAD
git clone -q --bare "$repo" "$work/scripts-origin"
fixture_git remote add origin "$work/scripts-origin"
fixture_git commit -q --no-verify --allow-empty -m unreviewed
unreviewed=$(fixture_git rev-parse HEAD)
fixture_git tag v0.0.1-rc.1
for t in ssh doctl gh; do
    printf '#!/bin/sh\ntouch %q\nexit 99\n' "$work/real-$t-called" >"$sb/never/$t"
done
cat >"$sb/ssh" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for ssh: logs its arguments and runs the remote command here, with
# the droplet's locations
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/ssh.calls"
while [ $# -gt 0 ]; do
    case "$1" in
        -t | -T) shift ;;
        -F) [ "$2" = none ] || exit 255; shift 2 ;;
        -o)
            # The shared connection's control directory, as each call sees it.
            case "$2" in ControlPath=*) d=${2#ControlPath=}; stat -c '%a %n' "${d%/*}" >>"$w/ssh.ctl" ;; esac
            shift 2
            ;;
        -i) shift 2 ;;
        --) shift; break ;;
        *) echo "stand-in ssh: unexpected $1" >&2; exit 255 ;;
    esac
done
case "$1" in
    root@203.0.113.7) export FIXTURE_ZONE=example.test ;;
    root@203.0.113.8) export FIXTURE_ZONE=staging.example.test ;;
    *) exit 255 ;;
esac
shift
. "$w/droplet.env"
if [ "$FIXTURE_ZONE" = staging.example.test ]; then export CONCH_ETC=$w/staging-etc; fi
# Map the real marker's path to the fixture's /etc/conch.
command=${*//\/etc\/conch\/environment/$CONCH_ETC/environment}
if [[ $command = 'bash -s -- '* && -n ${CONCH_TEST_LAYOUT:-} ]]; then
    printf '%s\n' "$CONCH_TEST_LAYOUT"
    exit 0
fi
if [[ $command = *' conchd@.service 0644' && -n ${CONCH_TEST_CORRUPT_UNIT:-} ]]; then
    bash -c "$command" && sed -i '/^User=/d' "$CONCH_TEST_CORRUPT_UNIT"
    exit $?
fi
exec bash -c "$command"
STANDIN
cat >"$sb/gh" <<'STANDIN'
#!/usr/bin/env bash
set -euo pipefail
w=$CONCH_TEST_WORK
mode=${CONCH_TEST_GH_MODE:-ok}
printf '%s\n' "$*" >>"$w/gh.calls"
[[ $4 = --repo && $5 = njdaniel/conch && $GH_HOST = github.com ]] || exit 9
case "$1 $2" in
    "release download")
        [[ $3 = v0.0.9 && $6 = --pattern && $7 = "conchd_${3}_linux_"* ]] || exit 9
        tag=$3 asset=$7
        shift 7
        manifest=
        if [[ $# -eq 4 && $1 = --pattern && $2 = checksums.txt ]]; then
            manifest=$w/approved-checksums.txt
            shift 2
        fi
        [[ $# -eq 2 && $1 = --dir && "$(stat -c %a -- "$2")" = 700 ]] || exit 9
        printf '%s\n' "$2" >>"$w/gh.dirs"
        file=$w/bin/conchd-v0.0.2
        [ "$mode" != altered ] || file=$w/release/$tag/$asset
        cp -- "$file" "$2/$asset"
        if [[ -n $manifest ]]; then cp -- "$manifest" "$2/checksums.txt"; fi
        ;;
    "attestation verify")
        [[ $# -eq 11 && $6 = --signer-workflow && $8 = --source-ref && ${10} = --format && ${11} = json ]] || exit 9
        signer=njdaniel/conch/.github/workflows/release.yml
        ref=refs/tags/v0.0.9
        case "$mode" in
            wrong-workflow) signer=njdaniel/conch/.github/workflows/other.yml ;;
            wrong-ref) ref=refs/tags/v0.0.8 ;;
            unavailable) exit 1 ;;
        esac
        [[ $7 = "$signer" && $9 = "$ref" ]] || exit 1
        asset=${3##*/}
        file=$w/bin/conchd-v0.0.2
        if [[ $asset = checksums.txt ]]; then file=$w/approved-checksums.txt; fi
        cmp -s -- "$3" "$file" || exit 1
        subject=$asset
        digest=$(sha256sum <"$3")
        if [ "$mode" = wrong-subject ]; then subject=other-"$asset"; fi
        jq -n --arg subject "$subject" --arg asset "$asset" --arg sha "${digest%% *}" '
            [{verificationResult: {statement: {subject: [
                {name: $asset, digest: {sha256: ("0" * 64)}},
                {name: $subject, digest: {sha256: $sha}}
            ]}}}]
        '
        ;;
    *) exit 9 ;;
esac
STANDIN
cat >"$sb/doctl" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for doctl on the zone example.test, keeping the test's DNS records
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/doctl.calls"
if [ -n "${!DIGITALOCEAN_*}" ]; then touch "$w/doctl-inherited-env"; exit 9; fi
case "$1 $2:$7" in
    "--context conch-production:example.test" | "--context conch-staging:staging.example.test") ;;
    *) exit 9 ;;
esac
[ "$3 $4 $5" = "compute domain records" ] || exit 9
verb=$6
shift 7
case "$verb" in
    list) [ "$*" = "--format ID,Type,Name,Data --no-header" ] || exit 9; cat "$w/dns-records" ;;
    create)
        while [ $# -gt 0 ]; do
            case "$1" in --record-type) t=$2; shift ;; --record-name) n=$2; shift ;; --record-data) d=$2; shift ;; esac
            shift
        done
        id=$((100 + $(wc -l <"$w/dns-records")))
        echo "$id $t $n $d" >>"$w/dns-records"
        echo "$id" ;;
    delete) [ "$2" = --force ] && grep -q "^$1 " "$w/dns-records" || exit 9; sed -i "/^$1 /d" "$w/dns-records" ;;
    *) exit 9 ;;
esac
STANDIN
cat >"$sb/doh" <<'STANDIN'
#!/usr/bin/env bash
# stand-in for curl's DNS-over-HTTPS queries, answered from the test's DNS records
w=$CONCH_TEST_WORK
printf '%s\n' "$*" >>"$w/doh.calls"
q=${!#}
q=${q#*\?name=}
name=${q%%&*}
t=${q##*type=}
case "$name" in
    *.staging.example.test) label=${name%.staging.example.test} ;;
    *) label=${name%.example.test} ;;
esac
awk -v t="$t" -v n="$label" -v q="$name" '
    BEGIN { c = (t == "A") ? 1 : 28; printf "{\"Status\":0,\"Answer\":[" }
    $2 == t && $3 == n { printf "%s{\"name\":\"%s.\",\"type\":%d,\"TTL\":300,\"data\":\"%s\"}", (k++ ? "," : ""), q, c, $4 }
    END { print "]}" }' "$w/dns-records"
STANDIN
chmod 0755 "$sb"/*
ssh-keygen -qt ed25519 -N '' -f "$work/id_production"
ssh-keygen -qt ed25519 -N '' -f "$work/id_staging"
mkdir -m 0700 "$work/settings" "$work/bad-settings" "$work/doc-settings"
cat >"$work/settings/server-production.env" <<EOF
# conch-server settings for the test
CONCH_SERVER_ENV=production
CONCH_SERVER_HOST=root@203.0.113.7
CONCH_SERVER_DOMAIN=example.test
CONCH_SERVER_SSH_KEY=$work/id_production
CONCH_SERVER_DOCTL_CONTEXT=conch-production
CONCH_SERVER_OPERATOR=Nick O'Brien
EOF
sed -e 's/production/staging/g' -e 's/203.0.113.7/203.0.113.8/' \
    -e 's/DOMAIN=example.test/DOMAIN=staging.example.test/' \
    "$work/settings/server-production.env" >"$work/settings/server-staging.env"
for entry in 'production .7' 'staging .8'; do
    read -r target octet <<<"$entry"
    printf '203.0.113%s %s\n' "$octet" "$(cut -d' ' -f1,2 "$work/id_$target.pub")" \
        >"$work/settings/known_hosts-$target"
done
chmod 0600 "$work/settings"/*
cp "$work/settings/"* "$work/bad-settings/"
# $work/cs: conch-server with the stand-ins, as one command (so it can run
# under script(1)); CS_CONFIG selects another configuration directory, and
# CS_GH selects a different gh fixture.
cat >"$work/cs" <<EOF
#!/usr/bin/env bash
export CONCH_SERVER_CONFIG_DIR=\${CS_CONFIG:-$work/settings} SSH=$sb/ssh DOCTL=$sb/doctl CURL=$sb/doh CONCH_SERVER_REPO=$repo
export GH=\${CS_GH:-$sb/gh}
export CONCH_SERVER_REMOTE_OPT=$(readlink -f "$opt") CONCH_SERVER_REMOTE_BIN=$work/remote-bin
export CONCH_SERVER_DOH='https://one.test/dns-query https://two.test/resolve' CONCH_SERVER_DNS_TIMEOUT=5 CONCH_SERVER_DNS_INTERVAL=0
export PATH=$sb/never:\$PATH
exec $(printf %q "$PWD/ops/conch-server") "\$@"
EOF
chmod 0755 "$work/cs"
cs() { "$work/cs" --env production "$@"; }

# Settings that are not exactly what they should be are refused before
# anything runs.
no_calls() {
    [ ! -s "$work/ssh.calls" ] && [ ! -s "$work/doctl.calls" ] ||
        fail "conch-server ran ssh or doctl: $(cat "$work/cs-bad.out")"
}
rejected() {
    local status=0
    "$@" >"$work/cs-bad.out" 2>&1 || status=$?
    [ "$status" = 2 ] || fail "$*: expected exit 2, got $status: $(cat "$work/cs-bad.out")"
    no_calls
}
for command in 'new beta' 'rm beta' list 'upgrade v0.0.1' sync; do
    read -ra words <<<"$command"
    rejected "$work/cs" "${words[@]}"
done
rejected "$work/cs" --env test list
rejected "$work/cs" --env production list --env staging
CONCH_SERVER_ENV=production rejected "$work/cs" list
CONCH_SERVER_CONFIG=$work/settings/server-staging.env rejected cs list
rejected cs new staging
rejected cs rm staging
rejected cs new 'kappa;id'
# shellcheck disable=SC2016 # the payload is literal
rejected cs new kappa --operator '$(id)'

bad=$work/bad-settings/server-production.env
peer=$work/bad-settings/server-staging.env
# shellcheck disable=SC2016 # the payloads are literal
for c in host domain extra twice empty-twice loose mismatch staging-zone context key-path copied-host shared-context; do
    cp -p "$work/settings/server-production.env" "$bad"
    case $c in
        host) sed -i 's/^CONCH_SERVER_HOST=.*/CONCH_SERVER_HOST=root@203.0.113.7;touch x/' "$bad" ;;
        domain) sed -i 's/^CONCH_SERVER_DOMAIN=.*/CONCH_SERVER_DOMAIN=$(id).test/' "$bad" ;;
        extra) echo 'PATH=/tmp' >>"$bad" ;;
        twice) echo 'CONCH_SERVER_DOMAIN=example.org' >>"$bad" ;;
        empty-twice) sed -i '/^CONCH_SERVER_OPERATOR=/i CONCH_SERVER_OPERATOR=' "$bad" ;;
        loose) chmod 0620 "$bad" ;;
        mismatch) sed -i 's/ENV=production/ENV=staging/' "$bad" ;;
        staging-zone) sed -i 's/DOMAIN=example.test/DOMAIN=staging.example.test/' "$bad" ;;
        context) sed -i 's/CONTEXT=conch-production/CONTEXT=default/' "$bad" ;;
        key-path) sed -i 's@/id_production@/../id_production@' "$bad" ;;
        copied-host) sed -i 's/root@203.0.113.7/other@203.0.113.8./' "$bad" ;;
        shared-context) sed -i 's/CONTEXT=conch-production/CONTEXT=conch-staging/' "$bad" ;;
    esac
    CS_CONFIG=$work/bad-settings rejected cs list
done
cp -p "$work/settings/server-production.env" "$bad"
chmod 0644 "$work/id_production"
CS_CONFIG=$work/bad-settings rejected cs list
chmod 0600 "$work/id_production"
chmod 0755 "$work/bad-settings"
CS_CONFIG=$work/bad-settings rejected cs list
chmod 0700 "$work/bad-settings"

# Check the actual deploy key even when the adjacent public file differs.
cp -p "$work/id_production" "$work/copied-key"
cp "$work/id_staging.pub" "$work/copied-key.pub"
ln -s "$work/id_production" "$work/linked-key"
for c in copied-key linked-key; do
    sed "s|id_staging|$c|" "$work/settings/server-staging.env" >"$peer"
    CS_CONFIG=$work/bad-settings rejected cs list
    grep -q 'share key_fingerprint' "$work/cs-bad.out" || fail "did not detect $c"
done
chmod 0666 "$peer"
CS_CONFIG=$work/bad-settings rejected cs list
rm "$peer"
mv "$bad" "$work/bad-settings/server.env"
CS_CONFIG=$work/bad-settings rejected cs list
mv "$work/bad-settings/server.env" "$bad"
rm "$work/bad-settings/known_hosts-production"
CS_CONFIG=$work/bad-settings rejected cs list
cp "$work/settings/known_hosts-staging" "$work/bad-settings/known_hosts-production"
CS_CONFIG=$work/bad-settings rejected cs list
cp "$work/settings/known_hosts-production" "$work/bad-settings/"
# This explicit old ref is known locally; the running tag needs a remote read.
rejected cs sync --scripts-ref v0.0.0
rejected cs rm beta --scripts-ref v0.0.0
onpty "$work/cs" --env production new legacy --scripts-ref v0.0.0 >"$work/cs-bad.out" 2>&1 &&
    fail "new accepted pre-split scripts"
no_calls
rejected cs sync --scripts-ref shared-pointer
grep -qF 'must be a release tag' "$work/cs-bad.out" || fail "invalid scripts tag refusal: $(cat "$work/cs-bad.out")"
rejected cs sync --scripts-ref "$unreviewed"
grep -qF 'must name a commit on the fetched origin/main' "$work/cs-bad.out" ||
    fail "non-ancestor scripts ref refusal: $(cat "$work/cs-bad.out")"
ok "conch-server: unsafe arguments and settings, cross-environment targets and explicit old refs make zero SSH and doctl calls"

# Marker failures need one read-only SSH call. No sync, DNS or other SSH.
for marker in missing mismatch loose; do
    rm -f "$work/ssh.calls" "$etc/environment"
    case "$marker" in
        mismatch) printf 'staging\n' >"$etc/environment" ;;
        loose) printf 'production\n' >"$etc/environment"; chmod 0664 "$etc/environment" ;;
    esac
    if CS_CONFIG=$work/bad-settings cs sync >"$work/cs-bad.out" 2>&1; then fail "$marker marker was accepted"; fi
    grep -q 'set-environment.sh' "$work/cs-bad.out" || fail "no marker migration help"
    [ "$(wc -l <"$work/ssh.calls")" = 1 ] && grep -qF /etc/conch/environment "$work/ssh.calls" &&
        [ ! -s "$work/doctl.calls" ] || fail "$marker marker allowed calls other than the probe"
done
printf 'production\n' >"$etc/environment"
chmod 0644 "$etc/environment"
rm -f "$work/ssh.calls"
ln -s "$opt/releases/v0.0.1" "$opt/current"
mv "$beta_pointer" "$beta_pointer.saved"
if cs sync >"$work/cs-bad.out" 2>&1; then fail "sync fell back to the legacy pointer"; fi
grep -q 'beta=(missing or invalid pointer).*--scripts-ref' "$work/cs-bad.out" || fail "unexpected missing-pointer error: $(cat "$work/cs-bad.out")"
[ "$(wc -l <"$work/ssh.calls")" = 2 ] && grep -qF 'bash -s' "$work/ssh.calls" &&
    [ ! -s "$work/doctl.calls" ] && [ -z "$(ls -A "$work/remote-bin")" ] ||
    fail "the missing pointer allowed more than the marker and pointer reads"
mv "$beta_pointer.saved" "$beta_pointer"
rm "$opt/current"
rm -f "$work/ssh.calls"
ok "conch-server: the first pinned SSH command fails closed on an absent, mismatched or unsafe marker; sync does not fall back when an instance pointer is missing"

if cs sync --scripts-ref v0.0.0-alpha.1 >"$work/cs-bad.out" 2>&1; then fail "sync installed shared-pointer scripts on a converted host"; fi
grep -q 'predates per-instance release pointers' "$work/cs-bad.out" || fail "unexpected shared-pointer sync error: $(cat "$work/cs-bad.out")"
[ -z "$(ls -A "$work/remote-bin")" ] || fail "refusing legacy scripts changed the installed scripts"
rm -f "$work/ssh.calls"

for layout in 'instance ../beta v0.0.1' 'instance beta ../v0.0.1' 'installed ../v0.0.1'; do
    if CONCH_TEST_LAYOUT=$layout cs sync >"$work/cs-bad.out" 2>&1; then
        fail "sync accepted an unsafe droplet report: $layout"
    fi
    grep -q 'the droplet reported an invalid' "$work/cs-bad.out" &&
        [ "$(wc -l <"$work/ssh.calls")" = 2 ] && [ -z "$(ls -A "$work/remote-bin")" ] ||
        fail "sync failed to validate the remote report before copying: $(cat "$work/cs-bad.out")"
    rm "$work/ssh.calls"
done
ok "conch-server: malformed droplet-reported instance names and release tags are refused before sync"

# The settings example is accepted without peer settings. Substitute only
# the operator's absolute key path for the fixture's.
awk '/Its production settings are in/ { f = 1; next }
    f && /^```sh$/ { c = 1; next }
    c && /^```$/ { exit }
    c { print }' docs/deploy.md | sed "s|^CONCH_SERVER_SSH_KEY=.*|CONCH_SERVER_SSH_KEY=$work/id_production|" \
    >"$work/doc-settings/server-production.env"
grep -qx 'CONCH_SERVER_OPERATOR=your-name' "$work/doc-settings/server-production.env" || fail "settings example missing"
cp "$work/settings/known_hosts-production" "$work/doc-settings/"
chmod 0600 "$work/doc-settings/server-production.env"
CS_CONFIG=$work/doc-settings cs sync >"$work/cs-doc.out" 2>&1 ||
    fail "conch-server refuses the settings example in docs/deploy.md: $(cat "$work/cs-doc.out")"
grep -qF -- "-F none -o UserKnownHostsFile=$work/doc-settings/known_hosts-production -o GlobalKnownHostsFile=none -o StrictHostKeyChecking=yes -o UpdateHostKeys=no -o IdentityAgent=none -o ForwardAgent=no -o IdentitiesOnly=yes" "$work/ssh.calls" ||
    fail "the production SSH options did not restrict keys, config and pins"
rm "$work/ssh.calls"
ok "conch-server: the production settings and pins work with no staging file"

synced_unit=$work/remote-bin/conchd@.service
cmp -s "$deploy/conchd@.service" "$synced_unit" &&
    [ "$(stat -c '%a' "$synced_unit")" = 644 ] && [ "$(stat -c '%a' "$synced_unit.sha256")" = 644 ] &&
    [ "$(sha256sum <"$synced_unit" | cut -d' ' -f1)" = "$(cat "$synced_unit.sha256")" ] ||
    fail "sync did not ship the repo unit and its SHA-256"
sed -i '/^ProtectSystem=/d' "$synced_unit"
if CONCH_TEST_CORRUPT_UNIT=$synced_unit cs sync --scripts-ref "$main_ancestor" >"$work/cs-bad.out" 2>&1; then
    fail "sync accepted corruption while transferring the unit"
fi
grep -qF 'does not match' "$work/cs-bad.out" || fail "sync corruption refusal: $(cat "$work/cs-bad.out")"
cs sync --scripts-ref "$main_ancestor" >"$work/cs-ref.out" 2>&1 ||
    fail "sync refused an ancestor of origin/main: $(cat "$work/cs-ref.out")"
cmp -s "$deploy/conchd@.service" "$synced_unit" &&
    grep -qF "installed $synced_unit from $main_ancestor" "$work/cs-ref.out" ||
    fail "sync did not repair the unit"
cs sync --scripts-ref v0.0.1-rc.1 >"$work/cs-ref.out" 2>&1 ||
    fail "sync refused a release tag outside origin/main: $(cat "$work/cs-ref.out")"
if grep -q installed "$work/cs-ref.out"; then fail "sync recopied files with matching hashes"; fi
ok "conch-server: sync verifies and repairs the unit by SHA-256; accepts release tags and origin/main ancestors and refuses unreviewed refs"

# new: a selected release on a mixed host, DNS made and waited for,
# add-instance run with every argument quoted, and the setup link on this
# terminal only. The shared scripts were synced before the canary.
kport=$((gport + 2))
alpha_pointer=$opt/instances/alpha/current
ln -sfnT "$opt/releases/v0.0.2" "$alpha_pointer"
DIGITALOCEAN_ACCESS_TOKEN=fixture DIGITALOCEAN_API_URL=https://unexpected.test DIGITALOCEAN_FUTURE=fixture \
    onpty "$work/cs" --env production new kappa --temporary --port "$kport" --release v0.0.1 --yes >"$work/cs-new.out" 2>&1 ||
    fail "conch-server new kappa failed: $(cat "$work/cs-new.out")"
[ "$(readlink "$opt/instances/kappa/current")" = "$opt/releases/v0.0.1" ] &&
    [ "$(readlink "$alpha_pointer")" = "$opt/releases/v0.0.2" ] ||
    fail "conch-server new did not seed the selected release or changed an existing instance's pointer"
ln -sfnT "$opt/releases/v0.0.1" "$alpha_pointer"
for s in add-instance.sh remove-instance.sh list-instances.sh conch-backup.sh conch-upgrade.sh; do
    cmp -s "$deploy/$s" "$work/remote-bin/$s" && [ "$(stat -c %a "$work/remote-bin/$s")" = 755 ] ||
        fail "the shared script $s was not installed 0755 from the tag"
done
grep -qx 'kappa' <(awk '$2 == "A" && $4 == "203.0.113.7" { print $3 }' "$work/dns-records") &&
    grep -qx 'kappa' <(awk '$2 == "AAAA" { print $3 }' "$work/dns-records") || fail "no A and AAAA records for kappa: $(cat "$work/dns-records")"
grep -qF "add-instance.sh kappa example.test --temporary --operator Nick\\ O\\'Brien --port $kport --release v0.0.1 --yes" "$work/ssh.calls" ||
    fail "the remote command is not quoted as expected: $(cat "$work/ssh.calls")"
grep -q "^-t .*add-instance.sh" "$work/ssh.calls" || fail "add-instance did not run with ssh -t"
grep -q "setup link for operator \"Nick O'Brien\"" "$work/cs-new.out" || fail "the operator's name did not reach conchd whole: $(cat "$work/cs-new.out")"
[ "$(grep -c '^https://kappa.example.test/app/#/setup/' "$work/cs-new.out")" = 1 ] || fail "conch-server new: the setup link is not shown once"
klink=$(grep '^https://kappa.example.test/app/#/setup/' "$work/cs-new.out")
ksecret=$(sed -n 's/^CONCHD_LIVEKIT_API_SECRET=//p' "$etc/kappa.env")
ktotp=$(sed -n 's/^CONCHD_TOTP_KEY=//p' "$etc/kappa.env")
for s in "$klink" "$ksecret" "$ktotp"; do
    if grep -qF -- "$s" "$work/ssh.calls" "$work/doctl.calls" "$work/doh.calls"; then fail "a secret is in the ssh, doctl or DNS logs"; fi
done
if grep -qF -- "$ksecret" "$work/cs-new.out" || grep -qF -- "$ktotp" "$work/cs-new.out"; then fail "conch-server new printed a secret"; fi
cs sync >"$work/cs-sync.out" 2>&1 || fail "conch-server sync failed: $(cat "$work/cs-sync.out")"
if grep -q installed "$work/cs-sync.out"; then fail "conch-server sync copied scripts that already match"; fi
[ ! -e "$work/doctl-inherited-env" ] || fail "doctl inherited DIGITALOCEAN_*"
ok "conch-server new kappa: the selected release starts on a mixed host, A and AAAA are made and seen, add-instance runs quoted over ssh -t, and the setup link is shown once"

# list and upgrade: every instance, all named. The signed asset held by gh
# and the droplet downloads are independent so either can be tampered with.
cs list >"$work/cs-list.out" 2>&1 || fail "conch-server list failed: $(cat "$work/cs-list.out")"
grep -Eq '^kappa +[0-9]+ +temporary +optional +active +ok v0\.0\.1$' "$work/cs-list.out" &&
    grep -Eq '^beta .* ok v0\.0\.1$' "$work/cs-list.out" || fail "conch-server list: $(cat "$work/cs-list.out")"
calls=$(wc -l <"$work/systemctl.calls")
cp "$journal" "$work/deploys-before-refusals"
find "$work/upbackups" -printf '%p %s %T@\n' | sort >"$work/backups-before-refusals"
no_deployment_changes() {
    [ ! -e "$opt/releases/v0.0.9" ] && [ "$(version)" = v0.0.1 ] &&
        [ ! -L "$opt/current" ] &&
        [ "$(wc -l <"$work/systemctl.calls")" = "$calls" ] &&
        cmp -s "$work/deploys-before-refusals" "$journal" &&
        find "$work/upbackups" -printf '%p %s %T@\n' | sort | cmp -s "$work/backups-before-refusals" - ||
        fail "a verification refusal changed the droplet: $(cat "$work/cs-up.out")"
}

: >"$work/ssh.calls"
: >"$work/gh.calls"
status=0
cs upgrade v0.0.9 beta >"$work/cs-up.out" 2>&1 || status=$?
[ "$status" = 2 ] && grep -qF 'requires --candidate-sha256' "$work/cs-up.out" &&
    grep -qF 'conch-server --env production evidence-check v0.0.9' "$work/cs-up.out" &&
    [ ! -s "$work/ssh.calls" ] && [ ! -s "$work/gh.calls" ] ||
    fail "production upgrade without an approved candidate: $(cat "$work/cs-up.out")"
no_deployment_changes
ok "conch-server: production upgrade requires the candidate digest before contacting the droplet or verifier"
printf '%s  %s\n' "$upgrade_sha" "conchd_v0.0.9_linux_$arch" >"$work/approved-checksums.txt"
approved_candidate=$(sha256sum <"$work/approved-checksums.txt")
approved_candidate=${approved_candidate%% *}

# A partially rolled out host needs a reviewed scripts ref for sync and
# upgrade, and a separate installed seed release for new.
ln -sfnT "$opt/releases/v0.0.2" "$alpha_pointer"
: >"$work/gh.calls"
dns_before=$(wc -l <"$work/doctl.calls")
for command in sync "upgrade v0.0.9 beta --candidate-sha256 $approved_candidate"; do
    read -ra mixed_command <<<"$command"
    if cs "${mixed_command[@]}" >"$work/cs-up.out" 2>&1; then fail "$command inferred scripts on a mixed host"; fi
    grep -q 'alpha=v0.0.2 beta=v0.0.1 kappa=v0.0.1.*--scripts-ref' "$work/cs-up.out" ||
        fail "$command did not name all instance releases: $(cat "$work/cs-up.out")"
done
if onpty "$work/cs" --env production new mixed --temporary --yes >"$work/cs-mixed.out" 2>&1; then
    fail "conch-server new chose a release on a mixed host"
fi
grep -q 'give --release <tag>. Installed releases: v0.0.1 v0.0.2' "$work/cs-mixed.out" ||
    fail "conch-server new did not list the installed releases: $(cat "$work/cs-mixed.out")"
if onpty "$work/cs" --env production new mixed --release v0.0.9 --temporary --yes >"$work/cs-mixed.out" 2>&1; then
    fail "conch-server new accepted an uninstalled release"
fi
grep -q 'v0.0.9 is not installed' "$work/cs-mixed.out" &&
    [ "$(wc -l <"$work/doctl.calls")" = "$dns_before" ] && [ ! -e "$opt/instances/mixed" ] &&
    [ ! -s "$work/gh.calls" ] ||
    fail "a mixed-host refusal changed DNS, an instance, or contacted the verifier"
cs sync --scripts-ref v0.0.1 >"$work/cs-sync.out" 2>&1 || fail "mixed sync refused a reviewed ref: $(cat "$work/cs-sync.out")"
if cs upgrade v0.0.9 beta --scripts-ref v0.0.1 --candidate-sha256 "$approved_candidate" >"$work/cs-up.out" 2>&1; then fail "the mixed upgrade accepted a bad checksum"; fi
grep -q 'scripts and migration unit match v0.0.1' "$work/cs-up.out" && grep -q 'does not match checksums.txt' "$work/cs-up.out" ||
    fail "mixed upgrade did not reach digest verification on the droplet: $(cat "$work/cs-up.out")"
ln -sfnT "$opt/releases/v0.0.1" "$alpha_pointer"
no_deployment_changes
ok "conch-server: mixed sync and upgrade require a reviewed scripts ref, and mixed new requires an installed release"

for mode in wrong-workflow wrong-ref unavailable altered wrong-subject missing-gh; do
    : >"$work/ssh.calls"
    gh_tool=$sb/gh reason='could not verify the release attestation'
    if [ "$mode" = missing-gh ]; then
        gh_tool=$work/missing-gh
        reason='gh is required'
    fi
    if [ "$mode" = wrong-subject ]; then reason='no verified attestation subject matches'; fi
    if CS_GH=$gh_tool CONCH_TEST_GH_MODE=$mode cs upgrade v0.0.9 --candidate-sha256 "$approved_candidate" >"$work/cs-up.out" 2>&1; then
        fail "the upgrade succeeded when verification was refused ($mode)"
    fi
    grep -qF "$reason" "$work/cs-up.out" || fail "wrong verification refusal ($mode): $(cat "$work/cs-up.out")"
    if grep -qF 'conch-upgrade.sh' "$work/ssh.calls"; then fail "a verification refusal ran the remote upgrade ($mode)"; fi
    if [ "$mode" = missing-gh ] && [ -s "$work/ssh.calls" ]; then fail "conch-server connected without gh"; fi
    no_deployment_changes
done
grep -qF -- '--repo njdaniel/conch --signer-workflow njdaniel/conch/.github/workflows/release.yml --source-ref refs/tags/v0.0.9' \
    "$work/gh.calls" || fail "conch-server did not pin the repo, signer workflow and source tag"
ok "conch-server: altered asset, wrong signer, wrong source ref, unavailable attestation, wrong subject and missing gh refused before any deploy"

if cs upgrade v0.0.9 --candidate-sha256 "$approved_candidate" >"$work/cs-up.out" 2>&1; then fail "an upgrade to a release that fails its checksum went ahead"; fi
grep -q 'does not match checksums.txt' "$work/cs-up.out" || fail "conch-server upgrade v0.0.9: $(cat "$work/cs-up.out")"
no_deployment_changes
(cd "$rel/v0.0.9" && sha256sum "./conchd_v0.0.9_linux_$arch" >checksums.txt)
if cs upgrade v0.0.9 --candidate-sha256 "$approved_candidate" >"$work/cs-up.out" 2>&1; then fail "the altered binary was accepted with its altered checksum"; fi
grep -qF "conch-upgrade.sh --verified-sha256 $upgrade_sha --verified-by workstation --operator $(id -un) v0.0.9 alpha beta kappa" "$work/ssh.calls" ||
    fail "conch-server did not send the verified digest, verifier, operator and every instance: $(tail -n 2 "$work/ssh.calls")"
grep -qF 'does not match the supplied SHA-256' "$work/cs-up.out" ||
    fail "the mismatching verified digest was refused for the wrong reason: $(cat "$work/cs-up.out")"
no_deployment_changes

: >"$work/ssh.calls"
if cs upgrade v0.0.9 beta --candidate-sha256 "$approved_candidate" >"$work/cs-up.out" 2>&1; then fail "named upgrade accepted the altered binary"; fi
grep -qE "conch-upgrade.sh --per-instance --verified-sha256 $upgrade_sha --verified-by workstation --operator $(id -un) v0.0.9 beta$" "$work/ssh.calls" ||
    fail "the named workstation upgrade did not pass only beta with the verified digest"
grep -qF 'does not match the supplied SHA-256' "$work/cs-up.out" || fail "named upgrade failed for the wrong reason"
no_deployment_changes

# A named request from the new workstation installs the per-instance script
# before running an upgrade on a droplet that still has the legacy script.
printf '#!/bin/sh\necho "legacy upgrade script ran" >&2\nexit 1\n' >"$work/remote-bin/conch-upgrade.sh"
if cs upgrade v0.0.9 beta --candidate-sha256 "$approved_candidate" >"$work/cs-up.out" 2>&1; then fail "a named upgrade accepted the altered binary"; fi
grep -q 'does not match the supplied SHA-256' "$work/cs-up.out" &&
    cmp -s "$deploy/conch-upgrade.sh" "$work/remote-bin/conch-upgrade.sh" ||
    fail "named upgrade did not replace the legacy script before using the verified digest: $(cat "$work/cs-up.out")"
no_deployment_changes
: >"$work/ssh.calls"
: >"$work/gh.calls"
if cs upgrade v0.0.9 beta --candidate-sha256 "$(printf '%064d' 0)" >"$work/cs-up.out" 2>&1; then
    fail "promotion accepted a different manifest digest"
fi
grep -qF 'does not match the approved candidate SHA-256' "$work/cs-up.out" &&
    ! grep -qF 'conch-upgrade.sh' "$work/ssh.calls" ||
    fail "promotion passed an unapproved manifest: $(cat "$work/cs-up.out")"
if cs upgrade v0.0.9 beta --candidate-sha256 "$approved_candidate" >"$work/cs-up.out" 2>&1; then
    fail "promotion accepted an altered binary on the droplet"
fi
grep -qF 'does not match the supplied SHA-256' "$work/cs-up.out" &&
    grep -qF 'attestation verify' "$work/gh.calls" &&
    grep -Eq 'attestation verify .*checksums.txt --repo njdaniel/conch' "$work/gh.calls" ||
    fail "promotion did not pass the digest bound to the approved manifest: $(cat "$work/cs-up.out")"
no_deployment_changes
ok "conch-server: production promotion binds the attested executable to the approved candidate digest"

while IFS= read -r dir; do
    [ ! -e "$dir" ] || fail "the workstation left behind the attestation directory $dir"
done <"$work/gh.dirs"
ok "conch-server: the verified digest reaches the droplet for all or named instances, and an altered binary with a matching checksum is refused"

# One SSH connection per run (issue #927): every call of a run shares one
# master through one control socket in a private directory, which is gone
# once the run ends, whether it succeeded or failed.
rm -f "$work/ssh.ctl"
calls_before=$(wc -l <"$work/ssh.calls")
cs sync >"$work/cs-sync2.out" 2>&1 || fail "conch-server sync failed: $(cat "$work/cs-sync2.out")"
tail -n +"$((calls_before + 1))" "$work/ssh.calls" >"$work/ssh.run"
[ "$(wc -l <"$work/ssh.run")" -ge 2 ] || fail "conch-server sync made fewer than two ssh calls: $(cat "$work/ssh.run")"
if grep -vqE -- '-o ControlMaster=auto -o ControlPath=[^ ]+/m -o ControlPersist=[0-9]+ ' "$work/ssh.run"; then
    fail "a conch-server ssh call does not share the connection: $(cat "$work/ssh.run")"
fi
[ "$(grep -oE 'ControlPath=[^ ]+' "$work/ssh.run" | sort -u | wc -l)" = 1 ] ||
    fail "the calls of one run use different control sockets: $(grep -oE 'ControlPath=[^ ]+' "$work/ssh.run" | sort -u)"
if cs rm nosuch >"$work/cs-nosuch.out" 2>&1; then fail "conch-server rm nosuch went ahead"; fi
[ "$(cut -d' ' -f2 "$work/ssh.ctl" | sort -u | wc -l)" = 2 ] || fail "expected one control directory per run: $(cat "$work/ssh.ctl")"
[ -s "$work/ssh.ctl" ] && ! grep -qv '^700 ' "$work/ssh.ctl" || fail "the SSH control directory is not private: $(cat "$work/ssh.ctl" 2>/dev/null)"
while read -r _ d; do [ ! -e "$d" ] || fail "the SSH control directory $d was left behind"; done <"$work/ssh.ctl"
ok "conch-server: the ssh calls of a run share one connection through one private control directory, removed after a run that succeeded and one that failed"

# With its output not on a terminal, new is refused before ssh or doctl run:
# ssh -t would give the droplet a terminal anyway, and the setup link would
# land in the file.
ssh_before=$(wc -l <"$work/ssh.calls") doctl_before=$(wc -l <"$work/doctl.calls")
status=0
cs new nu --temporary --yes >"$work/cs-notty.out" 2>&1 || status=$?
[ "$status" = 2 ] && grep -q 'printed to a terminal only' "$work/cs-notty.out" || fail "conch-server new to a file: exit $status: $(cat "$work/cs-notty.out")"
[ "$(wc -l <"$work/ssh.calls")" = "$ssh_before" ] && [ "$(wc -l <"$work/doctl.calls")" = "$doctl_before" ] ||
    fail "conch-server new to a file ran ssh or doctl"
ok "conch-server new: with its output on a file, it refuses before ssh or doctl runs"

# A name with a record pointing elsewhere is refused before anything is
# made; an add-instance that refuses has its new records deleted again.
printf '50 A lambda 198.51.100.9\n' >>"$work/dns-records"
doctl_before=$(wc -l <"$work/doctl.calls")
if onpty "$work/cs" --env production new lambda --temporary --yes >"$work/cs-lambda.out" 2>&1; then fail "conch-server new lambda went ahead"; fi
grep -q 'not this droplet' "$work/cs-lambda.out" || fail "conch-server new lambda: $(cat "$work/cs-lambda.out")"
if tail -n +"$((doctl_before + 1))" "$work/doctl.calls" | grep create >/dev/null; then fail "conch-server new lambda created a record"; fi
sed -i '/ lambda /d' "$work/dns-records"
cp "$work/dns-records" "$work/dns-before-mu"
if onpty "$work/cs" --env production new mu --temporary --port 8081 --yes >"$work/cs-mu.out" 2>&1; then fail "conch-server new mu went ahead on a taken port"; fi
grep -q 'port 8081 is taken' "$work/cs-mu.out" && grep -q 'deleted the record' "$work/cs-mu.out" || fail "conch-server new mu: $(cat "$work/cs-mu.out")"
cmp -s "$work/dns-records" "$work/dns-before-mu" || fail "the records conch-server new mu made were not deleted"
ok "conch-server new: a record pointing elsewhere is refused before any change; records made for a refused add are deleted"

# An add interrupted after it committed keeps the server, and conch-server
# keeps its DNS records.
touch "$work/fail-public"
: >"$work/public-curl.calls"
onpty "$work/cs" --env production new xi --temporary --port "$((kport + 1))" --yes >"$work/cs-xi.out" 2>&1 &
xpid=$!
wait_started=$SECONDS
while [ $((SECONDS - wait_started)) -lt "$health_wait" ]; do
    if grep -q 'xi.example.test' "$work/public-curl.calls"; then break; fi
    sleep 0.2
done
pkill -TERM -f "^bash $work/remote-bin/add-instance.sh xi " || fail "no add-instance xi to interrupt: $(cat "$work/cs-xi.out")"
status=0
wait "$xpid" || status=$?
rm -f "$work/fail-public"
[ "$status" = 4 ] && grep -q 'The DNS records are kept' "$work/cs-xi.out" || fail "conch-server new xi, interrupted: exit $status: $(cat "$work/cs-xi.out")"
[ "$(awk '$3 == "xi"' "$work/dns-records" | wc -l)" = 2 ] && kill -0 "$(cat "$work/pids/xi")" ||
    fail "conch-server deleted the records of a server it kept, or the server is gone"
typed xi "$work/cs" --env production rm xi >"$work/cs-rm-xi.out" 2>&1 || fail "conch-server rm xi failed: $(cat "$work/cs-rm-xi.out")"
ok "conch-server new: an add interrupted after it committed keeps the server and its DNS records (exit 4)"

# rm of a name the droplet does not list: refused, unless --force-normal, and
# then remove-instance refuses it (nothing there) and the records stay.
printf '60 A nu 203.0.113.7\n' >>"$work/dns-records"
if cs rm nu >"$work/cs-nu.out" 2>&1; then fail "conch-server rm nu went ahead"; fi
grep -q 'lists no server named nu' "$work/cs-nu.out" || fail "conch-server rm nu: $(cat "$work/cs-nu.out")"
if grep -q 'remove-instance.sh nu' "$work/ssh.calls"; then fail "conch-server rm nu ran remove-instance"; fi
status=0
typed nu "$work/cs" --env production rm nu --force-normal >"$work/cs-nu2.out" 2>&1 || status=$?
[ "$status" = 2 ] && grep -q 'nothing of nu is on this droplet' "$work/cs-nu2.out" || fail "conch-server rm nu --force-normal: exit $status: $(cat "$work/cs-nu2.out")"
grep -q '^60 A nu ' "$work/dns-records" || fail "conch-server rm deleted the records of a name with nothing on the droplet"
sed -i '/ nu /d' "$work/dns-records"
ok "conch-server rm: a name the droplet does not list is refused; with --force-normal, nothing there is refused too, and the records stay"

# rm: typed on the droplet's terminal, then the DNS records go.
typed kappa "$work/cs" --env production rm kappa >"$work/cs-rm.out" 2>&1 || fail "conch-server rm kappa failed: $(cat "$work/cs-rm.out")"
grep -q "^-t .*remove-instance.sh kappa$" "$work/ssh.calls" || fail "remove-instance did not run with ssh -t: $(tail -n 3 "$work/ssh.calls")"
if grep -q ' kappa ' "$work/dns-records"; then fail "kappa's DNS records were not deleted: $(cat "$work/dns-records")"; fi
[ ! -e "$etc/kappa.env" ] && ! grep -q '^conch-kappa:' "$work/passwd" || fail "conch-server rm left kappa on the droplet"
for s in "$ksecret" "$ktotp" "$klink"; do
    if grep -qF -- "$s" "$work/ssh.calls" "$work/doctl.calls" "$work/cs-rm.out"; then fail "a secret is in the logs after rm"; fi
done
for t in ssh doctl gh; do
    [ ! -e "$work/real-$t-called" ] || fail "conch-server tried to run $t outside the fixture"
done
grep -qF '[production] Type the name of the server to remove it (kappa)' "$work/cs-rm.out" ||
    fail "production removal prompt missed the droplet marker"
ok "conch-server rm kappa: removed on the droplet after the typed name, then its A and AAAA records deleted"

# Stage a refused new instance to exercise the staging DNS context and the
# remote confirmation without leaving the test droplet changed.
cp -a "$etc" "$work/staging-etc"
printf 'staging\n' >"$work/staging-etc/environment"
sed -i 's/wss:\/\/livekit\.example\.test/wss:\/\/livekit.staging.example.test/' "$work/staging-etc/"*.env
cp "$work/dns-records" "$work/dns-before-staging"
status=0
typed n "$work/cs" new stageprobe --env staging --temporary --port "$kport" >"$work/cs-staging.out" 2>&1 || status=$?
[ "$status" = 1 ] && grep -qF '[staging] Restarting LiveKit' "$work/cs-staging.out" &&
    grep -qF 'not confirmed' "$work/cs-staging.out" &&
    cmp -s "$work/dns-records" "$work/dns-before-staging" ||
    fail "staging add confirmation or cleanup: $(cat "$work/cs-staging.out")"
grep -qF -- "UserKnownHostsFile=$work/settings/known_hosts-staging" "$work/ssh.calls" &&
    grep -qF -- "-i $work/id_staging -- root@203.0.113.8" "$work/ssh.calls" &&
    grep -qF -- '--context conch-staging compute domain records list staging.example.test' "$work/doctl.calls" ||
    fail "staging used the wrong host, pins, key or DNS context"
ok "conch-server: staging selects its own host key, SSH key, DNS context and remote prompt"

: >"$work/gh.calls"
if CONCH_TEST_GH_MODE=wrong-ref "$work/cs" --env staging upgrade v0.0.9 beta --scripts-ref v0.0.1 >"$work/cs-up.out" 2>&1; then
    fail "staging upgrade accepted an executable attestation with the wrong ref"
fi
grep -qF 'could not verify the release attestation' "$work/cs-up.out" &&
    grep -qF 'attestation verify' "$work/gh.calls" && ! grep -qF 'checksums.txt' "$work/gh.calls" ||
    fail "staging upgrade did not reach executable verification without a candidate digest: $(cat "$work/cs-up.out")"
ok "conch-server: staging upgrade verifies the executable when no candidate digest is supplied"

echo "deploy-scripts-test: PASS"
