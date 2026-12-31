#!/usr/bin/env bash
# The check on the upload location that GHCR hands to the CI image publisher
# (issue #2626). The registry token is sent to that location, so it must lie
# in this one image's upload area on ghcr.io.
#
# This file only defines functions. The publish job has no checkout and runs no
# repository script (#2519, condition 3), so .github/workflows/ci-image.yml
# carries a copy of everything below the first empty line.
# scripts/ci-image-workflow-check.sh fails when the two differ, and
# scripts/ci-image-upload-location-test.sh tests this file.

# ghcr_upload_url HEADERS: print the URL to upload a blob to, from the response
# headers of GHCR's POST .../blobs/uploads/. Anything unexpected is refused,
# with only its shape on stderr.
#
# GHCR answers with a relative "/v2/<image>/blobs/upload/<number>.<uuid>":
# "upload", not the "uploads" that the OCI distribution spec calls common.
# Until mid-2026 the id was the UUID alone. An absolute URL and "uploads" are
# allowed by the spec and stay inside the same area.
ghcr_upload_url() {
    local LC_ALL=C location
    local id='([0-9]{1,10}\.)?[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}'
    location=$(awk 'tolower($0) ~ /^location:/ {
        sub(/^[^:]*:[ \t]*/, ""); sub(/[ \t\r]+$/, ""); print }' <<< "$1")
    if [[ $location =~ ^(https://ghcr\.io)?/v2/njdaniel/conch-ci-linux/blobs/uploads?/$id$ ]]; then
        printf 'https://ghcr.io%s\n' "${location#https://ghcr.io}"
        return
    fi
    printf 'Unexpected GHCR upload location: %s\n' "$(ghcr_location_shape "$location")" >&2
    return 1
}

# ghcr_location_shape LOCATION: describe a location without its upload id,
# query values, user info or fragment, which can be secret.
ghcr_location_shape() {
    local LC_ALL=C rest=$1 scheme=none host=none path='' query=none extra='' part more
    if [[ -z $rest ]]; then echo 'empty'; return; fi
    if [[ $rest == *$'\n'* ]]; then echo 'more than one Location header'; return; fi
    if [[ $rest == *'#'* ]]; then extra+=', with a fragment'; rest=${rest%%'#'*}; fi
    if [[ $rest == *'?'* ]]; then
        query='' more="${rest#*'?'}&" rest=${rest%%'?'*}
        while [[ -n $more ]]; do
            part=${more%%&*} more=${more#*&}
            if [[ $part =~ ^[A-Za-z_-]{1,32}= ]]; then part=${part%%=*}; else part=$(ghcr_text_shape "$part"); fi
            query+="${query:+ }$part"
        done
    fi
    if [[ $rest =~ ^([A-Za-z][A-Za-z0-9+.-]*):// ]]; then
        scheme=${BASH_REMATCH[1]} rest=${rest#*:}
        if [[ $scheme != http && $scheme != https ]]; then scheme=other; fi
    fi
    if [[ $rest == //* ]]; then
        rest=${rest#//} host=${rest%%/*} rest=${rest#"${rest%%/*}"}
        if [[ $host == *@* ]]; then extra+=', with user info'; host=${host##*@}; fi
        if ! [[ $host =~ ^[A-Za-z0-9.-]{1,100}(:[0-9]{1,5})?$ ]]; then host=$(ghcr_text_shape "$host"); fi
    fi
    more="$rest/"
    while [[ -n $more ]]; do
        part=${more%%/*} more=${more#*/}
        case $part in
            '' | . | .. | v2 | njdaniel | conch-ci-linux | blobs | upload | uploads | manifests) ;;
            *) part=$(ghcr_text_shape "$part") ;;
        esac
        path+="$part${more:+/}"
    done
    part="scheme $scheme, host $host, path ${path:-none}, query keys ${query:-none}$extra"
    printf '%s\n' "${part:0:600}"
}

# ghcr_text_shape TEXT: its length and the kinds of characters in it.
ghcr_text_shape() {
    local LC_ALL=C text=$1 kinds='' mark
    if [[ $text == *[0-9]* ]]; then kinds+=' 0-9'; fi
    if [[ $text == *[a-f]* ]]; then kinds+=' a-f'; fi
    if [[ $text == *[g-z]* ]]; then kinds+=' g-z'; fi
    if [[ $text == *[A-Z]* ]]; then kinds+=' A-Z'; fi
    for mark in . _ - '~' = + : % @ ','; do
        if [[ $text == *"$mark"* ]]; then kinds+=" $mark"; fi
    done
    if [[ $text == *[!0-9A-Za-z._~=+:%@,-]* ]]; then kinds+=' other'; fi
    printf '<%d characters:%s>' "${#text}" "$kinds"
}
