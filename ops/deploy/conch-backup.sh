#!/usr/bin/env bash
# conch-backup.sh [--instance-class production|staging] <instance> [--local-only] [--pre-upgrade <tag>]
# — back up one conchd instance.
#
# Makes one dated archive of the instance's database and uploaded files, with
# a SHA-256 beside it, keeps it locally for CONCH_BACKUP_KEEP_DAYS days, and
# copies it off the host with rclone or s3cmd when one is configured. The
# archive also holds an empty restore-pending file, so data unpacked from it
# is not served until conchd restore has run on it (docs/deploy.md).
#
# It is safe while conchd runs: the database is copied with SQLite's online
# backup (`sqlite3 .backup`), which takes a consistent snapshot of a database
# in WAL mode. The files come second, on purpose: a file's bytes are on disk
# before the row that names it. A pending upload can expire or a room can be
# purged after the snapshot, deleting both the row and its bytes
# (removeBlobs in internal/server/files.go). Tar therefore records the names
# it archives, and the snapshot compares them with the copied database's file
# rows. If one is missing, the coordinating step takes a fresh snapshot, at
# most three tries; the new database no longer has a row deleted with its
# file. A file that is still missing is reported and left for the restore
# drill to refuse (#3808).
#
# Who does what. Run as root (as conch-backup@.service does), the work is
# split so that no user holds more than its step needs:
#   conch-<instance>  takes the snapshot. conchd keeps the database and the
#                     uploads private to its user (mode 0600), so only that
#                     user can read them, and only its sqlite3 can open the
#                     live WAL database without leaving a -wal or -shm file
#                     conchd cannot use.
#   conch-backup      writes the archive, keeps it, and copies it off-site. It
#                     alone holds the off-site settings and credentials
#                     (backup.env, rclone.conf) and never reads the live data.
#   root              reads only the mode from its instance env file, then
#                     hands the snapshot from one to the other, and reads
#                     no file either of them owns.
# Each step runs in its own session with no terminal and none of root's
# environment (only PATH, CONCH_DATA_ROOT, CONCH_BACKUP_DIR and
# CONCH_BACKUP_ENV are passed). What it prints to root's terminal, and all
# it writes to standard error, is stripped of control characters.
# Run as any other user, both steps run as that user (the tests do this).
#
# Without an off-site destination the archive is still made, but the script
# says that no off-site copy exists and exits 3, so a timer shows as failed.
# --local-only says that is intended and skips the off-site copy. Temporary
# instances use that path automatically (ADR-011 item 2.2).
# CONCH_BACKUP_OFFSITE=pulled says the off-site copies are pulled from here by
# a workstation (ops/backup-pull.sh, docs/deploy.md §8, option B): nothing is
# pushed, the script says so and exits 0 after finding the pull user's recent
# SSH login in sshd's journal, and the workstation checks that its copies are
# fresh. No recent login, or a journal that cannot be read, exits 3. Unset,
# nothing changes (exit 3 without a destination).
#
# --pre-upgrade <tag> is for conch-upgrade.sh: a local-only archive named
# pre-upgrade-<tag>-<instance>-<time>.tar.gz, which the nightly retention
# (by age, conch-<instance>-*) never matches. Pre-upgrade archives are kept by
# count instead: the newest CONCH_BACKUP_KEEP_PRE_UPGRADE (default 3) of each
# instance, so the one a rollback needs is never aged out.
#
# Settings, read by the conch-backup step from /etc/conch/backup.env (mode
# 0600, owned by root or by the user running the step; see docs/deploy.md),
# or from the environment (run as root, only CONCH_BACKUP_DIR reaches it):
#   CONCH_BACKUP_DIR        default /var/backups/conch
#   CONCH_BACKUP_KEEP_DAYS  default 14
#   CONCH_BACKUP_KEEP_PRE_UPGRADE  default 3
#   CONCH_BACKUP_PULL_USER  default conch-pull
#   CONCH_BACKUP_PULL_MAX_AGE_HOURS  default 48
#   CONCH_JOURNALCTL        default journalctl (a stand-in in tests)
#   CONCH_BACKUP_RCLONE_DEST  e.g. conch-crypt:conch   (rclone remote path)
#   CONCH_BACKUP_S3CMD_DEST   e.g. s3://my-bucket/conch (s3cmd)
#   CONCH_BACKUP_OFFSITE    unset, or "pulled" (see above); a push destination,
#                           when one is set too, is still pushed to
# rclone and s3cmd read their own credentials (RCLONE_CONFIG, ~/.s3cfg); keep
# those in files of mode 0600 too, never in this repository.
# CONCH_DATA_ROOT (default /var/lib/conch) comes from the environment only.
# CONCH_ETC (default /etc/conch) locates the instance env file for the root
# step only; neither it nor the file's contents are passed to either user.
set -euo pipefail
# Character classes such as [0-9] mean ASCII only in the C locale.
export LC_ALL=C

