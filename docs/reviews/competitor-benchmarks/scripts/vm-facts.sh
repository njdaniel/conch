#!/bin/bash
# Inside a bench3013-* VM: the guest's own facts for the results (kernel, Docker,
# Compose, OS, vCPUs, memory), then the product's install footprint: the size of each
# image it runs and of its data after the last B1 repetition. No host detail.
# usage: vm-facts.sh <product>
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
P=$1
uname -r
docker --version
docker compose version
. /etc/os-release; echo "$PRETTY_NAME"
nproc
free -m | grep Mem
echo "--- install footprint"
if [ "$P" = conch ]; then
  ls -l /opt/conch/instances/alpha/current/conchd | awk '{printf "conchd binary bytes %s\n", $5}'
  dpkg-query -W -f='caddy package installed-size KiB ${Installed-Size} version ${Version}\n' caddy
  docker image ls --format 'image {{.Repository}}:{{.Tag}} {{.Size}}' | grep livekit
  sudo du -sk /var/lib/conch/alpha | awk '{printf "data dir KiB %s\n", $1}'
else
  cd /home/bench/$P
  for img in $(sudo docker compose --profile '*' config --images 2>/dev/null | sort -u); do
    sudo docker image inspect -f "image $img {{.Size}} bytes" "$img" 2>/dev/null
  done
  sudo du -sk --exclude=.git . | awk '{printf "project dir incl. data KiB %s\n", $1}'
fi
