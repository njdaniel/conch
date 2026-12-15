#!/usr/bin/env bash
# Prepares the release PR for a tag (issues #2344, #2376). The release skill
# (.claude/skills/release/SKILL.md, procedure step 2) runs it in the release
# PR; running it again changes nothing.
#
#   1. checks the tag (scripts/desktop-version.sh's grammar) and reads the
#      CHANGELOG fragments in changelog.d/ (changelog.d/README.md has the
#      convention); a misnamed or malformed fragment fails it, having changed
#      nothing;
#   2. writes the tag's CHANGELOG.md section, `## [<version>] - <date>`:
#      - with no such section yet, it adds one above the previous release,
#        holding the [Unreleased] notes (which it moves) and the fragments. The
#        tag must be newer than the newest release. With no fragments and no
#        [Unreleased] notes there is nothing to release: it prints the heading
#        and fails, having changed nothing;
#      - with one, it must be the newest release (an older tag would move
#        voice/ back), and the fragments are merged into it;
#      the fragments go under `### Added`, `### Changed`, `### Fixed` and
#      `### Security`, each sorted by number and appended to a subsection the
#      section already has, or in a new one placed in Keep a Changelog order
#      (other headings, such as `### Known issues`, stay after it). Every line
#      of every fragment must be in the result before anything is written;
#   3. sets [workspace.package] `version` in voice/Cargo.toml to the tag's
#      version, the version the desktop release guard and the packaged helper
#      are checked against (scripts/desktop-release-guard.sh);
#   4. runs `cargo update --workspace --offline` in voice/, which moves the
#      workspace members' entries in voice/Cargo.lock (four today) and nothing
#      else. Steps 2 to 5 happen together or not at all: if cargo fails,
#      CHANGELOG.md, both voice/ files and the migration lock are put back as
#      they were, and no fragment is deleted;
#   5. stamps the `unreleased` lines of internal/server/store/migrations.lock
#      with the upcoming tag (issue #2370), which records the first published
#      release that ships those migrations. If that release never publishes,
#      restamp those entries by hand with the new tag in the next release PR.
#      Stamping is part of the all-or-nothing group above, and a second run
#      finds no `unreleased` entries left;
#   6. deletes the fragments it assembled, runs scripts/release-version-check.sh,
#      the check `make check` makes, and prints a summary.
#
# It edits only CHANGELOG.md, changelog.d/, voice/Cargo.{toml,lock} and the
# migration lock; it does not commit. --dry-run prints the section and what
# would change, runs an advisory docs check against the proposed CHANGELOG,
# and changes nothing (it does not run cargo). Both runs end with the
# release's documentation checklist and that advisory docs check.
# usage: release-prep.sh [--dry-run] <tag>          for example v0.1.0-alpha.25
# RELEASE_CHECK_ROOT moves the repository root, for the script's test.
set -euo pipefail

fail() {
    echo "release-prep: FAIL: $*" >&2
    exit 1
}
usage="usage: release-prep.sh [--dry-run] <tag> (for example v0.1.0-alpha.25)"

dry_run=false
args=()
for a in "$@"; do
    case $a in
    --dry-run) dry_run=true ;;
    -*) fail "$usage" ;;
    *) args+=("$a") ;;
    esac
