#!/usr/bin/env python3
"""Idle CPU per component (% of one core over each 10-minute idle window, median over
repetitions) from a b1-<product>-all.jsonl (issue #2141).

usage: b1-component-cpu.py <b1-product-all.jsonl> [...]
"""
import json
import statistics
import sys
from collections import defaultdict

for path in sys.argv[1:]:
    runs = defaultdict(list)
    cur = None
    for line in open(path):
        d = json.loads(line)
        if d["kind"] == "meta":
            cur = (d["product"], d["variant"], d["rep"])
        elif d["kind"] == "sample":
            runs[cur].append(d)
    per = defaultdict(list)
    for (p, v, rep), ss in runs.items():
        first, last = ss[0], ss[-1]
        dur = last["t"] - first["t"]
        for name in last["groups"]:
            a, b = first["groups"].get(name), last["groups"].get(name)
            if a and b and dur:
                per[(p, v, name)].append((b["cpu_usec"] - a["cpu_usec"]) / 1e6 / dur * 100)
    for (p, v, n), xs in sorted(per.items()):
        print(f"{p},{v},{n},{len(xs)},{round(statistics.median(xs), 3)}")
