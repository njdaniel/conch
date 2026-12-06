#!/usr/bin/env bash
# conch-upgrade.sh [--instance-class production|staging] [--per-instance] --verified-sha256 <sha256> [--verified-by workstation|operator-supplied] [--operator <login>] <tag> [<instance>...]
# conch-upgrade.sh --rollback <instance>...
# conch-upgrade.sh --migrate-pointers
# conch-upgrade.sh --check-pointers <new-instance>
#
# Upgrade: download conchd_<tag>_linux_<arch> from the GitHub release, check it
# against checksums.txt and the digest verified on the workstation, install
# to /opt/conch/releases/<tag>/, take a local
# pre-upgrade backup of every selected instance and check each one (it exists and
# matches its .sha256) before anything is stopped, then repoint
# /opt/conch/instances/<instance>/current, restart each instance and check /healthz reports
# <tag>. What a rollback needs is written to /opt/conch/state/<instance>.
# Pre-upgrade backups are named pre-upgrade-<tag>-<instance>-<time>.tar.gz and
# kept by count, not age (conch-backup.sh), so the nightly retention never
# removes the one a rollback needs.
#
# Rollback: repoint each named instance at its previous release and restart. If
# an instance's schema version (PRAGMA user_version) changed during the
# upgrade, the old binary would refuse its database ("database schema version
# N is newer than this binary"), so that instance's data directory is replaced
# by the pre-upgrade backup. What the instance wrote since the upgrade is lost
# with it; the replaced directory is kept beside it as <data>.rolled-back-*,
# and the script prints that path. An instance whose version did not change
# keeps its data. Every backup a rollback will need is checked before
# anything is stopped.
#
# A restored backup holds every sign-in it held when it was taken, including
# ones ended since, so before the instance starts again the previous
# release's conchd restore makes it safe to serve (docs/deploy.md, "Restoring
# for real"). The data directory holds restore-pending from before the
# archive is unpacked until conchd restore has finished, and conchd serve
# refuses to start while it is there. A previous release that has no conchd
# restore is refused before anything is stopped. If conchd restore fails,
# the instance is left stopped with data its conchd refuses to serve, and
# running the rollback again, once the cause is fixed, runs conchd restore
# on it and starts it.
#
# As root, everything that touches an instance's data runs as that instance's
# user, conch-<instance> (docs/deploy.md), so no file in it ends up owned by
# root. Root never opens a file conch-backup owns either: the pre-upgrade
# archives are checked, and read for a restore, as conch-backup. Every step
# run as another user runs in its own session, with no terminal and none of
# root's environment, and what it prints is stripped of control characters.
#
# The rollback record /opt/conch/state/<instance> is never sourced. It is
# written with printf %q and read back by a parser that accepts only the keys
# this script writes, each value checked as the upgrade checked it: the
# archive must be exactly this instance's pre-upgrade backup for that tag, in
# the backup directory.
# Deployment outcomes are appended separately to /opt/conch/state/deploys.jsonl.
# A rollback can proceed if this journal is unavailable. A failed append is
# reported after the affected instance is healthy and does not stop the restart loop.
# A download refused by either checksum check leaves no state on the droplet.
#
# The release files are shared and immutable. Without names, upgrade every
# instance in the selected class (production by default).
# On an existing host, migration seeds the pointers before installing the new
# unit synced by conch-server, then restarts and checks active instances before
# removing the legacy link.
# Run as root. For tests, every location can be moved:
#   CONCH_OPT (/opt/conch)  CONCH_ETC (/etc/conch)  CONCH_DATA_ROOT (/var/lib/conch)
#   CONCH_BACKUP_DIR (/var/backups/conch)  SYSTEMCTL (systemctl)
#   CONCH_RELEASE_URL (https://github.com/njdaniel/conch/releases/download)
#   CONCH_BACKUP_SCRIPT (conch-backup.sh beside this script)
#   CONCH_SYSTEMD_DIR (/etc/systemd/system)
set -euo pipefail
# Character classes such as [0-9] mean ASCII only in the C locale.
export LC_ALL=C

