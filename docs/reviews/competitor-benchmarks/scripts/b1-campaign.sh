#!/bin/bash
# Host-side B1 campaign for one competitor (issue #2141, the #3013 method): 5 repetitions,
# a fresh Conch VM and the competitor's VM side by side (same host conditions for both),
# slot order reversed on even repetitions. Each slot pairs a Conch variant with a
# competitor variant ("-" = that VM sits idle in this slot).
# usage: BENCH_DIR=<scratch> b1-campaign.sh <competitor> "<conch>:<comp> <conch>:<comp> ..."
#   e.g. b1-campaign.sh stoat "min:- full:full"
# Host load (nproc, load1/5/15) is logged every 10 s for joining to every sample.
set -u
B=${BENCH_DIR:?set BENCH_DIR to a scratch directory for the run}
COMP=$1
SLOTS=$2
RAW=$B/raw/$COMP/b1
mkdir -p "$RAW"
"$B/scripts/host-load.sh" "$RAW/host-load.csv" &
hl=$!
trap 'kill $hl 2>/dev/null' EXIT
rev() { local out=""; for s in $1; do out="$s $out"; done; echo $out; }
for rep in 1 2 3 4 5; do
  if [ $((rep % 2)) -eq 1 ]; then order=$SLOTS; else order=$(rev "$SLOTS"); fi
  for slot in $order; do
    cv=${slot%%:*} xv=${slot##*:}
    echo "$(date -u +%FT%TZ) rep=$rep conch=$cv $COMP=$xv start"
    a="" b=""
    if [ "$cv" != "-" ]; then
      "$B/ssh.sh" conch "sudo python3 -I b1.py conch $cv $rep /home/bench/b1" > "$RAW/run-conch-$cv-$rep.log" 2>&1 &
      a=$!
    fi
    if [ "$xv" != "-" ]; then
      "$B/ssh.sh" comp "sudo python3 -I b1.py $COMP $xv $rep /home/bench/b1" > "$RAW/run-$COMP-$xv-$rep.log" 2>&1 &
      b=$!
    fi
    ra=- rb=-
    [ -n "$a" ] && { wait $a; ra=$?; }
    [ -n "$b" ] && { wait $b; rb=$?; }
    echo "$(date -u +%FT%TZ) rep=$rep conch=$cv $COMP=$xv done conch_rc=$ra ${COMP}_rc=$rb"
  done
done
"$B/ssh.sh" conch "cat /home/bench/b1/*.jsonl" > "$RAW/b1-conch-all.jsonl"
"$B/ssh.sh" comp "cat /home/bench/b1/*.jsonl" > "$RAW/b1-$COMP-all.jsonl"
echo "$(date -u +%FT%TZ) CAMPAIGN-DONE"
