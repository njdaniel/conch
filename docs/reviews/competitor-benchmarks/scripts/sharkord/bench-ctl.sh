#!/bin/bash
# Inside bench3013-sharkord, as root: wipe | start | health for B1 (issue #2141).
# One variant ("full"): voice (mediasoup) is built into the one server process.
# Health: the server's own GET /healthz on 4991 answers {"status":"ok"}.
set -uo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
cd /home/bench/sharkord || exit 1
case "$1" in
  wipe)
    docker compose down -v --timeout 130 >/dev/null 2>&1
    rm -rf data
    ;;
  start)
    docker compose up -d >/dev/null 2>&1
    ;;
  health)
    curl -s --max-time 2 http://127.0.0.1:4991/healthz | grep -q '"status":"ok"'
    ;;
  *) exit 2 ;;
esac
