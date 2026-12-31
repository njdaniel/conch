#!/usr/bin/env bash
# Every apt-get a CI workflow runs goes through this script (issue #2342), so
# an archive or network blip is retried instead of failing the job (an
# archive.ubuntu.com outage on 2026-12-01 failed desktop-deb, the Playwright
# installs and desktop-voice-check):
#
#   scripts/ci-apt.sh [--cache DIR] install [apt-get install option...] PACKAGE...
#   scripts/ci-apt.sh [--cache DIR] playwright-deps BROWSER...
#
# install       `apt-get update`, then `apt-get install -y` of the packages
#               (options such as --no-install-recommends go to apt-get as is).
# playwright-deps  the system packages that the Playwright in the current
#               directory's node_modules needs for BROWSER (chromium, firefox,
#               webkit), in place of `npx playwright install --with-deps`,
#               whose own apt-get is not retried: `apt-get update`, then
#               `npx playwright install-deps --dry-run` lists what is missing,
#               which is installed as above, and a second dry run must find
#               nothing missing. The browsers themselves are then
#               `npx playwright install BROWSER...`, without --with-deps.
# --cache DIR   apt's archive cache, the .debs it downloads, which the workflow
#               keeps between runs with actions/cache (as scripts/ci-voice-apt.sh
#               does): what is there is not downloaded again, and afterwards
#               the cache is pruned to what the indexes still name and handed
#               back to the runner's user so actions/cache can save it. The
#               package indexes are still fetched every run.
#
# A restored cache is not trusted. apt (2.8) does not hash-check a .deb that is
# already in its archive cache, only its size, so a same-size file put there
# would go to dpkg as root. So after `apt-get update` and before anything is
# installed, every .deb in the cache is checked against the SHA-256 that the
# signed index gives for that package, version and architecture
# (ci_apt_cache_verify): a mismatch, a file the index does not name and
# anything else in the cache is deleted, and apt downloads it again (checking
# the download). With CI_APT_STRICT=1 (release.yml) a mismatch also fails the
# job, after the deletion, before anything is installed.
#
# The retries (the logic of #2325, first written for
# scripts/desktop-deb-lifecycle.sh): each apt fetch runs with
# -o Acquire::Retries=5 and a 30 s timeout, and `apt-get update` (with
# APT::Update::Error-Mode=any, as by default it exits 0 when an index fails to
# download) and every install are tried up to three times (5 s, then 15 s
# apart) when apt's output shows a fetch or network error (Failed to fetch,
# Unable to connect, Temporary failure resolving, Could not resolve, Could not
# connect, Hash Sum mismatch, Some index files failed to download); a retried
# install runs `apt-get update` first, in case the archive moved on. Any other
# apt failure (a missing package, a Depends problem, a maintainer script: dpkg
# returned an error code) fails at once, with the tail of apt's output.
#
# Unlike the lifecycle test's clean container, a hosted runner's apt sources
# include third-party archives the jobs do not install from. So here an update
# that still fails after three attempts is reported and the install goes on:
# it fails by itself if an index it needs is missing, and a dead third-party
# archive does not fail a job that needs nothing from it (as before #2342).
#
# Sourced (`. scripts/ci-apt.sh`), it only defines the functions and settings
# below, for scripts/desktop-deb-lifecycle.sh (in its container, as root) and
# scripts/ci-voice-apt.sh. They need `set -o pipefail`, as both set.
#
# scripts/ci-apt-test.sh tests it with stub apt-get, apt-cache, sudo, sleep
# and npx.

# as_root: the prefix that runs a command as root (sudo unless already root).
# apt_get: apt-get as root, never asking.
if [ "$(id -u)" -eq 0 ]; then
    as_root=()
else
    as_root=(sudo)
