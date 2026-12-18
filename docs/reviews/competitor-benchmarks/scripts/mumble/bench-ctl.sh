#!/bin/bash
# Inside bench3013-mumble, as root: wipe | start | health for B1 (issue #2141).
# One variant ("full"): Mumble is a voice server with text chat; voice cannot be off.
# Health: the server answers Mumble's documented UDP ping (the 12-byte legacy ping that
# server lists and clients send) on 127.0.0.1:64738 with its 24-byte reply.
set -uo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
cd /home/bench/mumble || exit 1
case "$1" in
  wipe)
    docker compose down -v --timeout 130 >/dev/null 2>&1
    rm -rf data && install -d -o 10000 -g 10000 data
    ;;
  start)
    docker compose up -d >/dev/null 2>&1
    ;;
  health)
    python3 -I -c '
import socket, struct, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.settimeout(1.0)
s.sendto(struct.pack(">iQ", 0, 2141), ("127.0.0.1", 64738))
try:
    d, _ = s.recvfrom(64)
except OSError:
    sys.exit(1)
sys.exit(0 if len(d) == 24 and struct.unpack(">Q", d[4:12])[0] == 2141 else 1)
'
    ;;
  *) exit 2 ;;
esac
