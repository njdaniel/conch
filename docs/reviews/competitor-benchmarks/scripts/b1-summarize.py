#!/usr/bin/env python3
"""Summarise B1 raw JSONL into flat CSVs (issue #3013; generalised for #2141).

usage: b1-summarize.py <raw dir> <out dir> <competitor>
Reads b1-conch-all.jsonl, b1-<competitor>-all.jsonl and host-load.csv from <raw dir>.
Writes b1-samples.csv (every sample, with the host load nearest in time),
b1-runs.csv (one row per product/variant/repetition) and b1-summary.csv
(median and p95 over repetitions). Product memory = sum over the product's own
cgroups (Conch: conchd + Caddy [+ LiveKit container]; competitor: every container of
its Compose project);
dockerd/containerd are reported separately on both sides.
"""
import csv
import json
import os
import statistics
import sys
from datetime import datetime, timezone

RAW, OUT, COMP = sys.argv[1], sys.argv[2], sys.argv[3]
PRODUCTS = ("conch", COMP)
VARIANTS = ("min", "full", "sqlite")
MiB = 1 << 20


def ts(s):
    return datetime.strptime(s, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()


host = []
with open(os.path.join(RAW, "host-load.csv")) as f:
    for row in csv.reader(f):
        host.append((ts(row[0]), int(row[1]), float(row[2]), float(row[3]), float(row[4])))


def host_at(t):
    best = min(host, key=lambda h: abs(h[0] - t))
    return best if abs(best[0] - t) <= 15 else None


def pct(xs, q):
    s = sorted(xs)
    if not s:
        return ""
    k = max(0, min(len(s) - 1, int(round(q * (len(s) - 1)))))
    return s[k]


samples_rows, run_rows = [], []
for product in PRODUCTS:
    runs = {}
    with open(os.path.join(RAW, f"b1-{product}-all.jsonl")) as f:
        cur = None
        for line in f:
            d = json.loads(line)
            if d["kind"] == "meta":
                cur = (d["variant"], d["rep"])
                runs[cur] = {"meta": d, "samples": []}
            elif d["kind"] == "healthy":
                runs[cur]["healthy"] = d
            elif d["kind"] == "sample":
                runs[cur]["samples"].append(d)
    for (variant, rep), r in sorted(runs.items()):
        ss = r["samples"]
        own = sorted({k for s in ss for k in s["groups"] if k != "dockerd+containerd" and s["groups"][k]})
        tot = lambda s, key: sum(s["groups"][k][key] for k in own if s["groups"].get(k))
        for s in ss:
            h = host_at(ts(s["utc"]))
            samples_rows.append({
                "product": product, "variant": variant, "rep": rep, "i": s["i"], "t_s": s["t"], "utc": s["utc"],
                "product_rss_mib": round(tot(s, "rss") / MiB, 1), "product_pss_mib": round(tot(s, "pss") / MiB, 1),
                "product_memcg_mib": round(tot(s, "mem_current") / MiB, 1), "product_anon_mib": round(tot(s, "anon") / MiB, 1),
                "product_cpu_usec": tot(s, "cpu_usec"),
                "docker_daemons_pss_mib": round(s["groups"]["dockerd+containerd"]["pss"] / MiB, 1),
                "vm_used_mib": round(s["vm"]["vm_used"] / MiB, 1), "vm_load1": s["vm"]["vm_load1"],
                "groups": ";".join(f"{k}:pss={round(s['groups'][k]['pss']/MiB,1)}" for k in own if s["groups"].get(k)),
                "host_nproc": h[1] if h else "", "host_load1": h[2] if h else "", "host_load5": h[3] if h else "",
                "host_load15": h[4] if h else "",
            })
        idle = ss
        dur = idle[-1]["t"] - idle[0]["t"]
        cpu = (tot(idle[-1], "cpu_usec") - tot(idle[0], "cpu_usec")) / 1e6 / dur * 100 if dur else None
        loads = [h[2] for h in (host_at(ts(s["utc"])) for s in ss) if h]
        run_rows.append({
            "product": product, "variant": variant, "rep": rep, "start_utc": r["meta"]["utc"],
            "healthy_s": r["healthy"]["seconds"], "start_cmd_s": r["healthy"]["start_cmd_seconds"],
            "samples": len(ss), "idle_s": dur,
            "rss_mib_median": round(statistics.median(tot(s, "rss") for s in ss) / MiB, 1),
            "pss_mib_median": round(statistics.median(tot(s, "pss") for s in ss) / MiB, 1),
            "memcg_mib_median": round(statistics.median(tot(s, "mem_current") for s in ss) / MiB, 1),
            "anon_mib_median": round(statistics.median(tot(s, "anon") for s in ss) / MiB, 1),
            "rss_mib_last": round(tot(ss[-1], "rss") / MiB, 1),
            "cpu_pct_of_one_core_mean": round(cpu, 3) if cpu is not None else "",
            "vm_used_mib_median": round(statistics.median(s["vm"]["vm_used"] for s in ss) / MiB, 1),
            "docker_daemons_pss_mib_median": round(statistics.median(s["groups"]["dockerd+containerd"]["pss"] for s in ss) / MiB, 1),
            "host_load1_min": min(loads) if loads else "", "host_load1_median": statistics.median(loads) if loads else "",
            "host_load1_max": max(loads) if loads else "", "host_nproc": host[0][1],
        })

os.makedirs(OUT, exist_ok=True)
for name, rows in (("b1-samples.csv", samples_rows), ("b1-runs.csv", run_rows)):
    with open(os.path.join(OUT, name), "w", newline="") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0].keys()))
        w.writeheader()
        w.writerows(rows)

summary = []
metrics = ["healthy_s", "rss_mib_median", "pss_mib_median", "memcg_mib_median", "anon_mib_median",
           "cpu_pct_of_one_core_mean", "vm_used_mib_median", "docker_daemons_pss_mib_median"]
for product in PRODUCTS:
    for variant in VARIANTS:
        rs = [r for r in run_rows if r["product"] == product and r["variant"] == variant]
        if not rs:
            continue
        row = {"product": product, "variant": variant, "reps": len(rs)}
        for m in metrics:
            xs = [r[m] for r in rs if r[m] != ""]
            row[f"{m}_median"] = round(statistics.median(xs), 3)
            row[f"{m}_p95"] = pct(xs, 0.95)
            row[f"{m}_min"] = min(xs)
            row[f"{m}_max"] = max(xs)
        row["host_load1_range"] = f"{min(r['host_load1_min'] for r in rs)}-{max(r['host_load1_max'] for r in rs)}"
        summary.append(row)
with open(os.path.join(OUT, "b1-summary.csv"), "w", newline="") as f:
    w = csv.DictWriter(f, fieldnames=list(summary[0].keys()))
    w.writeheader()
    w.writerows(summary)
for row in summary:
    print(json.dumps(row))