fi
apt_get=("${as_root[@]}" env DEBIAN_FRONTEND=noninteractive apt-get)
# apt_opts: apt retries each download itself and gives up on a stalled one.
# A script that sources this may add to it (ci_apt_cache_use does).
apt_opts=(-o Acquire::Retries=5 -o Acquire::http::Timeout=30 -o Acquire::https::Timeout=30)
# apt_update_opts: `apt-get update` fails, not warns, when an index fails to
# download (by default it exits 0 and leaves the lists empty or stale).
apt_update_opts=(-o APT::Update::Error-Mode=any)
# apt_fetch_errors: the lines of apt's log that mean the archive or the network
# failed, not the packages. Only these are retried.
apt_fetch_errors='Failed to fetch|Unable to connect|Temporary failure resolving|Could not resolve|Could not connect|Hash Sum mismatch|Some index files failed to download'
# apt_dpkg_error: dpkg itself failed (a maintainer script, a file conflict).
# That is never retried, even when apt also met a fetch error on the way.
apt_dpkg_error='Sub-process /usr/bin/dpkg returned an error code'
# apt_backoff: the waits, in seconds, before the second and third attempts.
apt_backoff=(5 15)
# apt_show: 1 also prints apt's output as it runs (the workflows' logs), 0
# keeps it in the log file only (the lifecycle test prints the tail on failure).
apt_show=0
# apt_update_fatal: 1 makes a failed update stop a retried install (the
# lifecycle test's container); 0 lets the install go on (a runner, above).
apt_update_fatal=1

# apt_retry <log> <command>...: runs an apt command with its output in <log>,
# up to three attempts. It tries again only when the failed attempt's log has a
# fetch or network error and no dpkg error; any other failure returns at once.
# An update that exits 0 but says an index failed to download (an apt that
# ignores APT::Update::Error-Mode) counts as failed. The status is the last
# attempt's, and <log> holds the last attempt's output.
# apt_attempt is the current attempt's number, for the command to read.
apt_attempt=1
apt_retry() {
    local log=$1 rc
    shift
    apt_attempt=1
    while :; do
        rc=0
        if [ "$apt_show" = 1 ]; then
            # The command's own status, not tee's (needs pipefail).
            "$@" 2>&1 | tee "$log" || rc=${PIPESTATUS[0]}
        else
            "$@" >"$log" 2>&1 || rc=$?
        fi
        if [ "$rc" -eq 0 ]; then
            grep -qF 'Some index files failed to download' "$log" || return 0
            rc=100
        fi
        [ "$apt_attempt" -le "${#apt_backoff[@]}" ] || return "$rc"
        grep -qE "$apt_fetch_errors" "$log" || return "$rc"
        ! grep -qF "$apt_dpkg_error" "$log" || return "$rc"
        echo "  apt: fetch error on attempt $apt_attempt, retrying in ${apt_backoff[apt_attempt - 1]} s: $(grep -m1 -E "$apt_fetch_errors" "$log")"
        sleep "${apt_backoff[apt_attempt - 1]}"
        apt_attempt=$((apt_attempt + 1))
    done
}

# apt_update: `apt-get update`, failing when any index fails to download.
apt_update() {
    "${apt_get[@]}" "${apt_opts[@]}" "${apt_update_opts[@]}" update -q
}

# apt_get_install <option, package or file>...: `apt-get install` for
# apt_retry. A retry updates the package lists first, as a fetch that failed
# with 404 means the archive has moved on since the last update.
apt_get_install() {
    if [ "$apt_attempt" -gt 1 ]; then
        apt_update || [ "$apt_update_fatal" = 0 ] || return
    fi
    "${apt_get[@]}" "${apt_opts[@]}" install -y -q "$@"
}

# ci_apt_runner_mode: the settings for a runner: apt's output in the job's
# log, and a last failed update reported, not fatal (above).
ci_apt_runner_mode() {
    apt_show=1
    apt_update_fatal=0
}

# ci_apt_fail <message>: the runner-side failure line, then exit 1.
ci_apt_fail() {
    echo "ci-apt: FAIL: $*" >&2
    exit 1
}

# ci_apt_log: where the runner-side commands keep apt's output.
ci_apt_log=${RUNNER_TEMP:-${TMPDIR:-/tmp}}/ci-apt.log

# ci_apt_update: apt_update with retries; a last failure is reported, not
# fatal (above).
ci_apt_update() {
    if ! apt_retry "$ci_apt_log" apt_update; then
        echo "ci-apt: warning: apt-get update failed (attempt $apt_attempt of $((${#apt_backoff[@]} + 1))); going on, as the install fails by itself if it needs an index that is missing. The last lines:" >&2
        tail -n 15 "$ci_apt_log" >&2
    fi
}

