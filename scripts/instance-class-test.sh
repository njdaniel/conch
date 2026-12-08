#!/usr/bin/env bash
# Exercise instance class boundaries with local files and stand-ins only.
# The chained assertions all use the same fixture failure handler.
# shellcheck disable=SC2015
set -euo pipefail

root=${CONCH_INSTANCE_TEST_ROOT:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}
deploy=$root/ops/deploy
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export FIXTURE_WORK=$work FIXTURE_DEPLOY=$deploy
mkdir -p "$work/bin" "$work/opt/releases/v0.0.1" "$work/opt/instances" "$work/settings" "$work/etc" "$work/proc/400" \
    "$work/data" "$work/systemd" "$work/tmpfiles" "$work/backups"
export CONCH_PROC_DIR=$work/proc CONCH_DATA_ROOT=$work/data CONCH_SYSTEMD_DIR=$work/systemd
export CONCH_BACKUP_DIR=$work/backups CONCH_CADDYFILE=$work/Caddyfile CONCH_TMPFILES_DIR=$work/tmpfiles
export CONCH_SERVER_DNS_TIMEOUT=1 CONCH_SERVER_DNS_INTERVAL=0
export DOCTL=$work/bin/doctl CURL=$work/bin/curl
chmod 0700 "$work/settings"
export PATH="$work/bin:$PATH" CONCH_ETC=$work/etc CONCH_OPT=$work/opt
export CONCH_SERVER_REMOTE_OPT=$CONCH_OPT CONCH_SERVER_REMOTE_BIN=$work/remote-bin
mkdir "$CONCH_SERVER_REMOTE_BIN"
cp "$deploy/"*.sh "$deploy/conchd@.service" "$deploy/conchd-staging.conf" "$CONCH_SERVER_REMOTE_BIN/"
export CONCH_SERVER_CONFIG_DIR=$work/settings
export SSH=$work/bin/ssh GH=$work/bin/release-verifier SYSTEMCTL=$work/bin/systemctl

fail() { printf 'instance-class-test: FAIL: %s\n' "$*" >&2; exit 1; }
ok() { printf 'instance-class-test: ok: %s\n' "$*"; }

printf '#!/bin/sh\nexit 0\n' >"$work/opt/releases/v0.0.1/conchd"
chmod +x "$work/opt/releases/v0.0.1/conchd"
digest=$(sha256sum <"$work/opt/releases/v0.0.1/conchd")
digest=${digest%% *}
for name in alpha staging; do
    mkdir "$work/opt/instances/$name"
    ln -s "$work/opt/releases/v0.0.1" "$work/opt/instances/$name/current"
done
printf 'CONCHD_LISTEN=127.0.0.1:8101\nCONCHD_LIVEKIT_URL=wss://livekit.example.test\nCONCHD_LIVEKIT_API_KEY=alpha-01234567\n' >"$CONCH_ETC/alpha.env"
printf 'CONCHD_LISTEN=127.0.0.1:8102\nCONCHD_LIVEKIT_URL=wss://livekit.example.test\nCONCHD_LIVEKIT_API_KEY=staging-01234567\nCONCH_INSTANCE_CLASS=staging\n' >"$CONCH_ETC/staging.env"
chmod 0600 "$CONCH_ETC/"*.env
for spec in 'production 203.0.113.7 example.test' 'staging 203.0.113.7 staging.example.test'; do
    read -r environment address domain <<<"$spec"
    ssh-keygen -qt ed25519 -N '' -f "$work/id_$environment"
    printf '%s %s\n' "$address" "$(cut -d' ' -f1,2 "$work/id_$environment.pub")" >"$work/settings/known_hosts-$environment"
    cat >"$work/settings/server-$environment.env" <<CONFIG
CONCH_SERVER_ENV=$environment
CONCH_SERVER_HOST=root@$address
CONCH_SERVER_DOMAIN=$domain
CONCH_SERVER_SSH_KEY=$work/id_$environment
CONCH_SERVER_DOCTL_CONTEXT=conch-$environment
CONFIG
done
printf 'CONCH_SERVER_TOPOLOGY=same-host\n' >>"$work/settings/server-staging.env"
chmod 0600 "$work/settings/"*
printf 'production\n' >"$CONCH_ETC/environment"
chmod 0644 "$CONCH_ETC/environment"
printf '0.10 0.10 0.10 1/5 9\n' >"$CONCH_PROC_DIR/loadavg"
printf 'MemAvailable: 2097152 kB\n' >"$CONCH_PROC_DIR/meminfo"
printf 'VmRSS: 123456 kB\n' >"$CONCH_PROC_DIR/400/status"
printf 'alpha-01234567: fixture\nstaging-01234567: fixture\n' >"$CONCH_ETC/livekit-keys"
printf 'alpha.example.test {\n\treverse_proxy 127.0.0.1:8101\n}\n' >"$work/Caddyfile"
cp "$work/Caddyfile" "$work/caddy-production"
printf '\n# conch-instance staging begin\nstaging.example.test {\n\theader Strict-Transport-Security "max-age=31536000"\n\treverse_proxy 127.0.0.1:8102\n}\n# conch-instance staging end\n' >>"$work/Caddyfile"
printf '1 A alpha 203.0.113.7\n2 A staging 203.0.113.7\n3 AAAA staging 2001:db8::7\n4 A staging 203.0.113.9\n5 AAAA staging 2001:db8::9\n' >"$work/records"
: >"$work/services"
: >"$work/provider"
: >"$work/ssh"


