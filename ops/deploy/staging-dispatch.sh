#!/bin/bash -p
# OpenSSH forced command for the staging key, installed beside the production
# deployment scripts. The original command is a list of restricted tokens.
# No user-supplied shell, filename, service name, or environment is executed.
set -euo pipefail

here=$(cd -P -- "${BASH_SOURCE[0]%/*}" && pwd)
if [[ $# = 0 ]]; then
    exec /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C \
        SSH_ORIGINAL_COMMAND="${SSH_ORIGINAL_COMMAND:-}" "$here/staging-dispatch.sh" --clean
fi
[[ $# = 1 && $1 = --clean ]] || exit 2

# shellcheck source=ops/deploy/instance-class.sh
source "$here/instance-class.sh"
# shellcheck source=ops/deploy/staging-resources.sh
source "$here/staging-resources.sh"

die() { printf 'staging-dispatch: %s\n' "$1" >&2; exit "${2:-1}"; }
refuse() { die "expected a staging operation and its exact arguments" 2; }
valid_tag() { [[ $1 =~ ^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$ ]]; }
valid_domain() {
    [[ ${#1} -le 192 && $1 =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$ ]]
}

original=$SSH_ORIGINAL_COMMAND
[[ ${#original} -le 2048 && $original =~ ^[A-Za-z0-9._@+/=-]+(\ [A-Za-z0-9._@+/=-]+)*$ ]] || refuse
IFS=' ' read -r -a words <<<"$original"
operation=${words[0]}
set -- "${words[@]:1}"
etc=/etc/conch
marker=$etc/environment
env_file=$etc/staging.env
[[ -d $etc && ! -L $etc && -f $marker && ! -L $marker &&
    $(stat -c %u:%a -- "$marker") = 0:644 && $(cat -- "$marker") = production ]] ||
    die "same-host staging requires the production host marker"

case "$operation" in
    list)
        case "$#:${1:-}" in
            0:) exec "$here/list-instances.sh" --instance-class staging ;;
            1:--names) exec "$here/list-instances.sh" --instance-class staging --names ;;
            1:--addresses) exec "$here/list-instances.sh" --addresses ;;
            1:--marker) echo production ;;
            1:--arch) exec uname -m ;;
            *) refuse ;;
        esac ;;
    new)
        if [[ $# = 1 && $1 = --preflight ]]; then
            staging_preflight "$here" || die "staging resource preflight failed"
            exit 0
        fi
        if ! [[ $# -ge 4 && $1 = staging ]] || ! valid_domain "$2"; then refuse; fi
        args=(staging "$2")
        shift 2
        release=""
        while [ $# -gt 0 ]; do
            case "$1" in
                --release)
                    if ! [[ $# -ge 2 && -z $release ]] || ! valid_tag "$2"; then refuse; fi
                    release=$2
                    args+=("$1" "$2"); shift ;;
                --port)
                    [[ $# -ge 2 && $2 =~ ^[0-9]{4}$ ]] || refuse
                    (( 10#$2 >= 8081 && 10#$2 <= 8999 )) || refuse
                    args+=("$1" "$2"); shift ;;
                --operator-totp)
                    [[ $# -ge 2 && ( $2 = optional || $2 = required ) ]] || refuse
                    args+=("$1" "$2"); shift ;;
                --operator-base64)
                    [[ $# -ge 2 && $2 =~ ^[A-Za-z0-9+/]{2,88}={0,2}$ ]] || refuse
                    operator=$(printf '%s' "$2" | base64 -d) || refuse
                    [[ $(printf '%s' "$operator" | base64 -w0) = "$2" ]] || refuse
                    args+=(--operator "$operator"); shift ;;
                --temporary | --yes) args+=("$1") ;;
                *) refuse ;;
            esac
            shift
        done
        [ -n "$release" ] || refuse
        exec "$here/add-instance.sh" --instance-class staging "${args[@]}" ;;
    upgrade)
        if ! [[ $# = 4 && $1 = staging && $3 =~ ^[0-9a-f]{64}$ &&
            $4 =~ ^[A-Za-z0-9_][A-Za-z0-9._@-]{0,63}$ ]] || ! valid_tag "$2"; then refuse; fi
        # The forced key authenticates this dispatch. Its client supplies the
        # digest and cannot attest to a workstation identity or verification.
        exec "$here/conch-upgrade.sh" --instance-class staging --per-instance --verified-sha256 "$3" \
            --verified-by operator-supplied --operator staging-key "$2" staging ;;
    rollback)
        [[ $# = 1 && $1 = staging ]] || refuse
        SUDO_USER=staging-key exec "$here/conch-upgrade.sh" --instance-class staging --rollback staging ;;
    rm)
        [[ $# = 1 && $1 = staging ]] || refuse
        exec "$here/remove-instance.sh" --instance-class staging staging ;;
    start | stop | smoke)
        [[ $# = 1 && $1 = staging ]] || refuse
        exec 9<"$etc"
        flock -n 9 || die "another deployment or instance change is running"
        require_instance_class "$env_file" staging || exit 1
        pending=/opt/conch/instances/staging/rollback-pending
        if [[ $operation != stop && ( -e $pending || -L $pending ) ]]; then
            die "staging has an unfinished upgrade record"
        fi
        case "$operation" in
            start)
                "$here/conch-upgrade.sh" --instance-class staging --check-pointers staging 9<&-
                staging_preflight "$here" 9<&- || die "staging resource preflight failed"
                staging_caps_active staging 9<&- || die "staging systemd resource caps are not active"
                systemctl start conchd@staging 9<&- ;;
            stop) systemctl stop conchd@staging 9<&- ;;
            smoke)
                "$here/conch-upgrade.sh" --instance-class staging --check-pointers staging 9<&-
                url=$(sed -n 's/^CONCHD_LIVEKIT_URL=//p' "$env_file")
                [[ $url = wss://livekit.* ]] || die "invalid staging domain"
                domain=${url#wss://livekit.}
                valid_domain "$domain" || die "invalid staging domain"
                tag=$(readlink -f -- /opt/conch/instances/staging/current) || die "could not read the staging release pointer"
                health=$(curl -fsS --max-time 5 --resolve "staging.$domain:443:127.0.0.1" "https://staging.$domain/healthz" 9<&-) ||
                    die "staging did not answer through Caddy"
                # Print only validated, fixed-format measurements.
                [[ $health == *'"status":"ok"'* && $health == *"\"version\":\"${tag##*/}\""* ]] ||
                    die "staging did not report its installed release as healthy"
                printf 'staging.%s is healthy on %s\n' "$domain" "${tag##*/}" ;;
        esac ;;
    *) refuse ;;
esac