# ci_apt_install <option or package>...: apt_get_install with retries; any
# failure left is fatal, with the tail of apt's output.
ci_apt_install() {
    apt_retry "$ci_apt_log" apt_get_install "$@" || {
        echo "ci-apt: the last lines of apt's output:" >&2
        tail -n 15 "$ci_apt_log" >&2
        ci_apt_fail "apt-get install $* failed"
    }
}

# ci_apt_cache_use <dir>: apt keeps the .debs it downloads in <dir> and takes
# the ones already there from it.
ci_apt_cache_use() {
    local dir=$1
    apt_opts+=(
        -o Dir::Cache::Archives="$dir"
        # Kept after installing, which is what fills the cache.
        -o APT::Keep-Downloaded-Packages=true
        # The cache lives in the runner's home, which apt's download user
        # (_apt) cannot enter; without this apt warns and downloads as root.
        -o APT::Sandbox::User=root
    )
    mkdir -p "$dir/partial"
    echo "ci-apt: $(find "$dir" -maxdepth 1 -name '*.deb' | wc -l) cached .debs in $dir"
}

# ci_apt_index_sha256 <name> <version> <arch>: the SHA-256 (one per line; none
# when the indexes do not have it) of that package's .deb in the signed
# indexes that `apt-get update` fetched and verified.
ci_apt_index_sha256() {
    local spec=$1
    # An "all" package has no :all form; the Architecture field picks it.
    [ "$3" = all ] || spec=$1:$3
    # apt-cache fails for a package or version the indexes do not have.
    { apt-cache show -- "$spec=$2" 2>/dev/null || true; } | awk -v want="$3" '
        /^$/ { if (arch == want && sum != "") print sum; arch = ""; sum = ""; next }
        /^Architecture: / { arch = $2 }
        /^SHA256: / { sum = $2 }
        END { if (arch == want && sum != "") print sum }' | sort -u
}

