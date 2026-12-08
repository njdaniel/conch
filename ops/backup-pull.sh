#!/usr/bin/env bash
# backup-pull.sh — pull the droplet's nightly backups to this workstation
# (issue #2366; docs/deploy.md §8, "Off-site option B: pull to a workstation").
#
#   backup-pull.sh --env staging|production --key FILE [--instances a,b] [--keep-days N] [--dest DIR] [--dry-run]
#                  [--host [user@]host | /local/dir]
#                  [--remote-dir DIR] [--max-age-hours N]
#                  [--encrypt-to <age-recipient>]
#
# Pull, not push: the droplet holds no credential for this machine, so whoever
# takes the droplet cannot reach or delete the copies made here. This script
# is read-only toward the droplet, always: it only lists and copies from it
# with rsync, never with --delete or --remove-source-files, and the key it
# uses is meant to be restricted there to `rrsync -ro /var/backups/conch`, so
# it could not write or run anything even if it asked.
#
# What it pulls: from /var/backups/conch/<instance>/, the nightly archives
# conch-<instance>-<UTC time>.tar.gz that have their .sha256 beside them and
# whose two files are both more than a minute old. conch-backup.sh writes an
# archive as .part, renames it, then writes the .sha256, so anything else is
# a backup still being written, and is left for the next run. Pre-upgrade
# archives stay on the droplet, as they always have. Each pair is copied into
# a staging directory, the archive's SHA-256 is checked against its .sha256,
# and only a pair that matches is moved into DIR/<instance>/; one that does
# not is deleted here, said, and makes the run fail. An archive already kept
# is not pulled again.
#
# --encrypt-to <age1...> re-encrypts each verified archive with age for that
# recipient (DIR/<instance>/<name>.tar.gz.age; the .sha256 is still the
# plaintext's). It needs age installed and is refused without it. Plaintext is
# staged in a private directory under XDG_RUNTIME_DIR when that has room for
# the listed archive size plus a margin, otherwise in DIR/.incoming with one
# warning per run. Both staging roots are removed on exit.
#
# Retention: archives older than --keep-days (default 14), by the UTC time in
# their name, are removed here, and are not pulled. The newest archive of an
# instance is always kept, however old, so a droplet that stopped making
# backups never leaves this machine with none.
#
# Freshness: DIR/freshness gets one line per instance (the instance, ok or
# stale, its newest archive, and that archive's age in hours). An instance
# whose newest archive is more than --max-age-hours old (default 36: the
# droplet runs at 03:15 UTC, this at about 04:30 local, so a night may fall
# between them), or that has none, is stale.
#
# The instances: freshness is checked for the union of every directory the
# droplet has under /var/backups/conch (except removed/), every instance
# already in DIR and every one named with --instances, so an instance that
# vanishes from the droplet is reported stale, not dropped. --instances limits
# only what is pulled. No instance at all is a failure (exit 1), never an
# empty success. An instance removed on purpose stays stale until its
# directory in DIR is moved aside.
#
# Names more than a day in the future are refused: not pulled (the run fails)
# and, if one is here, neither counted as the newest nor removed by age.
#
# --dry-run lists what would be pulled and removed and the freshness that
# would follow; it writes nothing here.
#
# Exit: 0 all pulled and fresh; 1 a copy or a hash check failed, the droplet
# or an instance could not be listed, an instance vanished from it, an
# archive is named in the future, or there is no instance; 2 a usage or
# settings error; 3 every copy that was tried is kept, but an instance's
# newest archive is too old. 1 wins over 3.
#
# The selected workstation settings and SSH host pins are the same as
# conch-server's. A remote --host must name the configured host. The pull
# needs its own --key, checked against the configured deployment keys.
# Same-host staging shares the production SSH host and keeps its backups local.
# Separate-droplet settings still require distinct SSH hosts.
# Paths on the droplet are relative to rrsync's directory; an alternate
# read-only login can set --remote-dir /var/backups/conch. A --host that
# starts with / is a local backup source, marked with .conch-environment.
# The destination is also marked, and belongs to one environment.
#
# For tests, SSH moves the ssh command (default ssh).
set -euo pipefail
# Character classes such as [0-9] mean ASCII only in the C locale.
export LC_ALL=C

