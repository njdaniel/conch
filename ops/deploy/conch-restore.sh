#!/usr/bin/env bash
# conch-restore.sh [--instance <name>] <archive> <scratch-dir> — the restore drill.
#
# Unpacks a conch-backup.sh archive into <scratch-dir>/data and proves it is a
# working Conch database: the archive matches its SHA-256, the database passes
# PRAGMA integrity_check, every uploaded file the database names is there with
# the bytes it was stored with, conchd restore makes it safe to serve (every
# credential, sign-in link, pending sign-in and setup token in it stops
# working and every guest visit in it ends), and a conchd started on it
# (loopback, a spare port, no web client) answers /healthz with db ok. Then it
# stops that conchd and prints what it found. Nothing outside <scratch-dir> is
# touched, and the live instance is not involved, so it is safe to run on the
# droplet. It prints counts and names, never a credential or a code.
#
# The data directory holds restore-pending from before the archive is
# unpacked until conchd restore has finished, and conchd serve refuses to
# start while it is there: a drill that fails at any step leaves data that no
# conchd will serve.
#
# <scratch-dir> must not exist or must be empty. To restore for real, see
# docs/deploy.md: the drill's unpacked data, after conchd restore, is the same
# thing you would put in /var/lib/conch/<instance>.
#
# --instance selects its current/conchd under /opt/conch/instances. Set
# CONCHD to override it with the release being rehearsed.
# CONCH_OPT is the release and instance root (default: /opt/conch).
# CONCH_RESTORE_PORT is the loopback port to use (default: any free port,
# chosen by conchd).
set -euo pipefail
# Character classes such as [0-9] mean ASCII only in the C locale.
export LC_ALL=C

