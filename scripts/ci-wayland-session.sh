#!/usr/bin/env bash
# Run a command inside a disposable Sway, PipeWire and ScreenCast session.
# See docs/design/linux-desktop.md for the Linux voice E2E invocation.
# Pass --logind on the CI runner to open a Wayland login session first.
# Set CI_WAYLAND_LOG_DIR to retain the service logs outside the session.
set -Eeuo pipefail

if [[ ${1:-} == --pam-session ]]; then
    base=$2
    shift 2
    # Hand off the session ID before starting any children in its scope.
    printf '%s\n' "${XDG_SESSION_ID:?PAM did not set XDG_SESSION_ID}" > "$base/logind-session"
    [[ -f $base/start-session ]] || exit 143
    exec /usr/bin/dbus-run-session -- "$0" --session "$base" --logind "$@"
fi

cleanup_outer() {
    local status=$? session_id
    trap - EXIT
    trap '' INT TERM
    if [[ -n $unit ]]; then
        # Disarm startup in case cancellation arrives before systemd-run
        # has submitted its job. Children can live in the PAM scope
        # outside the service's cgroup, so tear down both by exact ID.
        rm -f -- "$base/start-session"
        timeout -k 1s 2s sudo -n systemctl --no-block stop "$unit" 2>/dev/null || true
        if [[ -f $base/logind-session ]] && read -r session_id < "$base/logind-session" \
            && [[ $session_id =~ ^[a-zA-Z0-9_]+$ ]]; then
            timeout -k 1s 2s sudo -n loginctl terminate-session "$session_id" 2>/dev/null || true
        fi
        if [[ -n $runner_pid ]]; then kill -TERM "$runner_pid" 2>/dev/null || true; fi
    fi
    rm -rf -- "$base"
    exit "$status"
}

if [[ ${1:-} == --session ]]; then
    shift
