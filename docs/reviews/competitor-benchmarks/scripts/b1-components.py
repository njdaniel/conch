#!/usr/bin/env python3
"""Median idle PSS per component (container or service) for each product and variant,
from a b1-samples.csv written by b1-summarize.py (issue #2141).

usage: b1-components.py <b1-samples.csv> <out csv>
"""
import csv
import statistics
import sys
from collections import defaultdict

vals = defaultdict(list)
with open(sys.argv[1]) as f:
    for r in csv.DictReader(f):
        for part in r["groups"].split(";"):
            if not part:
                continue
            name, _, pss = part.partition(":pss=")
            vals[(r["product"], r["variant"], name)].append(float(pss))
        vals[(r["product"], r["variant"], "dockerd+containerd")].append(float(r["docker_daemons_pss_mib"]))
with open(sys.argv[2], "w", newline="") as f:
    w = csv.writer(f)
    w.writerow(["product", "variant", "component", "samples", "pss_mib_median"])
    for (p, v, n), xs in sorted(vals.items()):
        w.writerow([p, v, n, len(xs), round(statistics.median(xs), 1)])
        print(p, v, n, round(statistics.median(xs), 1))
