#!/usr/bin/env bash
# Runs only inside the image build, with the inputs mounted read-only.
set -euo pipefail
export LC_ALL=C
cd /inputs

# shellcheck source=ci/image/pins.sh
. ci/image/pins.sh
# shellcheck source=scripts/ci-apt.sh
. scripts/ci-apt.sh
# shellcheck source=scripts/voice-pins.sh
. scripts/voice-pins.sh
# shellcheck source=scripts/desktop-pins.sh
. scripts/desktop-pins.sh

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
ci_apt_log="$work/apt.log"
apt_show=1
apt_opts+=(
    -o Acquire::AllowInsecureRepositories=false
    -o Acquire::AllowDowngradeToInsecureRepositories=false
    -o APT::Get::AllowUnauthenticated=false
)
manifest=/usr/local/share/conch-ci/package-manifest.tsv

fail() {
    echo "ci-image: $*" >&2
    exit 1
}

require_sha256() {
    [[ $2 =~ ^[0-9a-f]{64}$ ]] || fail "missing reviewed SHA-256 for $1"
}

fetch() {
    local url=$1 sha=$2 file=$3
    require_sha256 "$url" "$sha"
    curl --fail --silent --show-error --location --retry 4 \
        --proto '=https' --proto-redir '=https' --output "$file" "$url"
    printf '%s  %s\n' "$sha" "$file" | sha256sum --check --strict
}

record_tool() {
    printf 'tool\t%s\t%s\t%s\n' "$1" "$2" "$3" >> "$work/tools.tsv"
}

locked_package() {
    jq -er --arg package "node_modules/$2" '.packages[$package].version' "$1"
}

install_build() {
    require_sha256 Rust "$CONCH_CI_RUST_SHA256"
    local rust_archive="rust-$CONCH_CI_RUST_VERSION-x86_64-unknown-linux-gnu"
    local rust_version electron_archive electron_release packages voice_packages
    rust_version=$(sed -n 's/^channel = "\([^"]*\)"$/\1/p' voice/rust-toolchain.toml)
    [ "$rust_version" = "$CONCH_CI_RUST_VERSION" ] || fail 'Rust pin differs from voice/rust-toolchain.toml'
    # The Ubuntu archive keys come from the pinned base. Even if its default
    # source configuration changes, these are the only archives we use.
    rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources
    cat > /etc/apt/sources.list.d/ubuntu.sources <<'SOURCES'
Types: deb
URIs: http://archive.ubuntu.com/ubuntu/
Suites: noble noble-updates
Components: main universe
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: http://security.ubuntu.com/ubuntu/
Suites: noble-security
Components: main universe
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
SOURCES
    ci_apt_update_strict
    voice_packages=$(bash scripts/ci-voice-apt.sh --packages)
    mapfile -t packages <<< "$(ci_apt_image_build_packages)"$'\n'"$voice_packages"
    ci_apt_install --no-install-recommends -- "${packages[@]}" \
        ca-certificates curl g++ git jq make python3 rsync systemd unzip xz-utils \
        libasound2t64 libatk-bridge2.0-0t64 libcups2t64 libgbm1 libgtk-3-0t64 libnss3 libxss1
    [ "$(locked_package desktop/package-lock.json electron)" = "$CONCH_ELECTRON_VERSION" ] ||
        fail 'Electron pin differs from desktop/package-lock.json'

    # Use the existing verifier and keep its on-disk layout, including the
    # separately checked libwebrtc.a with the PipeWire stand-ins removed.
    bash scripts/voice-toolchain.sh
    record_tool clang "$CONCH_LLVM_VERSION" "$CONCH_LLVM_SHA256"
    record_tool cargo-deny "$CONCH_DENY_VERSION" "$CONCH_DENY_SHA256"
    record_tool libwebrtc "$CONCH_WEBRTC_TAG" "$CONCH_WEBRTC_SHA256"
    record_tool libwebrtc-linked "$CONCH_WEBRTC_TAG" "$CONCH_WEBRTC_LINKED_SHA256"

    electron_archive="electron-v$CONCH_ELECTRON_VERSION-linux-x64.zip"
    electron_release="https://github.com/electron/electron/releases/download/v$CONCH_ELECTRON_VERSION"
    # The zip is checked against the hash desktop-pins.sh already pins (the
    # same one scripts/desktop-electron.sh re-checks at job time).
    mkdir -p "$CONCH_CACHE/electron"
    fetch "$electron_release/$electron_archive" \
        "$CONCH_ELECTRON_LINUX_X64_SHA256" "$CONCH_CACHE/electron/$electron_archive"
    record_tool electron "$CONCH_ELECTRON_VERSION" "$CONCH_ELECTRON_LINUX_X64_SHA256"

    fetch "https://static.rust-lang.org/dist/$rust_archive.tar.xz" \
        "$CONCH_CI_RUST_SHA256" "$work/rust.tar.xz"
    tar -xJf "$work/rust.tar.xz" -C "$work"
    bash "$work/$rust_archive/install.sh" --prefix=/opt/conch/rust \
        --components=rustc,rust-std-x86_64-unknown-linux-gnu,cargo,rustfmt-preview,clippy-preview
    record_tool rust "$CONCH_CI_RUST_VERSION" "$CONCH_CI_RUST_SHA256"

    local base
    base=$(awk 'tolower($1) == "from" { print $2; exit }' ci/image/Dockerfile)
    record_tool ubuntu 24.04 "${base#*@}"
    record_tool buildkit linux/amd64 "${CONCH_CI_BUILDKIT_IMAGE#*@}"
}

