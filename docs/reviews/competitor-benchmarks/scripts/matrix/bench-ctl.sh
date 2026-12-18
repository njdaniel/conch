#!/bin/bash
# Inside bench3013-matrix, as root: wipe | start | health for B1 (issue #2141).
#   min    : Synapse + PostgreSQL + Element Web + Caddy
#   full   : min + MatrixRTC backend (LiveKit + lk-jwt-service), TURN off and
#            use_external_ip false, as Conch's LiveKit here
#   sqlite : Synapse on its default SQLite + Element Web + Caddy (not for production,
#            per Synapse's docs; measured because it is the closest to Conch's shape)
# Wipe = fresh install: database (PostgreSQL data or homeserver.db) and media store go;
# the generated config and signing key stay, as Conch keeps its env file.
# Health: GET /_matrix/client/versions through Caddy answers 200 and Element Web's / does;
# full also needs LiveKit's http://127.0.0.1:7880 and lk-jwt-service's /healthz (through
# Caddy) to answer 200.
set -uo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
cd /home/bench/matrix || exit 1
R="--resolve matrix.bench.internal:443:10.0.2.15"
H=https://matrix.bench.internal
code() { curl -sk -o /dev/null -w '%{http_code}' --max-time 2 $R "$1"; }
case "$1" in
  wipe)
    COMPOSE_PROFILES=pg,rtc SYNAPSE_CONFIG=homeserver-pg.yaml docker compose --env-file secrets.env down -v --timeout 130 >/dev/null 2>&1
    rm -rf pgdata conf/homeserver.db conf/homeserver.db-* conf/media_store
    case "$2" in
      min) p=pg; c=homeserver-pg.yaml ;;
      full) p=pg,rtc; c=homeserver-rtc.yaml ;;
      sqlite) p=; c=homeserver-sqlite.yaml ;;
      *) exit 2 ;;
    esac
    { cat secrets.env; echo "COMPOSE_PROFILES=$p"; echo "SYNAPSE_CONFIG=$c"; } > .env
    chmod 0600 .env
    ;;
  start)
    docker compose up -d >/dev/null 2>&1
    ;;
  health)
    [ "$(code $H/_matrix/client/versions)" = 200 ] || exit 1
    [ "$(code $H/)" = 200 ] || exit 1
    if [ "$2" = full ]; then
      [ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:7880)" = 200 ] || exit 1
      [ "$(code $H/livekit/jwt/healthz)" = 200 ] || exit 1
    fi
    ;;
  *) exit 2 ;;
esac
