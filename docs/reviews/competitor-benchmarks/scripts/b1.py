#!/usr/bin/env python3
"""B1 (issue #2141, the #3013 method): cold start to healthy, then idle footprint for 10 minutes.

Runs as root inside one bench3013 VM:  b1.py <product> <variant> <rep> <outdir>

This is the #3013 b1.py (docs/reviews/fluxer-benchmarks/scripts/b1.py) with the
Conch side unchanged and the Fluxer side generalised to any Docker Compose product:
  conch:  as in #3013 (systemd conchd@alpha + Caddy [+ LiveKit container]); health is
          GET https://10.0.2.15/healthz through Caddy answering status ok and db ok
          (full variant: and LiveKit's http://127.0.0.1:7880 answers 200).
  other:  /home/bench/<product>/bench-ctl.sh <wipe|start|health> <variant>. The product's
          footprint is every container of Compose project <product>, found at each sample.
Cold start: the product's data is wiped (fresh install), page caches dropped, then the
product is started and its health check is polled once a second until it passes.
Idle: every 10 s for 600 s, per product cgroup: memory.current, anon, file, summed RSS
and PSS of its processes, and cumulative CPU time; plus VM-wide used memory and load.
Prints one JSON object per line to <outdir>/b1-<product>-<variant>-r<rep>.jsonl.
No token, password or secret is written.
"""
import json
import os
import subprocess
import sys
import time

# Destructive (it deletes server data and restarts services): for a disposable
# bench3013-* VM only. Refuses to run anywhere else.
if not os.uname().nodename.startswith("bench3013-"):
    sys.exit("refusing: not a bench3013-* VM")

PRODUCT, VARIANT, REP, OUT = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4]
INTERVAL, DURATION, POLL = 10, int(os.environ.get("B1_DURATION", "600")), 1.0
CTL = f"/home/bench/{PRODUCT}/bench-ctl.sh"
os.makedirs(OUT, exist_ok=True)
path = os.path.join(OUT, f"b1-{PRODUCT}-{VARIANT}-r{REP}.jsonl")
out = open(path, "w", buffering=1)


def emit(obj):
    obj["utc"] = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())
    out.write(json.dumps(obj, sort_keys=True) + "\n")


def sh(cmd, check=True, **kw):
    return subprocess.run(cmd, shell=True, check=check, capture_output=True, text=True, **kw)


def docker_scope(name):
    r = sh(f"docker inspect -f '{{{{.Id}}}}' {name}", check=False)
    if r.returncode != 0:
        return None
    p = f"/sys/fs/cgroup/system.slice/docker-{r.stdout.strip()}.scope"
    return p if os.path.isdir(p) else None


def groups():
    g = {}
    if PRODUCT == "conch":
        g["conchd"] = "/sys/fs/cgroup/system.slice/system-conchd.slice/conchd@alpha.service"
        g["caddy"] = "/sys/fs/cgroup/system.slice/caddy.service"
        if VARIANT == "full":
            g["livekit"] = docker_scope("livekit")
    else:
        r = sh(f"docker ps --filter label=com.docker.compose.project={PRODUCT} "
               "--format '{{.Names}} {{.ID}}'", check=False)
        for line in sorted(r.stdout.split("\n")):
            if line.strip():
                name, _ = line.split()
                g[name] = docker_scope(name)
    g["dockerd+containerd"] = None  # filled below, both sides
    return g


def read(p, default=""):
    try:
        with open(p) as f:
            return f.read()
    except OSError:
        return default


def cg_sample(cg):
    if cg is None or not os.path.isdir(cg):
        return None
    stat = dict(l.split() for l in read(f"{cg}/memory.stat").splitlines() if l)
    cpu = dict(l.split() for l in read(f"{cg}/cpu.stat").splitlines() if l)
    pids = [p for p in read(f"{cg}/cgroup.procs").split()]
    return {
        "mem_current": int(read(f"{cg}/memory.current", "0") or 0),
        "anon": int(stat.get("anon", 0)),
        "file": int(stat.get("file", 0)),
        "cpu_usec": int(cpu.get("usage_usec", 0)),
        **proc_sum(pids),
    }


def proc_sum(pids):
    rss = pss = 0
    for pid in pids:
        for line in read(f"/proc/{pid}/smaps_rollup").splitlines():
            if line.startswith("Rss:"):
                rss += int(line.split()[1]) * 1024
            elif line.startswith("Pss:"):
                pss += int(line.split()[1]) * 1024
    return {"nprocs": len(pids), "rss": rss, "pss": pss}