# ci_apt_cache_verify <dir>: checks a restored cache before anything is
# installed from it (above). apt names a cached .deb
# <name>_<version>_<arch>.deb, with characters such as the epoch's colon
# %-quoted. <arch> is the index's Architecture, except for a package built for
# an architecture variant (Ubuntu 26.04, #3705): apt puts the variant, amd64v3,
# in the name, while the index's Architecture stays amd64. Only that name is
# mapped; any other architecture the index does not have is deleted. If the
# index has a version in both variants, the SHA-256 of either is accepted.
# Run after the update, so the indexes are current and verified.
ci_apt_cache_verify() {
    local dir=$1 f base name version arch want got kept=0 dropped=0 bad=0
    # A partial download resumes from what is there; start partials afresh.
    "${as_root[@]}" rm -rf -- "$dir/partial"
    mkdir -p "$dir/partial"
    while IFS= read -r -d '' f; do
        base=${f##*/}
        want=
        if [[ $base =~ ^([a-z0-9][a-z0-9+.-]+)_([^_]+)_([a-z0-9-]+)\.deb$ ]]; then
            name=${BASH_REMATCH[1]}
            version=$(printf '%b' "${BASH_REMATCH[2]//%/\\x}")
            arch=${BASH_REMATCH[3]}
            [ "$arch" != amd64v3 ] || arch=amd64
            want=$(ci_apt_index_sha256 "$name" "$version" "$arch")
        fi
        if [ -n "$want" ] && [ -f "$f" ] && [ ! -L "$f" ]; then
            got=$(sha256sum -- "$f" | cut -d' ' -f1)
            if grep -qxF -- "$got" <<<"$want"; then
                kept=$((kept + 1))
                continue
            fi
            echo "ci-apt: warning: $base does not match the SHA-256 in the signed index (cache tampered with or corrupt); deleted" >&2
            bad=$((bad + 1))
        fi
        "${as_root[@]}" rm -rf -- "$f"
        dropped=$((dropped + 1))
    done < <(find "$dir" -mindepth 1 -maxdepth 1 ! -name partial ! -name lock -print0)
    echo "ci-apt: cache $dir: $kept .debs match the signed index, $dropped other entries deleted ($bad mismatched)"
    if [ "$bad" -gt 0 ] && [ "${CI_APT_STRICT:-}" = 1 ]; then
        ci_apt_fail "$bad cached .debs did not match the signed index (CI_APT_STRICT=1: nothing is installed)"
    fi
}

# ci_apt_cache_done <dir>: drops .debs the indexes no longer name (an older
# version after an update) and hands <dir> back to the runner's user so
# actions/cache can read all of it when it saves.
ci_apt_cache_done() {
    local dir=$1
    "${apt_get[@]}" "${apt_opts[@]}" autoclean -q
    "${as_root[@]}" rm -rf "$dir/partial" "$dir/lock"
    "${as_root[@]}" chown -R "$(id -u):$(id -g)" "$dir"
    echo "ci-apt: $(find "$dir" -maxdepth 1 -name '*.deb' | wc -l) .debs to cache, $(du -sh "$dir" | cut -f1)"
}

# The Linux CI image uses the packages the host jobs hand to ci-apt:
# deployment checks and .deb packaging in build, display and audio in test.
ci_apt_image_build_packages() {
    printf '%s\n' sqlite3 shellcheck dpkg-dev desktop-file-utils
}

ci_apt_image_test_packages() {
    printf '%s\n' xvfb xauth gnome-keyring dbus x11-utils pulseaudio pulseaudio-utils
}

# ci_apt_playwright_deps <browser>...: the playwright-deps command (above).
# install-deps --dry-run simulates `apt-get install` of the browsers' packages
# and lists, under "Missing system dependencies (N):", one per line, each
# package the install would add or upgrade, exiting 1; with none missing it
# says "All system dependencies are installed." and exits 0. Anything else
# (another Playwright's output) fails here rather than going on unchecked.
ci_apt_playwright_deps() {
    local out rc=0 missing pkgs
    local -a playwright=(npx playwright)
    # The image verifies playwright-core before installing from it. The host
    # jobs already have their version in node_modules from npm ci.
    if [ -n "${CI_APT_PLAYWRIGHT_CLI:-}" ]; then
        playwright=(node "$CI_APT_PLAYWRIGHT_CLI")
    fi
    out=$("${playwright[@]}" install-deps --dry-run "$@" 2>&1) || rc=$?
    if [ "$rc" -eq 0 ] && grep -qxF 'All system dependencies are installed.' <<<"$out"; then
        echo "ci-apt: Playwright ($*): all system dependencies are installed"
        return 0
    fi
    missing=$(sed -n '/^Missing system dependencies (/,$ s/^  \([^[:space:]]\{1,\}\)$/\1/p' <<<"$out")
    if [ "$rc" -eq 0 ] || [ -z "$missing" ]; then
        printf '%s\n' "$out" >&2
        ci_apt_fail "cannot read the missing packages from npx playwright install-deps --dry-run $* (exit $rc)"
    fi
    mapfile -t pkgs <<<"$missing"
    echo "ci-apt: Playwright ($*) needs: ${pkgs[*]}"
    ci_apt_install --no-install-recommends -- "${pkgs[@]}"
    rc=0
    out=$("${playwright[@]}" install-deps --dry-run "$@" 2>&1) || rc=$?
    if [ "$rc" -ne 0 ] || ! grep -qxF 'All system dependencies are installed.' <<<"$out"; then
        printf '%s\n' "$out" >&2
        ci_apt_fail "Playwright ($*) still lacks system dependencies after the install"
    fi
    echo "ci-apt: Playwright ($*): all system dependencies are installed"
}

ci_apt_main() {
    local cache='' cmd
    if [ "${1:-}" = --cache ]; then
        [ $# -ge 2 ] || ci_apt_usage
        cache=$2
        shift 2
    fi
    [ $# -ge 2 ] || ci_apt_usage
    cmd=$1
    shift
    case $cmd in
    install | playwright-deps) ;;
    *) ci_apt_usage ;;
    esac
    ci_apt_runner_mode
    if [ -n "$cache" ]; then ci_apt_cache_use "$cache"; fi
    ci_apt_update
    if [ -n "$cache" ]; then ci_apt_cache_verify "$cache"; fi
    if [ "$cmd" = install ]; then
        ci_apt_install "$@"
    else
        ci_apt_playwright_deps "$@"
    fi
    if [ -n "$cache" ]; then ci_apt_cache_done "$cache"; fi
}

ci_apt_usage() {
    echo "usage: $0 [--cache DIR] install [apt-get install option...] PACKAGE..." >&2
    echo "       $0 [--cache DIR] playwright-deps BROWSER..." >&2
    exit 2
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
    set -euo pipefail
    ci_apt_main "$@"
fi