usage() { echo "usage: $0 [--instance-class production|staging] <instance> [--local-only] [--pre-upgrade <tag>]" >&2; exit 2; }
die() { echo "conch-backup: $1" >&2; exit "${2:-1}"; }

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=ops/deploy/instance-class.sh
source "$here/instance-class.sh"
instance_class=production
if [ "${1:-}" = --instance-class ]; then
    if ! [[ $# -ge 3 ]] || ! valid_instance_class "$2"; then usage; fi
    instance_class=$2
    shift 2
fi
instance=""
local_only=0
pre_upgrade=""
step=""
while [ $# -gt 0 ]; do
    case "$1" in
        --local-only) local_only=1 ;;
        --pre-upgrade) [ $# -ge 2 ] || usage; pre_upgrade=$2; shift ;;
        # Internal: one step, run by this script as the user it belongs to.
        --step=snapshot | --step=store) step=${1#--step=} ;;
        -*) usage ;;
        *) [ -z "$instance" ] || usage; instance=$1 ;;
    esac
    shift
done
[ -n "$instance" ] || usage
case "$instance" in
    *[!a-z0-9-]* | -*) die "instance must be lower-case letters, digits and '-'" 2 ;;
esac
if [[ $instance = staging && $instance_class != staging && -z $step ]]; then
    die "staging is reserved for the staging instance class" 2
fi
if [ -n "$pre_upgrade" ]; then
    case "$pre_upgrade" in *[!A-Za-z0-9._-]* | -*) die "bad tag $pre_upgrade" 2 ;; esac
    local_only=1
fi

# What the snapshot step exits with when a file the copied database names is not
# in the archive (EX_TEMPFAIL: worth another try). Nothing else here uses it.
file_missing=75

data=${CONCH_DATA_ROOT:-/var/lib/conch}/$instance
db=$data/conch.db

# snapshot: as the instance's user. A gzip'd tar of a consistent copy of the
# database and of files/, on stdout; everything said goes to stderr.
snapshot() {
    command -v sqlite3 >/dev/null || die "sqlite3 is required (apt install sqlite3)" 2
    [ -f "$db" ] || die "no database at $db" 2
    umask 077
    local stage check status
    stage=$(mktemp -d)
    # shellcheck disable=SC2064 # expand now: stage is local
    trap "rm -rf '$stage'" EXIT
    sqlite3 -cmd '.timeout 10000' "$db" ".backup '$stage/conch.db'" >&2
    check=$(sqlite3 "$stage/conch.db" 'PRAGMA integrity_check')
    [ "$check" = ok ] || die "the copied database failed its integrity check: $check"
    # An empty restore-pending goes into every archive (issue #716): unpacked
    # anywhere, the data is refused by conchd serve until conchd restore has
    # made it safe, whoever unpacks it and however. The live data directory
    # never holds it.
    : >"$stage/restore-pending"
    # Uploads are written to .upload-* first and renamed; a half-written one
    # is not part of any row. stdout is the archive, so -v writes the member
    # names to the index file instead.
    local tar_args=(-v --index-file="$stage/archived" --exclude='.upload-*' -C "$stage" conch.db restore-pending)
    if [ -d "$data/files" ]; then
        tar_args+=(-C "$data" files)
    fi
    # tar exits 1 when a file changed while it was read; that is a warning,
    # not a failed archive (the result is read back by the store step).
    status=0
    tar -czf - "${tar_args[@]}" || status=$?
    [ "$status" -le 1 ] || die "tar failed (status $status)"

    # The same rows as the restore drill's check (#3803), including a database
    # from before direct messages. A row deleted with its bytes after this
    # database copy names a member tar could not write. Only the small index
    # is kept beside the database copy; files/ is never copied a second time.
    # Both lists are sorted and compared at once: a server can have very many.
    local names dm have_files missing
    : >"$stage/named"
    have_files=$(sqlite3 "$stage/conch.db" "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'files'")
    if [ "$have_files" != 0 ]; then
        names='SELECT sha256 FROM files'
        dm=$(sqlite3 "$stage/conch.db" "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'dm_files'")
        if [ "$dm" != 0 ]; then
            names='SELECT sha256 FROM files UNION SELECT sha256 FROM dm_files'
        fi
        sqlite3 "$stage/conch.db" "$names" >"$stage/named"
    fi
    sed 's|^\(..\)|files/\1/\1|' "$stage/named" | sort -u >"$stage/wanted"
    sort -u "$stage/archived" >"$stage/have"
    comm -23 "$stage/wanted" "$stage/have" >"$stage/missing"
    missing=$(wc -l <"$stage/missing")
    if [ "$missing" -ne 0 ]; then
        if [ "$missing" -eq 1 ]; then
            echo "conch-backup: 1 file named by the database is missing from the archive" >&2
        else
            echo "conch-backup: $missing files named by the database are missing from the archive" >&2
        fi
        exit "$file_missing"
    fi
}