opt=${CONCH_OPT:-/opt/conch}
etc=${CONCH_ETC:-/etc/conch}
data_root=${CONCH_DATA_ROOT:-/var/lib/conch}
backup_dir=${CONCH_BACKUP_DIR:-/var/backups/conch}
systemctl=${SYSTEMCTL:-systemctl}
release_url=${CONCH_RELEASE_URL:-https://github.com/njdaniel/conch/releases/download}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=ops/deploy/instance-class.sh
source "$here/instance-class.sh"
# shellcheck source=ops/deploy/staging-resources.sh
source "$here/staging-resources.sh"
backup_script=${CONCH_BACKUP_SCRIPT:-$here/conch-backup.sh}
state=$opt/state
journal=$state/deploys.jsonl
instance_root=$opt/instances
systemd_dir=${CONCH_SYSTEMD_DIR:-/etc/systemd/system}
instance_exec='ExecStart=/opt/conch/instances/%i/current/conchd serve'
safe_path=/usr/sbin:/usr/bin:/sbin:/bin
# The users below may not be able to enter the directory this was started in.
cd /

# clean: only printable ASCII, tab and newline, so nothing another user wrote
# can send escape sequences to root's terminal.
clean() { LC_ALL=C tr -cd '\011\012\040-\176'; }

report_failure() { printf 'conch-upgrade: FAIL: %s\n' "$*" | clean >&2; }
warn() { printf 'conch-upgrade: WARNING: %s\n' "$*" | clean >&2; }
fail() { report_failure "$@"; exit 1; }
usage() {
    printf 'usage: %s [--instance-class production|staging] [--per-instance] --verified-sha256 <sha256> [--verified-by workstation|operator-supplied] [--operator <login>] <tag> [<instance>...]\n       %s --rollback <instance>...\n       %s --migrate-pointers\n       %s --check-pointers <new-instance>\n' "$0" "$0" "$0" "$0" >&2
    exit 2
}

[ $# -ge 1 ] || usage
instance_class=production
if [ "$1" = --instance-class ]; then
    if ! [[ $# -ge 3 ]] || ! valid_instance_class "$2"; then usage; fi
    instance_class=$2
    shift 2
fi
# The workstation sends this switch for named upgrades so a legacy script
# cannot interpret the request as permission to change the shared pointer.
if [ "$1" = --per-instance ]; then
    shift
    [ "${1:-}" = --verified-sha256 ] || usage
fi

# These end up in the rollback record, so they are kept to characters that
# need no quoting.
for d in "$opt" "$backup_dir"; do
    case "$d" in
        /*) ;;
        *) fail "$d is not an absolute path" ;;
    esac
    case "$d" in *[!A-Za-z0-9._/-]*) fail "$d: only letters, digits, '.', '_', '-' and '/' are allowed" ;; esac
done

valid_tag() {
    case "$1" in '' | . | .. | -* | *[!A-Za-z0-9._-]*) return 1 ;; esac
}
valid_int() { [[ $1 =~ ^-?[0-9]+$ ]]; }
valid_sha256() { [[ $1 =~ ^[0-9a-fA-F]{64}$ ]]; }
valid_deploy_operator() { [[ $1 =~ ^[A-Za-z0-9_][A-Za-z0-9._@-]{0,63}$ ]]; }

# pre_upgrade_path <archive> <instance> <tag>: it is exactly the name
# conch-backup.sh gives a pre-upgrade backup, in this instance's backup
# directory: <backup_dir>/<instance>/pre-upgrade-<tag>-<instance>-<UTC time>.tar.gz.
pre_upgrade_path() {
    local prefix=$backup_dir/$2/pre-upgrade-$3-$2- stamp='^[0-9]{8}T[0-9]{6}Z\.tar\.gz$'
    [ "${1:0:${#prefix}}" = "$prefix" ] && [[ ${1:${#prefix}} =~ $stamp ]]
}

# The loopback address an instance listens on, read from its env file.
listen_of() {
    local l
    l=$(sed -n 's/^CONCHD_LISTEN=//p' "$etc/$1.env" | tail -n 1)
    [ -n "$l" ] || fail "no CONCHD_LISTEN in $etc/$1.env"
    echo "$l"
}

# healthz_version <instance>: wait for /healthz to answer ok and print the
# version it reports.
healthz_version() {
    local listen out
    listen=$(listen_of "$1")
    for _ in $(seq 1 100); do
        if out=$(curl -fsS --max-time 2 "http://$listen/healthz" 2>/dev/null); then
            case "$out" in
                *'"status":"ok"'*) printf '%s\n' "$out" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p' | clean; return 0 ;;
            esac
        fi
        sleep 0.3
    done
    return 1
}

# guarded <command>...: run it holding no terminal. Its own session (setsid),
# so root's terminal is not its controlling one; stdin from /dev/null if it is
# a terminal; stdout through clean if it is a terminal; stderr always through
# clean. A file or a pipe on stdin or stdout is passed as it is.
guarded() {
    if [ -t 0 ]; then
        guarded "$@" </dev/null
        return
    fi
    if [ -t 1 ]; then
        guarded "$@" | clean
        return
    fi
    { setsid -w "$@" 9<&- 2>&1 1>&3 3>&- | clean >&2; } 3>&1
}

# as_user <user> <command>...: as root, run it as that user with none of
# root's environment; otherwise (the tests) as whoever this is. Root without
# that user is refused rather than run as root.
as_user() {
    local u=$1
    shift
    if [ "$(id -u)" = 0 ]; then
        id "$u" >/dev/null 2>&1 || fail "the user $u does not exist (docs/deploy.md)"
        guarded runuser -u "$u" -- env -i "PATH=$safe_path" "$@"
    else
        guarded "$@"
    fi
}
as_instance() {
    local i=$1
    shift
    as_user "conch-$i" "$@"
}
as_backup() { as_user conch-backup "$@"; }

# user_version <instance>: the database's schema version. As the service user,
# so reading a stopped WAL database never leaves a root-owned -wal or -shm
# file that conchd then cannot open.
user_version() {
    local v
    if ! v=$(as_instance "$1" sqlite3 "$data_root/$1/conch.db" 'PRAGMA user_version') ||
        ! [[ $v =~ ^(0|-?[1-9][0-9]*)$ ]]; then
        fail "could not read the schema version of $1"
    fi
    echo "$v"
}

# backup_sha256 <archive>: print the verified digest. As conch-backup, so root
# opens neither file. Both are regular files and not symlinks, and the .sha256
# must name this archive with the SHA-256 it has. Callers validate the
# returned digest before recording it.
backup_sha256() {
    [ -n "$1" ] || return 1
    # shellcheck disable=SC2016 # expanded by the inner bash
    as_backup bash -c '
        a=$1 s=$1.sha256
        if [ ! -f "$a" ] || [ -L "$a" ] || [ ! -f "$s" ] || [ -L "$s" ]; then exit 1; fi
        want=$(cat -- "$s") && have=$(sha256sum <"$a") || exit 1
        [ "$want" = "${have%% *}  ${a##*/}" ] && printf "%s\n" "${have%% *}"
    ' backup-check "$1"
}

# read_archive <archive>: its bytes on stdout, read by conch-backup.
read_archive() {
    # shellcheck disable=SC2016 # expanded by the inner bash
    as_backup bash -c '[ ! -L "$1" ] && exec cat -- "$1"' read-archive "$1"
}

validate_name() {
    [[ $1 =~ ^[a-z][a-z0-9-]{0,25}$ && $1 != *- ]] || fail "bad instance name $1"
    case "$1" in livekit | turn | backup | drill | www | removed) fail "bad instance name $1" ;; esac
}

validate_names() {
    local i
    local -A seen=()
    for i in "$@"; do
        validate_name "$i"
        [ -z "${seen[$i]:-}" ] || fail "instance $i was named twice"
        seen[$i]=1
        [[ -f $etc/$i.env && ! -L $etc/$i.env ]] || fail "no regular instance file $etc/$i.env"
    done
}

# Compare the link's named path to its resolved path so aliases through a
# symlink cannot masquerade as installed release directories.
pointer_release() {
    local pointer=$1 link target
    [[ -L $pointer ]] || fail "$pointer is missing or invalid; see the pointer migration in docs/deploy.md"
    link=$(readlink -- "$pointer") || fail "could not read $pointer"
    if [[ $link != /* ]]; then link=${pointer%/*}/$link; fi
    target=$(realpath -ms -- "$link") || fail "could not resolve $pointer"
    if ! valid_tag "${target##*/}" ||
        [[ $target != "$releases_real/${target##*/}" || $(readlink -f -- "$pointer") != "$target" ||
           ! -d $target || -L $target || ! -f $target/conchd || ! -x $target/conchd || -L $target/conchd ]]; then
        fail "$pointer does not point directly at an installed release"
    fi
    printf '%s\n' "$target"
}

# Resolve an instance pointer only within the directory of installed releases.
current_release() {
    local dir=$instance_root/$1
    [[ -d $dir && ! -L $dir ]] ||
        fail "$dir is missing or is not a real directory; see the pointer migration in docs/deploy.md"
    pointer_release "$dir/current"
}

# Publish a pointer next to its temporary symlink so the rename is atomic.
repoint() {
    local pointer=$instance_root/$1/current
    ln -sfnT -- "$2" "$pointer.new"
    mv -T -- "$pointer.new" "$pointer"
}

# Use the same class boundary for migration and the pointer/unit preflight.
list_instances() {
    local listing
    local -n names=$1
    listing=$(CONCH_ETC=$etc "$here/list-instances.sh" --instance-class "$instance_class" --names) ||
        fail "could not list $instance_class instances"
    if [ -n "$listing" ]; then
        mapfile -t names <<<"$listing"
        validate_names "${names[@]}"
    fi
}

require_instance_unit() {
    local i=$1 exec_start command=/opt/conch/instances/$1/current/conchd
    exec_start=$("$systemctl" show --property=ExecStart --value "conchd@$i" 9<&-) ||
        fail "could not read the command for conchd@$i"
    [[ $exec_start == "{ path=$command ; argv[]=$command serve ; "* && $exec_start != *'} {'* ]] ||
        fail "conchd@$i does not use its own release pointer; run the pointer migration in docs/deploy.md"
}

remove_legacy_pointer() {
    [ -L "$opt/current" ] || return 0
    rm -- "$opt/current"
    echo "conch-upgrade: removed legacy pointer $opt/current"
}

# Seed missing pointers before replacing the unit. Keep the legacy link
# until each restart is healthy, so the same command can resume a cutover.
migrate_pointers() (
    local unit=$here/conchd@.service i dir seed="" release got file expected actual staged_unit active status
    local -a host_instances=() unseeded=()
    if [[ -e $opt/current || -L $opt/current ]]; then
        seed=$(pointer_release "$opt/current") || exit 1
    fi
    list_instances host_instances
    for i in "${host_instances[@]}"; do
        dir=$instance_root/$i
        if [[ -L $dir || ( -e $dir && ! -d $dir ) ]]; then fail "$dir is not a real directory"; fi
        if [[ -e $dir/current || -L $dir/current ]]; then
            release=$(current_release "$i") || exit 1
            if [[ -n $seed && $release != "$seed" ]]; then
                fail "$dir/current names ${release##*/}, but $opt/current names ${seed##*/}; resolve the difference before rerunning migration"
            fi
        else
            unseeded+=("$i")
        fi
    done
    if [ -z "$seed" ]; then
        [ "${#unseeded[@]}" -eq 0 ] || fail "$opt/current is missing and some instances have no release pointer"
        return 0
    fi
    # Check the exact copy to be installed against the digest from workstation
    # sync. This covers the User= and sandbox directives as well as ExecStart.
    for file in "$unit" "$unit.sha256"; do
        [[ -f $file && ! -L $file && $(stat -c '%u:%a' -- "$file") = "$uid:644" ]] ||
            fail "$file must be a regular, mode-0644 file owned by the deploying user; run conch-server sync first"
    done
    expected=$(cat -- "$unit.sha256")
    staged_unit=$(mktemp "$systemd_dir/.conchd.XXXXXX")
    trap 'rm -f -- "$staged_unit"' EXIT
    install -m 0644 -- "$unit" "$staged_unit"
    actual=$(sha256sum <"$staged_unit")
    [[ ${actual%% *} = "$expected" ]] ||
        fail "$unit does not match the SHA-256 recorded by conch-server sync"
    [[ $(sed -n '/^[[:space:]]*ExecStart[[:space:]]*=/p' "$staged_unit") = "$instance_exec" ]] ||
        fail "$unit does not have exactly the per-instance ExecStart; run conch-server sync with a reviewed ref"
    if [ ! -d "$instance_root" ]; then mkdir -m 0755 -- "$instance_root"; fi
    for i in "${unseeded[@]}"; do
        if [ ! -d "$instance_root/$i" ]; then mkdir -m 0755 -- "$instance_root/$i"; fi
        repoint "$i" "$seed"
        echo "conch-upgrade: seeded $i from ${seed##*/}"
    done
    mv -T -- "$staged_unit" "$systemd_dir/conchd@.service"
    "$systemctl" daemon-reload 9<&-
    for i in "${host_instances[@]}"; do require_instance_unit "$i"; done
    for i in "${host_instances[@]}"; do
        status=0
        active=$("$systemctl" is-active "conchd@$i" 9<&-) || status=$?
        case "$status:$active" in
            0:* | 3:failed) ;;
            3:inactive) echo "conch-upgrade: conchd@$i is inactive; skipping restart"; continue ;;
            *) fail "could not determine whether conchd@$i is active (status ${active:-unknown}, systemctl exit $status)" ;;
        esac
        release=$(current_release "$i")
        "$systemctl" restart "conchd@$i" 9<&- || fail "could not restart conchd@$i during the pointer migration"
        if ! got=$(healthz_version "$i") || [ "$got" != "${release##*/}" ]; then
            fail "$i did not report ${release##*/} as healthy after the pointer migration (reported ${got:-no version})"
        fi
        echo "conch-upgrade: $i is healthy on $got after the pointer migration"
    done
    remove_legacy_pointer
)

