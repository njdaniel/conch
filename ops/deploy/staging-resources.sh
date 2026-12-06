#!/usr/bin/env bash
# Resource checks shared by staging creation, upgrade, rollback and start.
# Callers that change an instance hold the deployment lock across these checks.

staging_memory_kib=$((512 * 1024))
production_reserve_kib=$((768 * 1024))

staging_preflight() {
    local cpu load available names name pid rss total=0 projected
    # The directory and systemctl overrides let fixtures supply measurements.
    local proc=${CONCH_PROC_DIR:-/proc} systemctl=${SYSTEMCTL:-systemctl}
    cpu=$(nproc) && [[ $cpu =~ ^[1-9][0-9]{0,5}$ ]] || return 1
    read -r load _ <"$proc/loadavg" && [[ $load =~ ^[0-9]+\.[0-9]+$ ]] || return 1
    available=$(awk '$1 == "MemAvailable:" && $3 == "kB" {print $2}' "$proc/meminfo") &&
        [[ $available =~ ^(0|[1-9][0-9]{0,11})$ ]] || return 1
    names=$("$1/list-instances.sh" --names) || return 1
    while IFS= read -r name; do
        [ -n "$name" ] || continue
        [[ $name =~ ^[a-z][a-z0-9-]{0,25}$ && $name != *- && $name != staging ]] || return 1
        pid=$("$systemctl" show --property=MainPID --value "conchd@$name") &&
            [[ $pid =~ ^(0|[1-9][0-9]{0,9})$ ]] || return 1
        rss=0
        if [ "$pid" != 0 ]; then
            rss=$(awk '$1 == "VmRSS:" && $3 == "kB" {print $2}' "$proc/$pid/status") &&
                [[ $rss =~ ^(0|[1-9][0-9]{0,11})$ ]] || return 1
        fi
        total=$((total + rss))
        printf 'staging preflight: %s RSS %s KiB (PID %s)\n' "$name" "$rss" "$pid"
    done <<<"$names"

    # Production RSS is already accounted for in MemAvailable. Reserve the
    # full staging cap without subtracting resident production memory twice.
    projected=$((available - staging_memory_kib))
    printf 'staging preflight: CPUs %s, load %s, MemAvailable %s KiB, production RSS %s KiB, projected available %s KiB\n' \
        "$cpu" "$load" "$available" "$total" "$projected"
    if [ "$projected" -lt "$production_reserve_kib" ]; then
        printf 'staging preflight: projected available memory is below 768 MiB\n' >&2
        return 1
    fi
    if ! awk -v load="$load" -v cpu="$cpu" 'BEGIN {exit (load > 1.5 * cpu)}'; then
        printf 'staging preflight: load exceeds 1.5 per core\n' >&2
        return 1
    fi
}

# Verify effective settings as well as installing the drop-in. A later
# override or an omitted daemon-reload must keep staging from starting.
staging_caps_active() {
    local systemctl=${SYSTEMCTL:-systemctl} settings
    settings=$("$systemctl" show --property=MemoryMax,MemorySwapMax,TasksMax,CPUQuotaPerSecUSec,CPUWeight "conchd@$1") || return 1
    [ "$(printf '%s\n' "$settings" | LC_ALL=C sort)" = $'CPUQuotaPerSecUSec=500ms\nCPUWeight=50\nMemoryMax=536870912\nMemorySwapMax=0\nTasksMax=512' ]
}