clean() { LC_ALL=C tr -cd '\011\012\040-\176'; }
say() { printf 'backup-pull: %s\n' "$*" | clean; }
warn() { printf 'backup-pull: %s\n' "$*" | clean >&2; }
die() { printf 'backup-pull: %s\n' "$1" | clean >&2; exit "${2:-1}"; }
usage() {
    cat >&2 <<EOF
usage: backup-pull.sh --env staging|production --key FILE [--instances a,b] [--keep-days N] [--dest DIR] [--dry-run]
                      [--host [user@]host | /local/dir] [--remote-dir DIR]
                      [--max-age-hours N] [--encrypt-to <age-recipient>]
EOF
    exit 2
}

environment="" instances_arg="" keep_days=14 dest="" dry_run=0 host="" key="" remote_dir="" max_age_hours=36 encrypt_to=""
while [ $# -gt 0 ]; do
    case "$1" in
        --dry-run) dry_run=1; shift; continue ;;
        --env | --instances | --keep-days | --dest | --host | --key | --remote-dir | --max-age-hours | --encrypt-to)
            [ $# -ge 2 ] || usage ;;
        *) usage ;;
    esac
    case "$1" in
        --env)
            [ -z "$environment" ] || usage
            case "$2" in staging | production) environment=$2 ;; *) usage ;; esac ;;
        --instances) instances_arg=$2 ;;
        --keep-days) keep_days=$2 ;;
        --dest) dest=$2 ;;
        --host) host=$2 ;;
        --key) [[ -z $key && -n $2 ]] || usage; key=$2 ;;
        --remote-dir) remote_dir=$2 ;;
        --max-age-hours) max_age_hours=$2 ;;
        --encrypt-to) encrypt_to=$2 ;;
    esac
    shift 2
done

[[ -n $environment && -n $key ]] || usage

if ! [[ $keep_days =~ ^[1-9][0-9]{0,4}$ ]]; then die "--keep-days must be a whole number of days, at least 1" 2; fi
if ! [[ $max_age_hours =~ ^[1-9][0-9]{0,5}$ ]]; then die "--max-age-hours must be a whole number of hours, at least 1" 2; fi
valid_instance() {
    [[ $1 =~ ^[a-z0-9][a-z0-9-]{0,62}$ && $1 != removed ]] &&
        [[ $environment != production || $1 != staging ]]
}
instances=()
if [ -n "$instances_arg" ]; then
    IFS=, read -r -a instances <<<"$instances_arg"
    for i in "${instances[@]}"; do valid_instance "$i" || die "--instances: '$i' is not an instance name" 2; done
fi
if [ -n "$encrypt_to" ]; then
    [[ $encrypt_to =~ ^age1[0-9a-z]{20,100}$ ]] || die "--encrypt-to takes an age recipient (age1...)" 2
    command -v age >/dev/null || die "--encrypt-to needs age, which is not installed (apt install age)" 2
fi
if [ -n "$remote_dir" ] && ! [[ $remote_dir =~ ^[A-Za-z0-9._/-]+$ ]]; then
    die "--remote-dir: letters, digits, '.', '_', '-' and '/' only" 2
fi

# --- the droplet ---------------------------------------------------------------

here=$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")" && pwd)
# Use the helper beside an installed backup-pull, or in the checkout.
settings_helper=$here/conch-workstation-env.bash
[ -f "$settings_helper" ] || settings_helper=$here/deploy/workstation-env.bash
# shellcheck source=ops/deploy/workstation-env.bash
source "$settings_helper"

declare -A cfg=() peer_cfg=()
check_config_dir
read_server_env "$environment" cfg
[ "${cfg[CONCH_SERVER_TOPOLOGY]:-}" != same-host ] ||
    die "same-host staging keeps its backups on the droplet" 2
fingerprint=$(key_fingerprint "$key") || die "invalid --key" 2
[ "$fingerprint" != "${cfg[key_fingerprint]}" ] ||
    die "--key is the $environment deploy key; use the dedicated read-only pull key" 2