# read_state <instance> [file]: the rollback record, parsed, never sourced. Sets
# upgrade_tag, previous_release, previous_tag, backup_before and
# schema_version_before, or fails. Every line must be key=value with one of
# those keys, each once, and every value must be what the upgrade would have
# written; anything else and the record is refused.
read_state() {
    local i=$1 f=${2:-$state/$1} line key n=0
    if [ ! -f "$f" ] || [ -L "$f" ]; then fail "no upgrade recorded for $i ($f)"; fi
    [ "$(stat -c %u "$f")" = "$(id -u)" ] || fail "$f is not owned by $(id -un); refusing it. Nothing was stopped."
    upgrade_tag="" previous_release="" previous_tag="" backup_before="" schema_version_before=""
    while IFS= read -r line || [ -n "$line" ]; do
        key=${line%%=*}
        case "$key" in
            upgrade_tag | previous_release | previous_tag | backup_before | schema_version_before) ;;
            *) fail "$f holds a line this script does not write; refusing it. Nothing was stopped." ;;
        esac
        if [ "$key" = "$line" ] || [ -n "${!key}" ]; then
            fail "$f holds a key twice or a line without a value; refusing it. Nothing was stopped."
        fi
        printf -v "$key" '%s' "${line#*=}"
        n=$((n + 1))
    done <"$f"
    if [ "$n" != 5 ] ||
        ! valid_tag "$upgrade_tag" || ! valid_tag "$previous_tag" ||
        [ "$previous_release" != "$releases_real/$previous_tag" ] ||
        ! pre_upgrade_path "$backup_before" "$i" "$upgrade_tag" ||
        ! valid_int "$schema_version_before"; then
        fail "$f is not a rollback record this script wrote; refusing it. Nothing was stopped."
    fi
}

