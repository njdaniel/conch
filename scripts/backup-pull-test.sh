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
# age keeps only the encrypted file, stages no plaintext in the destination
# even when age fails, and warns on disk fallback; SSH uses the selected host
# pin and an explicit read-only key; and the droplet's directory is the same after every run, and
# the forced command refuses a write.
# "A && B || fail" is the test idiom.
# shellcheck disable=SC2015
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
pull=$PWD/ops/backup-pull.sh

fail() { echo "backup-pull-test: FAIL: $*" >&2; exit 1; }
ok() { echo "backup-pull-test: ok: $*"; }

for tool in rsync sha256sum flock ssh-keygen; do
    command -v "$tool" >/dev/null || fail "$tool is required (apt install rsync)"
done

work=$(mktemp -d)
case "$work" in *[[:space:]*?[]*) fail "the test's work directory must be a plain path: $work" ;; esac
trap 'rm -rf "${work:?}"' EXIT
remote=$work/remote
mkdir -p "$remote/removed"

# Stand-in sources and credentials are confined to this test.
export CONCH_SERVER_CONFIG_DIR=$work/settings
mkdir -m 0700 "$CONCH_SERVER_CONFIG_DIR"
unset CONCH_SERVER_CONFIG
ssh-keygen -qt ed25519 -N '' -f "$work/deploy-key"
ssh-keygen -qt ed25519 -N '' -f "$work/pull-key"
ssh-keygen -qt ed25519 -N '' -f "$work/staging-key"
for target in production staging; do
    target_host=droplet.test
    target_domain=example.test
    deploy_key=$work/deploy-key
    if [ "$target" = staging ]; then
        target_host=other.test
        target_domain=staging.example.test
        deploy_key=$work/staging-key
    fi
    cat >"$CONCH_SERVER_CONFIG_DIR/server-$target.env" <<EOF
CONCH_SERVER_ENV=$target
CONCH_SERVER_HOST=root@$target_host
CONCH_SERVER_DOMAIN=$target_domain
CONCH_SERVER_SSH_KEY=$deploy_key
CONCH_SERVER_DOCTL_CONTEXT=$target
EOF
    printf '%s %s\n' "$target_host" "$(cut -d' ' -f1,2 "$deploy_key.pub")" \
        >"$CONCH_SERVER_CONFIG_DIR/known_hosts-$target"
