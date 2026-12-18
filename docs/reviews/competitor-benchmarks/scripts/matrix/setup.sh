#!/bin/bash
# Inside bench3013-matrix, as the bench user, in /home/bench/matrix (compose.yaml and
# bench-ctl.sh already copied there): generate Synapse's config with its own `generate`
# command, derive the PostgreSQL and MatrixRTC variants, and write Element Web's config,
# the Caddyfile and LiveKit's settings. Secrets are generated here and stay in the VM.
# Issue #2141.
set -euo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
cd /home/bench/matrix
D=matrix.bench.internal
grep -q "$D" /etc/hosts || echo "10.0.2.15 $D" | sudo tee -a /etc/hosts >/dev/null
PG=$(openssl rand -hex 24); LK_KEY=API$(openssl rand -hex 6); LK_SECRET=$(openssl rand -hex 32)
umask 077
printf 'PG_PASSWORD=%s\nLK_KEY=%s\nLK_SECRET=%s\n' "$PG" "$LK_KEY" "$LK_SECRET" > secrets.env
umask 022
mkdir -p conf
# Synapse's documented first step: generate homeserver.yaml, the log config and the
# signing key. Defaults kept (SQLite, report_stats no).
docker run --rm -e SYNAPSE_SERVER_NAME=$D -e SYNAPSE_REPORT_STATS=no -v "$PWD/conf:/data" \
  matrixdotorg/synapse:v1.167.1@sha256:7349ce7195d8154b9aa1ba683cbae695d94b8eae172819bd3b372b94f2eb0550 generate >/dev/null
sudo chown -R 991:991 conf
sudo cp conf/homeserver.yaml conf/homeserver-sqlite.yaml
# PostgreSQL variant: the database block from Synapse's postgres docs.
sudo python3 -I - "$PG" <<'EOF'
import re, sys
pg = sys.argv[1]
s = open("conf/homeserver.yaml").read()
db = ("database:\n  name: psycopg2\n  args:\n    user: synapse\n    password: %s\n    dbname: synapse\n"
      "    host: postgres\n    cp_min: 5\n    cp_max: 10\n" % pg)
s = re.sub(r"database:\n(  .*\n)+", db, s)
open("conf/homeserver-pg.yaml", "w").write(s)
# MatrixRTC (Element Call) settings from Element Call's self-hosting guide.
rtc = s + ("experimental_features:\n  msc3266_enabled: true\n  msc4222_enabled: true\n"
           "max_event_delay_duration: 24h\n")
open("conf/homeserver-rtc.yaml", "w").write(rtc)
EOF
sudo chown 991:991 conf/homeserver-*.yaml
sudo chmod 0600 conf/homeserver-*.yaml
cat > element-config.json <<EOF
{"default_server_config": {"m.homeserver": {"base_url": "https://$D", "server_name": "$D"}},
 "disable_guests": true, "show_labs_settings": false}
EOF
cat > Caddyfile <<EOF
$D {
	header /.well-known/matrix/* Content-Type application/json
	header /.well-known/matrix/* Access-Control-Allow-Origin *
	respond /.well-known/matrix/server \`{"m.server":"$D:443"}\`
	respond /.well-known/matrix/client \`{"m.homeserver":{"base_url":"https://$D"},"org.matrix.msc4143.rtc_foci":[{"type":"livekit","livekit_service_url":"https://$D/livekit/jwt"}]}\`
	handle_path /livekit/jwt/* {
		reverse_proxy lk-jwt:8080
	}
	handle_path /livekit/sfu/* {
		reverse_proxy host.docker.internal:7880
	}
	reverse_proxy /_matrix/* synapse:8008
	reverse_proxy /_synapse/client/* synapse:8008
	reverse_proxy element-web:80
}
EOF
cat > livekit.yaml <<EOF
port: 7880
rtc:
  tcp_port: 7881
  port_range_start: 50100
  port_range_end: 50200
  use_external_ip: false
turn:
  enabled: false
room:
  auto_create: false
keys:
  $LK_KEY: $LK_SECRET
EOF
chmod 0644 livekit.yaml
echo SETUP-OK