prepare_state_dir() {
    local mode
    if [ ! -e "$state" ] && [ ! -L "$state" ]; then mkdir -m 0700 -- "$state"; fi
    [[ -d $state && ! -L $state && $(stat -c %u -- "$state") = "$uid" ]] ||
        fail "$state must be a directory owned by the deploying user"
    mode=$(stat -c %a -- "$state")
    (( (8#$mode & 8#022) == 0 )) || fail "$state must not be writable by other users"
}

# The journal is separate from the rollback records and only written by the
# deploying user (root on the droplet). An untrusted file must not redirect
# an append or claim to represent a deployment.
open_journal() {
    command -v dd >/dev/null || { report_failure "dd is required to append to $journal"; return 1; }
    if [ -e "$journal" ] || [ -L "$journal" ]; then
        [[ -f $journal && ! -L $journal && $(stat -c '%u:%a:%h' -- "$journal") = "$uid:600:1" ]] ||
            { report_failure "$journal must be a regular file owned by the deploying user, mode 0600"; return 1; }
    fi
    (umask 077; : >>"$journal") || { report_failure "could not open $journal for appending"; return 1; }
}

# All values are validated or fixed. Unknown measurements are JSON null;
# the health version is recorded only if it is safe to put in a JSON string.
append_deploy() {
    local i=$1 result=$2 line timestamp backup=null backup_hash=null health=null version=null verifier=null
    timestamp=$(date -u +%Y-%m-%dT%H:%M:%SZ) || return 1
    if [ -n "${backups[$i]:-}" ]; then printf -v backup '"%s"' "${backups[$i]##*/}"; fi
    if [ -n "${backup_hashes[$i]:-}" ]; then printf -v backup_hash '"%s"' "${backup_hashes[$i]}"; fi
    if [ -n "${health_versions[$i]:-}" ]; then printf -v version '"%s"' "${health_versions[$i]}"; fi
    if [ -n "${health_status[$i]:-}" ]; then
        printf -v health '{"status":"%s","version":%s}' "${health_status[$i]}" "$version"
    fi
    if [ -n "$verified_by" ]; then printf -v verifier '"%s"' "$verified_by"; fi
    printf -v line '{"environment":"%s","instance":"%s","from_tag":"%s","to_tag":"%s","executable_sha256":"%s","schema_before":%s,"schema_after":%s,"backup_filename":%s,"backup_sha256":%s,"healthz":%s,"operator":"%s","timestamp":"%s","result":"%s","verified_by":%s}\n' \
        "$environment" "$i" "${from_tags[$i]}" "${to_tags[$i]}" "${executable_shas[$i]}" "${schema_before[$i]:-null}" \
        "${schema_after[$i]:-null}" "$backup" "$backup_hash" "$health" "$operator" "$timestamp" "$result" "$verifier"
    # Read the whole line as one block and write it once to the O_APPEND fd.
    printf '%s' "$line" | dd iflag=fullblock bs="${#line}" status=none >>"$journal"
}

finish_deploy() {
    if [ -n "${pending[$1]:-}" ] && ! append_deploy "$1" "$2"; then
        warn "could not record $2 for $1 in $journal"
        journal_append_failed=1
    fi
    unset "pending[$1]"
}

# shellcheck disable=SC2317,SC2329 # invoked by the EXIT trap
cleanup() {
    local status=$? i
    for i in "${!unstopped_staged_records[@]}"; do
        if ! rm -f -- "$state/$i.new" || ! rm -f -- "$instance_root/$i/rollback-pending"; then
            warn "could not remove the staged rollback record or pending marker for $i"
        fi
    done
    if [ "$status" -ne 0 ]; then
        for i in "${instances[@]}"; do
            if [ -n "${pending[$i]:-}" ]; then
                append_deploy "$i" failed || report_failure "could not record failure for $i in $journal"
            fi
        done
    fi
    if [ -n "$work" ]; then rm -rf -- "$work"; fi
    if [ -n "$staged_release" ]; then rm -rf -- "$staged_release"; fi
    return "$status"
}

check_health() {
    local i=$1 got
    health_status[$i]=unavailable
    if got=$(healthz_version "$i"); then
        health_status[$i]=unexpected_version
        if valid_tag "$got" && [ "${#got}" -le 255 ]; then health_versions[$i]=$got; fi
        if [ "$got" = "${to_tags[$i]}" ]; then health_status[$i]=ok; fi
    fi
    [ "${health_status[$i]}" = ok ]
}

rollback=0
migrate=0
new_instance=""
verified_by=""
operator=${SUDO_USER:-$(id -un)}
case "$1" in
--rollback)
    [ $# -ge 2 ] || usage
    rollback=1
    shift
    ;;
--migrate-pointers)
    [ $# -eq 1 ] || usage
    migrate=1
    shift
    ;;
--check-pointers)
    [ $# -eq 2 ] || usage
    validate_name "$2"
    if [[ $2 = staging && $instance_class != staging ]]; then usage; fi
    new_instance=$2
    shift 2
    ;;
--verified-sha256)
    [ $# -ge 3 ] || usage
    valid_sha256 "$2" || fail "--verified-sha256 must be 64 hexadecimal characters"
    expected_sha=${2,,}
    shift 2
    verified_by="operator-supplied"
    while [[ ${1:-} = --verified-by || ${1:-} = --operator ]]; do
        [ $# -ge 3 ] || usage
        case "$1" in
            --verified-by)
                case "$2" in
                    workstation | operator-supplied) verified_by=$2 ;;
                    *) fail "--verified-by must be workstation or operator-supplied" ;;
                esac
                ;;
            --operator) operator=$2 ;;
        esac
        shift 2
    done
    to_tag=$1
    shift
    valid_tag "$to_tag" || fail "bad tag $to_tag"
    ;;
