#!/usr/bin/env bash
set -euo pipefail
[[ $GH_HOST = github.com && -z ${GH_REPO:-} && $GH_PROMPT_DISABLED = 1 ]]
release=$FIXTURE_DIR/release
seed_tag=v0.1.0-alpha.27
mode=${FIXTURE_MODE:-valid}
printf '%s\n' "$*" >>"$FIXTURE_DIR/gh-calls"

case "$1 $2" in
    'release download')
        [[ $4 = --repo && $5 = njdaniel/conch && $6 = --dir ]]
        case "$3" in
            "$seed_tag") release=$FIXTURE_DIR/seed ;;
            "$FIXTURE_TAG") ;;
            v0.1.0-alpha.28|v0.1.0-alpha.29) release=$FIXTURE_DIR/prior/$3 ;;
            *) exit 9 ;;
        esac
        dir=$7
        shift 7
        while [[ $# -gt 0 ]]; do
            [[ $1 = --pattern && $2 != */* ]]
            cp -- "$release/$2" "$dir/$2"
            shift 2
        done
        ;;
    'release view')
        [[ $# = 7 && $4 = --repo && $5 = njdaniel/conch && $6 = --json ]]
        [[ $7 = tagName || $7 = tagName,assets ]]
        case "$3" in
            "$seed_tag") cat "$FIXTURE_DIR/seed/release.json" ;;
            "$FIXTURE_TAG"|v0.1.0-alpha.28|v0.1.0-alpha.29)
                jq -n --arg tag "$3" '{tagName:$tag,assets:[{name:"release-evidence.json"},{name:"checksums.txt"}]}'
                ;;
            *) exit 9 ;;
        esac
        ;;
    'attestation verify')
        signer=njdaniel/conch/.github/workflows/release.yml
        ref=refs/tags/$FIXTURE_TAG
        if [[ $9 = "refs/tags/$seed_tag" ]]; then
            release=$FIXTURE_DIR/seed
            ref=refs/tags/$seed_tag
            [[ $mode != seed-unattested ]]
            [[ $mode != seed-wrong-ref ]] || ref=refs/tags/$FIXTURE_TAG
            [[ $mode != seed-wrong-workflow ]] || signer=njdaniel/conch/.github/workflows/dev-artifacts.yml
        elif [[ $9 = refs/tags/v0.1.0-alpha.28 || $9 = refs/tags/v0.1.0-alpha.29 ]]; then
            ref=$9
            release=$FIXTURE_DIR/prior/${9#refs/tags/}
            if [[ ${3##*/} = release-evidence.json && $9 = refs/tags/v0.1.0-alpha.28 ]]; then
                [[ $mode != prior-wrong-ref ]] || ref=refs/heads/main
                [[ $mode != prior-wrong-workflow ]] || signer=njdaniel/conch/.github/workflows/dev-artifacts.yml
            fi
        fi
        [[ $mode != wrong-workflow ]] || signer=njdaniel/conch/.github/workflows/dev-artifacts.yml
        [[ $mode != wrong-ref ]] || ref=refs/heads/main
        [[ $mode != invalid-attestation ]]
        [[ $mode != rollback-invalid-attestation || $9 != refs/tags/v0.1.0-alpha.28 || ${3##*/} != checksums.txt ]]
        [[ $# = 11 && $4 = --repo && $5 = njdaniel/conch && $6 = --signer-workflow &&
            $7 = "$signer" && $8 = --source-ref && $9 = "$ref" && ${10} = --format && ${11} = json ]]
        file=$3 name=${3##*/}
        cmp -s -- "$file" "$release/$name"
        sum=$(sha256sum <"$file")
        base= source_commit=
        if [[ $name = checksums.txt && -f $release/attested-base ]]; then
            read -r base <"$release/attested-base"
        fi
        if [[ $name = release-evidence.json && -f $release/attested-base-source ]]; then
            read -r source_commit <"$release/attested-base-source"
        elif [[ -f $release/attested-source ]]; then
            read -r source_commit <"$release/attested-source"
        fi
        [[ $mode != wrong-subject ]] || name=another-file
        jq -n --arg name "$name" --arg sum "${sum%% *}" --arg base "$base" --arg source "$source_commit" '
            [{verificationResult:{statement:{subject:(
                [{name:$name,digest:{sha256:$sum}}] +
                if $base == "" then [] else [{name:"release-evidence.json",digest:{sha256:$base}}] end
            )},signature:{certificate:{sourceRepositoryDigest:$source}}}}]'
        ;;
    'api --paginate')
        [[ $# = 4 && $3 = --slurp && $4 = 'repos/njdaniel/conch/releases?per_page=100' ]]
        cat "$FIXTURE_DIR/releases.json"
        ;;
    'api repos/njdaniel/conch/actions/runs/34')
        jq -e --arg mode "$mode" '
            if $mode == "matrix-commit" then .head_sha = ("0" * 40)
            elif $mode == "matrix-branch" then .head_branch = "main"
            elif $mode == "matrix-missing-branch" then del(.head_branch)
            elif $mode == "matrix-workflow" then .path = ".github/workflows/ci.yml"
            elif $mode == "matrix-event" then
                .event = "pull_request" | .head_branch = "other" | .head_repository.full_name = "some/fork"
            elif $mode == "matrix-conclusion" then .conclusion = "failure"
            elif $mode == "matrix-date" then .created_at = "2026-12-01T01:00:00Z"
            else . end
        ' "$FIXTURE_DIR/run.json"
        ;;
    'run download')
        [[ $* = 'run download 34 --repo njdaniel/conch --name compat-evidence --dir '* ]]
        [[ $mode != missing-matrix-artifact ]]
        dir=$9/$FIXTURE_TAG
        mkdir -p "$dir"
        jq -e --arg mode "$mode" '
            if $mode == "matrix-candidate" then .candidate = "v0.1.0-alpha.99"
            elif $mode == "matrix-source" then .candidate_source = "local build"
            elif $mode == "matrix-digest" then .artifacts[0].sha256 = ("0" * 64)
            elif $mode == "matrix-previous" then .previous |= reverse
            elif $mode == "matrix-incompatible" then .summary.incompatible = 1
            elif $mode == "matrix-missing-summary" then del(.summary.incompatible)
            elif $mode == "matrix-direction" then .pairs[0].checks[0].status = "fail"
            elif $mode == "matrix-missing-direction" then del(.pairs[0])
            else . end
        ' "$FIXTURE_DIR/matrix.json" >"$dir/compat-evidence.json"
        ;;
    *) printf 'unexpected gh fixture call: %s\n' "$*" >&2; exit 9 ;;
esac
