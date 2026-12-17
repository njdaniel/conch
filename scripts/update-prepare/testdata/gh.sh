#!/usr/bin/env bash
# A fake gh for update-prepare's tests. It answers only the three calls
# update-prepare makes, each with its exact argv, and fails like the real gh
# when an attestation does not match the pinned flags or the attested bytes.
#
# FIXTURE_DIR/release holds the release's attested files; FIXTURE_TAG is the
# released tag; FIXTURE_MODE selects a failure. Every call is appended to
# FIXTURE_DIR/gh-calls.
set -euo pipefail
[[ $GH_HOST = github.com && -z ${GH_REPO:-} && $GH_PROMPT_DISABLED = 1 ]]
release=$FIXTURE_DIR/release
mode=${FIXTURE_MODE:-valid}
printf '%s\n' "$*" >>"$FIXTURE_DIR/gh-calls"
if [[ $mode = gh-fails ]]; then
    echo 'HTTP 502: Bad Gateway (https://api.github.com/)' >&2
    exit 1
fi

case "$1 $2" in
    'release view')
        [[ $# = 7 && $3 = "$FIXTURE_TAG" && $4 = --repo && $5 = njdaniel/conch &&
            $6 = --json && $7 = tagName,isDraft,isImmutable ]]
        tag=$3 draft=false immutable=true
        [[ $mode != draft ]] || draft=true
        [[ $mode != mutable ]] || immutable=false
        [[ $mode != other-tag ]] || tag=v0.1.0-alpha.1
        if [[ $mode = no-immutable-field ]]; then
            printf '{"tagName":"%s","isDraft":%s}\n' "$tag" "$draft"
        else
            printf '{"tagName":"%s","isDraft":%s,"isImmutable":%s}\n' "$tag" "$draft" "$immutable"
        fi
        ;;
    'release download')
        [[ $3 = "$FIXTURE_TAG" && $4 = --repo && $5 = njdaniel/conch && $6 = --dir ]]
        dir=$7
        shift 7
        while [[ $# -gt 0 ]]; do
            [[ $1 = --pattern && $2 != */* && -f $release/$2 ]]
            if [[ $mode = missing-file && $2 = update-manifest.json ]]; then
                shift 2
                continue
            fi
            if [[ $mode = symlink && $2 = checksums.txt ]]; then
                ln -s -- "$release/$2" "$dir/$2"
            else
                cp -- "$release/$2" "$dir/$2"
            fi
            shift 2
        done
        [[ $mode != tamper-download ]] || printf ' ' >>"$dir/update-manifest.json"
        [[ $mode != extra-file ]] || printf 'extra\n' >"$dir/conchd_v0.1.0-alpha.33_linux_amd64"
        [[ $mode != directory ]] || mkdir "$dir/nested"
        ;;
    'attestation verify')
        signer=njdaniel/conch/.github/workflows/release.yml
        ref=refs/tags/$FIXTURE_TAG
        # The release's attestations were made by another workflow, or for
        # another ref: the real gh then refuses the pinned flags.
        [[ $mode != wrong-workflow ]] || signer=njdaniel/conch/.github/workflows/dev-artifacts.yml
        [[ $mode != wrong-ref ]] || ref=refs/heads/main
        file=$3 name=${3##*/}
        [[ $mode != "unattested-$name" ]]
        if ! [[ $# = 11 && $4 = --repo && $5 = njdaniel/conch && $6 = --signer-workflow &&
            $7 = "$signer" && $8 = --source-ref && $9 = "$ref" && ${10} = --format && ${11} = json ]]; then
            echo 'X Verification failed: no attestation matched the signer workflow and source ref' >&2
            exit 1
        fi
        if ! cmp -s -- "$file" "$release/$name"; then
            echo "X Verification failed: no attestation found for $name's digest" >&2
            exit 1
        fi
        sum=$(sha256sum <"$file")
        [[ $mode != wrong-subject ]] || name=another-file
        printf '[{"verificationResult":{"statement":{"subject":[{"name":"%s","digest":{"sha256":"%s"}}]}}}]\n' \
            "$name" "${sum%% *}"
        ;;
    *) printf 'unexpected gh fixture call: %s\n' "$*" >&2; exit 9 ;;
esac
