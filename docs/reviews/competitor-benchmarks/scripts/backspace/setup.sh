#!/bin/bash
# Inside bench3013-backspace, as the bench user: fetch the v1.12.0 recipe and write the
# .env variants and livekit.yaml as install.sh does (non-interactive). Secrets are
# generated here and stay in the VM. Issue #2141.
set -euo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
cd /home/bench
git clone -q --branch v1.12.0 --depth 1 https://github.com/TheZwiss/backspace backspace
cd backspace
test "$(git rev-parse HEAD)" = 068c6a137c4a15e7702683070f08b79e209432f2
D=backspace.bench.internal
grep -q "$D" /etc/hosts || echo "10.0.2.15 $D" | sudo tee -a /etc/hosts >/dev/null
JWT=$(openssl rand -hex 32)
KEY=API$(openssl rand -hex 6)
SECRET=$(openssl rand -hex 32)
IMG="1.12.0@${BACKSPACE_DIGEST:?set BACKSPACE_DIGEST}"
umask 077
cat > env-min <<EOF
DOMAIN=$D
DEPLOY_MODE=allinone
PORT=3000
HOST=0.0.0.0
JWT_SECRET=$JWT
REGISTRATION_OPEN=true
MAX_UPLOAD_SIZE=104857600
BACKSPACE_IMAGE_TAG=$IMG
EOF
cp env-min env-full
cat >> env-full <<EOF
LIVEKIT_URL=wss://$D/livekit
LIVEKIT_API_KEY=$KEY
LIVEKIT_API_SECRET=$SECRET
COMPOSE_PROFILES=voice
EOF
cp env-min .env
umask 022
cat > livekit.yaml <<EOF
port: 7880

rtc:
  tcp_port: 7881
  port_range_start: 50000
  port_range_end: 60000
  use_external_ip: false

turn:
  enabled: false

keys:
  $KEY: $SECRET

room:
  auto_create: true
  empty_timeout: 300
  departure_timeout: 20

logging:
  level: info
EOF
chmod 0644 livekit.yaml
echo SETUP-OK
