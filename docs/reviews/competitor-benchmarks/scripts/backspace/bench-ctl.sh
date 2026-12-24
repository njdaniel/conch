#!/bin/bash
# Inside bench3013-backspace, as root: wipe | start | health for B1 (issue #2141).
# Backspace v1.12.0 runs its own all-in-one docker-compose.yml (app + bundled Caddy;
# LiveKit under the "voice" profile) from /home/bench/backspace, with the .env and
# livekit.yaml its install.sh writes, for the name backspace.bench.internal (VM
# /etc/hosts; Caddy issues .internal names from its local CA, no ACME).
#   min:  no voice (install.sh's "voice disabled" .env);
#   full: COMPOSE_PROFILES=voice with LiveKit.
# Benchmark deviations, as on every product in this run: LiveKit use_external_ip false
# (no STUN lookup to a third-party server) and TURN off (as Conch's LiveKit here).
# Health: GET /api/health through Caddy answers 200 (what the image's HEALTHCHECK asks
# of the app directly); full also needs LiveKit's http://127.0.0.1:7880 to answer 200.
set -uo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
cd /home/bench/backspace || exit 1
R="--resolve backspace.bench.internal:443:10.0.2.15"
case "$1" in
  wipe)
    COMPOSE_PROFILES=voice docker compose down -v --timeout 130 >/dev/null 2>&1
    rm -rf data && mkdir -p data/uploads
    cp "env-$2" .env
    ;;
  start)
    docker compose up -d >/dev/null 2>&1
    ;;
  health)
    [ "$(curl -sk -o /dev/null -w '%{http_code}' --max-time 2 $R https://backspace.bench.internal/api/health)" = 200 ] || exit 1
    if [ "$2" = full ]; then
      [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:7880)" = 200 ] || exit 1
    fi
    ;;
  *) exit 2 ;;
esac