cat >"$work/bin/stat" <<'STUB'
#!/usr/bin/env bash
if [[ $* == *"$FIXTURE_WORK/etc/environment" ]]; then
    /usr/bin/stat "$@" | sed 's/^[0-9]\+:/0:/'
    exit
fi
exec /usr/bin/stat "$@"
STUB
cat >"$work/bin/ssh" <<'STUB'
#!/usr/bin/env bash
while [[ $1 != -- ]]; do shift; done
host=$2
shift 2
printf '%s %s\n' "$host" "$1" >>"$FIXTURE_WORK/ssh"
case "$1" in
    *conch-upgrade.sh* | upgrade\ *) printf '%s\n' "$1" >>"$FIXTURE_WORK/remote-upgrade" ;;
    list | list\ * | new\ * | rm\ * | start\ * | stop\ * | smoke\ * | rollback\ *)
        SSH_ORIGINAL_COMMAND=$1 exec "$FIXTURE_WORK/dispatch/staging-dispatch.sh" ;;
    *) exec bash -c "${1//\/etc\/conch\/environment/$CONCH_ETC/environment}" ;;
esac
STUB
cat >"$work/bin/systemctl" <<'STUB'
#!/usr/bin/env bash
case "$*" in
    'show --property=ExecStart --value conchd@'*)
        if [[ $4 = conchd@staging && -e $FIXTURE_WORK/bad-staging-unit ]]; then exit 99; fi
        path=/opt/conch/instances/${4#conchd@}/current/conchd
        printf '{ path=%s ; argv[]=%s serve ; ... }\n' "$path" "$path" ;;
    'show --property=MainPID --value conchd@alpha') echo 400 ;;
    'show --property=MemoryMax,MemorySwapMax,TasksMax,CPUQuotaPerSecUSec,CPUWeight conchd@'*)
        quota=500ms swap=0 tasks=512
        case $(cat "$FIXTURE_WORK/bad-caps" 2>/dev/null) in
            cpu) quota=infinity ;;
            swap) swap=infinity ;;
            tasks) tasks=513 ;;
        esac
        printf 'CPUQuotaPerSecUSec=%s\nCPUWeight=50\nMemoryMax=536870912\nMemorySwapMax=%s\nTasksMax=%s\n' "$quota" "$swap" "$tasks" ;;
    'is-active --quiet '* | 'is-enabled '*) exit 3 ;;
    'start conchd@staging')
        [[ ! -e "$FIXTURE_WORK/fail-staging-start" ]] || exit 99
        printf '%s\n' "$*" >>"$FIXTURE_WORK/services" ;;
    'start '* | 'stop '* | 'disable '* | 'enable '* | 'restart '* | 'reload '* | daemon-reload)
        printf '%s\n' "$*" >>"$FIXTURE_WORK/services" ;;
    *) exit 99 ;;
esac
STUB
cat >"$work/bin/curl" <<'STUB'
#!/usr/bin/env bash
case "${*: -1}" in
    */metadata/v1/interfaces/public/0/ipv4/address) echo 203.0.113.7 ;;
    */metadata/v1/interfaces/public/0/ipv6/address) echo 2001:db8::7 ;;
    https://staging.example.test/healthz) printf '{"status":"ok","version":"v0.0.1"}\n' ;;
    https://beta.example.test/healthz) printf '{"status":"ok","version":"v0.0.2"}\n' ;;
    *name=*.example.test\&type=A) printf '{"Answer":[{"type":1,"data":"203.0.113.7"}]}\n' ;;
    *name=*.example.test\&type=AAAA) printf '{"Answer":[{"type":28,"data":"2001:db8::7"}]}\n' ;;
    http://127.0.0.1:*/healthz)
        printf '%s\n' "${*: -1}" >>"$FIXTURE_WORK/probes"
        instance=alpha
        case "${*: -1}" in
            http://127.0.0.1:8102/healthz) instance=staging ;;
            http://127.0.0.1:8103/healthz) instance=beta ;;
        esac
        target=$(readlink "$CONCH_OPT/instances/$instance/current") || exit 99
        printf '{"status":"ok","version":"%s"}\n' "${target##*/}" ;;
    */checksums.txt)
        asset=$(cat "$FIXTURE_WORK/asset")
        printf '%s  %s\n' "$(sha256sum <"${3%/*}/$asset" | cut -d' ' -f1)" "$asset" >"$3" ;;
    */v0.0.2/conchd_*)
        cp "$FIXTURE_WORK/candidate-conchd" "$3"
        printf '%s\n' "${3##*/}" >"$FIXTURE_WORK/asset" ;;
    */v0.0.1/conchd_*)
        cp "$CONCH_OPT/releases/v0.0.1/conchd" "$3"
        printf '%s\n' "${3##*/}" >"$FIXTURE_WORK/asset" ;;
    *) exit 99 ;;
esac
STUB
cat >"$work/bin/release-verifier" <<'STUB'
#!/usr/bin/env bash
case "$1:$2" in
    release:download)
        asset=$7
        dir=${*: -1}
        case "$3" in
            v0.0.1) cp "$CONCH_OPT/releases/v0.0.1/conchd" "$dir/$asset" ;;
            v0.0.2) cp "$FIXTURE_WORK/candidate-conchd" "$dir/$asset" ;;
            *) exit 99 ;;
        esac
        if [[ $8 = --pattern ]]; then
            printf '%s  %s\n' "$(sha256sum <"$dir/$asset" | cut -d' ' -f1)" "$asset" >"$dir/checksums.txt"
        fi ;;
    attestation:verify)
        sha=$(sha256sum <"$3")
        printf '[{"verificationResult":{"statement":{"subject":[{"name":"%s","digest":{"sha256":"%s"}}]}}}]\n' "${3##*/}" "${sha%% *}" ;;
    *) exit 99 ;;
