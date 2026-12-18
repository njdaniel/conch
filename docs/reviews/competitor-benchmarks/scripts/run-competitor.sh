#!/bin/bash
# Host side, one competitor end to end (issue #2141): create a fresh bench3013-conch VM
# and a bench3013-<competitor> VM from the same recipe, provision both, smoke-test,
# turn the egress lock on, run the B1 campaign, collect facts and egress counts, then
# destroy both VMs and their disks. Never touches any VM not named bench3013-*.
# usage: BENCH_DIR=<scratch> run-competitor.sh <competitor> "<slots>"
# BENCH_DIR holds: img/ (the verified cloud image), keys/id_bench(.pub) (a per-run SSH
# key), build/ (conchd, conch, and ops/deploy copied as deploy/), scripts/ (this folder),
# and two local helpers: ssh.sh <conch|comp> <cmd> and scp.sh <conch|comp> <args>, which
# run ssh/scp as user bench to 127.0.0.1 port 2241 (Conch VM) or 2242 (competitor VM)
# with that key. Stoat was run step by step with the same scripts before this existed.
set -uo pipefail
B=${BENCH_DIR:?}
C=$1 SLOTS=$2
S=$B/scripts
OUT=$B/raw/$C
mkdir -p "$OUT"
log() { echo "$(date -u +%FT%TZ) $*"; }
die() { log "FAIL $*"; exit 1; }
ssh_() { "$B/ssh.sh" "$@"; }
scp_() { "$B/scp.sh" "$@"; }

log "create VMs"
"$S/create-vm.sh" bench3013-conch 12 13 2241 2>&1 | grep -v WARNING || die create-conch
"$S/create-vm.sh" "bench3013-$C" 14 15 2242 2>&1 | grep -v WARNING || die "create-$C"
for i in $(seq 1 120); do
  ssh_ conch test -f /var/lib/bench3013-ready 2>/dev/null && ssh_ comp test -f /var/lib/bench3013-ready 2>/dev/null && break
  sleep 10
done
ssh_ comp test -f /var/lib/bench3013-ready || die "VMs not ready"
[ "$(ssh_ comp hostname)" = "bench3013-$C" ] || die "competitor VM hostname"
log "VMs ready"

log "provision conch"
scp_ conch -r "$B/build/conchd" "$B/build/conch" "$B/build/deploy" "$S/b1.py" "$S/conch-provision.sh" \
  "$S/vm-prep.sh" "$S/egress-lock.sh" "$S/vm-facts.sh" bench@127.0.0.1: || die scp-conch
ssh_ conch "sudo bash vm-prep.sh && sudo bash conch-provision.sh" 2>&1 | tail -1 | grep -q PROVISIONED || die provision-conch

log "set up $C"
scp_ comp "$S/b1.py" "$S/vm-prep.sh" "$S/egress-lock.sh" "$S/vm-facts.sh" bench@127.0.0.1: || die scp-comp
ssh_ comp "sudo bash vm-prep.sh >/dev/null && mkdir -p $C" || die prep-comp
scp_ comp "$S/$C"/* "bench@127.0.0.1:$C/" || die scp-comp-files
case "$C" in
  backspace)
    ssh_ comp "cd /home/bench && mv backspace bs-files && BACKSPACE_DIGEST=sha256:ff07cd5fa43154eda2ef415c5d4f27bf89be5ce093947d6aa346b411a8b3416f bash bs-files/setup.sh && cp bs-files/bench-ctl.sh backspace/ && chmod +x backspace/bench-ctl.sh && rm -rf bs-files" | grep -q SETUP-OK || die setup
    ssh_ comp "cd backspace && cp env-full .env && sudo docker compose pull -q 2>&1 | tail -2; cp env-min .env" ;;
  matrix)
    ssh_ comp "cd matrix && chmod +x bench-ctl.sh && bash setup.sh" | grep -q SETUP-OK || die setup
    ssh_ comp "cd matrix && sudo COMPOSE_PROFILES=pg,rtc SYNAPSE_CONFIG=homeserver-pg.yaml docker compose --env-file secrets.env pull -q 2>&1 | tail -2" ;;
  *)
    ssh_ comp "cd $C && chmod +x bench-ctl.sh && sudo docker compose pull -q 2>&1 | tail -2" ;;
esac
# Conch's LiveKit image is pulled by conch-provision.sh.

log "smoke"
ssh_ conch "sudo B1_DURATION=0 python3 -I b1.py conch full 0 /home/bench/smoke && sudo B1_DURATION=0 python3 -I b1.py conch min 0 /home/bench/smoke" || die smoke-conch
for v in $(for s in $SLOTS; do echo "${s##*:}"; done | grep -v '^-$' | sort -u); do
  timeout 1200 "$B/ssh.sh" comp "sudo B1_DURATION=0 python3 -I b1.py $C $v 0 /home/bench/smoke" || die "smoke $C $v"
done
ssh_ conch "grep -h healthy /home/bench/smoke/*.jsonl" > "$OUT/smoke-conch.txt"
ssh_ comp "grep -h healthy /home/bench/smoke/*.jsonl" > "$OUT/smoke-$C.txt"
ssh_ conch "sudo rm -rf /home/bench/smoke /home/bench/b1"; ssh_ comp "sudo rm -rf /home/bench/smoke /home/bench/b1"

log "egress lock on"
ssh_ conch "sudo bash egress-lock.sh on" && ssh_ comp "sudo bash egress-lock.sh on" || die egress-lock

log "campaign"
BENCH_DIR=$B "$S/b1-campaign.sh" "$C" "$SLOTS" > "$OUT/b1-campaign.log" 2>&1
mkdir -p "$OUT/b1" && mv "$OUT/b1-campaign.log" "$OUT/b1/campaign.log"
grep -q CAMPAIGN-DONE "$OUT/b1/campaign.log" || log "campaign did not finish cleanly"

log "collect"
ssh_ conch "sudo bash egress-lock.sh count" > "$OUT/egress-conch.txt"
ssh_ comp "sudo bash egress-lock.sh count" > "$OUT/egress-$C.txt"
ssh_ conch "sudo bash vm-facts.sh conch" > "$OUT/conch-vm-facts.txt" 2>&1
ssh_ comp "sudo bash vm-facts.sh $C" > "$OUT/$C-vm-facts.txt" 2>&1
ssh_ comp "sudo docker images --digests --format '{{.Repository}}:{{.Tag}} {{.Digest}} {{.Size}}'" > "$OUT/$C-images.txt"
ssh_ conch "sudo docker images --digests --format '{{.Repository}}:{{.Tag}} {{.Digest}} {{.Size}}'" > "$OUT/conch-images.txt"

log "destroy"
"$S/destroy-vm.sh" "bench3013-$C"
"$S/destroy-vm.sh" bench3013-conch
log "DONE $C"