# store: as conch-backup. Reads the snapshot on stdin; writes, keeps and
# copies off-site.
store() {
    local env_file mode owner
    env_file=${CONCH_BACKUP_ENV:-/etc/conch/backup.env}
    if [[ $instance_class = production && -e $env_file ]]; then
        mode=$(stat -c %a "$env_file")
        owner=$(stat -c %u "$env_file")
        [ "$mode" = 600 ] || die "$env_file is mode $mode; it holds credentials, make it 0600" 2
        if [ "$owner" != 0 ] && [ "$owner" != "$(id -u)" ]; then
            die "$env_file is owned by uid $owner; it is sourced, so it must be owned by root or by $(id -un)" 2
        fi
        set -a
        # shellcheck disable=SC1090
        . "$env_file"
        set +a
    fi

    local backup_dir keep_days keep_pre pull_user pull_hours journalctl out_dir stamp archive
    backup_dir=${CONCH_BACKUP_DIR:-/var/backups/conch}
    keep_days=${CONCH_BACKUP_KEEP_DAYS:-14}
    keep_pre=${CONCH_BACKUP_KEEP_PRE_UPGRADE:-3}
    pull_user=${CONCH_BACKUP_PULL_USER:-conch-pull}
    pull_hours=${CONCH_BACKUP_PULL_MAX_AGE_HOURS:-48}
    journalctl=${CONCH_JOURNALCTL:-journalctl}
    case "$keep_days" in '' | *[!0-9]*) die "CONCH_BACKUP_KEEP_DAYS must be a number" 2 ;; esac
    case "$keep_pre" in '' | 0 | *[!0-9]*) die "CONCH_BACKUP_KEEP_PRE_UPGRADE must be a number above 0" 2 ;; esac
    case "${CONCH_BACKUP_OFFSITE:-}" in '' | pulled) ;; *) die "CONCH_BACKUP_OFFSITE must be unset or \"pulled\"" 2 ;; esac
    if [ "${CONCH_BACKUP_OFFSITE:-}" = pulled ]; then
        [[ $pull_hours =~ ^[1-9][0-9]*$ ]] || die "CONCH_BACKUP_PULL_MAX_AGE_HOURS must be a positive integer" 2
        [[ $pull_user =~ ^[a-z_][a-z0-9_-]{0,31}$ ]] || die "CONCH_BACKUP_PULL_USER must be a plain username" 2
    fi

    umask 077
    out_dir=$backup_dir/$instance
    if [[ $instance_class = staging && ( -L $backup_dir || -L $out_dir ) ]]; then
        die "staging backup path is a symlink"
    fi
    mkdir -p "$out_dir"
    stamp=$(date -u +%Y%m%dT%H%M%SZ)
    if [ -n "$pre_upgrade" ]; then
        archive=$out_dir/pre-upgrade-$pre_upgrade-$instance-$stamp.tar.gz
    else
        archive=$out_dir/conch-$instance-$stamp.tar.gz
    fi
    # shellcheck disable=SC2064 # expand now: archive is local
    trap "rm -f '$archive.part'" EXIT
    cat >"$archive.part"
    # grep without -q reads to the end, so tar never meets a closed pipe.
    tar -tzf "$archive.part" 2>/dev/null | grep -x conch.db >/dev/null ||
        die "the snapshot does not read back as an archive holding conch.db"
    mv "$archive.part" "$archive"
    (cd "$out_dir" && sha256sum "$(basename "$archive")" >"$(basename "$archive").sha256")
    echo "conch-backup: wrote $archive ($(stat -c %s "$archive") bytes)"

    # Local retention. Only this instance's archives, and only ones this
    # script made. Nightly ones by age; pre-upgrade ones by count, newest kept.
    find "$out_dir" -maxdepth 1 -type f \( -name "conch-$instance-*.tar.gz" -o -name "conch-$instance-*.tar.gz.sha256" \) \
        -mtime "+$keep_days" -print -delete | sed 's/^/conch-backup: removed old /'
    local pre=() old
    # shellcheck disable=SC2012 # names this script wrote: no newlines
    mapfile -t pre < <(ls -1t "$out_dir"/pre-upgrade-*-"$instance"-*.tar.gz 2>/dev/null || true)
    for old in "${pre[@]:keep_pre}"; do
        rm -f "$old" "$old.sha256"
        echo "conch-backup: removed old $old"
    done

    if [ -n "$pre_upgrade" ]; then
        echo "conch-backup: pre-upgrade backup, kept on this host only"
    elif [ "$local_only" = 1 ]; then
        echo "conch-backup: local only, as asked (--local-only); no off-site copy was made"
    elif [ -n "${CONCH_BACKUP_RCLONE_DEST:-}" ]; then
        command -v rclone >/dev/null || die "CONCH_BACKUP_RCLONE_DEST is set but rclone is not installed"
        rclone copy "$archive" "$CONCH_BACKUP_RCLONE_DEST/$instance/"
        rclone copy "$archive.sha256" "$CONCH_BACKUP_RCLONE_DEST/$instance/"
        echo "conch-backup: copied off-site with rclone to $CONCH_BACKUP_RCLONE_DEST/$instance/"
    elif [ -n "${CONCH_BACKUP_S3CMD_DEST:-}" ]; then
        command -v s3cmd >/dev/null || die "CONCH_BACKUP_S3CMD_DEST is set but s3cmd is not installed"
        s3cmd put "$archive" "$archive.sha256" "$CONCH_BACKUP_S3CMD_DEST/$instance/"
        echo "conch-backup: copied off-site with s3cmd to $CONCH_BACKUP_S3CMD_DEST/$instance/"
    elif [ "${CONCH_BACKUP_OFFSITE:-}" = pulled ]; then
        echo "conch-backup: off-site copies are pulled by a workstation (CONCH_BACKUP_OFFSITE=pulled), not pushed from here; their freshness is checked there (ops/backup-pull.sh)"
    else
        echo "conch-backup: NO OFF-SITE COPY WAS MADE: set CONCH_BACKUP_RCLONE_DEST or CONCH_BACKUP_S3CMD_DEST (docs/deploy.md). The archive is on this host only." >&2
        exit 3
    fi
    if [ -z "$pre_upgrade" ] && [ "$local_only" = 0 ] && [ "${CONCH_BACKUP_OFFSITE:-}" = pulled ]; then
        local pull_log
        if ! pull_log=$("$journalctl" --since "-${pull_hours}h" -q -o cat -t sshd -t sshd-session _COMM=sshd _COMM=sshd-session _UID=0 -g "^Accepted publickey for ${pull_user} "); then
            echo "conch-backup: NO WORKSTATION PULL in the last $pull_hours hours: could not read sshd's journal for $pull_user; check journalctl and make a workstation pull (docs/deploy.md, off-site option B)" >&2
            exit 3
        fi
        if [ -z "$pull_log" ]; then
            echo "conch-backup: NO WORKSTATION PULL in the last $pull_hours hours: no accepted public-key login for $pull_user; make a workstation pull (docs/deploy.md, off-site option B)" >&2
            exit 3
        fi
    fi
}

