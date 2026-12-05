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
        path=/opt/conch/instances/${4#conchd@}/current/conchd
        printf '{ path=%s ; argv[]=%s serve ; ... }\n' "$path" "$path" ;;
    'show --property=MainPID --value conchd@alpha') echo 400 ;;
    'show --property=MemoryMax,CPUQuotaPerSecUSec,CPUWeight conchd@'*)
        if [ -e "$FIXTURE_WORK/bad-caps" ]; then
            printf 'CPUQuotaPerSecUSec=infinity\nCPUWeight=50\nMemoryMax=536870912\n'
        else
            printf 'CPUQuotaPerSecUSec=500ms\nCPUWeight=50\nMemoryMax=536870912\n'
        fi ;;
    'is-active --quiet '* | 'is-enabled '*) exit 3 ;;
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
    *name=staging.example.test\&type=A) printf '{"Answer":[{"type":1,"data":"203.0.113.7"}]}\n' ;;
    *name=staging.example.test\&type=AAAA) printf '{"Answer":[{"type":28,"data":"2001:db8::7"}]}\n' ;;
    http://127.0.0.1:*/healthz)
        printf '%s\n' "${*: -1}" >>"$FIXTURE_WORK/probes"
        instance=alpha
        if [[ ${*: -1} = http://127.0.0.1:8102/healthz ]]; then instance=staging; fi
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
        cp "$CONCH_OPT/releases/v0.0.1/conchd" "$dir/$asset"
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
[[ $1 = --context && $2 = conch-staging && $3 = compute && $4 = domain && $5 = records && $7 = example.test ]] || exit 99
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
    'ahostsv4 staging.example.test') echo '203.0.113.7 STREAM' ;;
    'ahostsv6 staging.example.test') echo '2001:db8::7 STREAM' ;;
    *) exit 2 ;;
esac
STUB
printf '#!/bin/sh\nexit 0\n' >"$work/bin/caddy"
cp "$work/bin/caddy" "$work/bin/ss"
# shellcheck disable=SC2016 # expanded by the fixture command
printf '#!/bin/sh\ntouch "$FIXTURE_WORK/staging-user"\n' >"$work/bin/useradd"
# shellcheck disable=SC2016 # expanded by the fixture command
printf '#!/bin/sh\nrm -f "$FIXTURE_WORK/staging-user"\n' >"$work/bin/userdel"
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

sha_line() {
    case "$(uname -m)" in
        x86_64) arch=amd64 ;;
        aarch64 | arm64) arch=arm64 ;;
        *) fail "unsupported test architecture" ;;
    esac
    printf '%s  conchd_v0.0.1_linux_%s\n' "$digest" "$arch"
}
candidate=$(sha_line | sha256sum)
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
    touch "$work/bad-caps"
    refuses 'resource caps are not active' dispatch 'start staging'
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
    refuses 'no staging-class instance' server staging rm staging --force-normal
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

new_instance() {
    rm "$CONCH_ETC/staging.env" "$CONCH_OPT/instances/staging/current"
    rmdir "$CONCH_OPT/instances/staging"
    cp "$work/caddy-production" "$CONCH_CADDYFILE"
    sed -i '/^staging-/d' "$CONCH_ETC/livekit-keys"
    sed -i '/^[45] /d' "$work/records"
    onpty y "$root/ops/conch-server" --env staging new staging --release v0.0.1 --operator "Fixture O'Brien" >"$work/out" ||
        fail "new: $(cat "$work/out")"
    grep -qFx 'CONCH_INSTANCE_CLASS=staging' "$CONCH_ETC/staging.env" || fail "new did not write the class"
    [[ $(stat -c %a "$CONCH_ETC/staging.env") = 600 ]] || fail "staging instance env permissions"
    local cap=$CONCH_SYSTEMD_DIR/conchd@staging.service.d/50-conch-staging.conf
    [[ $(cat "$cap") = *$'\n[Service]\nMemoryMax=512M\nCPUQuota=50%\nCPUWeight=50' ]] || fail "incorrect staging drop-in contents"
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

deployment_evidence() {
    mkdir "$CONCH_DATA_ROOT/staging"
    sqlite3 "$CONCH_DATA_ROOT/staging/conch.db" 'create table fixture (id integer);'
    printf '#!/bin/sh\n# New release.\nexit 0\n' >"$work/candidate-conchd"
    local sha
    sha=$(sha256sum <"$work/candidate-conchd")
    dispatch "upgrade staging v0.0.2 ${sha%% *} fixture" >"$work/out" 2>&1 ||
        fail "staging upgrade: $(cat "$work/out")"
    [[ $(readlink "$CONCH_OPT/instances/staging/current") = "$CONCH_OPT/releases/v0.0.2" &&
        $(readlink "$CONCH_OPT/instances/alpha/current") = "$CONCH_OPT/releases/v0.0.1" ]] ||
        fail "upgrade changed the wrong release pointer"
    dispatch 'rollback staging' >"$work/out" 2>&1 || fail "staging rollback: $(cat "$work/out")"
    jq -es 'map(.environment + ":" + .instance + ":" + .result) == ["staging:staging:ok", "staging:staging:rolled_back"]' \
        "$CONCH_OPT/state/deploys.jsonl" >/dev/null || fail "journal did not identify the staging class"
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
    pending-upgrade) pending_upgrade ;;
    '')
        for test in workstation-production workstation-staging host-production host-staging \
            class-add class-remove class-upgrade class-rollback class-backup class-list invalid-class \
            topology-marker topology-domain topology-host topology-default topology-name \
            pressure-memory pressure-load pressure-missing-rss caps dispatcher teardown-refusal teardown teardown-shared-block host-domain new backup-local backup-pull deployment-evidence pending-upgrade; do
            "$0" "$test"
            ok "$test"
        done ;;
    *) fail "unknown test case $1" ;;
esac
