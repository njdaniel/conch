#!/bin/bash
# Appends "utc,nproc,load1,load5,load15" every 10 s to the file named in $1.
while :; do
  printf '%s,%s,%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$(nproc)" "$(cut -d' ' -f1-3 /proc/loadavg | tr ' ' ,)" >> "$1"
  sleep 10
done
