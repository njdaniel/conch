#!/bin/bash
# Destructive: for a disposable bench3013-* VM only. Refuses to run anywhere else.
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
# Inside bench3013-fluxer: start the Fluxer desktop app for 45 s on a throwaway HOME and a
# private D-Bus session (no keyring), then print its log tail and whether DevTools answers.
H=$(mktemp -d /tmp/bench3013-fxprobe-XXXX)
export HOME=$H XDG_CONFIG_HOME=$H/config XDG_DATA_HOME=$H/data XDG_CACHE_HOME=$H/cache
xvfb-run -a -s "-screen 0 1280x800x24" dbus-run-session -- timeout 45 \
  /home/bench/fxdl/Fluxer-2026.1213.22759-linux-x64/fluxer --remote-debugging-port=9333 > "$H/log" 2>&1 &
sleep 30
echo "--- json/version:"; curl -s -m 5 http://127.0.0.1:9333/json/version | head -c 300; echo
echo "--- json/list:"; curl -s -m 5 http://127.0.0.1:9333/json/list | head -c 1500; echo
wait
echo "--- log tail:"; grep -v '^\s*$' "$H/log" | tail -40 | cut -c1-220
rm -rf "$H"