def daemons_sample():
    pids = []
    for unit in ("docker.service", "containerd.service"):
        pids += read(f"/sys/fs/cgroup/system.slice/{unit}/cgroup.procs").split()
    s = proc_sum(pids)
    s["cpu_usec"] = sum(
        int(dict(l.split() for l in read(f"/sys/fs/cgroup/system.slice/{u}/cpu.stat").splitlines() if l).get("usage_usec", 0))
        for u in ("docker.service", "containerd.service"))
    return s


def vm_sample():
    mi = {l.split(":")[0]: int(l.split()[1]) * 1024 for l in read("/proc/meminfo").splitlines()}
    return {"vm_used": mi["MemTotal"] - mi["MemAvailable"], "vm_total": mi["MemTotal"],
            "vm_load1": float(read("/proc/loadavg").split()[0]),
            "vm_cpu_jiffies": [int(x) for x in read("/proc/stat").splitlines()[0].split()[1:8]]}


def healthy():
    if PRODUCT == "conch":
        r = sh("curl -sk --max-time 2 https://10.0.2.15/healthz", check=False)
        try:
            j = json.loads(r.stdout)
        except ValueError:
            return False
        ok = j.get("status") == "ok" and j.get("db") == "ok"
        if ok and VARIANT == "full":
            ok = sh("curl -s -o /dev/null -w '%{http_code}' --max-time 2 http://127.0.0.1:7880", check=False).stdout == "200"
        return ok
    try:
        return sh(f"{CTL} health {VARIANT}", check=False, timeout=15).returncode == 0
    except subprocess.TimeoutExpired:
        return False


def stop_and_wipe():
    if PRODUCT == "conch":
        sh("systemctl stop conchd@alpha caddy livekit", check=False)
        sh("docker rm -f livekit", check=False)
        sh("rm -rf /var/lib/conch/alpha")
        env = "/etc/conch/alpha-voice.env" if VARIANT == "full" else "/etc/conch/alpha-novoice.env"
        sh(f"install -m 0600 {env} /etc/conch/alpha.env")
        sh("install -d -m 0700 -o conch-alpha -g conch-alpha /var/lib/conch/alpha")
        # deploy.md step 6, before the first start; the token is discarded.
        sh("runuser -u conch-alpha -- /opt/conch/instances/alpha/current/conchd bootstrap-operator "
           "--data /var/lib/conch/alpha --name bench-operator >/dev/null")
        sh("chown -R conch-alpha:conch-alpha /var/lib/conch/alpha")
    else:
        sh(f"{CTL} wipe {VARIANT}")


def start():
    if PRODUCT == "conch":
        units = "caddy conchd@alpha" + (" livekit" if VARIANT == "full" else "")
        sh(f"systemctl start {units}")
    else:
        sh(f"{CTL} start {VARIANT}")


stop_and_wipe()
sh("sync; echo 3 > /proc/sys/vm/drop_caches")
time.sleep(5)
emit({"kind": "meta", "product": PRODUCT, "variant": VARIANT, "rep": REP, "vm": vm_sample()})
t0 = time.monotonic()
start()
t_started = time.monotonic() - t0
polls = 0
while True:
    polls += 1
    if healthy():
        break
    if time.monotonic() - t0 > 900:
        emit({"kind": "healthy", "ok": False, "seconds": None, "polls": polls})
        sys.exit(2)
    time.sleep(POLL)
t_healthy = time.monotonic() - t0
emit({"kind": "healthy", "ok": True, "seconds": round(t_healthy, 2), "start_cmd_seconds": round(t_started, 2),
      "polls": polls})

t_idle0 = time.monotonic()
i = 0
while True:
    target = t_idle0 + i * INTERVAL
    now = time.monotonic()
    if target > now:
        time.sleep(target - now)
    g = groups()
    s = {"kind": "sample", "i": i, "t": round(time.monotonic() - t_idle0, 2), "vm": vm_sample(), "groups": {}}
    for name, cg in g.items():
        s["groups"][name] = daemons_sample() if name == "dockerd+containerd" else cg_sample(cg)
    emit(s)
    if i * INTERVAL >= DURATION:
        break
    i += 1
emit({"kind": "done"})
