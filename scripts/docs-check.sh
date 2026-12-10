#!/usr/bin/env bash
# The offline documentation gate. --external also reports HTTP HEAD failures
# without affecting the exit status of the offline checks.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
exec python3 "$here/docs-check.py" "$@"
