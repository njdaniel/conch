#!/usr/bin/env bash
# The Android spike's gate (#1109): the repository's npm gates pointed at this
# directory, then the typecheck and the Gradle lockfile checks. Outside
# `make check` on purpose. Needs the Node in .nvmrc and `npm ci` done.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(git -C "$here" rev-parse --show-toplevel)
rel=${here#"$root"/}
cd "$root"

want=$(tr -d '[:space:]' <"$here/.nvmrc")
if [ "$(node -v)" != "v${want#v}" ]; then
    echo "check: FAIL: Node $(node -v) but .nvmrc pins ${want#v}" >&2
    exit 1
fi

scripts/web-depgate.sh "$rel" "$rel/deps-allowlist.txt"
scripts/web-licences.sh "$rel/package-lock.json" "$rel/licences-allowlist.txt"

(cd "$here" && npm ci --ignore-scripts && npx tsc --noEmit)
echo "check: tsc OK"

# The logic's unit tests (node --test over tsc output; no test dependency) and
# the byte-identity check of the schema copy.
(cd "$here" && npm test)
echo "check: unit tests OK"

# Gradle: the lockfiles must exist and name only exact versions (the build's
# plugins in buildscript-gradle.lockfile, the app's classpaths in
# app/gradle.lockfile).
for lock in "$here/android/buildscript-gradle.lockfile" "$here/android/app/gradle.lockfile"; do
    if ! grep -qvE '^(#|empty=)' "$lock" 2>/dev/null; then
        echo "check: FAIL: $lock missing or empty" >&2
        exit 1
    fi
    if grep -vE '^(#|empty=)' "$lock" | cut -d= -f1 | grep -E '[+\[(]|latest' >/dev/null; then
        echo "check: FAIL: $lock names a range" >&2
        exit 1
    fi
done
echo "check: Gradle lockfiles OK"

# Gradle's direct dependencies (#2866). Every *.gradle and *.gradle.kts under
# android/ is read, except in Gradle's build, .gradle and .cxx output
# directories. Inside a dependencies { } block, each line must be blank,
# a // comment, a closing brace, or exactly one recognised form:
#     <configuration>("group:artifact")  or  <configuration>("group:artifact:x.y.z")
# with <configuration> one of implementation, classpath or pushCoreRuntime.
# Each coordinate must be a line of deps-allowlist.txt, character for
# character; a version must be one exact x.y.z. Any other line in such a block
# fails. A block opens only on a line that is exactly `dependencies {` (with
# any spacing) and closes on a line that is only `}`. Outside a block, any
# line that is not a // comment and contains "ependencies" fails (so
# dependencies.add, project.dependencies, an opener with more on its line,
# testDependencies and the like), and so does any line containing
# detachedConfiguration or "apply from" (a script the gate would not read).
# app/build.gradle must exist and name at least one coordinate.
allow=$(grep -vE '^\s*(#|$)' "$here/deps-allowlist.txt")
if [ ! -f "$here/android/app/build.gradle" ]; then
    echo "check: FAIL: android/app/build.gradle is missing" >&2
    exit 1
fi
gradle_files=$(find "$here/android" \( -name build -o -name .gradle -o -name .cxx \) -prune -o \( -name '*.gradle' -o -name '*.gradle.kts' \) -type f -print | sort)
coords=0
app_coords=0
for f in $gradle_files; do
    if grep -nE 'detachedConfiguration|apply[[:space:]]+from' "$f" | grep -vE '^[0-9]+:[[:space:]]*//' >/dev/null; then
        echo "check: FAIL: $f uses detachedConfiguration or apply from, which this gate does not read" >&2
        exit 1
    fi
    # awk prints DEP <coord> or BAD <line number>: <text> for each line of a
    # dependencies block.
    out=$(awk '
        function count(s, c,   n, i) { n = 0; for (i = 1; i <= length(s); i++) if (substr(s, i, 1) == c) n++; return n }
        {
            line = $0
            if (depth == 0) {
                if (line ~ /^[[:space:]]*dependencies[[:space:]]*\{[[:space:]]*$/) { depth = 1; next }
                if (line ~ /ependencies/ && line !~ /^[[:space:]]*\/\//) { print "BAD " NR ": " line; next }
                next
            }
            if (line ~ /^[[:space:]]*$/ || line ~ /^[[:space:]]*\/\//) next
            if (line ~ /^[[:space:]]*\}[[:space:]]*$/) { depth = 0; next }
            if (match(line, /^[[:space:]]*(implementation|classpath|pushCoreRuntime)\("[^"]+"\)[[:space:]]*$/)) {
                c = line; sub(/^[^"]*"/, "", c); sub(/".*$/, "", c)
                print "DEP " c; next
            }
            print "BAD " NR ": " line
        }
        END { if (depth != 0) print "BAD EOF: unterminated dependencies block" }
    ' "$f")
    while read -r kind rest; do
        [ -n "$kind" ] || continue
        if [ "$kind" = BAD ]; then
            echo "check: FAIL: $f:$rest is not a recognised dependency line" >&2
            exit 1
        fi
        coord=$rest
        if ! [[ "$coord" =~ ^[A-Za-z0-9._-]+:[A-Za-z0-9._-]+(:[0-9]+\.[0-9]+\.[0-9]+)?$ ]]; then
            echo "check: FAIL: Gradle dependency $coord in $f is not group:artifact or group:artifact:x.y.z" >&2
            exit 1
        fi
        if ! grep -qxF "$coord" <<<"$allow"; then
            echo "check: FAIL: Gradle dependency $coord in $f is not in deps-allowlist.txt (new dependencies require Nick's sign-off)" >&2
            exit 1
        fi
        coords=$((coords + 1))
        [ "$f" = "$here/android/app/build.gradle" ] && app_coords=$((app_coords + 1))
    done <<<"$out"
done
if [ "$app_coords" -eq 0 ]; then
    echo "check: FAIL: no Gradle dependency found in android/app/build.gradle (the gate read nothing)" >&2
    exit 1
fi
echo "check: Gradle dependencies OK ($coords)"

# The push core (#2866) is pure Kotlin, so its tests run on the JVM
# (./gradlew pushCoreTest): no Android, React Native or connector import.
if grep -rlE '^import (android|androidx|com\.facebook|org\.unifiedpush)\.' "$here/android/app/src/main/java/com/conchspike/push/core" >/dev/null; then
    echo "check: FAIL: push/core imports a platform class; it must stay pure Kotlin" >&2
    exit 1
fi
echo "check: push core is pure Kotlin"

# So are the rules for pictures from outside (#3334, ./gradlew pictureCoreTest).
if [ ! -d "$here/android/app/src/main/java/com/conchspike/picture/core" ] ||
    grep -rlE '^import (android|androidx|com\.facebook)\.' "$here/android/app/src/main/java/com/conchspike/picture/core" >/dev/null; then
    echo "check: FAIL: picture/core is missing or imports a platform class; it must stay pure Kotlin" >&2
    exit 1
fi
echo "check: picture core is pure Kotlin"

# And so is the call mode (#3743, ./gradlew voiceCoreTest).
if [ ! -d "$here/android/app/src/main/java/com/conchspike/voice/core" ] ||
    grep -rlE '^import (android|androidx|com\.facebook)\.' "$here/android/app/src/main/java/com/conchspike/voice/core" >/dev/null; then
    echo "check: FAIL: voice/core is missing or imports a platform class; it must stay pure Kotlin" >&2
    exit 1
fi
echo "check: voice core is pure Kotlin"

# No permission to read photos or storage (#3334, ADR-016's amendment, item
# 7). This reads the app's own manifests; app/build.gradle's
# CheckPicturePermissions reads the merged one in every build, so that a
# library cannot bring one in either.
manifests=$(find "$here/android/app/src" -name AndroidManifest.xml | sort)
if ! grep -q 'android.permission.INTERNET' $manifests; then
    echo "check: FAIL: no permission found in the manifests (the gate read nothing)" >&2
    exit 1
fi
if grep -nE 'android\.permission\.(ACCESS_MEDIA_LOCATION|READ_MEDIA_|(READ|WRITE|MANAGE)_EXTERNAL_STORAGE)' $manifests >&2; then
    echo "check: FAIL: the app must not ask to read photos or storage; the system picker needs no permission" >&2
    exit 1
fi
echo "check: no photo or storage permission"
echo "check: OK"
