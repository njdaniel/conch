#!/usr/bin/env bash
# Shared by the droplet's scripts. Instance env files are data, never sourced.

valid_instance_class() { case "$1" in production | staging) return 0 ;; *) return 1 ;; esac; }

# Read the literal class assignment from a trusted instance env file.
# The deploying user is root on the droplet and the fixture owner in tests.
# Duplicate or ambiguous assignments must never fall back to production.
read_instance_class() {
    local file=$1 line mode class="" key value ambiguous=0
    [[ -f $file && ! -L $file && -r $file && $(stat -c %u -- "$file") = "$UID" ]] || return 1
    mode=$(stat -c %a -- "$file") || return 1
    (( (8#$mode & 8#022) == 0 )) || return 1
    if IFS= read -r -d '' line <"$file"; then return 1; fi
    while IFS= read -r line || [ -n "$line" ]; do
        case "${line#"${line%%[![:space:]]*}"}" in '' | '#'* | ';'*) continue ;; esac
        case "$line" in *\\) ambiguous=1 ;; esac
        # The deployment format is unquoted and has no continuations.
        # Reject quoted values that could hide a class line inside a value.
        value=${line#*=}
        value=${value#"${value%%[![:space:]]*}"}
        case "$value" in \'* | \"*) ambiguous=1 ;; esac
        key=${line%%=*}
        key=${key#"${key%%[![:space:]]*}"}
        key=${key%"${key##*[![:space:]]}"}
        case "$key" in
            CONCH_INSTANCE_CLASS) ;;
            export[[:space:]]*CONCH_INSTANCE_CLASS) return 1 ;;
            *) continue ;;
        esac
        [ -z "$class" ] || return 1
        case "$line" in
            CONCH_INSTANCE_CLASS=staging) class=staging ;;
            CONCH_INSTANCE_CLASS=production) class=production ;;
            *) return 1 ;;
        esac
    done <"$file" || return 1
    [[ -z $class || $ambiguous = 0 ]] || return 1
    printf '%s\n' "${class:-production}"
}

# Check a named instance before a caller touches its data or service.
require_instance_class() {
    local actual
    actual=$(read_instance_class "$1") || {
        printf 'could not determine the instance class of %s\n' "$1" >&2
        return 1
    }
    if [ "$actual" != "$2" ]; then
        printf '%s belongs to instance class %s, expected %s\n' "$1" "$actual" "$2" >&2
        return 1
    fi
}

# A release keeps the class that first installed it. Unmarked releases
# predate same-host staging. Reject any marker that we cannot trust.
release_installer_class() {
    local marker=$1/.installer-class
    if [[ ! -e $marker && ! -L $marker ]]; then
        printf 'production\n'
        return
    fi
    [[ -f $marker && ! -L $marker && $(stat -c %u:%a -- "$marker") = "$UID:644" ]] || return 1
    if cmp -s -- "$marker" <(printf 'staging\n'); then
        printf 'staging\n'
    elif cmp -s -- "$marker" <(printf 'production\n'); then
        printf 'production\n'
    else
        return 1
    fi
}