esac
STUB
cat >"$work/bin/git" <<'STUB'
#!/usr/bin/env bash
[[ $1 = -C ]] || exit 99
shift 2
case "$1" in
    rev-parse) printf 'fixture-ref\n' ;;
    cat-file) [[ -f $FIXTURE_DEPLOY/${3##*/} ]] ;;
    ls-tree) printf 'ops/deploy/%s\n' add-instance.sh remove-instance.sh list-instances.sh conch-backup.sh conch-upgrade.sh instance-class.sh staging-dispatch.sh staging-resources.sh ;;
    show) cat "$FIXTURE_DEPLOY/${2##*/}" ;;
    *) exit 99 ;;
esac
STUB
cat >"$work/bin/doctl" <<'STUB'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$FIXTURE_WORK/provider"
[[ $1 = --context && ( $2 = conch-staging || $2 = conch-production ) &&
    $3 = compute && $4 = domain && $5 = records && $7 = example.test ]] || exit 99
case "$6" in
    list) cat "$FIXTURE_WORK/records" ;;
    delete) sed -i "/^$8 /d" "$FIXTURE_WORK/records" ;;
    *) exit 99 ;;
esac
STUB
cat >"$work/bin/getent" <<'STUB'
#!/usr/bin/env bash
case "$*" in
    'passwd conch-staging') [[ -e $FIXTURE_WORK/staging-user ]] ;;
    'ahostsv4 '*.example.test) echo '203.0.113.7 STREAM' ;;
    'ahostsv6 '*.example.test) echo '2001:db8::7 STREAM' ;;
    *) exit 2 ;;
esac
STUB
printf '#!/bin/sh\nexit 0\n' >"$work/bin/caddy"
cp "$work/bin/caddy" "$work/bin/ss"
# shellcheck disable=SC2016 # expanded by the fixture command
printf '#!/bin/sh\ntouch "$FIXTURE_WORK/staging-user"\n' >"$work/bin/useradd"
# shellcheck disable=SC2016 # expanded by the fixture command
printf '#!/bin/sh\n[ ! -e "$FIXTURE_WORK/fail-userdel" ] || exit 99\nrm -f "$FIXTURE_WORK/staging-user"\n' >"$work/bin/userdel"
printf '#!/bin/sh\necho 2\n' >"$work/bin/nproc"
chmod +x "$work/bin/"*

# Run the real dispatcher against fixture paths. Production always uses the
# fixed droplet paths and clears the SSH-provided environment.
mkdir "$work/dispatch"
cp "$deploy/"*.sh "$deploy/conchd-staging.conf" "$work/dispatch/"
sed -i -e "s|PATH=/usr/sbin:/usr/bin:/sbin:/bin|PATH=$work/bin:/usr/sbin:/usr/bin:/sbin:/bin FIXTURE_WORK=$work CONCH_ETC=$CONCH_ETC CONCH_OPT=$CONCH_OPT CONCH_PROC_DIR=$CONCH_PROC_DIR CONCH_DATA_ROOT=$CONCH_DATA_ROOT CONCH_SYSTEMD_DIR=$CONCH_SYSTEMD_DIR CONCH_BACKUP_DIR=$CONCH_BACKUP_DIR CONCH_CADDYFILE=$CONCH_CADDYFILE CONCH_TMPFILES_DIR=$CONCH_TMPFILES_DIR TMPDIR=$work|" \
    -e "s|^etc=/etc/conch$|etc=$CONCH_ETC|" \
    -e "s|/opt/conch/instances/staging/|$CONCH_OPT/instances/staging/|g" \
    "$work/dispatch/staging-dispatch.sh"

case "$(uname -m)" in
    x86_64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) fail "unsupported test architecture" ;;
esac
candidate=$(printf '%s  conchd_v0.0.1_linux_%s\n' "$digest" "$arch" | sha256sum)
candidate=${candidate%% *}

workstation_all() {
    local environment=$1 target=$2
    shift 2
    : >"$work/remote-upgrade"
    "$root/ops/conch-server" --env "$environment" upgrade v0.0.1 "$@" >"$work/out" 2>&1 ||
        fail "workstation $environment no-name upgrade: $(cat "$work/out")"
    local expected="* v0.0.1 $target"
    if [ "$environment" = staging ]; then expected="upgrade staging v0.0.1 $digest *"; fi
    # shellcheck disable=SC2053 # the wildcard covers the deployment operator
    [[ $(cat "$work/remote-upgrade") = $expected ]] ||
        fail "workstation $environment no-name upgrade passed the wrong targets: $(cat "$work/remote-upgrade")"
}
host_all() {
    local environment=$1 port=$2
    shift 2
    : >"$work/probes"
    "$deploy/conch-upgrade.sh" "$@" --verified-sha256 "$digest" v0.0.1 >"$work/out" 2>&1 ||
        fail "host $environment no-name upgrade: $(cat "$work/out")"
    [[ $(cat "$work/probes") = "http://127.0.0.1:$port/healthz" ]] ||
        fail "host $environment no-name upgrade probed the wrong targets: $(cat "$work/probes")"
}
refuses() {
    local message=$1
    shift
    if "$@" >"$work/out" 2>&1; then fail "unexpected success: $*"; fi
    grep -Fq -- "$message" "$work/out" || fail "$*: expected '$message': $(cat "$work/out")"
}