*) usage ;;
esac
valid_deploy_operator "$operator" || fail "invalid deploying operator login"
uid=$(id -u)
marker=$etc/environment
if ! [[ -f $marker && ! -L $marker && $(stat -c '%u:%a' -- "$marker") = 0:644 ]] ||
    ! environment=$(cat -- "$marker"); then
    fail "could not verify $marker; see set-environment.sh in docs/deploy.md"
fi
case "$environment" in staging | production) ;; *) fail "invalid deployment environment in $marker" ;; esac

# Serialize pointer migration, upgrades, rollbacks, and instance add/remove.
# The lock itself writes no droplet state.
[[ -d $etc && ! -L $etc ]] || fail "$etc is not a directory"
# The read-only check can run while add-instance holds the lock.
if [ -z "$new_instance" ]; then
    command -v flock >/dev/null || fail "flock is required"
    exec 9<"$etc"
    flock -n 9 || fail "another deployment or instance change is running"
fi
[[ -d $opt/releases && ! -L $opt/releases ]] || fail "$opt/releases is not a real directory"
releases_real=$(readlink -f -- "$opt/releases")
if [[ -L $instance_root || ( -e $instance_root && ! -d $instance_root ) ]]; then fail "$instance_root is not a real directory"; fi
if [ "$migrate" = 1 ]; then
    [ "$instance_class" = production ] || fail "pointer migration is a production host operation"
    host_instances=()
    list_instances host_instances
    for i in "${host_instances[@]}"; do require_instance_class "$etc/$i.env" production || exit 1; done
    migrate_pointers
    exit 0
