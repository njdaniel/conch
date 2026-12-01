#!/usr/bin/env bash
# backup-pull-test.sh — the test of ops/backup-pull.sh (issue #2366).
#
# It needs no droplet and no network. A directory stands in for the droplet's
# /var/backups/conch, and is reached two ways: as a local path (--host /dir),
# and through a stand-in for ssh that does what sshd does with the documented
# forced command, `rrsync -ro <dir>`, so the restriction docs/deploy.md asks
# for is the one exercised (that leg is skipped, with a line, without rrsync).
#
# It checks: a finished archive is pulled, its hash checked, and kept in a
# mode 0700 destination; a pair with a mismatching or malformed .sha256 is
# deleted here and fails the run; a partial backup (no .sha256 yet, or files
# less than a minute old, or a .part) is not pulled; an archive kept already
# is not pulled again; retention by the time in the name, never removing the
# newest; the freshness file, and exit 3 when an instance is stale; --dry-run
# writes nothing; --encrypt-to without age is refused, and with a stand-in
# age keeps only the encrypted file; the host and key default from
# server.env; and the droplet's directory is the same after every run, and
# the forced command refuses a write.
# "A && B || fail" is the test idiom.
# shellcheck disable=SC2015
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
pull=$PWD/ops/backup-pull.sh

fail() { echo "backup-pull-test: FAIL: $*" >&2; exit 1; }
ok() { echo "backup-pull-test: ok: $*"; }

for tool in rsync sha256sum flock; do
    command -v "$tool" >/dev/null || fail "$tool is required (apt install rsync)"
done

work=$(mktemp -d)
case "$work" in *[[:space:]*?[]*) fail "the test's work directory must be a plain path: $work" ;; esac
trap 'rm -rf "${work:?}"' EXIT
remote=$work/remote
mkdir -p "$remote/removed"

# stamp <hours ago>: the UTC name stamp of that time.
stamp() { date -u -d "@$(($(date +%s) - $1 * 3600))" +%Y%m%dT%H%M%SZ; }
# archive <instance> <hours ago> [nosum|badsum|fresh]: an archive on the
# "droplet", named and dated as conch-backup.sh would, with its .sha256.
archive() {
    local inst=$1 h=$2 kind=${3:-} name at
    name=conch-$inst-$(stamp "$h").tar.gz
    at=$(($(date +%s) - h * 3600))
    mkdir -p "$remote/$inst"
    head -c 4096 /dev/urandom >"$remote/$inst/$name"
    (cd "$remote/$inst" && sha256sum "$name" >"$name.sha256")
    case "$kind" in
        nosum) rm "$remote/$inst/$name.sha256" ;;
        badsum) printf 'tampered' >>"$remote/$inst/$name" ;;
    esac
    if [ "$kind" != fresh ]; then touch -d "@$at" "$remote/$inst/$name"*; fi
    echo "$name"
}
# snapshot: everything on the "droplet", names, sizes, times and contents.
snapshot() { (cd "$remote" && find . -printf '%p %s %T@ %m\n' | sort && find . -type f -exec sha256sum {} + | sort); }

a_ok=$(archive alpha 2)
a_old_newest=$(archive alpha 30) # older than a_ok, inside the retention
a_beyond=$(archive alpha 500)    # past the retention: never pulled
a_nosum=$(archive alpha 1 nosum)
a_fresh=$(archive alpha 0 fresh)  # less than a minute old
head -c 100 /dev/urandom >"$remote/alpha/conch-alpha-$(stamp 0).tar.gz.part"
pre=pre-upgrade-v1-alpha-$(stamp 3).tar.gz
head -c 100 /dev/urandom >"$remote/alpha/$pre"
(cd "$remote/alpha" && sha256sum "$pre" >"$pre.sha256" && touch -d '-3 hours' "$pre" "$pre.sha256")
b_bad=$(archive beta 1 badsum)
b_good=$(archive beta 5)
g_stale=$(archive gamma 40)
before=$(snapshot)

