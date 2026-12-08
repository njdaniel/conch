#!/usr/bin/env bash
# Run a command inside a disposable Sway, PipeWire and ScreenCast session.
# See docs/design/linux-desktop.md for the Linux voice E2E invocation.
set -Eeuo pipefail

if [[ ${1:-} == --session ]]; then
    shift
else
    if [[ $# == 0 || $EUID == 0 ]]; then
        echo "usage (as a non-root user): $0 command [args...]" >&2
        exit 2
    fi
    for tool in dbus-run-session dbus-update-activation-environment gdbus         pipewire wireplumber pipewire-pulse pactl sway swaymsg jq; do
        command -v "$tool" >/dev/null || { echo "ci-wayland-session: missing $tool" >&2; exit 1; }
    done
    base=$(mktemp -d /tmp/conch-wayland.XXXXXXXX)
    trap 'rm -rf -- "$base"' EXIT
    dbus-run-session -- "$0" --session "$base" "$@"
    exit
fi

base=$1
shift
export XDG_RUNTIME_DIR=$base/run XDG_CONFIG_HOME=$base/config
export XDG_STATE_HOME=$base/state XDG_DATA_HOME=$base/data
export XDG_SESSION_TYPE=wayland XDG_CURRENT_DESKTOP=sway
# Keep the virtual graph separate from any host session, even on a local run.
unset DISPLAY WAYLAND_DISPLAY SWAYSOCK PIPEWIRE_REMOTE PIPEWIRE_RUNTIME_DIR PULSE_SERVER PULSE_RUNTIME_PATH CONCH_SMOKE_HEADLESS
mkdir -m 700 "$XDG_RUNTIME_DIR" "$XDG_CONFIG_HOME" "$XDG_STATE_HOME" "$XDG_DATA_HOME"
# Chromium 146+ uses the isolated XDG data directory for a new NSS DB. If
# there is a legacy ~/.pki/nssdb, Chromium uses it; local users can import
# their loopback CA into that existing store separately.
if [[ -n ${LINUX_VOICE_E2E_TLS_CA:-} ]]; then
    nss=$XDG_DATA_HOME/pki/nssdb
    mkdir -p "$nss"
    certutil -N --empty-password -d "sql:$nss"
    certutil -A -d "sql:$nss" -n conch-linux-voice-e2e -t 'C,,' -i "$LINUX_VOICE_E2E_TLS_CA"
fi
pids=()
cleanup() {
    local status=$?
    trap - EXIT
    if ((status != 0)); then
        for log in "$base"/*.log; do
            [[ -f $log ]] || continue
            echo "--- ${log##*/} ---" >&2
            tail -n 60 "$log" >&2
        done
    fi
    if ((${#pids[@]})); then
        kill "${pids[@]}" 2>/dev/null || true
        wait "${pids[@]}" 2>/dev/null || true
    fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

start() {
    local log=$1
    shift
    "$@" > "$base/$log.log" 2>&1 &
    pids+=("$!")
}
ready() {
    local what=$1
    shift
    for ((attempt = 0; attempt < 100; attempt++)); do
        if "$@" >/dev/null 2>&1; then return; fi
        sleep 0.2
    done
    echo "ci-wayland-session: timed out waiting for $what" >&2
    return 1
}

start pipewire pipewire
ready PipeWire test -S "$XDG_RUNTIME_DIR/pipewire-0"
start wireplumber wireplumber
start pipewire-pulse pipewire-pulse
ready PipeWire-Pulse pactl info
pactl load-module module-null-sink sink_name=conch_output >/dev/null
pactl set-default-sink conch_output
# The test writes PCM to this virtual microphone directly, so its input is
# never an ordinary playback stream eligible for the system-audio share.
mkfifo -m 600 "$base/mic.pcm"
pactl load-module module-pipe-source "file=$base/mic.pcm" source_name=conch_mic     format=s16le rate=48000 channels=1 >/dev/null
pactl set-default-source conch_mic
export CONCH_CI_MIC_FIFO=$base/mic.pcm

cat > "$base/sway.conf" <<'SWAY'
output HEADLESS-1 mode 1920x1080@60Hz
default_orientation horizontal
default_border none
focus_follows_mouse no
xwayland disable
SWAY
start sway env WLR_BACKENDS=headless WLR_LIBINPUT_NO_DEVICES=1 WLR_HEADLESS_OUTPUTS=1 \
    WLR_RENDERER=pixman sway --config "$base/sway.conf"
sway_ready() {
    local displays=("$XDG_RUNTIME_DIR"/wayland-*) sockets=("$XDG_RUNTIME_DIR"/sway-ipc.*.sock)
    local display
    for display in "${displays[@]}"; do
        if [[ -S $display && -S ${sockets[0]} ]]; then
            export WAYLAND_DISPLAY=${display##*/} SWAYSOCK=${sockets[0]}
            swaymsg -t get_outputs | jq -e '.[] | select(.name == "HEADLESS-1" and .active)'
            return
        fi
    done
    return 1
}
ready HEADLESS-1 sway_ready
dbus-update-activation-environment WAYLAND_DISPLAY XDG_CURRENT_DESKTOP XDG_SESSION_TYPE XDG_RUNTIME_DIR XDG_CONFIG_HOME

mkdir -p "$XDG_CONFIG_HOME/xdg-desktop-portal" "$XDG_CONFIG_HOME/xdg-desktop-portal-wlr"
cat > "$XDG_CONFIG_HOME/xdg-desktop-portal/sway-portals.conf" <<'PORTALS'
[preferred]
default=wlr
org.freedesktop.impl.portal.ScreenCast=wlr
PORTALS
cat > "$XDG_CONFIG_HOME/xdg-desktop-portal-wlr/config" <<'PORTAL'
[screencast]
chooser_type=none
output_name=HEADLESS-1
PORTAL
# Ubuntu installs the portal executables under /usr/libexec; D-Bus activation
# starts the frontend after the Wayland environment is available.
portal_wlr=/usr/libexec/xdg-desktop-portal-wlr
if [[ ! -x $portal_wlr ]]; then portal_wlr=/usr/lib/xdg-desktop-portal-wlr; fi
if [[ ! -x $portal_wlr ]]; then
    echo 'ci-wayland-session: cannot find the xdg-desktop-portal-wlr executable' >&2
    exit 1
fi
start portal-wlr "$portal_wlr" -l DEBUG -c "$XDG_CONFIG_HOME/xdg-desktop-portal-wlr/config"
ready ScreenCast-backend gdbus wait --session --timeout 1 org.freedesktop.impl.portal.desktop.wlr
portal_ready() {
    local types
    types=$(gdbus call --session --timeout 2 --dest org.freedesktop.portal.Desktop \
        --object-path /org/freedesktop/portal/desktop --method org.freedesktop.DBus.Properties.Get \
        org.freedesktop.portal.ScreenCast AvailableSourceTypes) || return
    [[ $types == '(<uint32 1>,)' || $types == '(<uint32 3>,)' ]]
}
ready ScreenCast-portal portal_ready
"$@"