case "$step" in
    snapshot) snapshot; exit 0 ;;
    store)
        if [ "$instance_class" = staging ]; then local_only=1; fi
        store
        exit 0 ;;
esac

# Only the coordinating step (root in the unit, the invoking user in tests)
# reads the root-owned instance env file, before handing off either step.
# Never source it or expose its secrets. The mode is read conservatively, by
# the same rule as remove-instance.sh and list-instances.sh (#885): the
# instance is temporary only when at least one line names CONCHD_MODE and
# every such line is exactly CONCHD_MODE=temporary, with no quote and no
# continued line anywhere outside a comment. systemd reads indented lines,
# blanks around '=', quotes and the last assignment, so any other form could
# run conchd as a normal server, and a normal server must not lose its
# required off-site copy. A missing or unreadable file is normal too.
env_mode() {
    local line n=0
    if [ ! -f "$1" ] || [ ! -r "$1" ]; then echo normal; return; fi
    while IFS= read -r line || [ -n "$line" ]; do
        case "$line" in *\\) echo normal; return ;; esac
        case "$line" in '#'* | ';'*) continue ;; esac
        case "$line" in *\'* | *\"*) echo normal; return ;; esac
        case "$line" in *CONCHD_MODE*) ;; *) continue ;; esac
        if [ "$line" != CONCHD_MODE=temporary ]; then echo normal; return; fi
        n=$((n + 1))
    done <"$1"
    if [ "$n" -gt 0 ]; then echo temporary; else echo normal; fi
}
instance_env=${CONCH_ETC:-/etc/conch}/$instance.env
if [[ $instance_class = staging || -e $instance_env || -L $instance_env ]]; then
    require_instance_class "$instance_env" "$instance_class" || exit 1
