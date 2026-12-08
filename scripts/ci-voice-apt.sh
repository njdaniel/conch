#!/usr/bin/env bash
# Installs the system packages the voice build needs on a GitHub-hosted runner
# (issue #1352), for CI's rust and voice-check jobs:
#
#   scripts/ci-voice-apt.sh DIR
#   scripts/ci-voice-apt.sh --packages  (list the packages for the CI image)
#
# DIR is apt's archive cache, the .debs it downloads, which the workflow keeps
# between runs with actions/cache, keyed on this file (the package list below)
# and the runner image. With a warm cache nothing is downloaded but the package
# indexes. Whatever is missing or out of date is fetched, then the cache is
# pruned to what the current indexes still name, so it does not grow. A
# restored cache is not trusted: before anything is installed, each .deb in
# it is checked against the SHA-256 in the signed index and deleted, to be
# downloaded again, when it does not match (scripts/ci-apt.sh,
# ci_apt_cache_verify; with CI_APT_STRICT=1, as in release.yml, a mismatch
# fails the job).
#
# The packages: GLib's headers for the LiveKit SDK's build, and PipeWire's
# headers and libclang for dmn-audio's (bindgen generates its PipeWire bindings
# with the system libclang; the pinned clang from scripts/voice-toolchain.sh
# ships no libclang.so). scripts/voice-env.sh says which is missing.
#
# A slow mirror must not hold the job: each connection gives up after 30
# seconds without data and is retried, and since a download that trickles
# never trips that, each download attempt is also cut off after
# APT_DOWNLOAD_SECONDS (default 180; the usual 41 MB takes a few seconds) and
# retried, resuming what it already has: the second attempt from the primary
# archive, the third with no bound, so a slow mirror slows the job and never
# fails it. The timeouts, the retries of `apt-get update` and of that last
# download on a fetch error, and the cache options are scripts/ci-apt.sh's,
# which every CI apt-get goes through (issue #2342).
set -euo pipefail

packages=(libglib2.0-dev libpipewire-0.3-dev libclang-dev pkg-config)
if [ "${1:-}" = --packages ] && [ "$#" -eq 1 ]; then
    printf '%s\n' "${packages[@]}"
    exit 0
fi

# shellcheck source=scripts/ci-apt.sh disable=SC1091 # shellcheck -x from the root follows it
. "$(dirname "$0")/ci-apt.sh"

if [ $# -ne 1 ]; then
    echo "usage: $0 ARCHIVE-DIR" >&2
    exit 2
fi
archives=$1
download_seconds=${APT_DOWNLOAD_SECONDS:-180}

# apt's output in the job's log; a last failed update is reported, not fatal
# (scripts/ci-apt.sh says why).
ci_apt_runner_mode
ci_apt_cache_use "$archives"
ci_apt_update
ci_apt_cache_verify "$archives"

# Two bounded attempts, the second from the primary archive; then the last
# runs to the end, however slowly. Failing on a slow mirror is worse than
# being slow: on 2026-11-05 main's first, cold run failed this way (#1352),
# since a cache saved on a PR branch is not one main can read.
# shellcheck disable=SC2154 # apt_opts is scripts/ci-apt.sh's
if ! sudo timeout "$download_seconds" apt-get "${apt_opts[@]}" install -y --no-install-recommends --download-only "${packages[@]}"; then
    # The runner's Azure mirror is the one seen trickling (#1352).
    echo "ci-voice-apt: switching from the runner's mirror to archive.ubuntu.com" >&2
    sudo find /etc/apt -name '*.list' -o -name '*.sources' | xargs -r sudo sed -i 's#http://azure\.archive\.ubuntu\.com/ubuntu#http://archive.ubuntu.com/ubuntu#g'
    ci_apt_update
    echo "ci-voice-apt: download attempt 2 of 3" >&2
    if ! sudo timeout "$download_seconds" apt-get "${apt_opts[@]}" install -y --no-install-recommends --download-only "${packages[@]}"; then
        echo "ci-voice-apt: download attempt 3 of 3, unbounded (resuming what it has; a fetch error is retried)" >&2
        ci_apt_install --no-install-recommends --download-only "${packages[@]}"
    fi
fi

# shellcheck disable=SC2154 # apt_get and apt_opts are scripts/ci-apt.sh's
"${apt_get[@]}" "${apt_opts[@]}" install -y --no-install-recommends --no-download "${packages[@]}"

# Drop .debs the indexes no longer name and hand the cache back to the
# runner's user (ci_apt_cache_done).
ci_apt_cache_done "$archives"