done
chmod 0600 "$CONCH_SERVER_CONFIG_DIR"/*
chmod 0400 "$work/pull-key"
# A production pull must work even if staging's settings are absent.
peer_settings=$CONCH_SERVER_CONFIG_DIR/server-staging.env
mv "$peer_settings" "$work/staging-settings"
pull_production=("$pull" --env production --key "$work/pull-key")
mark_source() { printf '%s\n' "${2:-production}" >"$1/.conch-environment"; }
mark_source "$remote"

# stamp <hours ago>: the UTC name stamp of that time.
stamp() { date -u -d "@$(($(date +%s) - $1 * 3600))" +%Y%m%dT%H%M%SZ; }
# archive <instance> <hours ago> [nosum|badsum|fresh]: an archive on the
# "droplet" ($into, default $remote), named and dated as conch-backup.sh
# would, with its .sha256.
archive() {
    local inst=$1 h=$2 kind=${3:-} name at
    name=conch-$inst-$(stamp "$h").tar.gz
    at=$(($(date +%s) - h * 3600))
    mkdir -p "$into/$inst"
    head -c 4096 /dev/urandom >"$into/$inst/$name"
    (cd "$into/$inst" && sha256sum "$name" >"$name.sha256")
    case "$kind" in
        nosum) rm "$into/$inst/$name.sha256" ;;
        badsum) printf 'tampered' >>"$into/$inst/$name" ;;
    esac
    if [ "$kind" != fresh ]; then touch -d "@$at" "$into/$inst/$name"*; fi
    echo "$name"
}
into=$remote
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
out=$("${pull_production[@]}" --host "$remote" --dest "$dest" --dry-run 2>&1) || status=$?
[ ! -e "$dest" ] || fail "--dry-run wrote $dest"
case "$out" in *"alpha: would pull $a_ok"*) ;; *) fail "--dry-run did not say it would pull $a_ok: $out" ;; esac
[ "$status" -eq 3 ] || fail "--dry-run exited $status, want 3 (gamma is stale): $out"
mv "$work/staging-settings" "$peer_settings"
ok "--dry-run accepts a mode-0400 key without peer settings, says what it would pull and writes nothing"

# --- the first pull ---------------------------------------------------------------

status=0
out=$("${pull_production[@]}" --host "$remote" --dest "$dest" 2>&1) || status=$?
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
out=$("${pull_production[@]}" --host "$remote" --dest "$dest" --instances alpha,gamma 2>&1) || status=$?
[ "$status" -eq 3 ] || fail "a stale instance exited $status, want 3: $out"
case "$out" in *kept*) fail "an archive kept already was pulled again: $out" ;; esac
status=0
out=$("${pull_production[@]}" --host "$remote" --dest "$dest" --instances alpha 2>&1) || status=$?
[ "$status" -eq 3 ] || fail "--instances alpha, with gamma stale on the droplet, exited $status, want 3: $out"
grep -q '^alpha	ok	' "$dest/freshness" && grep -q '^gamma	stale	' "$dest/freshness" ||
    fail "--instances limited the freshness check: $(cat "$dest/freshness")"
status=0
out=$("${pull_production[@]}" --host "$remote" --dest "$dest" --instances delta 2>&1) || status=$?
[ "$status" -eq 1 ] && grep -q '^delta	stale	-	-$' "$dest/freshness" || fail "an instance the droplet does not have: exit $status: $out"
ok "staleness exits 3; nothing is pulled twice; --instances limits the pull, not the freshness check; a missing instance is stale and fails"

# Only fresh instances: exit 0.
mkdir -p "$work/remote-ok"
mark_source "$work/remote-ok"
into=$work/remote-ok archive omega 3 >/dev/null
status=0
out=$("${pull_production[@]}" --host "$work/remote-ok" --dest "$work/dest-ok" 2>&1) || status=$?
[ "$status" -eq 0 ] && grep -q '^omega	ok	' "$work/dest-ok/freshness" || fail "a fresh instance exited $status, want 0: $out"
ok "every instance fresh: exit 0"

# Fails closed. A droplet listing no instance, with none kept here, is not a
# good night: exit 1. An instance kept here that vanished from the droplet is
# reported stale, and fails the run.
mkdir -p "$work/remote-empty/removed"
mark_source "$work/remote-empty"
status=0
out=$("${pull_production[@]}" --host "$work/remote-empty" --dest "$work/dest-empty" 2>&1) || status=$?
[ "$status" -eq 1 ] || fail "an empty listing exited $status, want 1: $out"
case "$out" in *"NO INSTANCES"*) ;; *) fail "an empty listing was not said: $out" ;; esac
mkdir -p "$work/remote-gone/removed"
mark_source "$work/remote-gone"
status=0
out=$("${pull_production[@]}" --host "$work/remote-gone" --dest "$work/dest-ok" 2>&1) || status=$?
[ "$status" -eq 1 ] || fail "a vanished instance exited $status, want 1: $out"
grep -q '^omega	stale	conch-omega-' "$work/dest-ok/freshness" || fail "the vanished instance is not stale: $(cat "$work/dest-ok/freshness")"
ok "an empty listing exits 1; an instance that vanished from the droplet is stale and fails"

# A name more than a day in the future is not pulled, is not counted as the
# newest, and does not stop real archives from rotating out.
mkdir -p "$work/remote-future"
mark_source "$work/remote-future"
into=$work/remote-future archive tau 2 >/dev/null
fut=conch-tau-20991231T000000Z.tar.gz
(cd "$work/remote-future/tau" && head -c 64 /dev/urandom >"$fut" && sha256sum "$fut" >"$fut.sha256" && touch -d '-2 hours' "$fut" "$fut.sha256")
status=0
out=$("${pull_production[@]}" --host "$work/remote-future" --dest "$work/dest-future" 2>&1) || status=$?
[ "$status" -eq 1 ] && [ ! -e "$work/dest-future/tau/$fut" ] || fail "a future-named archive: exit $status, or it was pulled: $out"
grep -q '^tau	ok	conch-tau-2026\|^tau	ok	conch-tau-20[0-9][0-9]' "$work/dest-future/freshness" && ! grep -q 2099 "$work/dest-future/freshness" ||
    fail "freshness counted the future archive: $(cat "$work/dest-future/freshness")"
old_tau=conch-tau-$(stamp 400).tar.gz
for f in "$fut" "$fut.sha256" "$old_tau" "$old_tau.sha256"; do printf x >"$work/dest-future/tau/$f"; done
rm "$work/remote-future/tau/$fut" "$work/remote-future/tau/$fut.sha256"
out=$("${pull_production[@]}" --host "$work/remote-future" --dest "$work/dest-future" 2>&1) || fail "after the future archive went: $out"
[ ! -e "$work/dest-future/tau/$old_tau" ] || fail "a planted future archive kept a real one from rotating: $out"
! grep -q 2099 "$work/dest-future/freshness" || fail "a planted future archive here counted as the newest: $(cat "$work/dest-future/freshness")"
ok "names more than a day in the future: not pulled (exit 1), not counted as newest, retention unaffected"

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
status=0
out=$("${pull_production[@]}" --host "$remote" --dest "$dest" --instances alpha,zeta --keep-days 14 2>&1) || status=$?
[ "$status" -eq 1 ] || fail "zeta, not on the droplet, did not fail the run (exit $status): $out"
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
out=$(PATH=$work/noage "$(command -v bash)" "${pull_production[@]}" --host "$remote" --dest "$work/dest-enc" --encrypt-to "$recipient" 2>&1) || status=$?
[ "$status" -eq 2 ] && [ ! -e "$work/dest-enc" ] || fail "--encrypt-to without age: exit $status: $out"
case "$out" in *"needs age"*) ;; *) fail "--encrypt-to without age: wrong reason: $out" ;; esac
mkdir "$work/fakebin"
cat >"$work/fakebin/age" <<'EOF'
#!/bin/sh
# stand-in for age -r <recipient> -o <out> <in>
[ "$1" = -r ] && [ "$3" = -o ] || exit 2
if [ -n "${AGE_EXPECT_RUNTIME:-}" ]; then
    case "$5" in "$AGE_EXPECT_RUNTIME"/*) ;; *) echo "plaintext is not under the runtime dir: $5" >&2; exit 8 ;; esac
fi
if [ -n "${AGE_EXPECT_DISK:-}" ]; then
    case "$5" in "$AGE_EXPECT_DISK"/.incoming/*) ;; *) echo "plaintext is not under .incoming: $5" >&2; exit 8 ;; esac
fi
if [ -n "${AGE_NO_PLAINTEXT_UNDER:-}" ] && find "$AGE_NO_PLAINTEXT_UNDER" -type f -name '*.tar.gz' -print | grep -q .; then
    : >"${AGE_PLAINTEXT_MARK:?}"
    exit 9
fi
if [ -n "${AGE_BLOCK_MARK:-}" ]; then
    : >"$AGE_BLOCK_MARK"
    n=0
    while [ ! -e "${AGE_BLOCK_RELEASE:?}" ] && [ "$n" -lt 200 ]; do
        sleep 0.05
        n=$((n + 1))
    done
    exit 1
fi
if [ "${AGE_FAIL:-0}" = 1 ]; then
    { echo "age-encrypted-for $2"; head -c 128 "$5"; } >"$4"
    : >"${AGE_FAIL_MARK:?}"
    exit 1
fi
{ echo "age-encrypted-for $2"; cat "$5"; } >"$4"
EOF
cat >"$work/fakebin/runtime-stat" <<'EOF'
#!/bin/sh
# stand-in for the XDG_RUNTIME_DIR filesystem probe
[ "$#" -eq 4 ] && [ "$1" = -f ] && [ "$2" = -c ] && [ "$3" = %T ] || exit 2
printf '%s\n' "${RUNTIME_FS_TYPE:-tmpfs}"
EOF
chmod +x "$work/fakebin/age" "$work/fakebin/runtime-stat"
mkdir -m 0700 "$work/runtime"
status=0
out=$(XDG_RUNTIME_DIR=$work/runtime CONCH_BACKUP_PULL_STAT=$work/fakebin/runtime-stat AGE_EXPECT_RUNTIME=$work/runtime AGE_NO_PLAINTEXT_UNDER=$work/dest-enc AGE_PLAINTEXT_MARK=$work/plaintext-found \
    PATH=$work/fakebin:$PATH "${pull_production[@]}" --host "$remote" --dest "$work/dest-enc" --instances alpha --encrypt-to "$recipient" 2>&1) || status=$?
[ "$status" -eq 3 ] || fail "--encrypt-to with age: exit $status, want 3 (gamma is stale): $out"
[ -f "$work/dest-enc/alpha/$a_ok.age" ] && [ -f "$work/dest-enc/alpha/$a_ok.sha256" ] && [ ! -e "$work/dest-enc/alpha/$a_ok" ] ||
    fail "--encrypt-to kept the wrong files: $(ls "$work/dest-enc/alpha")"
head -n 1 "$work/dest-enc/alpha/$a_ok.age" | grep -qx "age-encrypted-for $recipient" || fail "the archive was not passed through age"
tail -n +2 "$work/dest-enc/alpha/$a_ok.age" | cmp -s - "$remote/alpha/$a_ok" || fail "the encrypted input differs from the archive"
[ ! -e "$work/plaintext-found" ] || fail "plaintext appeared under the destination during runtime staging"
[ -z "$(find "$work/runtime" -mindepth 1 -print -quit)" ] || fail "runtime staging was left behind"
[ ! -e "$work/dest-enc/.incoming" ] || fail "runtime staging used or left .incoming"
ok "--encrypt-to: refused without age; runtime staging keeps plaintext out of the destination and removes it after encryption"

mkdir -p "$work/remote-fail"
mark_source "$work/remote-fail"
into=$work/remote-fail e_ok=$(archive epsilon 2)
into=$remote
mkdir -m 0700 "$work/runtime-fail"
status=0
out=$(XDG_RUNTIME_DIR=$work/runtime-fail CONCH_BACKUP_PULL_STAT=$work/fakebin/runtime-stat AGE_EXPECT_RUNTIME=$work/runtime-fail AGE_NO_PLAINTEXT_UNDER=$work/dest-enc-fail AGE_PLAINTEXT_MARK=$work/plaintext-fail-found \
    AGE_FAIL=1 AGE_FAIL_MARK=$work/age-failed PATH=$work/fakebin:$PATH \
    "${pull_production[@]}" --host "$work/remote-fail" --dest "$work/dest-enc-fail" --encrypt-to "$recipient" 2>&1) || status=$?
[ "$status" -eq 1 ] || fail "an age failure exited $status, want 1: $out"
[ -e "$work/age-failed" ] || fail "the age stand-in did not fail"
[ ! -e "$work/plaintext-fail-found" ] || fail "plaintext appeared under the destination before age failed"
for f in "$e_ok" "$e_ok.age" "$e_ok.sha256"; do
    [ ! -e "$work/dest-enc-fail/epsilon/$f" ] || fail "an age failure left $f in the destination"
done
[ -z "$(find "$work/runtime-fail" -mindepth 1 -print -quit)" ] || fail "an age failure left runtime staging behind"
[ ! -e "$work/dest-enc-fail/.incoming" ] || fail "an age failure left .incoming behind"
ok "an age failure removes runtime-staged plaintext and leaves no archive or checksum in the destination"

cat >"$work/fakebin/df" <<'EOF'
#!/bin/sh
# stand-in for df -Pk: no space in the runtime directory
printf 'Filesystem 1024-blocks Used Available Capacity Mounted on\n'
printf 'tmpfs 1024 1024 0 100%% /\n'
EOF
chmod +x "$work/fakebin/df"
mkdir -m 0700 "$work/runtime-low"
status=0
out=$(XDG_RUNTIME_DIR=$work/runtime-low CONCH_BACKUP_PULL_STAT=$work/fakebin/runtime-stat AGE_EXPECT_DISK=$work/dest-enc-low PATH=$work/fakebin:$PATH \
    "${pull_production[@]}" --host "$remote" --dest "$work/dest-enc-low" --instances alpha --encrypt-to "$recipient" 2>&1) || status=$?
rm "$work/fakebin/df"
[ "$status" -eq 3 ] || fail "the low-space disk fallback exited $status, want 3 (gamma is stale): $out"
[ -f "$work/dest-enc-low/alpha/$a_ok.age" ] && [ ! -e "$work/dest-enc-low/alpha/$a_ok" ] || fail "the disk fallback kept the wrong files: $out"
[ "$(printf '%s\n' "$out" | grep -c 'WARNING: plaintext archives are staged on disk.*removed after encryption')" -eq 1 ] ||
    fail "the disk fallback did not print exactly one plaintext warning: $out"
[ ! -e "$work/dest-enc-low/.incoming" ] || fail "the disk fallback left .incoming behind"
[ -z "$(find "$work/runtime-low" -mindepth 1 -print -quit)" ] || fail "the low-space fallback used the runtime directory"
ok "insufficient runtime space falls back to .incoming with one warning, and the plaintext staging is removed"

mkdir -m 0700 "$work/runtime-nontmpfs"
status=0
out=$(XDG_RUNTIME_DIR=$work/runtime-nontmpfs RUNTIME_FS_TYPE=ext4 CONCH_BACKUP_PULL_STAT=$work/fakebin/runtime-stat AGE_EXPECT_DISK=$work/dest-enc-nontmpfs PATH=$work/fakebin:$PATH \
    "${pull_production[@]}" --host "$remote" --dest "$work/dest-enc-nontmpfs" --instances alpha --encrypt-to "$recipient" 2>&1) || status=$?
[ "$status" -eq 3 ] || fail "the non-tmpfs disk fallback exited $status, want 3 (gamma is stale): $out"
[ -f "$work/dest-enc-nontmpfs/alpha/$a_ok.age" ] && [ ! -e "$work/dest-enc-nontmpfs/alpha/$a_ok" ] || fail "the non-tmpfs fallback kept the wrong files: $out"
[ "$(printf '%s\n' "$out" | grep -c 'WARNING: plaintext archives are staged on disk.*not RAM-backed.*removed after encryption')" -eq 1 ] ||
    fail "the non-tmpfs fallback did not print exactly one plaintext warning: $out"
[ ! -e "$work/dest-enc-nontmpfs/.incoming" ] || fail "the non-tmpfs fallback left .incoming behind"
[ -z "$(find "$work/runtime-nontmpfs" -mindepth 1 -print -quit)" ] || fail "the non-tmpfs fallback used the runtime directory"
ok "non-tmpfs runtime storage falls back to .incoming with one warning, and the plaintext staging is removed"

mkdir -m 0700 "$work/runtime-term"
XDG_RUNTIME_DIR=$work/runtime-term CONCH_BACKUP_PULL_STAT=$work/fakebin/runtime-stat AGE_EXPECT_RUNTIME=$work/runtime-term \
    AGE_BLOCK_MARK=$work/age-started AGE_BLOCK_RELEASE=$work/age-release PATH=$work/fakebin:$PATH \
    "${pull_production[@]}" --host "$remote" --dest "$work/dest-enc-term" --instances alpha --encrypt-to "$recipient" >"$work/term.out" 2>&1 &
term_pid=$!
term_wait=0
while [ ! -e "$work/age-started" ] && [ "$term_wait" -lt 200 ]; do
    kill -0 "$term_pid" 2>/dev/null || break
    sleep 0.05
    term_wait=$((term_wait + 1))
done
if [ ! -e "$work/age-started" ]; then
    touch "$work/age-release"
    wait "$term_pid" 2>/dev/null || true
    fail "the TERM test never reached the blocking age stand-in: $(cat "$work/term.out")"
fi
[ -n "$(find "$work/runtime-term" -type f -name '*.tar.gz' -print -quit)" ] || fail "the TERM test has no staged plaintext to remove"
kill -TERM "$term_pid" || fail "could not send TERM to backup-pull"
touch "$work/age-release"
status=0
wait "$term_pid" || status=$?
[ "$status" -eq 130 ] || fail "TERM during runtime staging exited $status, want 130: $(cat "$work/term.out")"
[ -z "$(find "$work/runtime-term" -mindepth 1 -print -quit)" ] || fail "TERM left runtime-staged plaintext behind"
[ ! -e "$work/dest-enc-term/.incoming" ] || fail "TERM left .incoming behind"
ok "TERM mid-run removes runtime-staged plaintext and exits 130"

# --- over ssh, with the forced command ----------------------------------------------------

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
export SSH=$work/ssh

rejected_pull() {
    local status=0
    out=$("$@" 2>&1) || status=$?
    [ "$status" = 2 ] && [ ! -s "$work/ssh.calls" ] ||
        fail "expected exit 2 and no SSH for $*: exit $status: $out"
}
rejected_pull "$pull" --env production --dest "$work/dest-ssh"
rejected_pull "$pull" --key "$work/pull-key" --dest "$work/dest-ssh"
rejected_pull "$pull" --env production --env staging --key "$work/pull-key" --dest "$work/dest-ssh"
rejected_pull "${pull_production[@]}" --host conch-pull@other.test --dest "$work/dest-ssh"
cp -p "$work/deploy-key" "$work/copied-deploy-key"
cp "$work/pull-key.pub" "$work/copied-deploy-key.pub"
rejected_pull "$pull" --env production --key "$work/copied-deploy-key" --dest "$work/dest-ssh"
case "$out" in *"deploy key"*) ;; *) fail "deploy key fingerprint was not checked: $out" ;; esac

cp -p "$peer_settings" "$work/staging-settings"
sed -i 's/^CONCH_SERVER_HOST=.*/CONCH_SERVER_HOST=other@DROPLET.test./' "$peer_settings"
rejected_pull "${pull_production[@]}" --dest "$work/dest-ssh"
case "$out" in *"production and staging have the same SSH host"*) ;; *) fail "peer host was not checked: $out" ;; esac
mv "$work/staging-settings" "$peer_settings"
ok "the same SSH host in both environments is refused without SSH"