fi
if [ "$instance_class" = staging ]; then
    # Keep even manual staging archives outside the production pull inventory.
    export CONCH_BACKUP_DIR=${CONCH_BACKUP_DIR:-/var/backups/conch}/.staging
    [ ! -L "$CONCH_BACKUP_DIR" ] || die "staging backup directory is a symlink"
    local_only=1
    echo "conch-backup: staging instance: local-only backup"
elif [ "$(env_mode "$instance_env")" = temporary ]; then
    local_only=1
    echo "conch-backup: temporary instance: local-only backup, by ADR-011 item 2.2"
fi

# The whole backup: the snapshot into a file only this process can read, then
# the store step reading it on stdin.
self=$(readlink -f "$0")
store_args=()
if [ "$instance_class" = staging ]; then store_args=(--instance-class staging); fi
store_args+=("$instance" --step=store)
[ "$local_only" = 0 ] || store_args+=(--local-only)
[ -z "$pre_upgrade" ] || store_args+=(--pre-upgrade "$pre_upgrade")

umask 077
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
snap=$work/snapshot.tar.gz

# clean: only printable ASCII, tab and newline, so a step cannot send escape
# sequences to whoever reads this output.
clean() { LC_ALL=C tr -cd '\011\012\040-\176'; }

# guarded <command>...: run it holding no terminal. Its own session (setsid),
# so the terminal is not its controlling one; stdin from /dev/null if it is a
# terminal; stdout through clean if it is a terminal; stderr always through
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
    { setsid -w "$@" 2>&1 1>&3 3>&- | clean >&2; } 3>&1
}

if [ "$(id -u)" = 0 ]; then
    for u in "conch-$instance" conch-backup; do
        id "$u" >/dev/null 2>&1 || die "run as root, this needs the users conch-$instance and conch-backup; $u does not exist (docs/deploy.md)" 2
    done
    # Only these reach a step from root's environment.
    step_env=(PATH=/usr/sbin:/usr/bin:/sbin:/bin)
    for v in CONCH_DATA_ROOT CONCH_BACKUP_DIR CONCH_BACKUP_ENV; do
        [ -z "${!v:-}" ] || step_env+=("$v=${!v}")
    done
    # as <user> <command>...: drop to that user, its groups and no capability,
    # with none of root's environment and no terminal. setpriv, not runuser:
    # no PAM session, which a sandboxed unit may not allow.
    as() {
        local u=$1
        shift
        guarded setpriv --reuid="$u" --regid="$(id -g "$u")" --init-groups --inh-caps=-all -- \
            env -i "${step_env[@]}" "$@"
    }
    cd /
    run_snapshot() { as "conch-$instance" "$self" "$instance" --step=snapshot; }
    run_store() { as conch-backup "$self" "${store_args[@]}"; }
else
    run_snapshot() { guarded "$self" "$instance" --step=snapshot; }
    run_store() { guarded "$self" "${store_args[@]}"; }
fi

# Status 75 (file_missing) means a file named by the copied database was not archived. Its row
# may have been deleted with the bytes after that copy, so start with an empty
# output and a new database copy. After three tries keep the last archive: a
# really missing file must not stop the nightly archive or an upgrade, and the
# restore drill must still refuse it (#3808).
status=0
for try in 1 2 3; do
    : >"$snap"
    if run_snapshot >"$snap" </dev/null; then status=0; else status=$?; fi
    [ "$status" -eq "$file_missing" ] || break
    if [ "$try" -lt 3 ]; then
        echo "conch-backup: taking a fresh database snapshot (try $((try + 1)) of 3)" >&2
        sleep 1
    else
        echo "conch-backup: keeping the archive after 3 tries; the missing files reported above are really gone, and the restore drill will refuse it" >&2
    fi
done
if [ "$status" -ne 0 ] && [ "$status" -ne "$file_missing" ]; then
    exit "$status"
fi
run_store <"$snap"