done
[ ${#args[@]} -eq 1 ] || fail "$usage"
tag=${args[0]}

here=$(cd "$(dirname "$0")" && pwd)
root=${RELEASE_CHECK_ROOT:-$here/..}
# Absolute, so a relative RELEASE_CHECK_ROOT means the same after the cd.
root=$(cd "$root" && pwd) || fail "no directory $root"

app=$("$here/desktop-version.sh" app "$tag") || exit 1

cd "$root"
cargo=voice/Cargo.toml
lock=voice/Cargo.lock
changelog=CHANGELOG.md
fragdir=changelog.d
miglock=internal/server/store/migrations.lock
for f in "$cargo" "$lock" "$changelog" "$miglock"; do
    [ -f "$f" ] || fail "$f is missing"
done

work=$(mktemp -d)
backup=
applied=false
tmp=
finish() {
    if [ -n "$backup" ] && [ "$applied" = false ]; then
        cp -p "$backup/Cargo.toml" "$cargo"
        cp -p "$backup/Cargo.lock" "$lock"
        cp -p "$backup/CHANGELOG.md" "$changelog"
        cp -p "$backup/migrations.lock" "$miglock"
    fi
    rm -rf "$work"
    [ -z "$backup" ] || rm -rf "$backup"
    [ -z "$tmp" ] || rm -f "$tmp"
}
trap finish EXIT
trap 'exit 130' INT TERM

# semver_gt <a> <b>: succeeds when version a is newer than b (SemVer 2.0.0
# precedence: a release is newer than its pre-releases, numeric identifiers
# compare as numbers and sort before alphanumeric ones).
semver_gt() {
    local a=$1 b=$2 ap='' bp='' i x y LC_ALL=C
    local -a ac bc ai bi
    case $a in *-*) ap=${a#*-} a=${a%%-*} ;; esac
    case $b in *-*) bp=${b#*-} b=${b%%-*} ;; esac
    IFS=. read -ra ac <<<"$a"
    IFS=. read -ra bc <<<"$b"
    for i in 0 1 2; do
        x=${ac[i]:-0} y=${bc[i]:-0}
        [ "$x" -eq "$y" ] || { [ "$x" -gt "$y" ]; return; }
    done
    [ -n "$ap" ] || { [ -n "$bp" ]; return; }
    [ -n "$bp" ] || return 1
    IFS=. read -ra ai <<<"$ap"
    IFS=. read -ra bi <<<"$bp"
    for ((i = 0; ; i++)); do
        [ "$i" -lt "${#ai[@]}" ] || return 1
        [ "$i" -lt "${#bi[@]}" ] || return 0
        x=${ai[i]} y=${bi[i]}
        [ "$x" != "$y" ] || continue
        if [[ $x =~ ^[0-9]+$ && $y =~ ^[0-9]+$ ]]; then
            [ "$x" -gt "$y" ]
            return
        fi
        [[ $x =~ ^[0-9]+$ ]] && return 1
        [[ $y =~ ^[0-9]+$ ]] && return 0
        [[ $x > $y ]]
        return
    done
}

# trim <file>: its lines without leading and trailing blank lines.
trim() {
    awk '{ sub(/\r$/, ""); l[NR] = $0 }
        END {
            s = 1; while (s <= NR && l[s] ~ /^[ \t\r]*$/) s++
            e = NR; while (e >= s && l[e] ~ /^[ \t\r]*$/) e--
            for (i = s; i <= e; i++) print l[i]
        }' "$1"
}

# 1. The fragments: <number>.<added|changed|fixed|security>.md, each one
# top-level bullet. $work/<type> collects each type's bullets, by number.
frags=()
bad=()
: >"$work/added"
: >"$work/changed"
: >"$work/fixed"
: >"$work/security"
if [ -d "$fragdir" ]; then
    names=$(find "$fragdir" -mindepth 1 -maxdepth 1 ! -name README.md ! -name '.*' | sed 's|.*/||' | LC_ALL=C sort -t. -k1,1n -k2,2)
    while IFS= read -r name; do
        [ -n "$name" ] || continue
        f=$fragdir/$name
        if ! [[ $name =~ ^[0-9]+\.(added|changed|fixed|security)\.md$ ]] || [ ! -f "$f" ]; then
            bad+=("$f: not <issue-or-PR number>.<added|changed|fixed|security>.md")
            continue
        fi
        type=${BASH_REMATCH[1]}
        body=$(trim "$f")
        if [ -z "$body" ]; then
            bad+=("$f: empty")
            continue
        fi
        if ! [[ $body =~ ^-\ [^[:space:]] ]]; then
            bad+=("$f: does not start with '- ' and text (one bullet: a bold lead, then a plain sentence)")
            continue
        fi
        # One top-level bullet: any further line is indented (a wrapped line
        # or a sub-bullet), and none is blank, which would split the list.
        if tail -n +2 <<<"$body" | grep -qvE '^ {2,}[^[:space:]]'; then
            bad+=("$f: holds more than one bullet, or a blank or unindented line after the first")
            continue
        fi
        printf '%s\n' "$body" >>"$work/$type"
        frags+=("$f")
    done <<<"$names"
fi
if [ ${#bad[@]} -gt 0 ]; then
    printf 'release-prep: %s\n' "${bad[@]}" >&2
    fail "fix the fragments above (changelog.d/README.md), then run release-prep.sh $tag again; nothing was changed"
fi
nfrags=${#frags[@]}

# 2. The CHANGELOG section.
newest=$(sed -n 's/^## \[\([^]]*\)\].*/\1/p' "$changelog" | grep -vx Unreleased | head -n 1 || true)
unreleased_notes=$(awk '
    /^## / { if (in_u) exit; in_u = ($0 ~ /^## \[Unreleased\]/); next }
    in_u && $0 !~ /^[ \t\r]*$/ { print; exit }
' "$changelog")
if grep -q "^## \[${app//./\\.}\]" "$changelog"; then
    [ "$newest" = "$app" ] ||
        fail "the newest release in $changelog is $newest, not $app: prepare the newest release (release-prep.sh v$newest), or add the $app section above it"
    if [ "$nfrags" -gt 0 ]; then mode=merge; else mode=none; fi
else
    if [ "$nfrags" -eq 0 ] && [ -z "$unreleased_notes" ]; then
        echo "release-prep: $changelog has no section for $app, and there are no fragments in $fragdir/ and no [Unreleased] notes to make one from. Add fragments ($fragdir/README.md), or write the section below [Unreleased], dated (Keep a Changelog):" >&2
        echo >&2
        echo "## [Unreleased]" >&2
        echo >&2
        echo "## [$app] - $(date -u +%Y-%m-%d)" >&2
        echo >&2
        fail "add the $app notes, then run release-prep.sh $tag again"
    fi
    if [ -n "$newest" ] && ! semver_gt "$app" "$newest"; then
        fail "$app is not newer than $newest, the newest release in $changelog: a new section goes above it"
    fi
    mode=insert
fi

# The new CHANGELOG.md, in $work/CHANGELOG.md. In merge mode the body is the
# tag's section's; in insert mode it is [Unreleased]'s, moved under the new
# heading (or empty, without an [Unreleased] heading, when the new section
# goes above the first release, or at the end of a file with none).
if [ "$mode" != none ]; then
    awk -v mode="$mode" -v app="$app" -v date="$(date -u +%Y-%m-%d)" -v frag="$work" '
        function trimlead(s) { sub(/^([ \t\r]*\n)+/, "", s); return s }
        function trimtail(s) { sub(/(\n[ \t\r]*)+$/, "", s); sub(/^[ \t\r]*$/, "", s); return s }
        function trimboth(s) { return trimtail(trimlead(s)) }
        function slurp(path,   l, s) {
            s = ""
            while ((getline l < path) > 0) s = (s == "" ? l : s "\n" l)
            close(path)
            return s
        }
        function rank(h,   t) {
            t = h; sub(/^### */, "", t); sub(/[ \t\r]+$/, "", t)
            return (t in order) ? order[t] : 0
        }
        # emit_body <from> <to>: the body lines from..to (to < from: none)
        # with the fragments merged in, as blocks one blank line apart. A new
        # subsection goes after the last Keep a Changelog one that ranks
        # below it; failing that, before the first that ranks above it;
        # failing that (none of the six), before the first other heading
        # ("### Known issues", "### Docs": the house style puts these last).
        function emit_body(from, to,   i, pre, k, ns, head, text, t, f, found, j, at, r) {
            pre = ""; ns = 0
            for (i = from; i <= to; i++) {
                if (line[i] ~ /^### /) { ns++; head[ns] = line[i]; text[ns] = ""; continue }
                if (ns == 0) pre = (pre == "" && i == from ? line[i] : pre "\n" line[i])
                else text[ns] = (text[ns] == "" ? line[i] : text[ns] "\n" line[i])
            }
            for (k = 1; k <= 4; k++) {
                t = types[k]
                f = slurp(frag "/" tolower(t))
                if (f == "") continue
                found = 0
                for (j = 1; j <= ns; j++) if (rank(head[j]) == order[t]) { found = j; break }
                if (found) {
                    text[found] = trimboth(text[found])
                    text[found] = (text[found] == "" ? f : text[found] "\n" f)
                    continue
                }
                at = 0
                for (j = 1; j <= ns; j++) { r = rank(head[j]); if (r > 0 && r < order[t]) at = j + 1 }
                if (!at) for (j = 1; j <= ns; j++) if (rank(head[j]) > order[t]) { at = j; break }
                if (!at) for (j = 1; j <= ns; j++) if (rank(head[j]) == 0) { at = j; break }
                if (!at) at = ns + 1
                for (j = ns; j >= at; j--) { head[j + 1] = head[j]; text[j + 1] = text[j] }
                head[at] = "### " t; text[at] = f; ns++
            }
            pre = trimboth(pre)
            if (pre != "") { print ""; print pre }
            for (j = 1; j <= ns; j++) {
                print ""
                print head[j]
                text[j] = trimboth(text[j])
                if (text[j] != "") print text[j]
            }
        }
        # next_heading <i>: the first "## " line after i, or n+1.
        function next_heading(i) {
            for (i++; i <= n; i++) if (line[i] ~ /^## /) return i
            return n + 1
        }
        function emit_rest(from,   i) {
            if (from > n) return
            print ""
            for (i = from; i <= n; i++) print line[i]
        }
        { line[++n] = $0 }
        END {
            split("Added Changed Fixed Security", types, " ")
            order["Added"] = 1; order["Changed"] = 2; order["Deprecated"] = 3
            order["Removed"] = 4; order["Fixed"] = 5; order["Security"] = 6
            target = "## [" app "]"
            unrel = 0; sec = 0; first = 0
            for (i = 1; i <= n; i++) {
                if (line[i] !~ /^## /) continue
                if (!first) first = i
                if (!unrel && index(line[i], "## [Unreleased]") == 1) unrel = i
                if (!sec && index(line[i], target) == 1) sec = i
            }
            if (mode == "merge") {
                for (i = 1; i <= sec; i++) print line[i]
                nh = next_heading(sec)
                emit_body(sec + 1, nh - 1)
                emit_rest(nh)
            } else if (unrel) {
                for (i = 1; i <= unrel; i++) print line[i]
                print ""
                print "## [" app "] - " date
                nh = next_heading(unrel)
                emit_body(unrel + 1, nh - 1)
                emit_rest(nh)
            } else {
                last = first ? first - 1 : n
                while (last > 0 && line[last] ~ /^[ \t\r]*$/) last--
                for (i = 1; i <= last; i++) print line[i]
                if (last > 0) print ""
                print "## [" app "] - " date
                emit_body(1, 0)
                if (first) emit_rest(first)
            }
        }
    ' "$changelog" >"$work/CHANGELOG.md"
fi

moved=${unreleased_notes:+ and the [Unreleased] notes}
# No fragment's text may be lost: every line of every fragment must be in the
# new CHANGELOG.md before anything is written or deleted.
for f in "${frags[@]}"; do
    while IFS= read -r l; do
        grep -qxF -- "$l" "$work/CHANGELOG.md" ||
            fail "internal error: the assembled $changelog lacks this line of $f, so nothing was changed: $l"
    done < <(trim "$f")
done

case $mode in
insert)
    changelog_line="$changelog: added the [$app] section from $nfrags fragment(s)$moved"
    changelog_dry="$changelog: would add the [$app] section from $nfrags fragment(s)$moved"
    ;;
merge)
    changelog_line="$changelog: merged $nfrags fragment(s) into the [$app] section"
    changelog_dry="$changelog: would merge $nfrags fragment(s) into the [$app] section"
    ;;
none)
    changelog_line="$changelog: has a [$app] section"
    changelog_dry="$changelog: has a [$app] section; no fragments to merge"
    ;;
esac

# The version line of the [workspace.package] table, and no other (the same
# reading as scripts/desktop-release-guard.sh).
read_voice() {
    awk '
        /^\[/ { in_pkg = ($0 == "[workspace.package]"); next }
        in_pkg && /^version[ \t]*=/ {
            v = $0
            sub(/^version[ \t]*=[ \t]*"/, "", v)
            sub(/".*$/, "", v)
            print v
            exit
        }
    ' "$cargo"
}
# Each migration the lock still marks unreleased ships in this tag.
nmig=$(grep -c ' unreleased$' "$miglock" || true)
was=$(read_voice)
[ -n "$was" ] || fail "no version in the [workspace.package] table of $cargo"

# The release's documentation step (#2758), printed by both runs. The docs
# check is advisory here: it reads the new CHANGELOG, so it names the README's
# "Available in" heading until the release PR updates it, and make check
# fails on the same finding.
docs_checklist() { # docs_checklist <CHANGELOG to check against>
    echo "release-prep: documentation checklist for $tag"
    echo "  Update the root README's \"Available in\" heading and release-notes link to name $tag; make docs-check fails until it does."
    echo "  Review README and component READMEs, manual, install guides, compatibility and platform matrices, download links, CHANGELOG and known limitations."
    echo "  Run make docs-check on the candidate and record the tag, commit, reviewer, checks and results on the release issue."
    echo "  After publication, confirm conchvoice.com shows $tag and run scripts/docs-check.sh --external; verify README links in a browser."
    if ! DOCS_CHECK_ROOT="$root" DOCS_CHECK_CHANGELOG="$1" "$here/docs-check.sh"; then
        echo "release-prep: advisory docs-check failed; resolve findings before tagging (the README heading finding is expected until the release PR updates it)" >&2
    fi
}

if [ "$dry_run" = true ]; then
    echo "release-prep: dry run for $tag; nothing is changed"
    echo "  $changelog_dry"
    if [ "$was" = "$app" ]; then
        echo "  $cargo: already $app"
    else
        echo "  $cargo: would move $was -> $app, and $lock with it (cargo update --workspace --offline)"
    fi
    [ "$nmig" -eq 0 ] || echo "  $miglock: would stamp $nmig unreleased migration(s) with v$app"
    for f in "${frags[@]}"; do
        echo "  would delete $f"
    done
    echo
    src=$changelog
    [ "$mode" = none ] || src=$work/CHANGELOG.md
    awk -v target="## [$app]" '
        /^## / { if (on) exit; on = (index($0, target) == 1) }
        on { print }
    ' "$src"
    echo
    docs_checklist "$src"
    exit 0
fi

# All or nothing: the three files are copied first, and put back unless the
# CHANGELOG, the version and the lock were all moved (a failed or interrupted
# cargo update).
# backup is set only once the copies are all made, so finish() never
# restores from a partial backup.
copies=$(mktemp -d)
cp -p "$cargo" "$lock" "$changelog" "$miglock" "$copies/" || {
    rm -rf "$copies"
    fail "could not back up $cargo, $lock, $changelog and $miglock; nothing was changed"
}
backup=$copies

if [ "$mode" != none ]; then
    # cat keeps the file's mode and inode.
    cat "$work/CHANGELOG.md" >"$changelog"
fi

if [ "$was" = "$app" ]; then
    voice_line="$cargo: already $app"
else
    tmp=$(mktemp "$root/voice/.Cargo.toml.XXXXXX")
    awk -v want="$app" '
        /^\[/ { in_pkg = ($0 == "[workspace.package]") }
        in_pkg && !done && /^version[ \t]*=/ { print "version = \"" want "\""; done = 1; next }
        { print }
    ' "$cargo" >"$tmp"
    # Keep the file's mode; mktemp's is 0600.
    chmod --reference="$cargo" "$tmp" 2>/dev/null || chmod 0644 "$tmp"
    mv "$tmp" "$cargo"
    tmp=
    [ "$(read_voice)" = "$app" ] || fail "could not set the version in $cargo"
    voice_line="$cargo: $was -> $app"
fi

lock_before=$(cksum <"$lock")
(cd voice && cargo update --workspace --offline --quiet) ||
    fail "cargo update --workspace --offline failed in voice/; $changelog, $cargo and $lock are as they were and no fragment was deleted (fetch the dependencies once with: cd voice && cargo fetch --locked, then run release-prep.sh $tag again)"
# The same text with ` unreleased` replaced by the tag, through a temporary
# file so an interrupted write cannot leave half a lock; cat keeps the mode.
sed "s/ unreleased\$/ v$app/" "$miglock" >"$work/migrations.lock"
cat "$work/migrations.lock" >"$miglock"
applied=true
if [ "$(cksum <"$lock")" = "$lock_before" ]; then
    lock_line="$lock: unchanged"
else
    lock_line="$lock: workspace members moved to $app"
fi
for f in "${frags[@]}"; do
    rm -f -- "$f"
done

echo "release-prep: $tag"
echo "  $voice_line"
echo "  $lock_line"
echo "  $changelog_line"
[ "$nmig" -eq 0 ] || echo "  $miglock: stamped $nmig migration(s) with v$app"
[ "$nfrags" -eq 0 ] || echo "  $fragdir/: deleted the $nfrags assembled fragment(s)"
RELEASE_CHECK_ROOT=$root "$here/release-version-check.sh" || fail "the version check failed; fix what it names, then run release-prep.sh $tag again"
echo
docs_checklist "$root/$changelog"
echo "release-prep: OK: commit $cargo, $lock, $changelog${frags[0]:+ and the deleted $fragdir/ fragments} in the release PR"
