#!/bin/bash
# Destructive: for a disposable bench3013-* VM only. Refuses to run anywhere else.
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
# Inside bench3013-fluxer: N Fluxer instances per docs operator/multiple-instances.mdx
# (own folder, project name, data volume and port; proxy edge mode), each on plain HTTP at
# http://127.0.0.1:81NN (loopback; requirements.mdx: browsers keep features on 127.0.0.1).
# Voice and search off on every instance (B9 needs neither; Conch's ten run without LiveKit).
# usage: fluxer-multi.sh up N | down N
set -euo pipefail
cmd=$1; n=${2:-10}
IMAGE=ghcr.io/fluxerapp/fluxer:2026.1217.10828
for i in $(seq 0 $((n - 1))); do
  port=$((8101 + i)); d=/home/bench/fx/fx$i
  if [ "$cmd" = up ]; then
    mkdir -p "$d"
    cat > "$d/compose.yaml" <<EOF
name: fx$i
services:
  fluxer:
    image: $IMAGE
    restart: unless-stopped
    stop_grace_period: 130s
    env_file: fluxer.env
    environment:
      FLUXER_INSTALL_METHOD: compose
    ports:
      - "127.0.0.1:$port:8080"
    volumes:
      - fluxer-data:/var/lib/fluxer
volumes:
  fluxer-data:
    name: fx$i-data
EOF
    cat > "$d/fluxer.env" <<EOF
FLUXER_DOMAIN=127.0.0.1
FLUXER_PUBLIC_ORIGIN=http://127.0.0.1:$port
FLUXER_PUBLIC_SCHEME=http
FLUXER_PUBLIC_PORT=$port
FLUXER_EDGE_MODE=proxy
FLUXER_SEARCH_ENGINE=none
FLUXER_LIVEKIT_ENABLED=false
EOF
    (cd "$d" && docker compose up -d --quiet-pull 2>&1 | tail -1)
  else
    (cd "$d" && docker compose down -v --timeout 130 2>&1 | tail -1) || true
  fi
done
