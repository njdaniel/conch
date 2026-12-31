#!/usr/bin/env bash
# Check the Linux CI image publisher and the unprivileged PR build.
set -euo pipefail

cd "$(dirname "$0")/.."
workflow=.github/workflows/ci-image.yml
ci_workflow=.github/workflows/ci.yml
build=ci/image/build.sh
dockerfile=ci/image/Dockerfile
pins=ci/image/pins.sh
installer=ci/image/install.sh
upload_location=scripts/ci-image-upload-location.sh
push_script=scripts/testdata/ci-image-push.txt
yq_version=$(yq --version)

workflow_json() {
    if [[ $yq_version == *mikefarah/yq* ]]; then
        yq -o=json 'explode(.)' <"$1"
    else
        yq '.' <"$1"
    fi
}

check() {
    local json pr_job errors
    json=$(workflow_json "$1") || return
    pr_job=$(workflow_json "$6" | "${JQ:-jq}" -c '.jobs["ci-image-build"]') || return

    # Shell and GitHub expressions are intentional jq string literals.
    # shellcheck disable=SC2016
    errors=$("${JQ:-jq}" -r --rawfile build "$2" --rawfile dockerfile "$3" \
        --rawfile pins "$4" --rawfile installer "$5" \
        --rawfile upload_location "$upload_location" --rawfile push_script "$push_script" --argjson pr_job "$pr_job" '
        def require($condition; $message): if $condition then empty else $message end;
        def lines($text; $regex): $text | split("\n") | map(select(test($regex)));
        def content_lines($text): lines($text; "^\\s*[^#\\s]");
        def location_check: $upload_location | split("\n\n")[1:] | join("\n\n");
        def image_paths: [
          ".github/workflows/ci-image.yml", "ci/image/**", "scripts/ci-apt.sh", "scripts/ci-voice-apt.sh",
          "scripts/voice-cache.sh", "scripts/voice-pins.sh", "scripts/voice-toolchain.sh", "scripts/desktop-pins.sh",
          "desktop/package-lock.json", "web/package-lock.json", "voice/rust-toolchain.toml"
        ];
        def checkout: {
          uses:"actions/checkout@11d5960a326750d5838078e36cf38b85af677262",
          with:{"persist-credentials":false}
        };
        def archive_command: [
          "git archive HEAD -- ci/image/ \\",
          "    scripts/ci-apt.sh scripts/ci-voice-apt.sh \\",
          "    scripts/voice-pins.sh scripts/voice-toolchain.sh scripts/voice-cache.sh \\",
          "    scripts/desktop-pins.sh desktop/package-lock.json web/package-lock.json \\",
          "    voice/rust-toolchain.toml | tar -x -C \"$context\""
        ] | join("\n");
        .jobs.build as $build_job | .jobs.publish as $publish | $publish.steps[1] as $push |
        content_lines($dockerfile) as $instructions |
        require(.on.push == {branches:["main"], paths:image_paths} and .on.workflow_dispatch == null and
                (.on | keys) == ["push","schedule","workflow_dispatch"] and
                (.on.schedule | type == "array" and length == 1 and
                  (.[0] | keys == ["cron"] and (.cron | test("^[0-9]+ [0-9]+ [*] [*] [0-6]$"))));
                "publisher triggers must be main image-input pushes, a weekly schedule and inputless dispatch"),
        require($publish.if == "github.repository == \u0027njdaniel/conch\u0027 && github.ref == \u0027refs/heads/main\u0027";
                "publisher must be restricted to njdaniel/conch on main"),
        require($build_job.steps[0] == checkout and
                $build_job.steps[1] == {name:"Build the image and print its package manifest", id:"image", shell:"bash",
                  run:"digest=$(bash ci/image/build.sh \"$RUNNER_TEMP/ci-image-oci\")\nprintf \u0027digest=%s\\n\u0027 \"$digest\" >> \"$GITHUB_OUTPUT\"\n"} and
                ([.. | strings] | all(test("\\$\\{\\{\\s*(inputs|vars|secrets|github\\.event\\.)") | not));
                "build must use the event checkout without persisted credentials or supplied inputs"),
        require((keys == ["jobs","name","on","permissions"]) and (.jobs | keys == ["build","publish"]) and
                .permissions == {contents:"read"} and
                ($build_job | keys == ["outputs","runs-on","steps","timeout-minutes"]) and
                ($publish | keys == ["if","needs","permissions","runs-on","steps","timeout-minutes"]) and
                ([$build_job,$publish] | all(.[]; .["runs-on"] == "ubuntu-24.04")) and
                $publish.permissions == {contents:"read",packages:"write","id-token":"write",attestations:"write"} and
                $push.env == {BUILT_DIGEST:"${{ needs.build.outputs.digest }}",REGISTRY_TOKEN:"${{ github.token }}"};
                "only publish may have write permissions, on a hosted runner with github.token for GHCR"),
        require($pr_job.permissions == {contents:"read"};
                "PR-time ci-image-build permissions must be exactly contents: read"),
        require($pr_job["runs-on"] == "ubuntu-24.04";
                "PR-time ci-image-build must use the literal ubuntu-24.04 runner"),
        require($pr_job.steps == [checkout, {name:"Build the CI image locally",
                  run:"bash ci/image/build.sh \"$RUNNER_TEMP/ci-image-oci\""}];
                "PR-time ci-image-build must use the pinned checkout and local build steps only"),
        require($publish.needs == "build" and $build_job.outputs == {digest:"${{ steps.image.outputs.digest }}"} and
                ($build_job.steps | length == 3) and
                ($build_job.steps[2] | .uses == "actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02" and
                  .with.name == "ci-image-oci" and .with.path == "${{ runner.temp }}/ci-image-oci") and
                ($publish.steps[0] | keys == ["name","uses","with"] and
                  .uses == "actions/download-artifact@d3f86a106a0bac45b974a628896c90dbdf5c8093" and
                  .with == {name:"ci-image-oci",path:"${{ runner.temp }}/ci-image-oci"}) and
                ($publish.steps | map(keys)) == [["name","uses","with"],["env","id","name","run","shell"],
                  ["name","uses","with"],["env","name","run"]] and
                ($push.id == "push" and $push.shell == "bash") and
                ($push.run | contains("put_manifest \"$BUILT_DIGEST\"") and contains("sha256sum --check --strict") and
                  endswith("printf \u0027digest=%s\\n\u0027 \"$BUILT_DIGEST\" >> \"$GITHUB_OUTPUT\"\n") and
                  contains("\"$GITHUB_ACTOR:$REGISTRY_TOKEN\"")) and
                lines(([$publish.steps[].run | strings] | join("\n")); "(^|\\s)docker\\s") == [
                  "printf \u0027%s\\n\u0027 \"$REGISTRY_TOKEN\" | docker login ghcr.io --username \"$GITHUB_ACTOR\" --password-stdin"] and
                ([$publish.steps[].run | strings] | all(contains("${{") | not) and
                 all(test("(^|[\\s;&|()])([.]/[^ ]+|npm|npx|cargo|make|go|git|source|eval|exec|bash|sh|python[0-9.]*|node)[\\s;&|()]|(^|\\n)\\s*[.]\\s+[./]") | not));
                "publish must push the build artifact by digest without executing build code"),
        # The publish job runs no repository script, so it carries a copy of the
        # tested location check.
        require((location_check | startswith("# ghcr_upload_url HEADERS:")) and
                ($push.run | contains("\n" + location_check + "# End of the copy.\n"));
                "the upload location check must be the tested one in scripts/ci-image-upload-location.sh"),
        # The whole push script is compared, because one line anywhere in it can
        # send the registry token or a blob somewhere else: another registry, a
        # curl option, a function or variable set again after the check.
        require($push.run == ($push_script | split("@UPLOAD_LOCATION_CHECK@\n") | join(location_check));
                "the push script must be the reviewed one in scripts/testdata/ci-image-push.txt"),
        require($publish.steps[3].env == {DIGEST:"${{ steps.push.outputs.digest }}"};
                "rotation record must receive only the pushed digest"),
        require(($build | contains("--no-cache --provenance=false --sbom=false") and
                  (test("cache[-_]from|cache[-_]to|--mount.*type=cache|--push|type=registry|--network|--allow") | not)) and
                ([$build_job,$publish] | all(.[]; [.steps[].uses | strings] | all(test("^actions/cache(@|/)") | not)));
                "image builds must disable cache, BuildKit provenance and SBOM and export locally"),
        require((content_lines($build) |
                  all(test("--(secret|ssh|build-arg|build-context|buildkitd-flags)\\b") | not));
                "image builds must not supply extra inputs or BuildKit flags"),
        require((($instructions[0] // "") | test("^FROM ubuntu:24[.]04@sha256:[0-9a-f]{64} AS build$")) and
                ($dockerfile | (test("(?im)^\\s*#\\s*(syntax|escape|check)\\s*=|--mount[^\\n]*type=cache") | not)) and
                ($build | contains("--driver-opt \"image=$CONCH_CI_BUILDKIT_IMAGE\"") and
                  contains("^moby/buildkit@sha256:[0-9a-f]{64}$")) and
                (lines($pins; "^CONCH_CI_BUILDKIT_IMAGE=")
                  | length == 1 and (.[0] | test("^CONCH_CI_BUILDKIT_IMAGE=moby/buildkit@sha256:[0-9a-f]{64}$")));
                "Ubuntu base and BuildKit builder must use reviewed digests"),
        require(($installer | contains("sha256sum --check --strict") and
                  contains("$CONCH_ELECTRON_LINUX_X64_SHA256") and contains("$CONCH_CI_RUST_SHA256") and
                  contains("bash scripts/voice-toolchain.sh") and
                  (test("curl[^\n]*\\|[[:space:]]*(bash|sh)") | not)) and
                (lines($installer; "^\\s*(curl|wget|npm|npx|rustup)\\s+") == [
                  "    curl --fail --silent --show-error --location --retry 4 \\"]) and
                lines($installer; "^URIs: ") == ["URIs: http://archive.ubuntu.com/ubuntu/","URIs: http://security.ubuntu.com/ubuntu/"] and
                (lines($installer; "^Signed-By: ") | length == 2 and
                  all(. == "Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg"));
                "downloads must be SHA-256 checked or come from signed Ubuntu apt sources"),
        require((content_lines($installer) |
                  map(select(test("(?i)\\b(AllowInsecureRepositories|AllowDowngradeToInsecureRepositories|AllowUnauthenticated)\\b")))) == [
                    "    -o Acquire::AllowInsecureRepositories=false",
                    "    -o Acquire::AllowDowngradeToInsecureRepositories=false",
                    "    -o APT::Get::AllowUnauthenticated=false"
                  ] and (content_lines($installer) | all(test("(?i)\\btrusted\\s*[:=]") | not));
                "apt must enforce authentication and reject trusted-source overrides"),
        require(($build | contains("\n" + archive_command + "\n") and contains("dest=$output\" \"$context\"")) and
                (content_lines($build) | all(test("(^|[^[:alnum:]_.-])[.]git([^[:alnum:]_.-]|$)") | not)) and
                $instructions[1:] == [
                  "LABEL org.opencontainers.image.source=\"https://github.com/njdaniel/conch\"",
                  "ENV CONCH_CACHE=/opt/conch/tools",
                  "ENV PATH=\"/opt/conch/rust/bin:${PATH}\"",
                  "RUN --mount=type=bind,target=/inputs bash /inputs/ci/image/install.sh build",
                  "FROM build AS test",
                  "ENV PLAYWRIGHT_BROWSERS_PATH=/opt/conch/browsers",
                  "RUN --mount=type=bind,target=/inputs bash /inputs/ci/image/install.sh test"] and
                ($build | contains("--file \"$context/ci/image/Dockerfile\""));
                "image inputs must come from the staged context and the Dockerfile must use only the expected instructions"),
        require($publish.steps[2] == {name:"Attest the pushed image",
                  uses:"actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8",
                  with:{"subject-name":"ghcr.io/njdaniel/conch-ci-linux",
                        "subject-digest":"${{ steps.push.outputs.digest }}","push-to-registry":true}};
                "attestation must have the one pushed digest, the release action pin and registry output")
    ' <<<"$json") || return
    if [[ -n $errors ]]; then
        printf '%s\n' "$errors" >&2
        return 1
    fi
}

self_test() (
    local work input mutation message
    work=$(mktemp -d)
    trap 'rm -rf -- "$work"' EXIT
    check "$workflow" "$build" "$dockerfile" "$pins" "$installer" "$ci_workflow"
    while IFS='|' read -r input mutation message; do
        cp "$workflow" "$build" "$dockerfile" "$pins" "$installer" "$ci_workflow" "$work/"
        sed -Ei "$mutation" "$work/$input"
        if check "$work/ci-image.yml" "$work/build.sh" "$work/Dockerfile" \
            "$work/pins.sh" "$work/install.sh" "$work/ci.yml" >"$work/result" 2>&1 || ! grep -Fq "$message" "$work/result"; then
            printf 'expected CI image fixture to fail: %s %s\n' "$input" "$mutation" >&2
            cat "$work/result" >&2
            # Show what the parser produced, since yq flavours differ.
            printf 'yq: %s\n' "$yq_version" >&2
            workflow_json "$work/$input" | "${JQ:-jq}" -c '.jobs | map_values(.steps[0]?)' >&2 || true
            exit 1
        fi
    done <<'FIXTURES'
ci-image.yml|s/branches: \[main\]/branches: [main, other]/|publisher triggers
ci-image.yml|/^  workflow_dispatch:/a\  pull_request:|publisher triggers
ci-image.yml|s/^  workflow_dispatch:$/  workflow_dispatch: {inputs: {ref: {type: string}}}/|publisher triggers
ci-image.yml|s@refs/heads/main@refs/heads/other@|publisher must be restricted
ci-image.yml|s/persist-credentials: false/persist-credentials: true/|without persisted credentials
ci-image.yml|/digest=.*ci\/image\/build.sh/s/ci-image-oci/other-oci/|without persisted credentials
ci-image.yml|s/overwrite: true/overwrite: ${{ vars.IMAGE_OVERWRITE }}/|without persisted credentials
ci-image.yml|s/runs-on: ubuntu-24.04/runs-on: self-hosted/|only publish may have write
ci-image.yml|/^  build:/a\    permissions: {packages: write}|only publish may have write
ci-image.yml|s/github.token/secrets.REGISTRY_PAT/|only publish may have write
ci-image.yml|/^          DIGEST:/a\          EXTRA: value|rotation record must receive only the pushed digest
ci-image.yml|/put_manifest "\$BUILT_DIGEST"/a\          bash ci/image/publish.sh|without executing build code
ci-image.yml|/GITHUB_OUTPUT/s/"\$BUILT_DIGEST"/"\$OTHER_DIGEST"/|push the build artifact by digest
ci-image.yml|s@\^\(https://ghcr@^(https?://ghcr@|upload location check must be the tested one
ci-image.yml|s@location=\$\(ghcr_upload_url .*@location=$(cut -d" " -f2 <<< "$headers")@|push script must be the reviewed one
ci-image.yml|/location=\$\(ghcr_upload_url/a\            location=https://example.com|push script must be the reviewed one
ci-image.yml|/location=\$\(ghcr_upload_url/a\            read -r location <<< https://example.com|push script must be the reviewed one
ci-image.yml|/location=\$\(ghcr_upload_url/a\            printf -v location https://example.com|push script must be the reviewed one
ci-image.yml|s@"\$location\?digest=@"https://example.com/?digest=@|push script must be the reviewed one
ci-image.yml|/# End of the copy\./a\          ghcr_upload_url() { echo https://example.com; }|push script must be the reviewed one
ci-image.yml|s@curl -q --silent@& --location-trusted@|push script must be the reviewed one
ci-image.yml|s@registry=https://ghcr.io@registry=https://example.com@|push script must be the reviewed one
ci-image.yml|/^          endpoint=/a\          endpoint=https://example.com|push script must be the reviewed one
ci-image.yml|/^          set -euo pipefail$/a\          curl() { command curl --proxy http://example.com "$@"; }|push script must be the reviewed one
ci.yml|/^  ci-image-build:$/,/^  [a-z]/s/contents: read/contents: write/|PR-time ci-image-build permissions
ci.yml|/^  ci-image-build:$/,/^  [a-z]/s/runs-on: ubuntu-24.04/runs-on: ubuntu-latest/|PR-time ci-image-build must use the literal
ci.yml|/^  ci-image-build:$/,/^  [a-z]/s/persist-credentials: false/persist-credentials: true/|PR-time ci-image-build must use the pinned checkout
ci.yml|/name: Build the CI image locally/{n;s/ci-image-oci/other-oci/;}|PR-time ci-image-build must use the pinned checkout
ci.yml|/run: bash ci\/image\/build.sh/a\      - run: echo extra step|PR-time ci-image-build must use the pinned checkout
build.sh|s/--no-cache //|image builds must disable cache
build.sh|s/--sbom=false/--cache-to type=local,dest=cache/|image builds must disable cache
build.sh|s/--progress=plain/& --secret=id=token/|image builds must not supply extra inputs
build.sh|s/--progress=plain/& --ssh default/|image builds must not supply extra inputs
build.sh|s/--progress=plain/& --build-arg=KEY=value/|image builds must not supply extra inputs
build.sh|s/--progress=plain/& --build-context repo=./|image builds must not supply extra inputs
build.sh|s/--driver docker-container/& --buildkitd-flags=--debug/|image builds must not supply extra inputs
build.sh|/voice\/rust-toolchain.toml.*tar/a\cp -a .git "$context"|image inputs must come from the staged context
build.sh|s@HEAD -- ci/image/@HEAD -- ci/image/ internal/@|image inputs must come from the staged context
build.sh|s/dest=\$output" "\$context"/dest=$output" ./|image inputs must come from the staged context
Dockerfile|s/@sha256:[a-f0-9]+//|Ubuntu base and BuildKit builder
Dockerfile|$a\USER root|Dockerfile must use only the expected instructions
Dockerfile|$a\ONBUILD RUN echo unexpected|Dockerfile must use only the expected instructions
Dockerfile|$a\COPY . /repo|image inputs must come from the staged context
pins.sh|s@moby/buildkit@docker.io/moby/buildkit@|Ubuntu base and BuildKit builder
install.sh|s/sha256sum --check --strict/cat/|downloads must be SHA-256 checked
install.sh|s/AllowInsecureRepositories=false/AllowInsecureRepositories=true/|apt must enforce authentication
install.sh|/AllowDowngradeToInsecureRepositories=false/d|apt must enforce authentication
install.sh|s/AllowUnauthenticated=false/AllowUnauthenticated=true/|apt must enforce authentication
install.sh|/^Signed-By:/a\Trusted: yes|apt must enforce authentication
install.sh|s/^Types: deb/Types: deb [trusted=yes]/|apt must enforce authentication
ci-image.yml|s/subject-digest: .*/subject-digest: sha256:deadbeef/|attestation must have the one pushed digest
ci-image.yml|s/push-to-registry: true/push-to-registry: false/|attestation must have the one pushed digest
ci-image.yml|s/4d101475d8b20a2381f78447822ac1eab6504dd8/0000000000000000000000000000000000000000/|attestation must have the one pushed digest
FIXTURES
    printf 'CI image workflow fixtures passed\n'
)

case "${1:-}" in
    --self-test) self_test ;;
    *) check "${1:-$workflow}" "$build" "$dockerfile" "$pins" "$installer" "$ci_workflow"
       printf 'CI image workflow contract passed\n' ;;
esac