dispatch() { SSH_ORIGINAL_COMMAND=$1 "$work/dispatch/staging-dispatch.sh"; }
server() { "$root/ops/conch-server" --env "$@"; }
onpty() {
    local answer=$1
    shift
    printf '%s\n' "$answer" | SHELL=/bin/bash script -qec "$(printf '%q ' "$@")" /dev/null | tr -d '\r'
}

wrong_class() {
    case "$1" in
        add) refuses 'belongs to instance class production, expected staging' "$deploy/add-instance.sh" --instance-class staging alpha example.test --dry-run ;;
        remove) refuses 'belongs to instance class production, expected staging' "$deploy/remove-instance.sh" --instance-class staging alpha ;;
        upgrade) refuses 'belongs to instance class production, expected staging' "$deploy/conch-upgrade.sh" --instance-class staging --verified-sha256 "$digest" v0.0.1 alpha ;;
        rollback) refuses 'belongs to instance class staging, expected production' "$deploy/conch-upgrade.sh" --rollback staging ;;
        backup)
            cp "$CONCH_ETC/staging.env" "$CONCH_ETC/staging-canary.env"
            refuses 'belongs to instance class staging, expected production' "$deploy/conch-backup.sh" staging-canary ;;
        list)
            [[ $("$deploy/list-instances.sh" --names) = alpha &&
                $("$deploy/list-instances.sh" --instance-class staging --names) = staging ]] ||
                fail "list exposed an instance from the wrong class" ;;
        *) fail "unknown class test: $1" ;;
    esac
    [ ! -s "$work/services" ] || fail "an instance from the wrong class changed a service"
}

invalid_class() {
    cp "$CONCH_ETC/staging.env" "$work/staging-env"
    for line in 'CONCH_INSTANCE_CLASS=' 'CONCH_INSTANCE_CLASS=typo' ' CONCH_INSTANCE_CLASS=staging' \
        'CONCH_INSTANCE_CLASS = staging' 'CONCH_INSTANCE_CLASS="staging"' 'export CONCH_INSTANCE_CLASS=staging' $'CONCH_INSTANCE_CLASS=staging\nCONCH_INSTANCE_CLASS=production'; do
        sed '/^CONCH_INSTANCE_CLASS=/d' "$work/staging-env" >"$CONCH_ETC/staging.env"
        printf '%s\n' "$line" >>"$CONCH_ETC/staging.env"
        refuses 'could not determine the instance class' "$deploy/list-instances.sh" --instance-class staging --names
    done
    printf 'CONCH_INSTANCE_CLASS=staging\0\n' >"$CONCH_ETC/staging.env"
    refuses 'could not determine the instance class' "$deploy/list-instances.sh" --instance-class staging --names
    cp "$work/staging-env" "$CONCH_ETC/staging.env"
    chmod 0660 "$CONCH_ETC/staging.env"
    refuses 'could not determine the instance class' "$deploy/list-instances.sh" --instance-class staging --names
}

topology() {
    case "$1" in
        marker)
            printf 'staging\n' >"$CONCH_ETC/environment"
            refuses 'could not verify' server staging list
            printf 'production\n' >"$CONCH_ETC/environment"
            server staging list >"$work/out" 2>&1 || fail "production marker refused: $(cat "$work/out")"
            grep -q '^staging ' "$work/out" || fail 'staging missing from list'
            if grep -q '^alpha ' "$work/out"; then fail 'production listed over staging'; fi ;;
        domain)
            sed -i 's/staging.example.test/staging.other.test/' "$work/settings/server-staging.env"
            refuses 'same-host staging must use staging.example.test' server staging list
            [ ! -s "$work/ssh" ] || fail "wrong domain reached SSH" ;;
        host)
            sed -i 's/203.0.113.7/203.0.113.8/' "$work/settings/server-staging.env"
            refuses 'same-host staging must use the production SSH host' server staging list
            [ ! -s "$work/ssh" ] || fail "wrong host reached SSH" ;;
        default)
            sed -i '/^CONCH_SERVER_TOPOLOGY=/d' "$work/settings/server-staging.env"
            refuses 'have the same SSH host' server staging list
            [ ! -s "$work/ssh" ] || fail "separate-droplet configuration reached shared host" ;;
        name)
            refuses 'same-host staging requires the instance name staging' server staging new alpha --release v0.0.1
            refuses "is reserved" server production new staging --release v0.0.1
            [ ! -s "$work/ssh" ] || fail "wrong name reached SSH" ;;
        *) fail "unknown topology test: $1" ;;
    esac
}

pressure() {
    local what=$1
    case "$what" in
        memory) printf 'MemAvailable: 1310719 kB\n' >"$CONCH_PROC_DIR/meminfo"; what='projected available memory is below 768 MiB' ;;
        load) printf '3.01 3.00 3.00 1/5 9\n' >"$CONCH_PROC_DIR/loadavg"; what='load exceeds 1.5 per core' ;;
        missing-rss) rm "$CONCH_PROC_DIR/400/status"; what='staging resource preflight failed' ;;
        *) fail "unknown pressure test: $what" ;;
    esac
    refuses "$what" dispatch 'new --preflight'
    refuses "$what" dispatch 'start staging'
    [ ! -s "$work/services" ] || fail "staging started under pressure"
}

