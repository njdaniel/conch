#!/usr/bin/env bash
set -euo pipefail
[[ $# = 7 && $1 = issue && $2 = comment && $3 = 123 &&
    $4 = --repo && $5 = example/repo && $6 = --body-file && $7 = - ]]
cat