cp -p "$work/staging-key" "$work/copied-staging-key"
rejected_pull "$pull" --env production --key "$work/copied-staging-key" --dest "$work/dest-ssh"
case "$out" in *"staging deploy key"*) ;; *) fail "peer deploy key fingerprint was not checked: $out" ;; esac
ok "a copy of the peer deploy key is refused without SSH"

for mode in 0640 0604 0620 0602; do
    chmod "$mode" "$work/pull-key"
    rejected_pull "${pull_production[@]}" --dest "$work/dest-ssh"
    case "$out" in *"invalid --key"*) ;; *) fail "pull key mode $mode was not refused: $out" ;; esac
done
chmod 0400 "$work/pull-key"
ok "pull keys with group or other read or write permission are refused without SSH"
[ ! -e "$work/dest-ssh" ] || fail "a refused SSH pull created the destination"

# A destination for staging cannot be read, relabelled or rotated by
# production. Neither can an existing directory whose origin is unknown.
mkdir -p "$work/staging-dest/alpha" "$work/unmarked"
mark_source "$work/staging-dest" staging
printf 'keep me\n' >"$work/staging-dest/alpha/$old"
printf 'staging freshness\n' >"$work/staging-dest/freshness"
printf 'existing archive\n' >"$work/unmarked/archive"
rejected_pull "${pull_production[@]}" --dest "$work/staging-dest"
rejected_pull "${pull_production[@]}" --dest "$work/staging-dest" --dry-run
rejected_pull "${pull_production[@]}" --dest "$work/unmarked"
rejected_pull "${pull_production[@]}" --host "$work/staging-dest" --dest "$dest"
grep -qx staging "$work/staging-dest/.conch-environment" &&
    grep -qx 'keep me' "$work/staging-dest/alpha/$old" &&
    grep -qx 'staging freshness' "$work/staging-dest/freshness" &&
    grep -qx production "$dest/.conch-environment" &&
    [ ! -e "$work/unmarked/.conch-environment" ] || fail "a refused pull changed the backup destination"
