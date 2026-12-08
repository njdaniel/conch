#!/usr/bin/env bash
# Build from the event checkout. The publish job receives only the OCI layout
# and the manifest digest. PR CI uses the same exporter and discards its output.
set -euo pipefail

cd "$(dirname "$0")/../.."
output=${1:?usage: bash ci/image/build.sh /absolute/output-directory}
[[ $output = /* && ! -e $output ]]

# shellcheck source=ci/image/pins.sh
. ci/image/pins.sh
if ! [[ $CONCH_CI_BUILDKIT_IMAGE =~ ^moby/buildkit@sha256:[0-9a-f]{64}$ ]]; then
    echo 'ci-image: set the reviewed CONCH_CI_BUILDKIT_IMAGE digest in ci/image/pins.sh' >&2
    exit 1
fi

context=$(mktemp -d)
builder=
cleanup() {
    rm -rf -- "$context"
    if [ -n "$builder" ]; then docker buildx rm "$builder" >&2; fi
}
trap cleanup EXIT

# Only files from HEAD reach BuildKit, with no checkout token, .git directory
# or dependency caches. Keep the workflow's push and PR paths in step.
git archive HEAD -- ci/image/ \
    scripts/ci-apt.sh scripts/ci-voice-apt.sh \
    scripts/voice-pins.sh scripts/voice-toolchain.sh scripts/voice-cache.sh \
    scripts/desktop-pins.sh desktop/package-lock.json web/package-lock.json \
    voice/rust-toolchain.toml | tar -x -C "$context"

builder=$(docker buildx create --driver docker-container \
    --driver-opt "image=$CONCH_CI_BUILDKIT_IMAGE")
mkdir -p "$output"
docker buildx build --builder "$builder" --file "$context/ci/image/Dockerfile" \
    --platform linux/amd64 --target test --progress=plain \
    --no-cache --provenance=false --sbom=false \
    --output "type=oci,tar=false,oci-mediatypes=true,compression=gzip,dest=$output" "$context" >&2

jq -er '
    .manifests | select(length == 1) | .[0]
    | select(.mediaType == "application/vnd.oci.image.manifest.v1+json")
    | select(.platform.os == "linux" and .platform.architecture == "amd64")
    | .digest | select(test("^sha256:[0-9a-f]{64}$"))
' "$output/index.json"