peer=staging
[ "$environment" = production ] || peer=production
configured_host=${cfg[CONCH_SERVER_HOST]}
if [ -e "$config_dir/server-$peer.env" ] || [ -L "$config_dir/server-$peer.env" ]; then
    read_server_env "$peer" peer_cfg
    if [ "${peer_cfg[CONCH_SERVER_TOPOLOGY]:-}" = same-host ]; then
        check_same_host_pair "${peer_cfg[CONCH_SERVER_HOST]}" "${peer_cfg[CONCH_SERVER_DOMAIN]}" "$configured_host" "${cfg[CONCH_SERVER_DOMAIN]}"
    else
        [ "$(host_address "$configured_host")" != "$(host_address "${peer_cfg[CONCH_SERVER_HOST]}")" ] ||
            die "$environment and $peer have the same SSH host" 2
    fi
    [ "$fingerprint" != "${peer_cfg[key_fingerprint]}" ] ||
        die "--key is the $peer deploy key; use the dedicated read-only pull key" 2
fi

matching_marker() {
    [ -f "$1" ] && [ ! -L "$1" ] && cmp -s -- "$1" <(printf '%s\n' "$environment")
}

local_src=0
case "$host" in
    /*)
        local_src=1
        if [ ! -d "$host" ] || ! matching_marker "$host/.conch-environment"; then
            die "--host $host must be a local backup source marked $environment (docs/deploy.md, Off-site option B)" 2
        fi ;;
    *)
        host=${host:-conch-pull@${configured_host##*@}}
        valid_host "$host" || die "--host must be [user@]host" 2
        [ "$(host_address "$host")" = "$(host_address "$configured_host")" ] ||
            die "--host must match the $environment host in $config_dir/server-$environment.env" 2
        set_ssh_options "$environment" "$host" ;;
esac
ssh_cmd=${SSH:-ssh}
[[ $ssh_cmd =~ ^[A-Za-z0-9._/-]+$ ]] || die "SSH must be a plain command or path" 2

# rsync_from <args>...: rsync with this droplet's ssh. Its only direction is
# from the droplet to here.
rsync_from() {
    if [ "$local_src" = 1 ]; then
        rsync "$@"
    else
        local e="$ssh_cmd ${ssh_options[*]} -o BatchMode=yes -o ClearAllForwardings=yes -i $key"
        rsync -e "$e" "$@"
    fi
}
# src <path>: <path> on the droplet, as rsync names it.
src() {
    if [ "$local_src" = 1 ]; then
        printf '%s/%s\n' "$host" "$1"
    else
        printf '%s:%s\n' "$host" "${remote_dir:+$remote_dir/}$1"
    fi
}
# listing <path>: "<type> <mtime-epoch> <bytes> <name>" for each entry of the
# droplet's directory <path>, from rsync --list-only (its times are this
# machine's local time). Names that are not plain are dropped.
listing() {
    local out perms size day time name
    out=$(rsync_from --list-only "$(src "$1")") || return 1
    while read -r perms size day time name; do
        if [ -z "$name" ] || [ "$name" = . ]; then continue; fi
        [[ $name =~ ^[A-Za-z0-9._-]+$ ]] || continue
        [[ $size =~ ^[0-9][0-9,]*$ ]] || continue
        printf '%s %s %s %s\n' "${perms:0:1}" "$(date -d "${day//\//-} $time" +%s)" "${size//,/}" "$name"
    done <<<"$out"
}

# --- times ---------------------------------------------------------------------

now=$(date +%s)
# stamp_epoch <name>: the UTC time in conch-<instance>-YYYYMMDDTHHMMSSZ...
stamp_epoch() {
    local s
    [[ $1 =~ -([0-9]{8}T[0-9]{6}Z)\.tar\.gz ]] || return 1
    s=${BASH_REMATCH[1]}
    date -u -d "${s:0:4}-${s:4:2}-${s:6:2} ${s:9:2}:${s:11:2}:${s:13:2}" +%s
}
# future <epoch>: more than a day ahead of this clock. Such a name is refused:
# a planted conch-<instance>-2099... must not pass for the newest archive.
future() { [ "$1" -gt $((now + 86400)) ]; }
keep_secs=$((keep_days * 86400))

# --- the destination -------------------------------------------------------------

if [ -z "$dest" ]; then
    dest=${XDG_DATA_HOME:-$HOME/.local/share}/conch/backups
    [ "$environment" = production ] || dest+=-staging
fi
dest=$(realpath -ms -- "$dest")
umask 077
[ ! -L "$dest" ] || die "$dest is a symlink; refusing it" 2
[ "$dry_run" = 1 ] || mkdir -p "$dest"
if [ -e "$dest" ]; then
    [[ -d $dest && $(stat -c %u "$dest") = "$(id -u)" ]] ||
        die "$dest must be your backup directory" 2
    # Lock the directory itself so a missing marker can be created without
    # adding files to a destination we have not accepted yet.
    [ "$dry_run" = 1 ] || {
        exec 9<"$dest"
        flock -n 9 || die "another backup-pull is running on $dest" 1
    }
    marker=$dest/.conch-environment
    if [ -e "$marker" ] || [ -L "$marker" ]; then
        matching_marker "$marker" ||
            die "$dest is not marked $environment; use a destination for that environment" 2
    else
        [ -z "$(find "$dest" -mindepth 1 -maxdepth 1 -print -quit)" ] ||
            die "$dest is unmarked and nonempty; see the migration step in docs/deploy.md, Off-site option B" 2
        [ "$dry_run" = 1 ] || (set -C; printf '%s\n' "$environment" >"$marker")
    fi
fi
if [ "$dry_run" = 0 ]; then
    chmod 0700 "$dest"
    stage=$dest/.incoming
    runtime_stage=""
    disk_stage_warned=0
    rm -rf "$stage"
    trap 'rm -rf "$stage"; [ -z "$runtime_stage" ] || rm -rf "$runtime_stage"' EXIT
    trap 'rm -rf "$stage"; [ -z "$runtime_stage" ] || rm -rf "$runtime_stage"; exit 130' INT TERM HUP
fi

# stage_for <instance> <name> <listed bytes>: choose this archive's staging
# directory, preferring RAM-backed runtime storage for an encrypted pull.
stage_for() {
    local inst=$1 bytes=$3 avail required runtime_fs
    pull_dir=$stage/$inst
    [ -n "$encrypt_to" ] || return 0
    if [ -n "${XDG_RUNTIME_DIR:-}" ]; then
        runtime_fs=$("${CONCH_BACKUP_PULL_STAT:-stat}" -f -c %T "$XDG_RUNTIME_DIR" 2>/dev/null) || runtime_fs=""
        if [ "$runtime_fs" = tmpfs ] || [ "$runtime_fs" = ramfs ]; then
            avail=$(df -Pk "$XDG_RUNTIME_DIR" 2>/dev/null | awk 'END { print $4 }') || avail=""
            if [[ $avail =~ ^[0-9]+$ ]] && [[ $bytes =~ ^[0-9]+$ ]]; then
                required=$(((bytes + bytes / 10 + 1048576 + 1023) / 1024))
                if [ "$avail" -ge "$required" ]; then
                    if [ -z "$runtime_stage" ]; then
                        runtime_stage=$(mktemp -d "$XDG_RUNTIME_DIR/conch-backup-pull.XXXXXXXX") || runtime_stage=""
                        if [ -n "$runtime_stage" ] && ! chmod 0700 "$runtime_stage"; then
                            rm -rf "$runtime_stage"
                            runtime_stage=""
                        fi
                    fi
                    if [ -n "$runtime_stage" ]; then
                        pull_dir=$runtime_stage/$inst
                        return 0
                    fi
                fi
            fi
        fi
    fi
    if [ "$disk_stage_warned" = 0 ]; then
        warn "WARNING: plaintext archives are staged on disk in $stage because XDG_RUNTIME_DIR is unset, is not RAM-backed, or has insufficient free space; each is removed after encryption, whether encryption succeeds or fails"
        disk_stage_warned=1
    fi
}

rc=0
# The instances whose freshness is checked: the union of those the droplet
# lists, those kept here already and those named with --instances, so one
# that vanishes from the droplet is still reported (stale), and an empty
# listing cannot pass for a good night. --instances limits what is pulled.
declare -A on_droplet=() checked=() pulled=()
listed=0
if remote=$(listing ./); then
    listed=1
    while read -r type _ _ name; do
        if [ "$type" = d ] && valid_instance "$name"; then on_droplet[$name]=1; fi
    done <<<"$remote"
else
    warn "could not list the droplet's backups ($(src ./)); reporting what is kept here"
    rc=1
fi
for d in "$dest"/*; do
    [ -d "$d" ] || continue
    i=${d##*/}
    if valid_instance "$i"; then
        [ ! -L "$d" ] || die "$d is a symlink; refusing it" 2
        checked[$i]=1
    fi