# --- dry run: nothing written -----------------------------------------------------

dest=$work/dest
status=0
out=$("$pull" --host "$remote" --dest "$dest" --dry-run 2>&1) || status=$?
[ ! -e "$dest" ] || fail "--dry-run wrote $dest"
case "$out" in *"alpha: would pull $a_ok"*) ;; *) fail "--dry-run did not say it would pull $a_ok: $out" ;; esac
[ "$status" -eq 3 ] || fail "--dry-run exited $status, want 3 (gamma is stale): $out"
ok "--dry-run says what it would pull and writes nothing"

# --- the first pull ---------------------------------------------------------------

status=0
out=$("$pull" --host "$remote" --dest "$dest" 2>&1) || status=$?
[ "$status" -eq 1 ] || fail "a run with a hash mismatch exited $status, want 1: $out"
[ "$(stat -c %a "$dest")" = 700 ] || fail "the destination is mode $(stat -c %a "$dest"), want 700"
for n in "$a_ok" "$a_old_newest" "$b_good" "$g_stale"; do
    inst=${n#conch-} inst=${inst%%-*}
    [ -f "$dest/$inst/$n" ] && [ -f "$dest/$inst/$n.sha256" ] || fail "$n was not kept: $out"
    (cd "$dest/$inst" && sha256sum -c "$n.sha256" >/dev/null) || fail "$n does not verify here"
    [ "$(stat -c %a "$dest/$inst/$n")" = 600 ] || fail "$n is not mode 0600 here"
done
ok "finished archives pulled, hash checked, kept 0600 in a 0700 destination"

[ ! -e "$dest/beta/$b_bad" ] && [ ! -e "$dest/beta/$b_bad.sha256" ] || fail "an archive whose hash does not match was kept"
case "$out" in *"beta: HASH MISMATCH for $b_bad"*) ;; *) fail "the mismatch was not said: $out" ;; esac
[ ! -e "$dest/.incoming" ] || fail "the staging directory was left behind"
ok "a hash mismatch is deleted here, said, and fails the run (exit 1)"

for n in "$a_nosum" "$a_fresh" "$a_beyond" "$pre"; do
    [ ! -e "$dest/alpha/$n" ] || fail "$n was pulled"