capacities() {
    local property
    for property in cpu swap tasks; do
        printf '%s\n' "$property" >"$work/bad-caps"
        refuses 'resource caps are not active' dispatch 'start staging'
    done
    [ ! -s "$work/services" ] || fail "staging started without its resource caps"
    rm "$work/bad-caps"
    printf '3.00 3.00 3.00 1/5 9\n' >"$CONCH_PROC_DIR/loadavg"
    printf 'MemAvailable: 1310720 kB\n' >"$CONCH_PROC_DIR/meminfo"
    dispatch 'start staging' >"$work/out" 2>&1 || fail "at the limits: $(cat "$work/out")"
    grep -qFx 'start conchd@staging' "$work/services" || fail "staging did not start"
    grep -qF 'CPUs 2, load 3.00, MemAvailable 1310720 KiB, production RSS 123456 KiB, projected available 786432 KiB' "$work/out" ||
        fail "preflight did not report the measurements: $(cat "$work/out")"
    dispatch 'stop staging'
    grep -qFx 'stop conchd@staging' "$work/services" || fail "staging did not stop"
    dispatch 'smoke staging' >"$work/out" 2>&1 || fail "smoke did not verify the running release: $(cat "$work/out")"
}

dispatcher() {
    for command in '' 'start alpha' 'stop alpha' 'rm alpha' 'new alpha example.test --release v0.0.1' \
        'upgrade alpha v0.0.1' 'rollback alpha' 'smoke alpha' 'list --all-classes' 'sync' 'bash' \
        'sh -c id' 'stop staging;id' $'start staging\nid' 'stop staging extra'; do
        refuses 'expected a staging operation and its exact arguments' dispatch "$command"
    done
    : >"$CONCH_ETC/staging.env"
    for operation in start stop smoke rm; do
        refuses 'belongs to instance class production, expected staging' dispatch "$operation staging"
    done
    [ ! -s "$work/services" ] || fail "a forbidden SSH command reached systemctl"
}

teardown_refusal() {
    sed -i '/^CONCH_INSTANCE_CLASS=/d' "$CONCH_ETC/staging.env"
    refuses 'belongs to instance class production, expected staging' server staging rm staging
    [ -f "$CONCH_ETC/staging.env" ] && [ ! -s "$work/services" ] && [ ! -s "$work/provider" ] ||
        fail "refused rm changed host or DNS state"
}

teardown() {
    mkdir "$CONCH_DATA_ROOT/staging" "$CONCH_SYSTEMD_DIR/conchd@staging.service.d"
    cp "$deploy/conchd-staging.conf" "$CONCH_SYSTEMD_DIR/conchd@staging.service.d/50-conch-staging.conf"
    printf 'staging-fedcba98: unrelated-fixture-key\n' >>"$CONCH_ETC/livekit-keys"
    cp "$CONCH_ETC/alpha.env" "$work/alpha-before"
    onpty staging "$root/ops/conch-server" --env staging rm staging >"$work/out" || fail "teardown: $(cat "$work/out")"
    [ ! -e "$CONCH_ETC/staging.env" ] && [ ! -e "$CONCH_DATA_ROOT/staging" ] &&
        [ ! -e "$CONCH_OPT/instances/staging" ] && [ ! -e "$CONCH_SYSTEMD_DIR/conchd@staging.service.d" ] ||
        fail "teardown left staging state"
    cmp -s "$work/alpha-before" "$CONCH_ETC/alpha.env" &&
        cmp -s "$work/caddy-production" "$CONCH_CADDYFILE" &&
        [[ $(readlink "$CONCH_OPT/instances/alpha/current") = "$CONCH_OPT/releases/v0.0.1" ]] ||
        fail "teardown changed production"
    [[ $(cat "$CONCH_ETC/livekit-keys") = $'alpha-01234567: fixture\nstaging-fedcba98: unrelated-fixture-key' ]] ||
        fail "teardown removed another LiveKit key"
    [[ $(cut -d' ' -f1 "$work/records") = $'1\n4\n5' ]] ||
        fail "teardown removed the wrong DNS records: $(cat "$work/records")"
    if grep -Evq '^--context conch-staging compute domain records (list|delete) example.test ' "$work/provider"; then
        fail "teardown used an unrelated provider operation"
    fi
}

teardown_shared_block() {
    sed -i 's/^staging\.example\.test {/alpha.example.test {/' "$CONCH_CADDYFILE"
    cp "$CONCH_CADDYFILE" "$work/shared-before"
    refuses 'malformed' dispatch 'rm staging'
    cmp -s "$work/shared-before" "$CONCH_CADDYFILE" || fail "teardown changed an unrelated Caddy site"
    [[ ! -s $work/services && -e $CONCH_ETC/staging.env ]] || fail "teardown modified the host with an unrelated site in its block"
}

host_domain() {
    rm "$CONCH_ETC/staging.env" "$CONCH_OPT/instances/staging/current"
    rmdir "$CONCH_OPT/instances/staging"
    cp "$work/caddy-production" "$CONCH_CADDYFILE"
    sed -i '/^staging-/d' "$CONCH_ETC/livekit-keys"
    sed -i '/^CONCHD_LIVEKIT_URL=/d' "$CONCH_ETC/alpha.env"
    refuses 'could not confirm the production domain' dispatch 'new staging example.test --release v0.0.1 --yes'
    [[ ! -s $work/services && ! -e $CONCH_ETC/staging.env ]] || fail "new changed a host with no verified production domain"
}

clear_staging() {
    rm "$CONCH_ETC/staging.env" "$CONCH_OPT/instances/staging/current"
    rmdir "$CONCH_OPT/instances/staging"
    cp "$work/caddy-production" "$CONCH_CADDYFILE"
    sed -i '/^staging-/d' "$CONCH_ETC/livekit-keys"
}

