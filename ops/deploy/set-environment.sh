#!/usr/bin/env bash
# Set the droplet's identity once, during provisioning or migration.
set -euo pipefail

case "$#:${1:-}" in
    1:staging | 1:production) ;;
    *) echo 'usage: set-environment.sh staging|production' >&2; exit 2 ;;
esac
[ "$(id -u)" = 0 ] || { echo 'set-environment: run as root on the droplet' >&2; exit 2; }

etc=/etc/conch
marker=$etc/environment
[ ! -L "$etc" ] || { echo "set-environment: refusing symlink $etc" >&2; exit 2; }
[ -e "$etc" ] || install -d -o root -g root -m 0755 "$etc"
[[ -d $etc && $(stat -c %u -- "$etc") = 0 ]] ||
    { echo "set-environment: $etc must be a root-owned directory" >&2; exit 2; }
if [ -f "$marker" ] && [ ! -L "$marker" ] &&
    [ "$(stat -c %u:%a -- "$marker")" = 0:644 ] && [ "$(cat -- "$marker")" = "$1" ]; then
    exit 0
fi

tmp=$(mktemp "$etc/.environment.XXXXXX")
trap 'rm -f -- "$tmp"' EXIT
printf '%s\n' "$1" >"$tmp"
chown root:root "$tmp"
chmod 0644 "$tmp"
# Publish atomically without overwriting an existing marker, even if another
# provisioning run races this one.
if ! ln -T -- "$tmp" "$marker"; then
    echo "set-environment: $marker already exists; inspect it on the droplet before changing anything" >&2
    exit 1
fi