usage() { echo "usage: $0 [--instance <name>] <archive> <scratch-dir> (give --instance or set CONCHD)" >&2; exit 2; }
instance=""
if [ "${1:-}" = --instance ]; then
    [[ $# -eq 4 && $2 =~ ^[a-z][a-z0-9-]{0,25}$ && $2 != *- ]] || usage
    instance=$2
    shift 2
fi
[[ $# -eq 2 && ( -n $instance || -n ${CONCHD:-} ) ]] || usage
archive=$1
scratch=$2
conchd=${CONCHD:-${CONCH_OPT:-/opt/conch}/instances/$instance/current/conchd}

fail() { echo "conch-restore: FAIL: $*" >&2; exit 1; }
for tool in sqlite3 tar sha256sum curl; do
    command -v "$tool" >/dev/null || fail "$tool is required"
done
[ -f "$archive" ] || fail "no archive at $archive"
[ -x "$conchd" ] || fail "no conchd at $conchd (set CONCHD)"
sumfile=$archive.sha256
[ -f "$sumfile" ] || fail "no checksum at $sumfile; a backup without its SHA-256 is not trusted"
if [ -e "$scratch" ] && [ -n "$(ls -A "$scratch")" ]; then
    fail "$scratch is not empty"
fi

umask 077
mkdir -p "$scratch"
data=$scratch/data
mkdir "$data"
# Before anything is unpacked: until conchd restore removes it, no conchd
# serves this directory.
: >"$data/restore-pending"

# 1. The archive is the one that was written.
want=$(cut -d' ' -f1 "$sumfile")
have=$(sha256sum "$archive" | cut -d' ' -f1)
[ "$want" = "$have" ] || fail "SHA-256 mismatch: the archive is not the one that was backed up"
echo "sha256:        ok ($have)"

# 2. Unpack. Refuse a member that would land outside the data directory.
if tar -tzf "$archive" | grep -Eq '(^/|(^|/)\.\.(/|$))'; then
    fail "the archive holds an absolute or parent path"
fi
# The files become the user running the drill's, with modes from its umask,
# whatever the archive says (and whoever runs it, root included).
tar --no-same-owner --no-same-permissions -xzf "$archive" -C "$data"
[ -f "$data/conch.db" ] || fail "the archive has no conch.db"

# 3. The database is intact.
check=$(sqlite3 "$data/conch.db" 'PRAGMA integrity_check')
[ "$check" = ok ] || fail "integrity_check: $check"
echo "integrity:     ok"
user_version=$(sqlite3 "$data/conch.db" 'PRAGMA user_version')
messages=$(sqlite3 "$data/conch.db" 'SELECT count(*) FROM messages')
echo "user_version:  $user_version"
echo "messages:      $messages"

# 4. Every file the database names is on disk with the bytes it was stored with:
# the files of channels (files) and of direct messages (dm_files). A removed or
# expired file has no row any more, so it is not asked for. A database from
# before direct messages has no dm_files. Every bad file is named before the
# drill fails.
names='SELECT DISTINCT sha256, size FROM files'
dm=$(sqlite3 "$data/conch.db" "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'dm_files'")
if [ "$dm" != 0 ]; then
    names='SELECT sha256, size FROM files UNION SELECT sha256, size FROM dm_files'
fi
# Read before the loop, so that a query that fails ends the drill.
rows=$(sqlite3 -separator ' ' "$data/conch.db" "$names")
files=0
missing=0
wrong=0
while read -r sum size; do
    [ -n "$sum" ] || continue
    files=$((files + 1))
    blob=$data/files/${sum:0:2}/$sum
    if [ ! -f "$blob" ]; then
        echo "conch-restore: file $sum is in the database but not in the archive" >&2
        missing=$((missing + 1))
    elif [ "$(stat -c %s "$blob")" != "$size" ] || [ "$(sha256sum "$blob" | cut -d' ' -f1)" != "$sum" ]; then
        echo "conch-restore: file $sum does not match its stored size and SHA-256" >&2
        wrong=$((wrong + 1))
    fi
done <<<"$rows"
[ $((missing + wrong)) = 0 ] ||
    fail "$((missing + wrong)) of $files files are bad: $missing missing, $wrong with the wrong size or SHA-256"
echo "files:         $files, each with its stored size and SHA-256"

# 5. conchd restore makes it safe to serve: nothing the backup could sign
# someone in with works afterwards. It says what it did, as counts.
env -i PATH="$PATH" "$conchd" restore --data "$data" ||
    fail "conchd restore failed; $data is not to be served, and conchd serve refuses it"
[ ! -e "$data/restore-pending" ] || fail "conchd restore left $data/restore-pending"

# 6. conchd opens it. Loopback, an empty environment (no LiveKit, no ntfy),
# and no web client. It binds port 0 unless CONCH_RESTORE_PORT names one, and
# the port is read from the line conchd prints once it holds it, so the check
# below can only reach this conchd, never another one on the same machine.
log=$scratch/conchd.log
env -i PATH="$PATH" "$conchd" serve --data "$data" --listen "127.0.0.1:${CONCH_RESTORE_PORT:-0}" --no-web >"$log" 2>&1 &
pid=$!
stop() {
    if kill -0 "$pid" 2>/dev/null; then
        kill "$pid" 2>/dev/null || true
        wait "$pid" 2>/dev/null || true
    fi
}
trap stop EXIT

port=""
for _ in $(seq 1 100); do
    port=$(sed -n 's/.* listening on 127\.0\.0\.1:\([0-9]*\) (data .*/\1/p' "$log" 2>/dev/null | head -n 1)
    [ -z "$port" ] || break
    kill -0 "$pid" 2>/dev/null || { tail -n 5 "$log" >&2; fail "conchd exited on the restored data"; }
    sleep 0.1
done
[ -n "$port" ] || { tail -n 5 "$log" >&2; fail "conchd did not say which port it holds"; }

health=""
for _ in $(seq 1 100); do
    kill -0 "$pid" 2>/dev/null || { tail -n 5 "$log" >&2; fail "conchd exited on the restored data"; }
    if health=$(curl -fsS "http://127.0.0.1:$port/healthz" 2>/dev/null); then break; fi
    health=""
    sleep 0.2
done
[ -n "$health" ] || { tail -n 5 "$log" >&2; fail "conchd did not answer /healthz"; }
case "$health" in
    *'"status":"ok"'*'"db":"ok"'*) ;;
    *) fail "/healthz said $health" ;;
esac
echo "healthz:       $health"
# The first start on restored data refuses the authenticator codes an
# operator may already have used; it says so once.
grep -q 'restore: first start on restored data' "$log" || fail "conchd did not start as on restored data"
stop
trap - EXIT

echo "conch-restore: OK: $archive restores to a working database in $data"