else
    logind=0
    if [[ ${1:-} == --logind ]]; then
        logind=1
        shift
    fi
    if [[ $# == 0 || $EUID == 0 ]]; then
        echo "usage (as a non-root user): $0 [--logind] command [args...]" >&2
        exit 2
    fi
    for tool in dbus-run-session dbus-update-activation-environment gdbus \
        pipewire wireplumber pipewire-pulse pactl sway swaymsg jq; do
        command -v "$tool" >/dev/null || { echo "ci-wayland-session: missing $tool" >&2; exit 1; }
    done
    base=$(mktemp -d "${TMPDIR:-/tmp}/conch-wayland.XXXXXXXX")
    unit=''
    runner_pid=''
    trap cleanup_outer EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    if ((logind)); then
        # The system manager does not inherit the Actions step's environment.
        # Keep the loopback LiveKit secret out of the unit's argv and Environment=.
        (
            umask 077
            for name in PATH TMPDIR CI GITHUB_ACTIONS RUNNER_TRACKING_ID PLAYWRIGHT_BROWSERS_PATH CI_WAYLAND_LOG_DIR \
                LINUX_VOICE_E2E_LIVEKIT LINUX_VOICE_E2E_LIVEKIT_KEY LINUX_VOICE_E2E_LIVEKIT_SECRET \
                LINUX_VOICE_E2E_TLS_CERT LINUX_VOICE_E2E_TLS_KEY LINUX_VOICE_E2E_TLS_CA; do
                [[ -v $name ]] || continue
                value=${!name}
                value=${value//\\/\\\\}
                printf '%s="%s"\n' "$name" "${value//\"/\\\"}"
            done > "$base/runner.env"
        )
        # pam_systemd registers the session before launching the private bus.
        # Sway and Playwright then inherit the runner's logind session scope.
        unit=${base##*/}.service
        : > "$base/start-session"
        sudo -n systemd-run --unit="$unit" --wait --pipe --collect --service-type=exec --expand-environment=no \
            --uid="$EUID" --working-directory="$PWD" --property=PAMName=login --property=TimeoutStopSec=5s \
            --setenv=XDG_SESSION_TYPE=wayland --setenv=XDG_SESSION_CLASS=user \
            --property="EnvironmentFile=$base/runner.env" \
            "$(realpath -- "$0")" --pam-session "$base" "$@" <&0 &
        runner_pid=$!
        # Bash can run the signal trap while waiting on a background job.
        status=0
        wait "$runner_pid" || status=$?
        runner_pid=''
        exit "$status"
    else
        dbus-run-session -- "$0" --session "$base" "$@"
    fi
    exit
fi

base=$1
shift
log_dir=${CI_WAYLAND_LOG_DIR:-$base}
stage='initialize the private session'
logs=()
cleanup() {
    local status=$? attempt
    local -a active
    trap - EXIT
    trap '' INT TERM
    if ((status != 0)); then
        printf 'ci-wayland-session: failed to %s (exit %d)\n' "$stage" "$status" >&2
        for log in "${logs[@]}"; do
            echo "--- ${log##*/} ---" >&2
            tail -n 60 "$log" >&2 || true
        done
        if [[ $stage == 'start WirePlumber and PipeWire-Pulse' ]]; then pulse_state >&2 || true; fi
    fi
    mapfile -t active < <(jobs -p)
    if ((${#active[@]})); then
        kill -TERM "${active[@]}" 2>/dev/null || true
        for ((attempt = 0; attempt < 20; attempt++)); do
            [[ -n $(jobs -p) ]] || break
            sleep 0.1
        done
        mapfile -t active < <(jobs -p)
        # Give up waiting after the grace period, even if a child is stuck.
        if ((${#active[@]})); then kill -KILL "${active[@]}" 2>/dev/null || true; fi
    fi
    exit "$status"
}
# Who owns the Pulse directory, and which processes use this private runtime
# directory. Other sessions' processes are never listed.
pulse_state() {
    local environment pid pids=()
    echo '--- pulse directory ---'
    ls -ld -- "$XDG_RUNTIME_DIR/pulse" || true
    echo '--- session processes ---'
    for environment in /proc/[0-9]*/environ; do
        if grep -qzFx "XDG_RUNTIME_DIR=$XDG_RUNTIME_DIR" "$environment" 2>/dev/null; then
            pid=${environment#/proc/}
            pids+=("${pid%/environ}")
        fi
    done
    local IFS=,
    ps -o pid,ppid,user,stat,args -p "${pids[*]}" || true
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mkdir -p -- "$log_dir"
if [[ ${1:-} == --logind ]]; then
    shift
    stage='verify the Wayland logind session'
    : "${XDG_SESSION_ID:?PAM did not set XDG_SESSION_ID}"
    loginctl --no-pager show-session "$XDG_SESSION_ID" \
        --property=Id --property=User --property=Type --property=Class --property=Scope --property=LockedHint \
        | tee "$log_dir/logind.log"
    grep -Fxq "User=$EUID" "$log_dir/logind.log"
    grep -Fxq 'Type=wayland' "$log_dir/logind.log"
    grep -Fxq 'Class=user' "$log_dir/logind.log"

    # Resolve this PID and read its hint on the system bus as Electron does.
    stage='resolve the CI process session on the logind system bus'
    session=$(LC_ALL=C gdbus call --system --timeout 5 --dest org.freedesktop.login1 \
        --object-path /org/freedesktop/login1 --method org.freedesktop.login1.Manager.GetSessionByPID "$$")
    session_reply="^\\(objectpath '(/org/freedesktop/login1/session/[A-Za-z0-9_]+)',\\)$"
    if [[ ! $session =~ $session_reply ]]; then
        printf 'ci-wayland-session: unexpected GetSessionByPID reply %s\n' "$session" >&2
        exit 1
    fi
    stage='read an unlocked LockedHint from logind'
    locked_hint=$(LC_ALL=C gdbus call --system --timeout 5 --dest org.freedesktop.login1 \
        --object-path "${BASH_REMATCH[1]}" --method org.freedesktop.DBus.Properties.Get \
        org.freedesktop.login1.Session LockedHint)
    if [[ $locked_hint != '(<false>,)' ]]; then
        printf 'ci-wayland-session: expected LockedHint=false, got %s\n' "$locked_hint" >&2
        exit 1
    fi
fi

export XDG_RUNTIME_DIR=$base/run XDG_CONFIG_HOME=$base/config
export XDG_STATE_HOME=$base/state XDG_DATA_HOME=$base/data
export XDG_SESSION_TYPE=wayland XDG_CURRENT_DESKTOP=sway
# Keep the virtual graph separate from any host session, even on a local run.
unset DISPLAY WAYLAND_DISPLAY SWAYSOCK PIPEWIRE_REMOTE PIPEWIRE_RUNTIME_DIR PULSE_SERVER PULSE_RUNTIME_PATH CONCH_SMOKE_HEADLESS
mkdir -m 700 "$XDG_RUNTIME_DIR" "$XDG_CONFIG_HOME" "$XDG_STATE_HOME" "$XDG_DATA_HOME"
# pipewire-pulse checks for this directory and then creates it, and fails if it
# appeared in between. pactl (libpulse) creates it too, so make it before either.
mkdir -m 700 "$XDG_RUNTIME_DIR/pulse"
# Chromium 146+ uses the isolated XDG data directory for a new NSS DB. If
# there is a legacy ~/.pki/nssdb, Chromium uses it; local users can import
# their loopback CA into that existing store separately.
if [[ -n ${LINUX_VOICE_E2E_TLS_CA:-} ]]; then
    stage='import the LiveKit CA into the Chromium NSS database'
    nss=$XDG_DATA_HOME/pki/nssdb
    mkdir -p "$nss"
    certutil -N --empty-password -d "sql:$nss"
    certutil -A -d "sql:$nss" -n conch-linux-voice-e2e -t 'C,,' -i "$LINUX_VOICE_E2E_TLS_CA"
fi

start() {
    local log=$log_dir/$1.log
    shift
    "$@" > "$log" 2>&1 &
    logs+=("$log")
}
ready() {
    local what=$1 attempt
    shift
    for ((attempt = 0; attempt < 100; attempt++)); do
        if "$@" > "$base/readiness.log" 2>&1; then return; fi
        sleep 0.2
    done
    echo "ci-wayland-session: timed out waiting for $what" >&2
    cat "$base/readiness.log" >&2
    return 1
}

stage='start PipeWire'
start pipewire pipewire
ready PipeWire test -S "$XDG_RUNTIME_DIR/pipewire-0"
stage='start WirePlumber and PipeWire-Pulse'
start wireplumber wireplumber
start pipewire-pulse pipewire-pulse
ready PipeWire-Pulse pactl info
stage='create the virtual speaker'
pactl load-module module-null-sink sink_name=conch_output >/dev/null
# pactl info only waits for the Pulse server. WirePlumber publishes the
# metadata needed to set defaults separately, so retry until it is ready.
stage='set conch_output as the default sink'
ready 'pactl set-default-sink conch_output' pactl set-default-sink conch_output
# The test writes PCM to this virtual microphone directly, so its input is
# never an ordinary playback stream eligible for the system-audio share.
stage='create the virtual microphone'
mkfifo -m 600 "$base/mic.pcm"
# pactl joins the arguments before PipeWire parses them as key/value pairs.
mic_path=${base//\\/\\\\}/mic.pcm
pactl load-module module-pipe-source "file=\"${mic_path//\"/\\\"}\"" source_name=conch_mic \
    format=s16le rate=48000 channels=1 >/dev/null
stage='set conch_mic as the default source'
ready 'pactl set-default-source conch_mic' pactl set-default-source conch_mic
export CONCH_CI_MIC_FIFO=$base/mic.pcm

stage='start Sway'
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
stage='publish the Wayland environment to D-Bus'
dbus-update-activation-environment WAYLAND_DISPLAY XDG_CURRENT_DESKTOP XDG_SESSION_TYPE XDG_RUNTIME_DIR XDG_CONFIG_HOME

stage='configure the ScreenCast portals'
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
# Ubuntu installs the portal executables under /usr/libexec. Start the
# frontend explicitly once Wayland is available so we can capture its logs.
portal_executable() {
    local name=$1
    if command -v "$name"; then return; fi
    local path
    for path in "/usr/libexec/$name" "/usr/lib/$name"; do
        if [[ -x $path ]]; then printf '%s\n' "$path"; return; fi
    done
    echo "ci-wayland-session: cannot find the $name executable" >&2
    return 1
}
stage='start the ScreenCast portal backend'
portal_wlr=$(portal_executable xdg-desktop-portal-wlr)
start portal-wlr "$portal_wlr" -l DEBUG -c "$XDG_CONFIG_HOME/xdg-desktop-portal-wlr/config"
ready ScreenCast-backend gdbus wait --session --timeout 1 org.freedesktop.impl.portal.desktop.wlr
stage='start the ScreenCast portal frontend'
portal=$(portal_executable xdg-desktop-portal)
start portal "$portal" --verbose
ready ScreenCast-frontend gdbus wait --session --timeout 1 org.freedesktop.portal.Desktop
portal_ready() {
    local types
    types=$(gdbus call --session --timeout 2 --dest org.freedesktop.portal.Desktop \
        --object-path /org/freedesktop/portal/desktop --method org.freedesktop.DBus.Properties.Get \
        org.freedesktop.portal.ScreenCast AvailableSourceTypes) || return
    if [[ $types == '(<uint32 1>,)' || $types == '(<uint32 3>,)' ]]; then return; fi
    printf 'ci-wayland-session: unexpected ScreenCast AvailableSourceTypes reply %s\n' "$types" >&2
    return 1
}
stage='check ScreenCast portal capabilities'
ready ScreenCast-portal portal_ready
stage='run the requested command'
printf 'ci-wayland-session: session ready, running %s\n' "$1" >&2
"$@" <&0 &
wait "$!"
