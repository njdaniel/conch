#!/usr/bin/env python3
"""Inside bench3013-fluxer: make the first account of a fresh Fluxer instance through its
public API (the setup wizard's own calls): username sign-in, then register with the setup
token. usage: fluxer-provision.py <instance index>. Writes the synthetic credentials to
/home/bench/fx-cred-<i>.json (mode 0600, VM only, never committed); prints only statuses.
"""
import json
import os
import secrets
import subprocess
import sys
import urllib.error
import urllib.request

i = int(sys.argv[1])
base = f"http://127.0.0.1:{8101 + i}/api"
token = subprocess.run(["docker", "exec", f"fx{i}-fluxer-1", "/opt/fluxer/current/bin/fluxerd", "setup-token"],
                       capture_output=True, text=True, check=True).stdout.strip().splitlines()[-1].strip()


def call(method, path, body=None, auth=None):
    req = urllib.request.Request(base + path, method=method,
                                 data=None if body is None else json.dumps(body).encode(),
                                 headers={"Content-Type": "application/json", **({"Authorization": auth} if auth else {})})
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            return r.status, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"null")


s, b = call("PUT", "/instance/setup/account-identity", {"mode": "username", "setup_token": token})
print("account-identity", s, (b or {}).get("code") if s >= 300 else "")
user = {"username": f"bench{i}", "password": secrets.token_urlsafe(18)}
s, b = call("POST", "/auth/register", {**user, "consent": True, "date_of_birth": "1990-01-01", "setup_token": token})
print("register", s, (b or {}).get("code") if s >= 300 else sorted((b or {}).keys()))
if s < 300:
    path = f"/home/bench/fx-cred-{i}.json"
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        json.dump({**user, "token": b.get("token")}, f)
