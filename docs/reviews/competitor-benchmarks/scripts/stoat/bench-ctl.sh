#!/bin/bash
# Inside bench3013-stoat, as root: wipe | start | health for B1 (issue #2141).
# Stoat runs its official self-hosted Compose recipe from /home/bench/stoat, configured
# by its own generate_config.sh (built-in Caddy, video on, whitelabel assets) for the name
# stoat.bench.internal (VM /etc/hosts; Caddy issues .internal names from its local CA,
# no ACME). Benchmark deviation: LiveKit use_external_ip false (no STUN
# lookup to a third-party server), as on every product in this run.
# Only one variant: the recipe has no supported way to run without voice (LiveKit and
# voice-ingress are always in compose.yml), so "full" = the stock stack.
set -uo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
cd /home/bench/stoat || exit 1
case "$1" in
  wipe)
    docker compose down -v --timeout 130 >/dev/null 2>&1
    rm -rf data
    ;;
  start)
    docker compose up -d >/dev/null 2>&1
    ;;
  health)
    # The API root answers with its build/feature document; the web app answers at /.
    R="--resolve stoat.bench.internal:443:10.0.2.15"
    api=$(curl -sk --max-time 2 $R https://stoat.bench.internal/api/) || exit 1
    echo "$api" | grep -q '"revolt"' || exit 1
    [ "$(curl -sk -o /dev/null -w '%{http_code}' --max-time 2 $R https://stoat.bench.internal/)" = 200 ] || exit 1
    ;;
  *) exit 2 ;;
esac
