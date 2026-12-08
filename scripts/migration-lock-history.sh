#!/usr/bin/env bash
# One-off history helper (issue #2370) used to seed
# internal/server/store/migrations.lock. Prints "<number> <first tag>" for
# each migration found in local v* tags. The first tag of migration N is the
# oldest v* tag whose store.go declares at least N migrations. Confirm
# publication separately because the lock records the first published release
# that ships each migration. The script counts top-level entries in the
# migrations slice of that tag's store.go (a `{` block, `{},`, a one-line
# `{...},` or an identifier).
# From the commit that introduced namedMigrations, entries are `{` blocks or
# one-line `{name: ...}` forms and the same count applies.
# usage: migration-lock-history.sh        (run from anywhere in the repository)
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
file=internal/server/store/store.go
count() { # count <tag>: the number of migrations in that tag's store.go
    git show "$1:$file" 2>/dev/null | awk '
        /^var (migrations|namedMigrations) = / { on = 1; next }
        on && /^}/ { exit }
        on && (/^\t\{$/ || /^\t\{\},$/ || /^\t\{`.*`\},$/ || /^\t\{name: .*\},$/ || /^\t[A-Za-z_][A-Za-z0-9_]*,$/) { n++ }
        END { print n + 0 }'
}
declare -A first
max=0
for tag in $(git tag -l 'v*' | sort -V); do
    n=$(count "$tag")
    for ((i = max + 1; i <= n; i++)); do first[$i]=$tag; done
    [ "$n" -le "$max" ] || max=$n
done
for ((i = 1; i <= max; i++)); do
    echo "$i ${first[$i]}"
done