fi
if [[ $rollback = 0 && -z $new_instance && $# -eq 0 ]]; then
    listing=$(CONCH_ETC=$etc "$here/list-instances.sh" --instance-class "$instance_class" --names) ||
        fail "could not list $instance_class instances"
    [ -n "$listing" ] || fail "no $instance_class instances"
    mapfile -t selected_instances <<<"$listing"
    set -- "${selected_instances[@]}"
fi
instances=("$@")
if [ -z "$new_instance" ]; then
    for tool in curl sha256sum sqlite3 setsid; do command -v "$tool" >/dev/null || fail "$tool is required"; done
    validate_names "$@"
    for i in "$@"; do
        require_instance_class "$etc/$i.env" "$instance_class" || exit 1
        if [[ $i = staging && $instance_class != staging ]]; then fail "staging is reserved for the staging instance class"; fi
    done
fi
if [[ -e $opt/current || -L $opt/current ]]; then
    [ "$instance_class" = production ] || fail "finish the production pointer migration before operating on staging"
    pointer_release "$opt/current" >/dev/null
fi
declare -A from_tags=() to_tags=() executable_shas=() previous=() pending=() backups=() backup_hashes=()
declare -A schema_before=() schema_after=() health_status=() health_versions=() recorded_schema=()
# Require a completed cutover within the selected class, even when the
# legacy link has already been removed. Only selected instances can change.
host_instances=()
list_instances host_instances
for i in "${host_instances[@]}"; do
    previous[$i]=$(current_release "$i") || exit 1
done
for i in "${host_instances[@]}"; do require_instance_unit "$i"; done
if [ -n "$new_instance" ]; then
    require_instance_unit "$new_instance"
    exit 0
fi
archive_root=$backup_dir
class_args=()
if [ "$instance_class" = staging ]; then
    backup_dir+=/.staging
    [ ! -L "$backup_dir" ] || fail "staging backup directory is a symlink"
    class_args=(--instance-class staging)
    # Evidence describes the instance being changed. It may share the
    # production droplet and its deployment journal.
    environment=staging
    staging_preflight "$here" 9<&- || fail "staging resource preflight failed"
    for i in "$@"; do
        staging_caps_active "$i" 9<&- || fail "$i does not have the required staging systemd resource caps"
    done
fi
declare -A unstopped_staged_records=()
work="" staged_release="" journal_append_failed=0
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

if [ "$rollback" = 1 ]; then
    for i in "$@"; do
        pending_record=$instance_root/$i/rollback-pending
        [[ ! -e $pending_record && ! -L $pending_record ]] ||
            fail "$i has an unfinished upgrade record; rerun the upgrade to finish it. Nothing was stopped."
        read_state "$i"
        installed=${previous[$i]}
        if [[ $installed != "$releases_real/$upgrade_tag" && $installed != "$previous_release" ]]; then
            fail "$i's installed release does not match its rollback record. Nothing was stopped."
        fi
        [[ -d $previous_release && ! -L $previous_release && -x $previous_release/conchd && ! -L $previous_release/conchd ]] ||
            fail "the previous release $previous_release is gone or invalid"
        digest=$(sha256sum <"$previous_release/conchd") || fail "could not hash $previous_release/conchd"
        from_tags[$i]=$upgrade_tag
        to_tags[$i]=$previous_tag
        executable_shas[$i]=${digest%% *}
        backups[$i]=$backup_before
        previous[$i]=$previous_release
        recorded_schema[$i]=$schema_version_before
    done
    prepare_state_dir
    if open_journal; then
        for i in "$@"; do pending[$i]=1; done
    else
        warn "deployment journal unavailable at $journal; continuing rollback without recording it"
    fi

    # Before anything is stopped: which instances need their pre-upgrade
    # backup, and is each of those there and intact? conchd migrates only at
    # start, so the version read from the running instance is the one the
    # old binary would meet.
    declare -A restore
    for i in "$@"; do
        backup_before=${backups[$i]}
        schema_version_before=${recorded_schema[$i]}
        now=$(user_version "$i")
        schema_before[$i]=$now
        if digest=$(backup_sha256 "$backup_before"); then
            valid_sha256 "$digest" || fail "the pre-upgrade backup of $i ($backup_before) returned an invalid SHA-256. Nothing was stopped."
            backup_hashes[$i]=$digest
        else
            digest=""
        fi
        if [ "$now" != "$schema_version_before" ]; then
            [ -n "$digest" ] ||
                fail "$i needs its pre-upgrade backup ($backup_before), which is missing, is a symlink, or does not match its .sha256. Nothing was stopped. Find that archive (off-site copies are nightly ones, not this one) or restore a nightly backup by hand (docs/deploy.md, \"Restoring for real\")."
            restore[$i]="$schema_version_before -> $now"
        fi
    done

    # A restored backup is served only after the previous release's conchd
    # restore has made it safe (issue #716). A release from before that
    # command cannot do it, and its serve does not know restore-pending
    # either: started on restored data, by a reboot or by hand, it would
    # serve every sign-in the backup holds. So if any instance needs a
    # restore, or holds one an earlier run left unfinished, the previous
    # release must name the command in its usage, or nothing is stopped.
    for i in "$@"; do
        if [ -n "${restore[$i]:-}" ] || [ -e "$data_root/$i/restore-pending" ]; then
            previous_release=${previous[$i]}
            previous_tag=${to_tags[$i]}
            usage_text=$(as_instance "$i" "$previous_release/conchd" help 2>&1 </dev/null || true)
            case "$usage_text" in
                *"conchd restore --data"*) ;;
                *) fail "$i must be restored from its pre-upgrade backup, but $previous_tag has no conchd restore to make that backup safe to serve. Nothing was stopped. Restore by hand instead (docs/deploy.md, \"Upgrading and rolling back\")." ;;
            esac
        fi
    done

    for i in "$@"; do
        previous_release=${previous[$i]}
        previous_tag=${to_tags[$i]}
        backup_before=${backups[$i]}
        "$systemctl" stop "conchd@$i" 9<&-
        repoint "$i" "$previous_release"
        if [ -n "${restore[$i]:-}" ]; then
            echo "conch-upgrade: $i: schema version went ${restore[$i]}; restoring the pre-upgrade backup $backup_before"
            kept=$data_root/$i.rolled-back-$(date -u +%Y%m%dT%H%M%SZ)
            mv "${data_root:?}/$i" "$kept"
            echo "conch-upgrade: $i: the replaced data directory is kept at $kept"
            if [ "$(id -u)" = 0 ]; then
                install -d -m 0700 -o "conch-$i" -g "conch-$i" "$data_root/$i"
            else
                mkdir -m 0700 "$data_root/$i"
            fi
            # Before anything is unpacked: until conchd restore removes it,
            # no conchd serves this directory.
            as_instance "$i" touch "$data_root/$i/restore-pending" ||
                fail "$i: could not mark $data_root/$i as being restored; $i is not started"
            # Read by conch-backup and unpacked by the service user from that
            # stream: root never opens the archive, every file is the service
            # user's, and no owner or mode in the archive is taken from it.
            read_archive "$backup_before" |
                as_instance "$i" tar --no-same-owner --no-same-permissions -xzf - -C "$data_root/$i" ||
                fail "$i: restoring $backup_before failed; the replaced data is kept (see above)"
        else
            echo "conch-upgrade: $i: schema version unchanged (${schema_before[$i]}); data kept"
        fi
        # A restore above, or one an earlier run of this rollback left
        # unfinished.
        if [ -e "$data_root/$i/restore-pending" ]; then
            as_instance "$i" "$previous_release/conchd" restore --data "$data_root/$i" ||
                fail "$i: conchd restore failed on the restored backup, so $i is not started and will not serve until it succeeds. If $previous_tag predates conchd restore (\"unknown command\"), see docs/deploy.md, \"Upgrading and rolling back\". Then run this rollback again."
        fi
        "$systemctl" start "conchd@$i" 9<&-
        check_health "$i" || fail "$i did not report $previous_tag as healthy after the rollback (reported ${health_versions[$i]:-no version})"
        schema_after[$i]=$(user_version "$i")
        finish_deploy "$i" rolled_back
        echo "conch-upgrade: $i is back on $previous_tag"
        rm -f "${state:?}/${i:?}"
    done
    exit "$journal_append_failed"