new_instance() {
    clear_staging
    sed -i '/^[45] /d' "$work/records"
    onpty y "$root/ops/conch-server" --env staging new staging --release v0.0.1 --operator "Fixture O'Brien" >"$work/out" ||
        fail "new: $(cat "$work/out")"
    grep -qFx 'CONCH_INSTANCE_CLASS=staging' "$CONCH_ETC/staging.env" || fail "new did not write the class"
    [[ $(stat -c %a "$CONCH_ETC/staging.env") = 600 ]] || fail "staging instance env permissions"
    local cap=$CONCH_SYSTEMD_DIR/conchd@staging.service.d/50-conch-staging.conf
    [[ $(cat "$cap") = *$'\n[Service]\nMemoryMax=512M\nMemorySwapMax=0\nTasksMax=512\nCPUQuota=50%\nCPUWeight=50' ]] ||
        fail "incorrect staging drop-in contents"
    grep -qFx 'start conchd@staging' "$work/services" || fail "new did not start staging"
    if grep -Eq '(backup@staging|^enable conchd@staging)' "$work/services"; then fail "staging is enabled at boot or has a backup timer"; fi
    grep -q 'staging.example.test' "$CONCH_CADDYFILE" || fail "new did not create the staging domain"
}

backup_local() {
    mkdir "$CONCH_DATA_ROOT/staging"
    sqlite3 "$CONCH_DATA_ROOT/staging/conch.db" 'create table fixture (id integer);'
    printf '#!/bin/sh\nexit 98\n' >"$work/bin/rclone"
    chmod +x "$work/bin/rclone"
    CONCH_BACKUP_RCLONE_DEST=fixture "$deploy/conch-backup.sh" --instance-class staging staging >"$work/out" 2>&1 ||
        fail "staging backup: $(cat "$work/out")"
    compgen -G "$CONCH_BACKUP_DIR/.staging/staging/conch-staging-*.tar.gz" >/dev/null ||
        fail "staging archive is not isolated from the pull inventory"
    grep -qF 'no off-site copy was made' "$work/out" || fail "staging backup did not stay local"
}

pending_upgrade() {
    ln -s "$work/unfinished" "$CONCH_OPT/instances/staging/rollback-pending"
    refuses 'staging has an unfinished upgrade record' dispatch 'start staging'
    refuses 'staging has an unfinished upgrade record' dispatch 'smoke staging'
    [ ! -s "$work/services" ] || fail "staging started before finishing the previous upgrade"
}

make_candidate() {
    printf '#!/bin/sh\n# New release.\nexit 0\n' >"$work/candidate-conchd"
    candidate_executable=$(sha256sum <"$work/candidate-conchd")
    candidate_executable=${candidate_executable%% *}
}

upgrade_staging() {
    mkdir "$CONCH_DATA_ROOT/staging"
    sqlite3 "$CONCH_DATA_ROOT/staging/conch.db" 'create table fixture (id integer);'
    dispatch "upgrade staging v0.0.2 $candidate_executable fixture" >"$work/out" 2>&1 ||
        fail "staging upgrade: $(cat "$work/out")"
}

deployment_evidence() {
    make_candidate
    upgrade_staging
    [[ $(readlink "$CONCH_OPT/instances/staging/current") = "$CONCH_OPT/releases/v0.0.2" &&
        $(readlink "$CONCH_OPT/instances/alpha/current") = "$CONCH_OPT/releases/v0.0.1" ]] ||
        fail "upgrade changed the wrong release pointer"
    dispatch 'rollback staging' >"$work/out" 2>&1 || fail "staging rollback: $(cat "$work/out")"
    jq -es 'map([.environment, .instance, .result, .operator, .verified_by]) ==
        [["staging", "staging", "ok", "staging-key", "operator-supplied"],
         ["staging", "staging", "rolled_back", "staging-key", null]]' \
        "$CONCH_OPT/state/deploys.jsonl" >/dev/null || fail "journal did not identify the staging class"
}

production_isolation() {
    make_candidate
    mkdir "$CONCH_DATA_ROOT/alpha"
    sqlite3 "$CONCH_DATA_ROOT/alpha/conch.db" 'create table fixture (id integer);'
    # Exercise the pointer and unit checks independently.
    rm "$CONCH_OPT/instances/staging/current"
    "$deploy/conch-upgrade.sh" --verified-sha256 "$candidate_executable" v0.0.2 >"$work/out" 2>&1 ||
        fail "production upgrade with a missing staging pointer: $(cat "$work/out")"
    ln -s "$CONCH_OPT/releases/v0.0.1" "$CONCH_OPT/instances/staging/current"
    touch "$work/bad-staging-unit"
    "$deploy/conch-upgrade.sh" --rollback alpha >"$work/out" 2>&1 ||
        fail "production rollback with an invalid staging unit: $(cat "$work/out")"
    rm "$CONCH_OPT/instances/staging/current"
    "$deploy/add-instance.sh" beta example.test --dry-run >"$work/out" 2>&1 ||
        fail "production new with a missing staging pointer and invalid unit: $(cat "$work/out")"
    if grep -Fq 'conchd@staging' "$work/services"; then fail "production changed the staging unit"; fi
}