done
for f in "$dest"/alpha/*.part; do [ ! -e "$f" ] || fail "a .part was pulled"; done
ok "partial backups (no .sha256, under a minute old, .part), pre-upgrade ones and ones past the retention are not pulled"

[ "$(snapshot)" = "$before" ] || fail "the droplet's directory changed"
ok "the droplet's directory is unchanged"

# --- freshness ----------------------------------------------------------------------

grep -q "^alpha	ok	$a_ok	2$" "$dest/freshness" || fail "freshness for alpha: $(cat "$dest/freshness")"
grep -q "^beta	ok	$b_good	5$" "$dest/freshness" || fail "freshness for beta: $(cat "$dest/freshness")"
grep -q "^gamma	stale	$g_stale	40$" "$dest/freshness" || fail "freshness for gamma: $(cat "$dest/freshness")"
if grep -q removed "$dest/freshness"; then fail "removed/ was taken for an instance"; fi
case "$out" in *"gamma: STALE"*) ;; *) fail "the stale instance was not said: $out" ;; esac
ok "freshness file: newest archive and its age per instance; removed/ is not an instance"

status=0
out=$("$pull" --host "$remote" --dest "$dest" --instances alpha,gamma 2>&1) || status=$?
[ "$status" -eq 3 ] || fail "a stale instance exited $status, want 3: $out"
case "$out" in *kept*) fail "an archive kept already was pulled again: $out" ;; esac
status=0
out=$("$pull" --host "$remote" --dest "$dest" --instances alpha 2>&1) || status=$?
[ "$status" -eq 0 ] || fail "a fresh instance exited $status, want 0: $out"
grep -q '^alpha	ok	' "$dest/freshness" && ! grep -q '^gamma' "$dest/freshness" || fail "--instances alpha: $(cat "$dest/freshness")"
status=0
out=$("$pull" --host "$remote" --dest "$dest" --instances delta 2>&1) || status=$?
[ "$status" -eq 1 ] && grep -q '^delta	stale	-	-$' "$dest/freshness" || fail "an instance the droplet does not have: exit $status: $out"
ok "staleness exits 3; nothing is pulled twice; --instances; a missing instance is stale and fails"

# --- retention ----------------------------------------------------------------------

old=conch-alpha-$(stamp 400).tar.gz
printf x >"$dest/alpha/$old"
printf x >"$dest/alpha/$old.sha256"
other=conch-other-$(stamp 400).tar.gz
printf x >"$dest/alpha/$other"
lone=conch-zeta-$(stamp 600).tar.gz
mkdir -p "$dest/zeta"
printf x >"$dest/zeta/$lone"
printf x >"$dest/zeta/$lone.sha256"
out=$("$pull" --host "$remote" --dest "$dest" --instances alpha,zeta --keep-days 14 2>&1) || true
[ ! -e "$dest/alpha/$old" ] && [ ! -e "$dest/alpha/$old.sha256" ] || fail "an archive past the retention was kept: $out"
[ -e "$dest/alpha/$other" ] || fail "retention removed a file that is not this instance's archive"
[ -e "$dest/alpha/$a_ok" ] && [ -e "$dest/alpha/$a_old_newest" ] || fail "retention removed an archive inside it"
[ -e "$dest/zeta/$lone" ] && [ -e "$dest/zeta/$lone.sha256" ] || fail "retention removed an instance's newest archive: $out"
grep -q "^zeta	stale	$lone	600$" "$dest/freshness" || fail "freshness for zeta: $(cat "$dest/freshness")"
ok "retention by the time in the name; the newest archive is always kept"

# --- encryption -----------------------------------------------------------------------

recipient=age1qyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqs3290gq
mkdir "$work/noage"
for t in rsync sha256sum flock date stat mkdir chmod rm mv head sort tr cat id; do
    ln -s "$(command -v "$t")" "$work/noage/$t"
done
status=0
out=$(PATH=$work/noage "$(command -v bash)" "$pull" --host "$remote" --dest "$work/dest-enc" --encrypt-to "$recipient" 2>&1) || status=$?
[ "$status" -eq 2 ] && [ ! -e "$work/dest-enc" ] || fail "--encrypt-to without age: exit $status: $out"
case "$out" in *"needs age"*) ;; *) fail "--encrypt-to without age: wrong reason: $out" ;; esac
mkdir "$work/fakebin"
cat >"$work/fakebin/age" <<'EOF'
#!/bin/sh
# stand-in for age -r <recipient> -o <out> <in>
[ "$1" = -r ] && [ "$3" = -o ] || exit 2
{ echo "age-encrypted-for $2"; cat "$5"; } >"$4"
EOF
chmod +x "$work/fakebin/age"
out=$(PATH=$work/fakebin:$PATH "$pull" --host "$remote" --dest "$work/dest-enc" --instances alpha --encrypt-to "$recipient" 2>&1) ||
    fail "--encrypt-to with age: $out"
[ -f "$work/dest-enc/alpha/$a_ok.age" ] && [ -f "$work/dest-enc/alpha/$a_ok.sha256" ] && [ ! -e "$work/dest-enc/alpha/$a_ok" ] ||
    fail "--encrypt-to kept the wrong files: $(ls "$work/dest-enc/alpha")"
head -n 1 "$work/dest-enc/alpha/$a_ok.age" | grep -qx "age-encrypted-for $recipient" || fail "the archive was not passed through age"
ok "--encrypt-to: refused without age; with age only the encrypted archive and its .sha256 are kept"

# --- over ssh, with the forced command ----------------------------------------------------

touch "$work/pull-key"
cat >"$work/ssh" <<EOF
#!/bin/sh
# stand-in for ssh, and for sshd running the authorized_keys line
# restrict,command="rrsync -ro $remote"
echo "\$*" >>"$work/ssh.calls"
while [ \$# -gt 0 ]; do
    case "\$1" in droplet.test | conch-pull@droplet.test) shift; break ;; esac
    shift
done
SSH_ORIGINAL_COMMAND="\$*" exec rrsync -ro "$remote"
EOF
chmod +x "$work/ssh"
printf 'CONCH_SERVER_HOST=root@droplet.test\nCONCH_SERVER_DOMAIN=example.com\nCONCH_SERVER_SSH_KEY=%s\nCONCH_SERVER_DOCTL_CONTEXT=x\n' \
    "$work/pull-key" >"$work/server.env"
chmod 0600 "$work/server.env"
if command -v rrsync >/dev/null && command -v python3 >/dev/null; then
    status=0
    out=$(SSH=$work/ssh CONCH_SERVER_CONFIG=$work/server.env "$pull" --dest "$work/dest-ssh" --instances alpha 2>&1) || status=$?
    [ "$status" -eq 0 ] && [ -f "$work/dest-ssh/alpha/$a_ok" ] || fail "the pull through rrsync -ro: exit $status: $out"
    grep -q -- "-i $work/pull-key -l conch-pull droplet.test rsync --server --sender" "$work/ssh.calls" ||
        fail "the host and key did not default from server.env: $(cat "$work/ssh.calls")"
    printf x >"$work/evil"
    if rsync -e "$work/ssh" "$work/evil" conch-pull@droplet.test:alpha/ >/dev/null 2>&1; then fail "rrsync -ro took a write"; fi
    [ "$(snapshot)" = "$before" ] || fail "the droplet's directory changed"
    ok "over ssh with rrsync -ro: pulled; host and key from server.env; a write is refused"
else
    echo "backup-pull-test: skipped: rrsync (or python3) is not installed, so the forced-command leg did not run"
fi

# A settings file others can write is refused, as ops/conch-server refuses it.
chmod 0666 "$work/server.env"
status=0
out=$(SSH=$work/ssh CONCH_SERVER_CONFIG=$work/server.env "$pull" --dest "$work/dest-loose" 2>&1) || status=$?
[ "$status" -eq 2 ] && [ ! -e "$work/dest-loose" ] || fail "a server.env writable by others: exit $status: $out"
ok "a server.env writable by others is refused"

# The workstation units: valid, nightly at 04:30 local, Persistent=true.
# systemd-analyze verify reads only them and the distribution's units; the
# binary the service names is on the workstation only, the one complaint
# allowed.
units=ops/workstation
grep -qx 'OnCalendar=\*-\*-\* 04:30:00' "$units/conch-backup-pull.timer" &&
    grep -qx 'Persistent=true' "$units/conch-backup-pull.timer" || fail "the timer is not nightly at 04:30 with Persistent=true"
if command -v systemd-analyze >/dev/null; then
    mkdir "$work/units"
    cp "$units"/conch-backup-pull.service "$units"/conch-backup-pull.timer "$work/units/"
    vendor=/usr/lib/systemd/system
    [ -d "$vendor" ] || vendor=/lib/systemd/system
    out=$(SYSTEMD_UNIT_PATH="$work/units:$vendor" systemd-analyze verify "$work/units"/conch-backup-pull.* 2>&1 | grep -v 'is not executable' || true)
    [ -z "$out" ] || fail "systemd-analyze verify: $out"
    ok "the workstation units verify; the timer is nightly at 04:30, Persistent=true"
elif [ -n "${CI:-}" ]; then
    fail "systemd-analyze is not installed (CI is set, so this is not a skip)"
else
    echo "backup-pull-test: skipped: systemd-analyze is not installed"
fi

echo "backup-pull-test: PASS"
