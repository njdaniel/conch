#!/bin/bash
# Inside a bench3013-* VM, as root: every 5 s, note which container (or the VM itself)
# holds a socket to a public (non-private) address, with protocol and peer port, in
# /root/egress-watch.log. Used to check that idle products talk to no third party.
set -uo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
while :; do
  {
    ss -tunH | sed 's/^/vm /'
    for id in $(docker ps -q 2>/dev/null); do
      n=$(docker inspect -f '{{.Name}}' "$id"); pid=$(docker inspect -f '{{.State.Pid}}' "$id")
      nsenter -t "$pid" -n ss -tunH 2>/dev/null | sed "s#^#${n#/} #"
    done
  } | python3 -I -c '
import ipaddress, sys, time
for line in sys.stdin:
    f = line.split()
    if len(f) < 7:
        continue
    host, _, port = f[6].rpartition(":")
    try:
        ip = ipaddress.ip_address(host.strip("[]").split("%")[0])
    except ValueError:
        continue
    if ip.is_global:
        print(time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), f[0], f[1], f[2], "peer-port", port, "public", flush=True)
' >> /root/egress-watch.log
  sleep 5
done