done
for i in "${!on_droplet[@]}"; do checked[$i]=1; done
if [ "${#instances[@]}" -gt 0 ]; then
    for i in "${instances[@]}"; do checked[$i]=1 pulled[$i]=1; done
else
    for i in "${!checked[@]}"; do pulled[$i]=1; done
fi
if [ "${#checked[@]}" -eq 0 ]; then
    warn "NO INSTANCES: the droplet lists none and none is kept here; nothing is backed up"
    [ "$dry_run" = 1 ] || printf '# backup-pull freshness, checked %s: no instances\n' "$(date -u -d "@$now" +%Y-%m-%dT%H:%M:%SZ)" >"$dest/freshness"
    exit 1
fi
mapfile -t instances < <(printf '%s\n' "${!checked[@]}" | sort)

# kept <instance> <name>: the archive is here, verified (its .sha256 is moved
# in last).
regular_archive_file() { [ -f "$1" ] && [ ! -L "$1" ]; }
kept() {
    regular_archive_file "$dest/$1/$2.sha256" &&
        { regular_archive_file "$dest/$1/$2" || regular_archive_file "$dest/$1/$2.age"; }
}

# pull_one <instance> <name> <listed bytes>: copy, check, keep. Returns 1 if not kept.
pull_one() {
    local inst=$1 name=$2 bytes=$3 dir line want got
    stage_for "$inst" "$name" "$bytes"
    dir=$pull_dir
    mkdir -p "$dir" "$dest/$inst"
    chmod 0700 "$dest/$inst"
    if ! rsync_from -t --chmod=F600 "$(src "$inst/$name")" "$(src "$inst/$name.sha256")" "$dir/"; then
        warn "$inst: copying $name failed; not kept"
        return 1
    fi
    if [ ! -f "$dir/$name" ] || [ ! -f "$dir/$name.sha256" ]; then
        warn "$inst: $name did not arrive; not kept"
        return 1
    fi
    line=$(head -c 512 "$dir/$name.sha256")
    want=${line%%  *}
    if ! [[ $want =~ ^[0-9a-f]{64}$ ]] || [ "$line" != "$want  $name" ]; then
        rm -f "$dir/$name" "$dir/$name.sha256"
        warn "$inst: $name.sha256 does not name $name with a SHA-256; not kept"
        return 1
    fi
    got=$(sha256sum <"$dir/$name")
    got=${got%% *}
    if [ "$got" != "$want" ]; then
        rm -f "$dir/$name" "$dir/$name.sha256"
        warn "$inst: HASH MISMATCH for $name (want $want, got $got); deleted here, not kept"
        return 1
    fi
    if [ -n "$encrypt_to" ]; then
        if ! age -r "$encrypt_to" -o "$dir/$name.age" "$dir/$name"; then
            rm -f "$dir/$name" "$dir/$name.age" "$dir/$name.sha256"
            warn "$inst: age could not encrypt $name; not kept"
            return 1
        fi
        rm -f "$dir/$name"
        mv "$dir/$name.age" "$dest/$inst/"
    else
        mv "$dir/$name" "$dest/$inst/"
    fi
    mv "$dir/$name.sha256" "$dest/$inst/"
    say "$inst: kept $name (SHA-256 checked$([ -z "$encrypt_to" ] || echo ", encrypted with age"))"
}

