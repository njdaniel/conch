# Workstation-only settings for conch-server and backup-pull.sh.
# Each caller supplies die and selects the environment on its command line.

valid_host() { [[ $1 =~ ^([a-z_][a-z0-9_-]*@)?[A-Za-z0-9][A-Za-z0-9.:-]*$ ]]; }
valid_domain() {
    [ "${#1}" -le 200 ] && [[ $1 =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$ ]]
}
valid_operator() { [[ $1 =~ ^[A-Za-z0-9]([A-Za-z0-9\ ._\'-]{0,62}[A-Za-z0-9._\'-])?$ ]]; }
# Deployment records identify the initiating system login, not the Conch
# operator set by CONCH_SERVER_OPERATOR when bootstrapping an instance.
valid_deploy_operator() { [[ $1 =~ ^[A-Za-z0-9_][A-Za-z0-9._@-]{0,63}$ ]]; }
valid_config_path() { [[ $1 =~ ^/[A-Za-z0-9._/-]+$ && "$1/" != */../* ]]; }

# ip6_expand: as in add-instance.sh, the full lower-case form, so addresses
# written differently compare equal.
ip6_expand() {
    local a=${1,,} h t g i out=""
    local -a hg=() tg=() all=()
    [[ $a =~ ^[0-9a-f:]{2,39}$ ]] || return 1
    if [[ $a == *::* ]]; then
        h=${a%%::*} t=${a#*::}
        [[ $t != *::* ]] || return 1
        [[ $h != :* && $h != *: && $t != :* && $t != *: ]] || return 1
        [ -z "$h" ] || IFS=: read -ra hg <<<"$h"
        [ -z "$t" ] || IFS=: read -ra tg <<<"$t"
        [ $((${#hg[@]} + ${#tg[@]})) -le 7 ] || return 1
        all=("${hg[@]}")
        for ((i = ${#hg[@]} + ${#tg[@]}; i < 8; i++)); do all+=(0); done
        all+=("${tg[@]}")
    else
        [[ $a != :* && $a != *: ]] || return 1
        IFS=: read -ra all <<<"$a"
        [ "${#all[@]}" -eq 8 ] || return 1
    fi
    for g in "${all[@]}"; do
        [[ $g =~ ^[0-9a-f]{1,4}$ ]] || return 1
        printf -v g '%04x' "$((16#$g))"
        out+=$g:
    done
    printf '%s\n' "${out%:}"
}
# Ignore the login, DNS case and trailing dot when comparing targets.
host_address() {
    local address=${1##*@}
    address=${address%.}
    if [[ $address == *:* ]]; then
        ip6_expand "$address" && return
    fi
    printf '%s\n' "${address,,}"
}

# The two logins may differ, but same-host staging uses the production
# droplet and a single staging label in the production DNS zone.
check_same_host_pair() {
    [ "$(host_address "$1")" = "$(host_address "$3")" ] ||
        die "same-host staging must use the production SSH host" 2
    [ "$2" = "staging.$4" ] || die "same-host staging must use staging.$4" 2
}

# Keep SSH options literal, including when rsync builds the SSH argv.
config_dir=${CONCH_SERVER_CONFIG_DIR:-${XDG_CONFIG_HOME:-$HOME/.config}/conch}

check_config_dir() {
    [ -z "${CONCH_SERVER_CONFIG+x}" ] ||
        die "CONCH_SERVER_CONFIG was retired; use CONCH_SERVER_CONFIG_DIR (docs/deploy.md)" 2
    if ! valid_config_path "$config_dir" ||
        ! [[ -d $config_dir && ! -L $config_dir && $(stat -c '%u:%a' -- "$config_dir") = "$(id -u):700" ]]; then
        die "$config_dir must be your configuration directory, mode 0700" 2
    fi
}

check_config_file() {
    local file=$1 mode
    [[ -f $file && ! -L $file && -r $file ]] ||
        die "no readable regular file $file (docs/deploy.md, A second instance)" 2
    [ "$(stat -c %u -- "$file")" = "$(id -u)" ] || die "$file is not yours; refusing it" 2
    mode=$(stat -c %a -- "$file")
    [ $((8#$mode & 8#022)) -eq 0 ] || die "$file is writable by others (mode $mode); chmod 0600 it" 2
}

# A copied key or a symlink to a key has the same fingerprint.
key_fingerprint() {
    local key_file=$1 fingerprint key_info
    if ! valid_config_path "$key_file" ||
        [ ! -f "$key_file" ] || [ ! -r "$key_file" ] ||
        ! key_info=$(stat -Lc '%u:%a' -- "$key_file") ||
        [ "${key_info%:*}" != "$(id -u)" ] || ((8#${key_info#*:} & 8#066)); then
        echo "$key_file must be your readable SSH key with no group or other read/write permissions (use mode 0400 or 0600), with an absolute path and no '..' components" >&2
        return 1
    fi
    # An adjacent .pub file can override ssh-keygen's result for a path.
    fingerprint=$(ssh-keygen -lf /dev/stdin <"$key_file") || return 1
    if ! [[ $fingerprint =~ ^[0-9]+\ (SHA256:[A-Za-z0-9+/]+)\ [^$'\n']+$ ]]; then return 1; fi
    printf '%s\n' "${BASH_REMATCH[1]}"
}

# read_server_env <environment> <associative array>: read literal settings.
read_server_env() {
    local selected=$1 line key value required
    local file=$config_dir/server-$selected.env
    # The caller declares the referenced array associative.
    local -n settings=$2
    check_config_file "$file"
    if IFS= read -r -d '' line <"$file"; then die "$file contains a NUL byte" 2; fi
    while IFS= read -r line || [ -n "$line" ]; do
        case "$line" in '' | '#'*) continue ;; esac
        key=${line%%=*}
        value=${line#*=}
        case "$key" in
            CONCH_SERVER_ENV | CONCH_SERVER_HOST | CONCH_SERVER_DOMAIN | CONCH_SERVER_SSH_KEY | CONCH_SERVER_DOCTL_CONTEXT | CONCH_SERVER_OPERATOR | CONCH_SERVER_TOPOLOGY) ;;
            *) die "$file: a line that is not one of its keys; refusing it" 2 ;;
        esac
        if [ "$key" = "$line" ] || [ "${settings[$key]+set}" ]; then
            die "$file: $key without a value, or twice; refusing it" 2
        fi
        # shellcheck disable=SC2004 # nameref to an associative array
        settings[$key]=$value
    done <"$file"
    for required in CONCH_SERVER_ENV CONCH_SERVER_HOST CONCH_SERVER_DOMAIN CONCH_SERVER_SSH_KEY CONCH_SERVER_DOCTL_CONTEXT; do
        [ -n "${settings[$required]:-}" ] || die "$file has no $required" 2
    done
    [ "${settings[CONCH_SERVER_ENV]}" = "$selected" ] || die "$file: CONCH_SERVER_ENV must be $selected" 2
    # The separate-droplet settings are the default and remain valid as written.
    case "$selected:${settings[CONCH_SERVER_TOPOLOGY]-separate-droplet}" in
        production:separate-droplet | staging:separate-droplet | staging:same-host) ;;
        *) die "$file: CONCH_SERVER_TOPOLOGY must be separate-droplet, or same-host for staging" 2 ;;
    esac
    valid_host "${settings[CONCH_SERVER_HOST]}" || die "$file: CONCH_SERVER_HOST must be [user@]host" 2
    value=${settings[CONCH_SERVER_DOMAIN]}
    valid_domain "$value" || die "$file: CONCH_SERVER_DOMAIN must be a lower-case DNS name" 2
    case "$selected:.$value." in
        staging:*.staging.*) ;;
        staging:*) die "$file: the staging DNS domain must contain a staging label" 2 ;;
        production:*.staging.*) die "$file: the production DNS domain cannot contain a staging label" 2 ;;
    esac
    value=${settings[CONCH_SERVER_DOCTL_CONTEXT]}
    [[ $value =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ && ${value,,} != default ]] ||
        die "$file: CONCH_SERVER_DOCTL_CONTEXT must be a named context other than default" 2
    value=${settings[CONCH_SERVER_OPERATOR]:-}
    [ -z "$value" ] || valid_operator "$value" ||
        die "$file: CONCH_SERVER_OPERATOR must be a valid operator name" 2
    # shellcheck disable=SC2154 # associative key, read by the caller
    settings[key_fingerprint]=$(key_fingerprint "${settings[CONCH_SERVER_SSH_KEY]}") ||
        die "$file: invalid CONCH_SERVER_SSH_KEY" 2
}

# Only trust the pins for the selected environment. Ignore user and system SSH
# configuration, system-wide host pins, and the SSH agent.
set_ssh_options() {
    local pins=$config_dir/known_hosts-$1 address=${2##*@}
    check_config_file "$pins"
    ssh-keygen -l -F "$address" -f "$pins" >/dev/null ||
        die "$pins has no pinned host key for $address" 2
    # shellcheck disable=SC2034 # read by the calling scripts
    ssh_options=(-F none -o "UserKnownHostsFile=$pins" -o GlobalKnownHostsFile=none
        -o StrictHostKeyChecking=yes -o UpdateHostKeys=no -o IdentityAgent=none
        -o ForwardAgent=no -o IdentitiesOnly=yes -o PreferredAuthentications=publickey)
}