install_test() {
    local version bare name dir revision url pin browser executable downloads packages
    local -A hashes=(
        [chromium]="$CONCH_CI_CHROMIUM_SHA256"
        [chromium_headless_shell]="$CONCH_CI_CHROMIUM_HEADLESS_SHELL_SHA256"
        [firefox]="$CONCH_CI_FIREFOX_SHA256"
        [ffmpeg]="$CONCH_CI_FFMPEG_SHA256"
    )
    local -A executables=(
        [chromium]=chrome-linux64/chrome
        [chromium_headless_shell]=chrome-headless-shell-linux64/chrome-headless-shell
        [firefox]=firefox/firefox
        [ffmpeg]=ffmpeg-linux
    )
    require_sha256 playwright-core "$CONCH_CI_PLAYWRIGHT_CORE_SHA256"
    for name in "${!hashes[@]}"; do require_sha256 "$name" "${hashes[$name]}"; done
    version=$(locked_package web/package-lock.json playwright-core)
    if [ "$version" != "$CONCH_CI_PLAYWRIGHT_VERSION" ] ||
        [ "$(locked_package web/package-lock.json @playwright/test)" != "$version" ]; then
        fail 'Playwright pin differs from web/package-lock.json'
    fi
    fetch "https://registry.npmjs.org/playwright-core/-/playwright-core-$version.tgz" \
        "$CONCH_CI_PLAYWRIGHT_CORE_SHA256" "$work/playwright.tgz"
    tar -xzf "$work/playwright.tgz" -C "$work"
    record_tool playwright-core "$version" "$CONCH_CI_PLAYWRIGHT_CORE_SHA256"

    ci_apt_update_strict
    mapfile -t packages < <(ci_apt_image_test_packages)
    ci_apt_install --no-install-recommends -- nodejs "${packages[@]}"
    CI_APT_PLAYWRIGHT_CLI="$work/package/cli.js" ci_apt_playwright_deps chromium firefox

    # The checked CLI supplies the revision-specific URL and install directory.
    # Download just those four archives, verifying each before unpacking it.
    downloads=$(node "$work/package/cli.js" install --dry-run chromium firefox |
        awk '/^  Install location:/ { dir=$NF } /^  Download url:/ { print dir, $NF }')
    while read -r dir url; do
        bare=${dir##*/}
        [[ $bare =~ ^([a-z_]+)-([0-9]+)$ && $dir = "$PLAYWRIGHT_BROWSERS_PATH/$bare" ]] ||
            fail "unexpected Playwright install directory: $dir"
        browser=${BASH_REMATCH[1]}
        revision=${BASH_REMATCH[2]}
        pin=${hashes[$browser]:-}
        [ -n "$pin" ] || fail "unexpected Playwright download: $browser"
        executable=${executables[$browser]}
        fetch "$url" "$pin" "$work/browser.zip"
        mkdir -p -- "$dir"
        unzip -q "$work/browser.zip" -d "$dir"
        chmod 755 "$dir/$executable"
        touch "$dir/INSTALLATION_COMPLETE"
        rm "$work/browser.zip"
        record_tool "$browser" "$revision" "$pin"
        unset 'hashes[$browser]'
    done <<< "$downloads"
    [ "${#hashes[@]}" -eq 0 ] || fail 'Playwright dry run did not list all four pinned downloads'

    # Preserve the build tool pins, then regenerate the package list with the
    # packages installed in this target.
    awk -F '\t' '$1 == "tool"' "$manifest" >> "$work/tools.tsv"
}

ci_apt_update_strict() {
    apt_retry "$ci_apt_log" apt_update || fail 'Ubuntu apt indexes could not be verified and updated'
}

case "${1:-}" in
    build) install_build ;;
    test) install_test ;;
    *) fail 'expected build or test' ;;
esac

apt-get clean
rm -rf /var/lib/apt/lists/*
mkdir -p "$(dirname "$manifest")"
{
    dpkg-query -W -f='${db:Status-Status}\t${Package}\t${Version}\t${Architecture}\n' |
        awk -F '\t' '$1 == "installed" { printf "deb\t%s\t%s\t%s\n", $2, $3, $4 }'
    cat "$work/tools.tsv"
} | sort > "$manifest"
cat "$manifest"
