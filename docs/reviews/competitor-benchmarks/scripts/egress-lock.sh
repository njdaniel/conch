#!/bin/bash
# Inside a bench3013-* VM, as root: on | off | count. While "on", new connections from
# the VM or its containers to any public (non-private) address are rejected, so no
# product contacts a third-party service during the measurement (rule: no traffic to
# real third-party services beyond downloading software). Images and packages are
# fetched before it is turned on. "count" prints how many connection attempts were
# rejected: the product's own attempts to reach the internet while it ran.
# Applied the same way in every VM of the run, Conch's included.
set -uo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
# A chain that returns for private destinations and rejects the rest, counted by name.
setup() {
  local t=$1 chain=$2; shift 2
  $t -N "$chain" 2>/dev/null || $t -F "$chain"
  for net in "$@"; do $t -A "$chain" -d "$net" -j RETURN; done
  $t -A "$chain" -j REJECT
}
V4="10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 127.0.0.0/8 169.254.0.0/16"
V6="::1/128 fe80::/10 fc00::/7"
hooks() {
  iptables "$1" OUTPUT -m conntrack --ctstate NEW -j BENCH-EGRESS-VM
  iptables "$1" DOCKER-USER -m conntrack --ctstate NEW -j BENCH-EGRESS-CT
  ip6tables "$1" OUTPUT -m conntrack --ctstate NEW -j BENCH-EGRESS-VM6
}
case "$1" in
  on)
    hooks -D 2>/dev/null
    setup iptables BENCH-EGRESS-VM $V4
    setup iptables BENCH-EGRESS-CT $V4
    setup ip6tables BENCH-EGRESS-VM6 $V6
    hooks -I
    ;;
  off) hooks -D 2>/dev/null; true ;;
  count)
    iptables -nvxL BENCH-EGRESS-VM | awk '/REJECT/ {print "vm and host-network containers, rejected new connections:", $1}'
    iptables -nvxL BENCH-EGRESS-CT | awk '/REJECT/ {print "bridged containers, rejected new connections:", $1}'
    ip6tables -nvxL BENCH-EGRESS-VM6 | awk '/REJECT/ {print "vm ipv6, rejected new connections:", $1}'
    ;;
  *) exit 2 ;;
esac
