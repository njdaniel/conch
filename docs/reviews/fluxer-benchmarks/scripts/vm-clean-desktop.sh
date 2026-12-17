#!/bin/bash
# Destructive: for a disposable bench3013-* VM only. Refuses to run anywhere else.
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
# Inside a bench3013 VM: stop every process a desktop benchmark run started (test runner,
# app, disposable servers, private bus, keyring, notification server, Xvfb) and remove
# its temporary directories. Matches by full command line of known programs only.
for pat in 'playwright test' 'conch-desktop' 'Fluxer' 'conchd serve --data /tmp/bench3013' 'notifyd.py' \
           'gnome-keyring-daemon' 'dbus-daemon --config-file' 'Xvfb' 'xvfb-run'; do
  pgrep -f -- "$pat" | grep -vx "$$" | xargs -r kill 2>/dev/null
done
sleep 3
for pat in 'conch-desktop' 'Fluxer' 'conchd serve --data /tmp/bench3013' 'Xvfb'; do
  pgrep -f -- "$pat" | grep -vx "$$" | xargs -r kill -9 2>/dev/null
done
rm -rf /tmp/bench3013-* /tmp/cdk-* /tmp/conch-desktop-keyring-* /tmp/xvfb-run.* /tmp/.X99-lock /tmp/.X11-unix/X99
echo "left: $(pgrep -fc 'conch-desktop|conchd serve --data /tmp|Xvfb|Fluxer' )"
