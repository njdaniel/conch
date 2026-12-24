#!/bin/bash
# Runs as root inside a bench3013-* VM after cloud-init: turns off the same background
# services on every VM (as in #3013), so idle numbers are not disturbed by them.
set -euo pipefail
case "$(hostname)" in bench3013-*) ;; *) echo "refusing: not a bench3013-* VM" >&2; exit 1 ;; esac
systemctl disable --now unattended-upgrades.service apt-daily.timer apt-daily-upgrade.timer \
  motd-news.timer fwupd-refresh.timer snapd.service snapd.socket snapd.seeded.service >/dev/null 2>&1 || true
systemctl mask snapd.service snapd.socket >/dev/null 2>&1 || true
echo PREPPED
