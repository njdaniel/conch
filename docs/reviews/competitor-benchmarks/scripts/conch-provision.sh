#!/bin/bash
# Runs as root inside bench3013-conch. Installs conchd per docs/deploy.md steps 3-7,
# with these benchmark deviations (recorded in the results):
#  - binary built from main at a recorded SHA (not a release download/attestation);
#  - Caddy uses `tls internal` on the VM's private address (no public DNS/ACME);
#  - LiveKit runs the documented image digest and livekit.yaml with TURN off (no TURN cert),
#    matching Fluxer's bundled LiveKit, which gives clients no TURN server by default;
#  - no firewall.sh, no backups timer (not part of the idle footprint being compared);
#  - #2141: LiveKit use_external_ip false (no STUN lookup to a third-party server), the
#    same setting given to every competitor's LiveKit; deploy kit now at ops/deploy.
set -euo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
TAG=v0.1.0-bench.2141
SRC=/home/bench

# Caddy from its official apt repository (deploy.md step 2).
if ! command -v caddy >/dev/null; then
  apt-get install -y -q debian-keyring debian-archive-keyring apt-transport-https gnupg >/dev/null
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor --yes -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' > /etc/apt/sources.list.d/caddy-stable.list
  apt-get update -q >/dev/null
  apt-get install -y -q caddy >/dev/null
fi
systemctl disable --now caddy >/dev/null 2>&1 || true

# Step 3 prerequisites (deploy.md): the backup user and directory; conchd@.service
# hides /var/backups/conch and refuses to start without it.
id conch-backup >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin conch-backup
install -d -m 0700 -o conch-backup -g conch-backup /var/backups/conch

# Step 3: release store and instance pointer.
install -d -m 0755 /opt/conch/releases/$TAG /opt/conch/instances/alpha
install -m 0755 $SRC/conchd /opt/conch/releases/$TAG/conchd
install -m 0755 $SRC/conch /usr/local/bin/conch
ln -sfnT /opt/conch/releases/$TAG /opt/conch/instances/alpha/current

# Step 4: LiveKit key file and settings (TURN off, see header).
install -d -m 0755 /etc/conch
if [ ! -f /etc/conch/livekit-keys ]; then
  umask 077
  key=alpha-$(openssl rand -hex 4); secret=$(openssl rand -hex 32)
  echo "$key: $secret" > /etc/conch/livekit-keys
  umask 022
fi
sed -e '/^turn:/,$d' -e 's/use_external_ip: true/use_external_ip: false/' $SRC/deploy/livekit.yaml > /etc/conch/livekit.yaml
sed -e '/ExecStartPre=\/usr\/bin\/test -f/d' -e '/certificates\/acme-v02/d' $SRC/deploy/livekit.service > /etc/systemd/system/livekit.service
docker pull -q livekit/livekit-server:v1.13.7@sha256:6fd3b7088874c4d119160dd688798dfec852bc014786d392caad15f6f63912a3 >/dev/null

# Step 5: user and env file.
id conch-alpha >/dev/null 2>&1 || useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin conch-alpha
key=$(cut -d: -f1 /etc/conch/livekit-keys); secret=$(cut -d' ' -f2 /etc/conch/livekit-keys)
umask 077
cat > /etc/conch/alpha.env <<EOF
CONCHD_DATA=/var/lib/conch/alpha
CONCHD_LISTEN=127.0.0.1:8080
CONCHD_LIVEKIT_URL=wss://livekit.bench.test
CONCHD_LIVEKIT_API_URL=http://127.0.0.1:7880
CONCHD_LIVEKIT_ROOM_PREFIX=alpha-
CONCHD_LIVEKIT_API_KEY=$key
CONCHD_LIVEKIT_API_SECRET=$secret
CONCHD_TRUSTED_PROXIES=127.0.0.1/32,::1/128
CONCHD_TOTP_KEY=$(openssl rand -base64 32)
EOF
# The no-voice variant: same file without the LiveKit lines.
cp /etc/conch/alpha.env /etc/conch/alpha-voice.env
grep -v '^CONCHD_LIVEKIT' /etc/conch/alpha.env > /etc/conch/alpha-novoice.env
umask 022
chmod 0600 /etc/conch/alpha.env /etc/conch/alpha-novoice.env

# Step 7: units and Caddy.
cp "$SRC/deploy/conchd@.service" /etc/systemd/system/
cat > /etc/caddy/Caddyfile <<'EOF'
{
	admin unix//var/lib/caddy/admin.sock
}

https://10.0.2.15, alpha.bench.test {
	tls internal
	header Strict-Transport-Security "max-age=31536000"
	reverse_proxy 127.0.0.1:8080
}

livekit.bench.test {
	tls internal
	handle /rtc* {
		reverse_proxy 127.0.0.1:7880
	}
	handle {
		respond 404
	}
}
EOF
grep -q bench.test /etc/hosts || echo '10.0.2.15 alpha.bench.test livekit.bench.test' >> /etc/hosts
caddy validate --config /etc/caddy/Caddyfile >/dev/null 2>&1
systemctl daemon-reload
echo PROVISIONED