fresh=() t=$'\t'
for inst in "${instances[@]}"; do
    [ ! -L "$dest/$inst" ] || die "$dest/$inst is a symlink; refusing it" 2
    # newest: the newest archive kept here, or about to be.
    newest="" newest_at=0
    for f in "$dest/$inst/conch-$inst-"*.tar.gz.sha256; do
        [ -f "$f" ] || continue
        f=${f##*/} f=${f%.sha256}
        kept "$inst" "$f" || continue
        at=$(stamp_epoch "$f") || continue
        if future "$at"; then
            warn "$inst: $f is named more than a day in the future; not counted"
            continue
        fi
        [ "$at" -le "$newest_at" ] || { newest=$f newest_at=$at; }
    done

    gone=0
    if [ -z "${pulled[$inst]:-}" ]; then
        : # not asked for this run (--instances); its freshness is still checked
    elif [ "$listed" = 1 ] && [ -z "${on_droplet[$inst]:-}" ]; then
        gone=1
        warn "$inst: the droplet no longer lists it"
        rc=1
    elif list=$(listing "$inst/"); then
        # Finished pairs only: both files regular and more than a minute old.
        declare -A mtime=() sizes=()
        while read -r type at bytes name; do
            if [ "$type" = - ]; then mtime[$name]=$at sizes[$name]=$bytes; fi
        done <<<"$list"
        cands=()
        for name in "${!mtime[@]}"; do
            [[ $name =~ ^conch-$inst-[0-9]{8}T[0-9]{6}Z\.tar\.gz$ ]] || continue
            sum_at=${mtime[$name.sha256]:-}
            [ -n "$sum_at" ] || continue
            if [ $((now - mtime[$name])) -lt 60 ] || [ $((now - sum_at)) -lt 60 ]; then continue; fi
            if future "$(stamp_epoch "$name")"; then
                warn "$inst: $name is named more than a day in the future; not pulled"
                rc=1
                continue
            fi
            cands+=("$name")
        done
        unset mtime
        if [ "${#cands[@]}" -gt 0 ]; then mapfile -t cands < <(printf '%s\n' "${cands[@]}" | sort); fi
        last=""
        [ "${#cands[@]}" -eq 0 ] || last=${cands[-1]}
        for name in "${cands[@]}"; do
            kept "$inst" "$name" && continue
            at=$(stamp_epoch "$name")
            # Past the retention and not the newest: it would be removed again.
            [ $((now - at)) -le "$keep_secs" ] || [ "$name" = "$last" ] || continue
            if [ "$dry_run" = 1 ]; then
                say "$inst: would pull $name"
            elif ! pull_one "$inst" "$name" "${sizes[$name]}"; then
                rc=1
                continue
            fi
            [ "$at" -le "$newest_at" ] || { newest=$name newest_at=$at; }
        done
        unset sizes
    else
        warn "$inst: could not list $(src "$inst/")"
        rc=1
    fi

    # Retention here, by the time in the name; never the newest.
    for f in "$dest/$inst/conch-$inst-"*; do
        [ -f "$f" ] || continue
        base=${f##*/}
        [[ $base =~ ^conch-$inst-[0-9]{8}T[0-9]{6}Z\.tar\.gz(\.age|\.sha256)?$ ]] || continue
        arch=${base%.sha256} arch=${arch%.age}
        [ "$arch" != "$newest" ] || continue
        at=$(stamp_epoch "$arch")
        if future "$at"; then continue; fi
        [ $((now - at)) -gt "$keep_secs" ] || continue
        if [ "$dry_run" = 1 ]; then
            say "$inst: would remove $base (older than $keep_days days)"
        else
            rm -f "$f"
            say "$inst: removed $base (older than $keep_days days)"
        fi
    done

    if [ "$gone" = 1 ]; then
        fresh+=("$inst${t}stale$t${newest:--}$t$([ -z "$newest" ] && echo - || echo $(((now - newest_at) / 3600)))")
        warn "$inst: STALE: not on the droplet any more; move $dest/$inst aside once that is intended"
    elif [ -z "$newest" ]; then
        fresh+=("$inst${t}stale$t-$t-")
        warn "$inst: STALE: no archive is kept here"
    else
        age_h=$(((now - newest_at) / 3600))
        if [ $((now - newest_at)) -gt $((max_age_hours * 3600)) ]; then
            fresh+=("$inst${t}stale$t$newest$t$age_h")
            warn "$inst: STALE: the newest archive, $newest, is ${age_h}h old (more than ${max_age_hours}h)"
        else
            fresh+=("$inst${t}ok$t$newest$t$age_h")
            say "$inst: fresh: the newest archive, $newest, is ${age_h}h old"
        fi
    fi
done

stale=0
for l in "${fresh[@]}"; do
    case "$l" in *"${t}stale$t"*) stale=1 ;; esac
done
if [ "$dry_run" = 0 ]; then
    {
        printf '# backup-pull freshness, checked %s: instance, ok or stale, newest archive, its age in hours\n' "$(date -u -d "@$now" +%Y-%m-%dT%H:%M:%SZ)"
        [ "${#fresh[@]}" -eq 0 ] || printf '%s\n' "${fresh[@]}"
    } >"$dest/freshness.tmp"
    mv "$dest/freshness.tmp" "$dest/freshness"
fi
if [ "$rc" = 0 ] && [ "$stale" = 1 ]; then rc=3; fi
exit "$rc"