fi

tag=$to_tag

case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) fail "no release for $(uname -m)" ;;
esac
asset=conchd_${tag}_linux_$arch

work=$(mktemp -d)
curl -fsSL -o "$work/$asset" "$release_url/$tag/$asset" || fail "could not download $asset"
curl -fsSL -o "$work/checksums.txt" "$release_url/$tag/checksums.txt" || fail "could not download checksums.txt"
# checksums.txt lists "<sha256>  ./<asset>".
want=$(awk -v a="./$asset" -v b="$asset" '$2 == a || $2 == b { print $1 }' "$work/checksums.txt")
[ -n "$want" ] || fail "$asset is not in checksums.txt"
have=$(sha256sum <"$work/$asset")
have=${have%% *}
[ "$want" = "$have" ] || fail "$asset does not match checksums.txt"
[ "$expected_sha" = "$have" ] || fail "$asset does not match the supplied SHA-256"
echo "conch-upgrade: $asset matches checksums.txt and the supplied SHA-256"
release_dir=$releases_real/$tag
selected=()
for i in "$@"; do
    if [ "${previous[$i]}" = "$release_dir" ]; then
        if installed=$(healthz_version "$i") && [ "$installed" = "$tag" ]; then
            echo "conch-upgrade: $i already runs $tag"
            continue
        fi
        fail "$i already points to $tag but is unhealthy; check conchd@$i or roll it back first"
    fi
    selected+=("$i")
    from_tags[$i]=${previous[$i]##*/}
    to_tags[$i]=$tag
    executable_shas[$i]=$have
done
set -- "${selected[@]}"
prepare_state_dir
open_journal || exit 1
for i in "$@"; do
    pending[$i]=1
done
if [[ -e $release_dir || -L $release_dir ]]; then
    # An earlier deploy may already have installed this tag for another
    # instance. Reuse it only if it is the same binary.
    [[ -d $release_dir && ! -L $release_dir && -f $release_dir/conchd && ! -L $release_dir/conchd && -x $release_dir/conchd ]] ||
        fail "$release_dir exists and is not an installed release"
    [ "$(sha256sum "$release_dir/conchd" 2>/dev/null | cut -d' ' -f1)" = "$want" ] ||
        fail "$release_dir exists and is not this release; remove it if you are sure"
else
    staged_release=$(mktemp -d "$releases_real/.install.XXXXXX")
    install -m 0755 "$work/$asset" "$staged_release/conchd"
    printf '%s\n' "$instance_class" >"$staged_release/.installer-class"
    chmod 0644 "$staged_release/.installer-class"
    chmod 0755 "$staged_release"
    mv -T -- "$staged_release" "$release_dir"
    staged_release=""
fi
if [ "$#" -eq 0 ]; then
    remove_legacy_pointer
    exit 0
fi

# The pre-upgrade backups, every one made and checked before any instance is
# stopped. The path is the one the backup script says it wrote, so an older
# archive can never stand in for a failed backup. That output comes from the
# conch-backup user, so the path is accepted only if it is exactly the name a
# pre-upgrade backup of this instance for this tag has, in the backup
# directory; anything else, whatever it holds, stops the upgrade.
for i in "$@"; do
    out=$(CONCH_DATA_ROOT=$data_root CONCH_BACKUP_DIR=$archive_root "$backup_script" "${class_args[@]}" "$i" --pre-upgrade "$tag" 9<&-) ||
        fail "the pre-upgrade backup of $i failed. Nothing was stopped; $tag is unpacked in $release_dir but not in use. Fix the backup (run conch-backup.sh $i --local-only as root to see why), then run this upgrade again."
    printf '%s\n' "$out" | clean
    b=$(printf '%s\n' "$out" | sed -n 's/^conch-backup: wrote \(.*\) ([0-9]* bytes)$/\1/p' | tail -n 1)
    pre_upgrade_path "$b" "$i" "$tag" ||
        fail "the pre-upgrade backup of $i named ${b:-no archive}, which is not $backup_dir/$i/pre-upgrade-$tag-$i-<time>.tar.gz. Nothing was stopped; $tag is unpacked in $release_dir but not in use. Check $backup_dir/$i and the backup (run conch-backup.sh $i --local-only as root), then run this upgrade again."
    backups[$i]=$b
    digest=$(backup_sha256 "$b") ||
        fail "the pre-upgrade backup of $i ($b) is missing, is a symlink, or does not match its .sha256. Nothing was stopped; $tag is unpacked in $release_dir but not in use. Check $backup_dir/$i and the backup (run conch-backup.sh $i --local-only as root), then run this upgrade again."
    valid_sha256 "$digest" ||
        fail "the pre-upgrade backup of $i ($b) returned an invalid SHA-256. Nothing was stopped; check the backup, then run this upgrade again."
    backup_hashes[$i]=$digest
done
echo "conch-upgrade: every pre-upgrade backup is there and matches its .sha256"

# Stage and validate every rollback record before stopping anything. Record
# the intent beside the pointer so a failed write in the state directory
# cannot make a later rollback consume an older record for the same release.
# Records are written with %q (the values need no quoting) and never sourced.
for i in "$@"; do schema_before[$i]=$(user_version "$i"); done
for i in "$@"; do
    pending_record=$instance_root/$i/rollback-pending
    # An earlier interrupted stop may still need its pending marker.
    marker_existed=0
    if [[ -e $pending_record || -L $pending_record ]]; then marker_existed=1; fi
    ln -sfnT -- "$release_dir" "$pending_record" ||
        fail "could not mark $i's rollback record as pending. Nothing was stopped."
    if ! rm -f -- "$state/$i.new" || ! (
        set -C
        printf '%s=%q\n' upgrade_tag "$tag" previous_release "${previous[$i]}" \
            previous_tag "${from_tags[$i]}" backup_before "${backups[$i]}" \
            schema_version_before "${schema_before[$i]}" >"$state/$i.new"
    ); then
        fail "could not write $state/$i.new. Nothing was stopped."
    fi
    if [ "$marker_existed" = 0 ]; then unstopped_staged_records[$i]=1; fi
    read_state "$i" "$state/$i.new"
done
for i in "$@"; do
    # Once requested, a stop may take effect even if systemctl is interrupted.
    unset "unstopped_staged_records[$i]"
    "$systemctl" stop "conchd@$i" 9<&-
    mv -T -- "$state/$i.new" "$state/$i"
    rm -- "$instance_root/$i/rollback-pending"
    repoint "$i" "$release_dir"
    "$systemctl" start "conchd@$i" 9<&-
    check_health "$i" || fail "$i did not report $tag as healthy (reported ${health_versions[$i]:-no version}); roll back with: $0 --rollback $i"
    schema_after[$i]=$(user_version "$i")
    finish_deploy "$i" ok
    echo "conch-upgrade: $i runs $tag (schema version ${schema_after[$i]})"
done
remove_legacy_pointer
echo "conch-upgrade: done. To go back: $0 --rollback $*"
exit "$journal_append_failed"