unreadable_staging() {
    chmod 000 "$CONCH_ETC/staging.env"
    "$deploy/list-instances.sh" --names >"$work/names" 2>"$work/out" ||
        fail "production list: $(cat "$work/out")"
    [[ $(cat "$work/names") = alpha ]] && grep -Fq 'skipping staging entry' "$work/out" ||
        fail "production list did not report the skipped staging entry"
    server production upgrade v0.0.1 --candidate-sha256 "$candidate" >"$work/out" 2>&1 ||
        fail "production upgrade with an unsafe staging env: $(cat "$work/out")"
    "$deploy/add-instance.sh" beta example.test --dry-run >"$work/out" 2>&1 ||
        fail "production new with an unsafe staging env: $(cat "$work/out")"
    refuses 'could not determine the instance class' dispatch 'list --names'
    refuses 'could not determine the instance class' dispatch 'rm staging'
}

stopped_staging_port() {
    # With no listener and an unsafe env file, only Caddy reserves 8102.
    chmod 0660 "$CONCH_ETC/staging.env"
    refuses 'port 8102 is taken' "$deploy/add-instance.sh" beta example.test --port 8102 --dry-run
    # Review of #2565: a "to" line in a reverse_proxy block and a quoted
    # upstream reserve their ports too; a commented-out one does not.
    printf 'extra.example.test {\n\treverse_proxy {\n\t\tto 127.0.0.1:8103\n\t}\n\treverse_proxy "127.0.0.1:8104"\n\t# reverse_proxy 127.0.0.1:8105\n}\n' >>"$CONCH_CADDYFILE"
    refuses 'port 8103 is taken' "$deploy/add-instance.sh" beta example.test --port 8103 --dry-run
    refuses 'port 8104 is taken' "$deploy/add-instance.sh" beta example.test --port 8104 --dry-run
    "$deploy/add-instance.sh" beta example.test --port 8105 --dry-run >/dev/null 2>&1 || fail 'a commented-out upstream reserved port 8105'
}

confirmation_timeout() {
    local operation=$1 answer
    local -a args
    if [ "$operation" = add ]; then
        clear_staging
        args=("$deploy/add-instance.sh" --instance-class staging staging example.test --release v0.0.1)
        answer=y
    else
        args=("$deploy/remove-instance.sh" --instance-class staging staging)
        answer=staging
    fi
    # Simulate Bash's timeout status for the exact production timeout, without
    # waiting five minutes. A read without -t can still consume the answer.
    cat >"$work/timeout.bash" <<'STUB'
read() {
    if [[ $* = '-r -t 300 answer' ]]; then
        return 142
    fi
    builtin read "$@"
}
STUB
    refuses 'staging confirmation did not complete' onpty "$answer" env BASH_ENV="$work/timeout.bash" "${args[@]}"
    flock -n "$CONCH_ETC" true || fail "$operation kept the deployment lock after timeout"
    [ ! -s "$work/services" ] || fail "$operation changed services after timeout"
}

teardown_recovery() {
    rm "$CONCH_ETC/staging.env"
    mkdir "$CONCH_DATA_ROOT/staging" "$CONCH_DATA_ROOT/staging-other"
    touch "$work/staging-user"
    mkdir "$CONCH_SYSTEMD_DIR/conchd@staging.service.d"
    cp "$deploy/conchd-staging.conf" "$CONCH_SYSTEMD_DIR/conchd@staging.service.d/50-conch-staging.conf"
    refuses 'malformed' server staging rm staging
    cp "$work/caddy-production" "$CONCH_CADDYFILE"
    refuses 'could not rule out a staging key' server staging rm staging
    sed -i '/^staging-/d' "$CONCH_ETC/livekit-keys"
    touch "$CONCH_OPT/instances/staging/.unowned"
    refuses 'unexpected staging path' server staging rm staging
    rm "$CONCH_OPT/instances/staging/.unowned"
    [ ! -s "$work/services" ] && [ ! -s "$work/provider" ] || fail "ambiguous recovery made changes"
    onpty staging "$root/ops/conch-server" --env staging rm staging >"$work/out" ||
        fail "recovery: $(cat "$work/out")"
    [[ ! -e $CONCH_DATA_ROOT/staging && ! -e $CONCH_OPT/instances/staging &&
        ! -e $CONCH_SYSTEMD_DIR/conchd@staging.service.d && ! -e $work/staging-user ]] ||
        fail "recovery left staging paths"
    [[ -d $CONCH_DATA_ROOT/staging-other && -L $CONCH_OPT/instances/alpha/current ]] &&
        cmp -s "$work/caddy-production" "$CONCH_CADDYFILE" &&
        [[ $(cat "$CONCH_ETC/livekit-keys") = "alpha-01234567: fixture" &&
            $(cut -d' ' -f1 "$work/records") = $'1\n4\n5' ]] || fail "recovery changed unrelated resources"
    : >"$work/provider"
    refuses 'nothing of staging is on this droplet' server staging rm staging
    [ ! -s "$work/provider" ] || fail "a failed recovery touched DNS"
}

failed_staging_add_hint() {
    clear_staging
    touch "$work/fail-staging-start" "$work/fail-userdel"
    refuses 'ROLLBACK INCOMPLETE: remove what is left with conch-server --env staging rm staging.' \
        onpty y "$deploy/add-instance.sh" --instance-class staging staging example.test --release v0.0.1
    [[ ! -e $CONCH_ETC/staging.env && -e $work/staging-user ]] || fail "fixture did not leave an interrupted add"
}

