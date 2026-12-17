#!/bin/bash
# Host-side B1 campaign: 5 repetitions x 2 variants, both VMs in parallel (same host
# conditions for both products), alternating variant order between repetitions.
# Host load (uptime, nproc) is logged every 10 s for joining to every sample.
set -u
B=${BENCH_DIR:?set BENCH_DIR to a scratch directory for the run}
RAW=$B/raw/b1
mkdir -p "$RAW"
(
  while :; do
    printf '%s,%s,%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$(nproc)" "$(cut -d' ' -f1-3 /proc/loadavg | tr ' ' ',')"
    sleep 10
  done
) >> "$RAW/host-load.csv" &
hl=$!
echo "$hl" > "$RAW/host-load.pid"
trap 'kill $hl 2>/dev/null' EXIT
for rep in 1 2 3 4 5; do
  if [ $((rep % 2)) -eq 1 ]; then order="min full"; else order="full min"; fi
  for v in $order; do
    echo "$(date -u +%FT%TZ) rep=$rep variant=$v start"
    "$B/ssh.sh" conch "sudo python3 -I b1.py conch $v $rep /home/bench/b1" > "$RAW/run-conch-$v-$rep.log" 2>&1 &
    a=$!
    "$B/ssh.sh" fluxer "sudo python3 -I b1.py fluxer $v $rep /home/bench/b1" > "$RAW/run-fluxer-$v-$rep.log" 2>&1 &
    b=$!
    wait $a; ra=$?
    wait $b; rb=$?
    echo "$(date -u +%FT%TZ) rep=$rep variant=$v done conch=$ra fluxer=$rb"
  done
done
for p in conch fluxer; do
  "$B/ssh.sh" $p "cat /home/bench/b1/*.jsonl" > "$RAW/b1-$p-all.jsonl"
done
echo "$(date -u +%FT%TZ) CAMPAIGN-DONE"
