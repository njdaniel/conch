#!/usr/bin/env python3
"""Summarise B10 runs (issue #3013) into one CSV row per repetition and scenario.

usage: b10-summarize.py <out.csv> <result.json>...
Pass rule (Appendix A): no saved sign-in deleted. Conch: vault entries unchanged and all
ten servers restore after the relaunch. Fluxer: the account row is still in the desktop
store and the relaunch opens signed in.
"""
import csv
import json
import sys

rows = []
for path in sys.argv[2:]:
    d = json.load(open(path))
    rep = path.rsplit("-r", 1)[-1].split(".")[0] if "-r" in path.rsplit("/", 1)[-1] else "1"
    for s in d.get("b10", []):
        if d["product"] == "fluxer":
            acc = lambda k: s[k].get("accounts") if isinstance(s[k], dict) else None
            before, after = acc("store_before"), acc("store_after_relaunch")
            ok = s["relaunch"]["signedIn"] and before == after and (before or 0) >= 1
            rows.append({"product": "fluxer", "rep": rep, "scenario": s["scenario"], "saved_before": before,
                         "saved_during": acc("store_after_quit"), "saved_after_relaunch": after,
                         "signed_in_during_outage": s["during"]["signedIn"], "restored_after_relaunch": int(s["relaunch"]["signedIn"]),
                         "of": 1, "pass": ok})
        else:
            ok = s["vault_after_relaunch"] == s["vault_before"] and s["restored_after_relaunch"] == 10
            rows.append({"product": "conch", "rep": rep, "scenario": s["scenario"], "saved_before": s["vault_before"],
                         "saved_during": s["vault_during"], "saved_after_relaunch": s["vault_after_relaunch"],
                         "signed_in_during_outage": s.get("banner_during", "")[:120].replace("\n", " "),
                         "restored_after_relaunch": s["restored_after_relaunch"], "of": 10, "pass": ok})
with open(sys.argv[1], "w", newline="") as f:
    w = csv.DictWriter(f, fieldnames=list(rows[0].keys()))
    w.writeheader()
    w.writerows(rows)
for r in rows:
    print(r["product"], r["rep"], r["scenario"], r["saved_before"], r["saved_during"], r["saved_after_relaunch"], r["restored_after_relaunch"], r["pass"])