staging_release_gate() {
    make_candidate
    upgrade_staging
    local release=$CONCH_OPT/releases/v0.0.2
    local marker=$release/.installer-class approved
    [[ $(cat "$marker") = staging && $(stat -c '%u:%a' "$marker") = "$UID:644" ]] ||
        fail "staging release did not record its installer"
    approved=$(printf '%s  conchd_v0.0.2_linux_%s\n' "$candidate_executable" "$arch" | sha256sum)
    approved=${approved%% *}
    local -a new=(onpty y "$root/ops/conch-server" --env production new beta --release v0.0.2 --port 8103)
    refuses 'was installed by staging' "${new[@]}"
    refuses 'was installed by staging' "$deploy/add-instance.sh" beta example.test --release v0.0.2 --dry-run
    refuses 'does not match the approved candidate SHA-256' "${new[@]}" --candidate-sha256 "$candidate"
    chmod 0664 "$marker"
    refuses 'invalid installer class marker' "${new[@]}" --candidate-sha256 "$approved"
    chmod 0644 "$marker"
    [ ! -s "$work/provider" ] || fail "candidate refusal reached DNS"
    printf '6 A beta 203.0.113.7\n7 AAAA beta 2001:db8::7\n' >>"$work/records"
    printf '\n# Tampered fixture.\n' >>"$release/conchd"
    refuses 'installed v0.0.2 executable does not match the verified candidate' "${new[@]}" --candidate-sha256 "$approved"
    cat "$work/candidate-conchd" >"$release/conchd"
    "${new[@]}" --candidate-sha256 "$approved" >"$work/out" 2>&1 ||
        fail "production new with an approved staging release: $(cat "$work/out")"
    [[ $(readlink "$CONCH_OPT/instances/beta/current") = "$release" ]] || fail "new did not pin the approved executable"
}

staging_ports() {
    local port
    for port in 8080 9000 65535; do
        refuses 'expected a staging operation and its exact arguments' dispatch "new staging example.test --release v0.0.1 --port $port"
    done
    for port in 8081 8999; do
        refuses 'already exists' dispatch "new staging example.test --release v0.0.1 --port $port"
    done
}

dns_custody() {
    local section
    section=$(sed -n '/^## Same-host staging$/,/^## Staging$/p' "$root/docs/deploy.md")
    [[ $section = *'with domain-only'* && $section = *'write'*'access to the production zone'* &&
        $section = *"Record Nick's acceptance of shared DNS"* ]] || fail "same-host DNS custody is incomplete"
}

backup_pull() {
    ssh-keygen -qt ed25519 -N '' -f "$work/id_pull"
    printf 'production\n' >"$CONCH_BACKUP_DIR/.conch-environment"
    mkdir "$CONCH_BACKUP_DIR/alpha" "$CONCH_BACKUP_DIR/staging"
    local stamp archive
    stamp=$(date -u -d '5 minutes ago' +%Y%m%dT%H%M%SZ)
    for name in alpha staging; do
        archive=$CONCH_BACKUP_DIR/$name/conch-$name-$stamp.tar.gz
        printf 'fixture' >"$archive"
        sha256sum "$archive" >"$archive.sha256"
        touch -d '5 minutes ago' "$archive" "$archive.sha256"
    done
    local -a pull=("$root/ops/backup-pull.sh" --key "$work/id_pull" --host "$CONCH_BACKUP_DIR" --dest "$work/pull" --dry-run)
    "${pull[@]}" --env production >"$work/out" 2>&1 || fail "production backup pull: $(cat "$work/out")"
    grep -q 'conch-alpha-' "$work/out" || fail "production pull did not see its archive"
    if grep -q 'conch-staging-' "$work/out"; then fail "production pull selected staging"; fi
    refuses 'same-host staging keeps its backups on the droplet' "${pull[@]}" --env staging
}

case "${1:-}" in
    workstation-production) workstation_all production alpha --candidate-sha256 "$candidate" ;;
    workstation-staging) workstation_all staging staging ;;
    host-production) host_all production 8101 ;;
    host-staging) host_all staging 8102 --instance-class staging ;;
    class-*) wrong_class "${1#class-}" ;;
    invalid-class) invalid_class ;;
    topology-*) topology "${1#topology-}" ;;
    pressure-*) pressure "${1#pressure-}" ;;
    caps) capacities ;;
    dispatcher) dispatcher ;;
    teardown) teardown ;;
    teardown-refusal) teardown_refusal ;;
    teardown-shared-block) teardown_shared_block ;;
    host-domain) host_domain ;;
    new) new_instance ;;
    backup-local) backup_local ;;
    backup-pull) backup_pull ;;
    deployment-evidence) deployment_evidence ;;
    production-isolation) production_isolation ;;
    unreadable-staging) unreadable_staging ;;
    stopped-staging-port) stopped_staging_port ;;
    timeout-*) confirmation_timeout "${1#timeout-}" ;;
    teardown-recovery) teardown_recovery ;;
    failed-add-hint) failed_staging_add_hint ;;
    staging-release-gate) staging_release_gate ;;
    staging-ports) staging_ports ;;
    dns-custody) dns_custody ;;
    pending-upgrade) pending_upgrade ;;
    '')
        for test in workstation-production workstation-staging host-production host-staging \
            class-add class-remove class-upgrade class-rollback class-backup class-list invalid-class \
            topology-marker topology-domain topology-host topology-default topology-name \
            pressure-memory pressure-load pressure-missing-rss caps dispatcher teardown-refusal teardown teardown-shared-block host-domain new backup-local backup-pull deployment-evidence pending-upgrade \
            production-isolation unreadable-staging stopped-staging-port timeout-add timeout-remove teardown-recovery failed-add-hint staging-release-gate staging-ports dns-custody; do
            "$0" "$test"
            ok "$test"
        done ;;
    *) fail "unknown test case $1" ;;
esac