ok "explicit environment and separate key required; wrong host, mixed destination and unmarked archives are refused without SSH"

# A settings file others can write is refused, as ops/conch-server refuses it.
chmod 0666 "$CONCH_SERVER_CONFIG_DIR/server-production.env"
rejected_pull "${pull_production[@]}" --dest "$work/dest-loose"
chmod 0600 "$CONCH_SERVER_CONFIG_DIR/server-production.env"
[ ! -e "$work/dest-loose" ] || fail "an unsafe configuration created the destination"
ok "a production settings file writable by others is refused"

if command -v rrsync >/dev/null && command -v python3 >/dev/null; then
    status=0
    out=$("${pull_production[@]}" --dest "$work/dest-ssh" --instances alpha 2>&1) || status=$?
    [ "$status" -eq 3 ] && [ -f "$work/dest-ssh/alpha/$a_ok" ] || fail "the pull through rrsync -ro: exit $status, want 3 (gamma is stale): $out"
    grep -q '^alpha	ok	' "$work/dest-ssh/freshness" || fail "over ssh: $(cat "$work/dest-ssh/freshness")"
    grep -qF -- "-F none -o UserKnownHostsFile=$CONCH_SERVER_CONFIG_DIR/known_hosts-production -o GlobalKnownHostsFile=none -o StrictHostKeyChecking=yes -o UpdateHostKeys=no -o IdentityAgent=none -o ForwardAgent=no -o IdentitiesOnly=yes" "$work/ssh.calls" &&
        grep -qF -- "-i $work/pull-key -l conch-pull droplet.test rsync --server --sender" "$work/ssh.calls" &&
        ! grep -Eq 'staging|other.test|deploy-key' "$work/ssh.calls" ||
        fail "production used the wrong host, key or pins: $(cat "$work/ssh.calls")"
    printf x >"$work/evil"
    if rsync -e "$work/ssh" "$work/evil" conch-pull@droplet.test:alpha/ >/dev/null 2>&1; then fail "rrsync -ro took a write"; fi
    [ "$(snapshot)" = "$before" ] || fail "the droplet's directory changed"
    ok "over ssh with rrsync -ro: production host, pins and dedicated key used; a write is refused"
else
    echo "backup-pull-test: skipped: rrsync (or python3) is not installed, so the forced-command leg did not run"
fi

# The workstation units: valid, nightly at 04:30 local, Persistent=true.
# systemd-analyze verify reads only them and the distribution's units; the
# binary the service names is on the workstation only, the one complaint
# allowed.
units=ops/workstation
grep -qx 'ExecStart=%h/.local/bin/conch-backup-pull --env production --key %h/.ssh/conch-backup-pull --dest %h/.local/share/conch/backups' \
    "$units/conch-backup-pull.service" &&
    grep -qx 'UnsetEnvironment=SSH_AUTH_SOCK' "$units/conch-backup-pull.service" ||
    fail "the service does not explicitly use the production destination and dedicated key"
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
