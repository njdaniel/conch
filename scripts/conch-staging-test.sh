#!/usr/bin/env bash
# Exercise the workstation workflow with local provider and droplet fixtures.
# An optional case name and script path let a mutation be tested in isolation.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
script=${CONCH_STAGING_TEST_SCRIPT:-$PWD/ops/conch-staging}
only=${1:-}
(( $# <= 1 )) || exit 2

fail() { printf 'conch-staging-test: FAIL: %s\n' "$*" >&2; exit 1; }
ok() { printf 'conch-staging-test: ok: %s\n' "$*"; }
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
export FIXTURE_STATE=$tmp/state FIXTURE_LOG=$tmp/log FIXTURE_REMOTE_BIN=$tmp/remote
export CONCH_SERVER_CONFIG_DIR=$tmp/config
export FIXTURE_KEYGEN
FIXTURE_KEYGEN=$(command -v ssh-keygen)
config=$CONCH_SERVER_CONFIG_DIR
state=$FIXTURE_STATE
log=$FIXTURE_LOG
record=$config/staging-provision.json
output=$tmp/stdout errors=$tmp/stderr
stage_zone=staging.example.net
firewall=00000000-0000-0000-0000-000000000042
tag=v0.1.0-alpha.24
desktop=conch-desktop_0.1.0.alpha.24_amd64.deb
mkdir "$tmp/bin" "$FIXTURE_REMOTE_BIN" "$state"
export PATH="$tmp/bin:$PATH"

cat >"$tmp/stub" <<'STUB'
#!/usr/bin/env bash
# shellcheck disable=SC2016 # expected provider output and remote snippets are literals.
set -euo pipefail
state=$FIXTURE_STATE
config=$CONCH_SERVER_CONFIG_DIR
tool=${0##*/}
ip=192.0.2.41
zone=staging.example.net
firewall=00000000-0000-0000-0000-000000000042
log() { printf '%s\n' "$*" >>"$FIXTURE_LOG"; }
bad() { log "unexpected:$tool:$*"; printf 'unexpected %s call: %s\n' "$tool" "$*" >&2; exit 97; }
printf -v operator_token 'conch_%043d' 0
arg() {
    local flag=$1
    shift
    while (( $# > 1 )); do
        if [[ $1 == "$flag" ]]; then printf '%s\n' "$2"; return; fi
        shift
    done
    bad "missing $flag"
}
array() { jq -cs '.' "$@"; }
team_id() {
    case "$1" in
        compute) [[ ! -e $state/shared ]] && echo team-compute || echo team-production ;;
        production) echo team-production ;;
        spaces) echo "${FIXTURE_SPACE_TEAM:-team-spaces}" ;;
        *) bad "team $1" ;;
    esac
}
replace() {
    local f=$1
    shift
    jq "$@" "$f" >"$f.next"
    mv -- "$f.next" "$f"
}

case "$tool" in
doctl)
    [[ -z ${DIGITALOCEAN_ACCESS_TOKEN+x} ]] || bad 'ambient DigitalOcean token'
    if [[ $* == version ]]; then echo 'doctl version 2.0.0-release'; exit; fi
    team=compute
    if [[ $1 == --config ]]; then
        [[ $2 == "$config/doctl-staging-spaces.yaml" && $4 == conch-staging ]] || bad "$@"
        team=spaces
        shift 2
    fi
    [[ $1 == --context ]] || bad "$@"
    case "$2" in
        conch-staging) ;;
        conch-production) [[ $team == compute ]] || bad "$@"; team=production ;;
        *) bad "$@" ;;
    esac
    shift 2
    if [[ ${FIXTURE_DRAIN_PROVIDER:-} == yes && $* == *' delete '* ]]; then
        # Interactive provider confirmations must not read the stage list.
        cat >/dev/null
    fi
    if [[ $team == production ]]; then
        log "production:$*"
        case "$*" in
            'account get -o json' | 'compute domain records list example.net -o json' | \
            'compute domain records list staging.example.net -o json' | 'compute droplet list -o json') ;;
            *) bad "production write $*" ;;
        esac
    fi
    case "$1 $2" in
        'account get') jq -nc --arg uuid "$(team_id "$team")" '[{team: {uuid: $uuid}}]' ;;
        'auth token') printf 'fake_%s_token\n' "$team" ;;
        'compute region' | 'compute image') echo 'nyc1 (ubuntu-24-04-x64)' ;;
        'compute ssh-key')
            case "$3" in
                import)
                    fp=$("$FIXTURE_KEYGEN" -E md5 -lf "$(arg --public-key-file "$@")" | awk '{sub(/^MD5:/, "", $2); print $2}')
                    jq -nc --arg name "$4" --arg fp "$fp" \
                        '{id: 51, name: $name, fingerprint: $fp}' >"$state/ssh-key"
                    log 'create:ssh-key:51'
                    array "$state/ssh-key" ;;
                delete)
                    [[ $# == 5 && $4 == 51 && $5 == --force ]] || bad "$@"
                    if [[ ${FIXTURE_DELETE_RETAINS:-} != ssh-key ]]; then rm -- "$state/ssh-key"; fi
                    log 'delete:ssh-key:51' ;;
                *) bad "$@" ;;
            esac ;;
        'compute droplet')
            case "$3" in
                create)
                    [[ $(arg --ssh-keys "$@") == 51 && $(arg --size "$@") == s-2vcpu-4gb &&
                       $(arg --image "$@") == ubuntu-24-04-x64 && $(arg --tag-names "$@") == conch-staging ]] || bad "$@"
                    grep -q '^      staging$' "$(arg --user-data-file "$@")" || bad 'cloud-init marker'
                    jq -nc --arg name "$4" --arg ip "$ip" \
                        '{id:41, name:$name, tags:["conch-staging"], networks:{v4:[{type:"public",ip_address:$ip}]}}' >"$state/droplet"
                    log 'create:droplet:41'
                    array "$state/droplet" ;;
                list)
                    files=("$state/production-droplet")
                    if [[ -e $state/shared && -e $state/droplet ]]; then files+=("$state/droplet"); fi
                    if [[ ${FIXTURE_PROD_DRIFT:-} == droplet && -e $state/droplet-deleted ]]; then
                        jq -cs '.[0].name = "production-changed"' "${files[@]}"
                    else
                        array "${files[@]}"
                    fi ;;
                delete)
                    [[ $# == 5 && $4 == 41 && $5 == --force ]] || bad "$@"
                    if [[ ${FIXTURE_DELETE_RETAINS:-} != droplet ]]; then rm -- "$state/droplet"; fi
                    touch "$state/droplet-deleted"
                    log 'delete:droplet:41' ;;
                *) bad "$@" ;;
            esac ;;
        'compute firewall')
            case "$3" in
                create)
                    [[ $(arg --droplet-ids "$@") == 41 &&
                       $(arg --inbound-rules "$@") == 'protocol:tcp,ports:22,address:192.0.2.0/24 '* ]] || bad "$@"
                    jq -nc --arg id "$firewall" --arg name "$(arg --name "$@")" \
                        '{id:$id,name:$name,droplet_ids:[41],tags:[],pending_changes:[]}' >"$state/firewall"
                    log "create:firewall:$firewall"
                    array "$state/firewall" ;;
                delete)
                    [[ $# == 5 && $4 == "$firewall" && $5 == --force ]] || bad "$@"
                    if [[ ${FIXTURE_DELETE_RETAINS:-} != firewall ]]; then rm -- "$state/firewall"; fi
                    log "delete:firewall:$firewall" ;;
                *) bad "$@" ;;
            esac ;;
        'compute domain')
            [[ $3 == records ]] || bad "$@"
            if [[ $team == production ]]; then
                if [[ ${FIXTURE_PROD_DRIFT:-} == dns && -e $state/droplet-deleted ]]; then
                    jq -cs '.[0].data = "production-changed"' "$state/production-dns"
                else
                    array "$state/production-dns"
                fi
                exit
            fi
            [[ $5 == "$zone" ]] || bad "$@"
            case "$4" in
                list)
                    shopt -s nullglob
                    array "$state/staging-kept" "$state"/dns-* ;;
                create)
                    name=$(arg --record-name "$@")
                    case "$name" in alpha) id=61 ;; livekit) id=62 ;; turn) id=63 ;; *) bad "$@" ;; esac
                    [[ $(arg --record-type "$@") == A && $(arg --record-data "$@") == "$ip" ]] || bad "$@"
                    jq -nc --argjson id "$id" --arg name "$name" --arg ip "$ip" \
                        '{id:$id,name:$name,type:"A",data:$ip}' >"$state/dns-$id"
                    log "create:dns:$id"
                    if [[ ${FIXTURE_DNS_WITHOUT_RECEIPT:-} == "$name" ]]; then exit 42; fi
                    array "$state/dns-$id" ;;
                delete)
                    [[ $# == 7 && $6 =~ ^6[1-3]$ && $7 == --force ]] || bad "$@"
                    if [[ ${FIXTURE_DELETE_RETAINS:-} != "dns-$6" ]]; then rm -- "$state/dns-$6"; fi
                    log "delete:dns:$6"
                    if [[ ${FIXTURE_INTERRUPT:-} == "dns-$6" ]]; then exit 42; fi ;;
                *) bad "$@" ;;
            esac ;;
        'spaces keys')
            [[ $team == spaces ]] || bad "$@"
            case "$3" in
                create)
                    [[ $* == *' --show -o json' ]] || bad "$@"
                    name=$4 role=${4##*-}
                    case "$role" in setup|backup|probe) ;; *) bad "$@" ;; esac
                    grant=$(arg --grants "$@")
                    bucket=${grant#bucket=}
                    bucket=${bucket%;permission=*}
                    id="fake${role}key"
                    jq -nc --arg name "$name" --arg access "$id" --arg bucket "$bucket" --arg permission "${grant##*=}" \
                        '{name:$name,access_key:$access,grants:[{bucket:$bucket,permission:$permission}]}' >"$state/$id"
                    log "create:spaces:$role"
                    jq -c '[. + {secret_key: "FakeSpacesSecret"}]' "$state/$id" ;;
                get)
                    [[ -f $state/$4 ]] || exit 44
                    array "$state/$4" ;;
                delete)
                    role=${4#fake}
                    role=${role%key}
                    rm -- "$state/$4"
                    log "delete:spaces:$role" ;;
                *) bad "$@" ;;
            esac ;;
        *) bad "$@" ;;
    esac
    ;;
curl)
    [[ $1 == -q && $* == *' --header @- '* ]] || bad "$@"
    IFS= read -r authorization
    path=${!#}
    if [[ ${FIXTURE_PINNED_SSH:-} == yes ]]; then
        [[ $path == http://127.0.0.1:8080/v1/* && $(arg --noproxy "$@") == '*' &&
           $authorization == "Authorization: Bearer $operator_token" ]] || bad 'staging loopback request'
        if IFS= read -r; then bad 'unexpected data after authorization header'; fi
        path=${path#http://127.0.0.1:8080}
        method=$(arg --request "$@")
        [[ ! -e $state/conch-stopped ]] || bad 'Conch was already stopped'
        log "loopback:$method:$path"
        case "$method $path" in
            'GET /v1/principals/81/credentials')
                touch "$state/credential-listed"
                jq -c '{credentials:map(select(.principal_id == 81))}' "$state/credentials" ;;
            'DELETE /v1/credentials/'9[1-9])
                id=${path##*/}
                replace "$state/credentials" --argjson id "$id" 'map(if .id == $id then .revoked_at = "now" else . end)'
                log "revoke:script:$id" ;;
            'POST /v1/principals/81/disable')
                [[ -e $state/ai ]] || bad 'no AI administrator to disable'
                touch "$state/ai-disabled"
                log 'revoke:ai:81' ;;
            'GET /v1/principals?kind=agent&state='*'&name_prefix=staging-admin')
                group=${path#*state=}; group=${group%%&*}
                ai_group=active
                if [[ -e $state/ai-disabled ]]; then ai_group=disabled; fi
                if [[ ! -e $state/ai ]]; then ai_group=missing; fi
                jq -nc --arg group "$group" --arg ai_group "$ai_group" --arg name "${FIXTURE_AI_NAME:-staging-admin}" '
                    {principals: (if $group == $ai_group then [{id:81, kind:"agent", name:$name,
                      disabled_at:(if $group == "disabled" then "now" else null end), live_credentials:0}] else [] end)}' ;;
            *) bad "$method $path" ;;
        esac
        exit
    fi
    [[ $path == https://api.digitalocean.com/v2/* ]] || bad "$path"
    path=${path#https://api.digitalocean.com/v2}
    log "lookup:$path"
    team=compute
    if [[ $path == /spaces/* || $authorization == 'Authorization: Bearer fake_spaces_token' ]]; then team=spaces; fi
    [[ $authorization == "Authorization: Bearer fake_${team}_token" ]] || bad 'lookup context'
    case "$path" in
        /account)
            jq -nc --arg uuid "$(team_id "$team")" '{account:{team:{uuid:$uuid}}}'
            printf '200\n'; exit ;;
        /droplets/41) f=droplet wrapper=droplet ;;
        "/firewalls/$firewall") f=firewall wrapper=firewall ;;
        /account/keys/51) f=ssh-key wrapper=ssh_key ;;
        "/domains/$zone/records/"6[1-3]) f=dns-${path##*/} wrapper=domain_record ;;
        /spaces/keys/fake*key) f=${path##*/} wrapper=key ;;
        *) bad "$path" ;;
    esac
    code=200
    if [[ -e $state/$f ]]; then
        if [[ ${FIXTURE_RECHECK_MISMATCH:-} == "$f" ]]; then
            # The first lookup passes. The lookup immediately before delete sees drift.
            if [[ -e $state/lookup-$f ]]; then
                jq -nc --slurpfile obj "$state/$f" --arg key "$wrapper" '
                    {($key): ($obj[0] | if $key == "firewall" then .droplet_ids += [10] else .id = 999 end)}'
                printf '200\n'; exit
            fi
            touch "$state/lookup-$f"
        fi
        jq -c --arg key "$wrapper" '{($key):.}' "$state/$f"
    elif [[ ${FIXTURE_BAD_ABSENCE:-} == "$f" ]]; then
        echo '{"id":"forbidden"}'
        code=404
    else
        echo '{"id":"not_found"}'
        code=404
    fi
    printf '%s\n' "$code"
    ;;
aws)
    [[ ${AWS_CONFIG_FILE:-} == /dev/null && ${AWS_SHARED_CREDENTIALS_FILE:-} == /dev/null &&
       -z ${AWS_PROFILE+x} && ${AWS_SECRET_ACCESS_KEY:-} == FakeSpacesSecret ]] || bad 'AWS configuration'
    [[ $(arg --endpoint-url "$@") == https://nyc3.digitaloceanspaces.com ]] || bad "$@"
    while [[ $1 != s3api ]]; do shift; done
    shift
    operation=$1
    role=${AWS_ACCESS_KEY_ID#fake}
    role=${role%key}
    [[ -f $state/$AWS_ACCESS_KEY_ID ]] || bad 'AWS credential'
    bucket=$(jq -r '.space.bucket' "$config/staging-provision.json")
    if [[ $operation != list-buckets ]]; then [[ $2 == --bucket && $3 == "$bucket" ]] || bad "$@"; fi
    case "$operation" in
        list-buckets) [[ $role == setup ]] || bad "$@"; echo '{"Buckets":[{"Name":"production-bucket"}]}' ;;
        create-bucket)
            [[ $role == setup ]] || bad "$@"
            touch "$state/bucket"
            log 'create:bucket'
            jq -nc --arg bucket "$bucket" '{Location:("/" + $bucket)}'
            if [[ ${FIXTURE_INTERRUPT:-} == bucket ]]; then exit 42; fi ;;
        put-bucket-versioning) [[ $role == setup ]] || bad "$@"; touch "$state/versioned" ;;
        get-bucket-versioning)
            [[ $role == backup && -e $state/versioned ]] || bad "$@"
            echo '{"Status":"Enabled"}' ;;
        list-object-versions)
            if [[ ! -e $state/bucket ]]; then
                printf 'An error occurred (NoSuchBucket) when calling the ListObjectVersions operation: %s\n' "$bucket" >&2
                exit 254
            fi
            if [[ $* == *' --max-keys 1 '* ]]; then
                [[ $role == probe ]] || bad "$@"
                jq -nc --arg bucket "$bucket" '{Name:$bucket}'
            else
                jq -nc --arg bucket "$bucket" --slurpfile versions "$state/versions" \
                    '{Name:$bucket, IsTruncated:false, Versions:$versions}'
            fi ;;
        list-multipart-uploads)
            jq -nc --arg bucket "$bucket" --slurpfile uploads "$state/uploads" \
                --argjson truncated "${FIXTURE_TRUNCATED:-false}" \
                '{Bucket:$bucket, IsTruncated:$truncated, Uploads:$uploads}' ;;
        delete-object)
            [[ $role == backup && $4 == --key=* && $5 == --version-id=* ]] || bad "$@"
            key=${4#*=} version=${5#*=}
            jq -cs --arg key "$key" --arg version "$version" \
                'map(select(.Key == $key and .VersionId == $version)) | length == 1' "$state/versions" | grep -qx true
            jq -c --arg key "$key" --arg version "$version" \
                'select(.Key != $key or .VersionId != $version)' "$state/versions" >"$state/next"
            mv -- "$state/next" "$state/versions"
            log "delete:version:$version" ;;
        abort-multipart-upload)
            [[ $role == backup && $4 == --key=staging/* && $5 == --upload-id=upload1 ]] || bad "$@"
            : >"$state/uploads"
            log 'delete:upload:upload1' ;;
        delete-bucket)
            [[ $role == probe && ! -s $state/versions && ! -s $state/uploads ]] || bad "$@"
            rm -- "$state/bucket"
            log 'delete:bucket' ;;
        *) bad "$@" ;;
    esac
    ;;
gh)
    [[ $GH_HOST == github.com && ${GH_PROMPT_DISABLED:-} == 1 &&
       $(arg --repo "$@") == njdaniel/conch ]] || bad "$@"
    case "$1 $2" in
        'release view')
            log "release:view:$3"
            if [[ ${FIXTURE_RELEASE:-} == missing ]]; then exit 4; fi
            jq -nc --arg tag "${FIXTURE_RELEASE_TAG:-$3}" --argjson draft "${FIXTURE_DRAFT:-false}" \
                '{tagName:$tag,isDraft:$draft,isPrerelease:true}' ;;
        'release download')
            tag=$3 version=${3#v}
            dir=$(arg --dir "$@")
            server=conchd_${tag}_linux_amd64
            desktop=conch-desktop_${version/-/.}_amd64.deb
            log "release:download:$tag"
            [[ $* == *" --pattern $server --pattern $desktop --pattern checksums.txt --pattern release-evidence.json" ]] || bad "$@"
            printf 'server payload\n' >"$dir/$server"
            printf 'desktop payload\n' >"$dir/$desktop"
            (cd "$dir" && sha256sum "$server" "$desktop") >"$dir/checksums.txt"
            server_sha=$(sha256sum <"$dir/$server"); desktop_sha=$(sha256sum <"$dir/$desktop")
            case "${FIXTURE_MANIFEST:-}" in
                duplicate)
                    first=$(head -1 "$dir/checksums.txt")
                    printf '%s\n' "$first" >>"$dir/checksums.txt" ;;
                wrong-digest)
                    # Both attested metadata files agree on a digest that is
                    # different from the actual server binary's digest.
                    printf -v server_sha '%064d' 0
                    printf '%s  %s\n' "$server_sha" "$server" "${desktop_sha%% *}" "$desktop" >"$dir/checksums.txt" ;;
            esac
            candidate=$(sha256sum <"$dir/checksums.txt")
            jq -nc --arg tag "$tag" --arg sha "${FIXTURE_EVIDENCE_SHA:-${candidate%% *}}" \
                --arg server "$server" --arg sv "${server_sha%% *}" \
                --arg desktop "$desktop" --arg dv "${desktop_sha%% *}" \
                '{tag:$tag, candidate_sha256:$sha, base:{assets:{($server):$sv,($desktop):$dv}}}' >"$dir/release-evidence.json" ;;
        'attestation verify')
            name=${3##*/}
            [[ $(arg --signer-workflow "$@") == njdaniel/conch/.github/workflows/release.yml &&
               $(arg --source-ref "$@") == refs/tags/v0.1.0-alpha.24 && $(arg --format "$@") == json ]] || bad "$@"
            log "release:attest:$name"
            sha=$(sha256sum <"$3")
            if [[ ${FIXTURE_WRONG_SUBJECT:-} == "$name" ]]; then name=other; fi
            jq -nc --arg name "$name" --arg sha "${sha%% *}" \
                '[{verificationResult:{statement:{subject:[{name:$name,digest:{sha256:$sha}}]}}}]' ;;
        *) bad "$@" ;;
    esac
    ;;
ssh-keygen)
    if [[ $1 == -t ]]; then exec "$FIXTURE_KEYGEN" -q -N '' "$@"; fi
    exec "$FIXTURE_KEYGEN" "$@"
    ;;
ssh)
    [[ $* == *'StrictHostKeyChecking=yes'* && $* == *'IdentityAgent=none'* ]] || bad "$@"
    while [[ $1 != -- ]]; do shift; done
    shift
    case "$1" in
        root@192.0.2.10)
            remote=$(cat)
            [[ $remote == *'== production'* && $remote == *'/etc/conch/rclone.conf'* ]] || bad "$remote"
            printf 'https://nyc3.digitaloceanspaces.com\nproduction-bucket\n' ;;
        root@192.0.2.41)
            [[ ! -e /proc/$$/fd/3 ]] || bad 'staging SSH inherited the stage loop descriptor'
            [[ $2 != *"$operator_token"* ]] || bad 'bearer leaked into SSH arguments'
            FIXTURE_PINNED_SSH=yes PATH="$FIXTURE_REMOTE_BIN:$PATH" bash -c "$2" ;;
        *) bad "$@" ;;
    esac
    ;;
cat)
    case "$*" in
        /etc/conch/environment)
            log 'ssh:marker'
            if [[ ${FIXTURE_MARKER_AFTER_LIST:-} == production && -e $state/credential-listed ]]; then
                echo production
            else
                echo "${FIXTURE_MARKER:-staging}"
            fi ;;
        /etc/conch/alpha.env) printf 'CONCHD_LISTEN=%s\n' "${FIXTURE_CONCH_LISTEN:-127.0.0.1:8080}" ;;
        *) exec /bin/cat "$@" ;;
    esac ;;
rclone) [[ $* == 'obscure -' ]] || bad "$@"; cat >/dev/null; echo 'FakeObscure' ;;
sudo)
    case "$*" in
        "apt install ./conch-desktop_"*) [[ -f $3 ]] || bad "$@"; log "apt:$3" ;;
        *' bootstrap-operator '*)
            [[ $* == *'--name staging-owner' ]] || bad "$@"
            printf '%s\n' "$operator_token"
            log 'owner:bootstrap' ;;
        *' operator setup '*)
            [[ $* == *'--origin https://alpha.staging.example.net 71' ]] || bad "$@"
            printf 'https://alpha.staging.example.net/setup#FakeSetupLink\n'
            log 'owner:setup' ;;
        *) bad "$@" ;;
    esac ;;
install)
    if [[ $* == *'/dev/stdin'* ]]; then
        target=${!#}
        /bin/cat >"$state/remote-${target##*/}"
    fi ;;
apt-get) [[ $* == 'install -y rclone' ]] || bad "$@" ;;
systemctl)
    case "$*" in
        'restart conchd@alpha') log 'restart:conch' ;;
        'start conch-backup@alpha') log 'smoke:backup' ;;
        'show --property=LoadState --value '*) echo loaded ;;
        'show --property=ActiveState --value '*) echo inactive ;;
        'stop conchd@alpha.service') log 'stop:conch'; touch "$state/conch-stopped" ;;
        'stop conch-backup@alpha.timer' | 'stop conch-backup@alpha.service' | \
        'disable conch-backup@alpha.timer') ;;
        *) bad "$@" ;;
    esac ;;
journalctl)
    [[ -z ${FIXTURE_BACKUP_FAIL:-} ]] && echo 'copied off-site' || echo 'backup skipped' ;;
conch)
    [[ -z ${CONCH_TOKEN+x} && $CONCH_SERVER == "https://alpha.$zone" &&
       $CONCH_CONFIG_DIR == "$config"/staging-work.*/staging-conch && ! -e $state/conch-stopped ]] || bad "$@"
    case "$*" in
        login)
            IFS= read -r token
            [[ $token == "$operator_token" ]] || bad 'operator token'
            (umask 077; mkdir -p "$CONCH_CONFIG_DIR"; jq -nc --arg origin "$CONCH_SERVER" --arg token "$token" \
                '{($origin):{token:$token}}' >"$CONCH_CONFIG_DIR/credentials.json") ;;
        whoami) printf 'id: 71\nname: staging-owner\nowner: true\nkind: human\n' ;;
        'admin ai-admin create --entry-name conch-staging staging-admin')
            touch "$state/ai"
            echo 'created agent staging-admin (id 81)' >&2
            if [[ ${FIXTURE_INTERRUPT:-} == ai-principal ]]; then exit 42; fi
            echo '{"token":"FakeMCPToken"}'
            if [[ ${FIXTURE_INTERRUPT:-} == ai ]]; then exit 42; fi ;;
        'admin credential issue --json --label '*)
            [[ ${!#} == 81 ]] || bad "$@"
            next=$(jq 'map(.id) | max + 1' "$state/credentials")
            identity=$(jq -nc --argjson id "$next" --arg label "$(arg --label "$@")" \
                '{id:$id,principal_id:81,label:$label}')
            replace "$state/credentials" --argjson key "$identity" '. + [$key]'
            jq -nc --argjson key "$identity" '{credential:$key,token:"FakeScriptToken"}'
            if [[ ${FIXTURE_INTERRUPT:-} == credential ]]; then exit 42; fi ;;
        *) bad "$@" ;;
    esac ;;
*) bad "$@" ;;
esac
STUB
chmod +x "$tmp/stub"
for tool in doctl curl aws gh ssh-keygen ssh rclone conch sudo; do ln -s "$tmp/stub" "$tmp/bin/$tool"; done
for tool in cat sudo install apt-get systemctl journalctl; do ln -s "$tmp/stub" "$FIXTURE_REMOTE_BIN/$tool"; done

run() { "$script" "$@" >"$output" 2>"$errors"; }
succeed() {
    if ! run "$@"; then
        cat "$output" "$errors" >&2
        fail "expected success from $*"
    fi
}
reject() {
    if run "$@"; then fail "expected refusal from $*"; fi
    omits "$log" 'unexpected:'
}
contains() { grep -qF -- "$2" "$1" || fail "$1 is missing $2"; }
omits() { if grep -qF -- "$2" "$1"; then fail "$1 unexpectedly contains $2"; fi; }
record_is() { jq -e "$1" "$record" >/dev/null || fail "record check $1"; }
edit_record() {
    jq "$@" "$record" >"$record.next"
    chmod 0600 "$record.next"
    mv -- "$record.next" "$record"
}
events() { sed -n -E '/^(delete:|revoke:|stop:)/p' "$log"; }
check_events() {
    local actual
    actual=$(events)
    if [[ $actual != "$1" ]]; then
        diff -u <(printf '%s\n' "$1") <(printf '%s\n' "$actual") >&2 || true
        fail 'unexpected teardown order or targets'
    fi
}
check_no_writes() {
    [[ -z $(events) ]] || fail 'teardown mutated resources after failed check'
    omits "$log" 'unexpected:'
}
new_fixture() {
    rm -rf -- "$config" "$state"
    mkdir -m 0700 "$config" "$state"
    : >"$log"
    "$FIXTURE_KEYGEN" -q -t ed25519 -N '' -f "$config/production-key"
    (
        umask 077
        cat >"$config/server-production.env" <<EOF
CONCH_SERVER_ENV=production
CONCH_SERVER_HOST=root@192.0.2.10
CONCH_SERVER_DOMAIN=example.net
CONCH_SERVER_SSH_KEY=$config/production-key
CONCH_SERVER_DOCTL_CONTEXT=conch-production
EOF
        printf 'CONCH_SERVER_DOMAIN=%s\n' "$stage_zone" >"$config/server-staging.env"
        printf '192.0.2.10 %s\n' "$(cat "$config/production-key.pub")" >"$config/known_hosts-production"
        printf '192.0.2.41 %s\n' "$(cat "$config/production-key.pub")" >"$config/known_hosts-staging"
        : >"$config/doctl-staging-spaces.yaml"
    )
    printf '%s\n' '{"id":10,"name":"production","tags":[],"networks":{"v4":[]}}' >"$state/production-droplet"
    printf '%s\n' '{"id":11,"name":"www","type":"A","data":"192.0.2.10"}' >"$state/production-dns"
    printf '%s\n' '{"id":99,"name":"kept","type":"A","data":"192.0.2.41"}' >"$state/staging-kept"
    printf '%s\n' '[{"id":90,"principal_id":82,"label":"unrelated"}]' >"$state/credentials"
    : >"$state/versions"
    : >"$state/uploads"
}
provision() {
    local input=$'yes\n192.0.2.0/24\nyes\nyes'
    if [[ -e $state/shared ]]; then input=$'yes\n'"$input"; fi
    succeed provision <<<"$input"
    work=$(jq -er '.work' "$record")
    record_is '.stages == ["snapshot","droplet","firewall","dns","space","keys"]'
}
snapshot_fixture() {
    mkdir -p "$tmp/$1"
    cp -a -- "$config" "$state" "$tmp/$1/"
}
load_fixture() {
    rm -rf -- "$config" "$state"
    cp -a -- "$tmp/$1/config" "$tmp/$1/state" "$tmp/"
    work=$(jq -er '.work' "$record")
    : >"$log"
}
provisioned() {
    if [[ ! -d $tmp/provisioned ]]; then
        new_fixture
        provision
        snapshot_fixture provisioned
    fi
    load_fixture provisioned
}
verified() {
    if [[ ! -d $tmp/verified ]]; then
        provisioned
        succeed verify "$tag"
        snapshot_fixture verified
    fi
    load_fixture verified
}
installed() {
    if [[ ! -d $tmp/installed ]]; then
        verified
        succeed verify --bootstrap-owner
        succeed verify --owner-setup
        succeed verify --finish-install
        succeed verify --issue-credential 'synthetic smoke client'
        succeed verify --issue-credential 'second synthetic client'
        printf '%s\n' '{"Key":"staging/file","VersionId":"first"}' \
            '{"Key":"staging/a key * with spaces","VersionId":"second"}' >"$state/versions"
        printf '%s\n' '{"Key":"staging/in progress","UploadId":"upload1"}' >"$state/uploads"
        snapshot_fixture installed
    fi
    load_fixture installed
}

case_provision() {
    new_fixture
    DIGITALOCEAN_ACCESS_TOKEN=ambient AWS_PROFILE=production provision
    record_is '.droplet.id == 41 and .ssh_key.id == 51 and .dns == {alpha:61,livekit:62,turn:63}
      and .space.bucket == .run_name and .spaces_revoked.setup == true'
    [[ ! -e $state/fakesetupkey && -e $state/fakebackupkey ]] || fail 'setup key lifecycle'
    contains "$config/server-staging.env" 'CONCH_SERVER_HOST=root@192.0.2.41'
    contains "$config/server-staging.env" "CONCH_SERVER_SSH_KEY=$work/droplet-key"
    contains "$log" 'production:compute domain records list example.net -o json'
    contains "$log" 'production:compute droplet list -o json'
    [[ $(stat -c '%a' "$record" "$work/spaces-backup.json") == $'600\n600' ]] || fail 'receipt permissions'
    omits "$record" 'FakeSpacesSecret'
    omits "$output" 'FakeSpacesSecret'
    reject provision </dev/null
}
case_arguments() {
    new_fixture
    for cmd in provision teardown resume smoke-record; do reject "$cmd" --droplet-id 41; done
    reject verify "$tag" --token typed-secret
    reject verify 41
    reject verify --issue-credential client 81
    reject verify --owner-setup 71
    reject verify --desktop "$desktop"
    reject list
    [[ ! -s $log ]] || fail 'bad arguments reached a service'
    reject provision <<<'typed-secret'
    [[ ! -e $record ]] || fail 'invalid confirmation accepted'
    reject provision <<<$'yes\n41'
    omits "$log" 'create:'
}
case_zone_labels() {
    new_fixture
    sed -i 's/staging\.example\.net/not-staging.example.net/' "$config/server-staging.env"
    reject provision <<<$'yes\n192.0.2.0/24\nyes\nyes'
    contains "$errors" 'must contain a staging label'
    omits "$log" 'create:dns:'
    new_fixture
    sed -i 's/DOMAIN=example.net/DOMAIN=www.staging.example.net/' "$config/server-production.env"
    reject provision <<<$'yes\n192.0.2.0/24\nyes\nyes'
    contains "$errors" 'cannot contain a staging label'
    omits "$log" 'create:'
}
case_provision_guards() {
    new_fixture
    touch "$state/shared"
    reject provision <<<'no'
    omits "$log" 'create:'
    new_fixture
    FIXTURE_SPACE_TEAM=team-production reject provision </dev/null
    omits "$log" 'create:'
    new_fixture
    reject provision <<<$'yes\n0.0.0.0/0'
    omits "$log" 'create:'
    new_fixture
    printf '%s\n' '{"id":99,"name":"livekit","type":"TXT","data":"occupied"}' >"$state/staging-kept"
    reject provision <<<$'yes\n192.0.2.0/24\nyes\nyes'
    omits "$log" 'create:dns:'
    new_fixture
    reject provision <<<$'yes\n192.0.2.0/24\nyes\nno'
    record_is '.stages == ["snapshot","droplet","firewall"]'
    omits "$log" 'create:bucket'
}
case_provision_ipv4() {
    local cidr
    for cidr in 999.0.0.1/24 192.256.0.1/24 192.0.0.256/24 192.0.0000.1/24; do
        new_fixture
        reject provision <<<$'yes\n'"$cidr"
        contains "$errors" 'Use a trusted IPv4 CIDR'
        omits "$log" 'create:'
    done
}
case_verify() {
    provisioned
    reject verify --bootstrap-owner
    omits "$log" 'owner:bootstrap'
    succeed verify "$tag"
    for asset in "conchd_${tag}_linux_amd64" "$desktop" checksums.txt release-evidence.json; do
        contains "$log" "release:attest:$asset"
        if [[ $asset != release-evidence.json ]]; then contains "$output" "$asset"; fi
    done
    contains "$output" "Verified tag: $tag"
    succeed verify --shell </dev/null
    candidate=$(jq -er '.candidate' "$record")
    (
        cd "$candidate"
        cp -- "$script" ./conch-staging
        script=$PWD/conch-staging
        succeed verify --desktop
        contains "$log" "apt:./$desktop"
        : >"$log"
        printf 'modified\n' >>"$desktop"
        reject verify --desktop
        omits "$log" 'apt:'
    )
}
case_published_release() {
    provisioned
    FIXTURE_DRAFT=true reject verify "$tag"
    FIXTURE_RELEASE_TAG=v0.1.0-alpha.40 reject verify "$tag"
    FIXTURE_RELEASE=missing reject verify "$tag"
    omits "$log" 'release:download:'
    record_is '.candidate == null'
    [[ ! -s $output ]] || fail 'printed inputs for an unpublished release'
}
case_install_input_gate() {
    provisioned
    for asset in checksums.txt release-evidence.json "conchd_${tag}_linux_amd64" "$desktop"; do
        FIXTURE_WRONG_SUBJECT=$asset reject verify "$tag"
        [[ ! -s $output ]] || fail "printed install inputs before checking $asset"
    done
    FIXTURE_MANIFEST=duplicate reject verify "$tag"
    [[ ! -s $output ]] || fail 'printed install inputs with ambiguous manifest'
    FIXTURE_MANIFEST=wrong-digest reject verify "$tag"
    [[ ! -s $output ]] || fail 'printed install inputs with incorrect install digest'
    FIXTURE_EVIDENCE_SHA=wrong reject verify "$tag"
    [[ ! -s $output ]] || fail 'printed install inputs with mismatched evidence'
    record_is '.candidate == null'
    reject verify --bootstrap-owner
    omits "$log" 'owner:bootstrap'
}
case_verification_invalidates() {
    local failure
    for failure in draft attestation invalid-tag; do
        verified
        case "$failure" in
            draft) FIXTURE_DRAFT=true reject verify v0.1.0-alpha.25 ;;
            attestation) FIXTURE_WRONG_SUBJECT=release-evidence.json reject verify "$tag" ;;
            invalid-tag) reject verify v0.1.0-beta.1 ;;
        esac
        contains "$errors" 'Proceed to teardown.'
        [[ ! -s $output ]] || fail 'failed verification printed install inputs'
        record_is '.candidate == null and .candidate_tag == null and .candidate_receipt_sha256 == null'
        reject verify --bootstrap-owner
        omits "$log" 'owner:bootstrap'
    done
}
case_verification_receipt() {
    local candidate receipt missing step receipt_sha
    for missing in directory verified-candidate.json wrong-tag incomplete checksums.txt release-evidence.json \
        "conchd_${tag}_linux_amd64" "$desktop"; do
        verified
        candidate=$(jq -er '.candidate' "$record")
        receipt=$candidate/verified-candidate.json
        case "$missing" in
            directory) mv "$candidate" "$candidate.missing" ;;
            wrong-tag | incomplete)
                if [[ $missing == wrong-tag ]]; then
                    jq '.tag = "v0.1.0-alpha.25"' "$receipt" >"$receipt.next"
                else
                    jq 'del(.assets["release-evidence.json"])' "$receipt" >"$receipt.next"
                fi
                cat "$receipt.next" >"$receipt"
                receipt_sha=$(sha256sum <"$receipt")
                edit_record --arg sha "${receipt_sha%% *}" ".candidate_receipt_sha256 = \$sha" ;;
            *) rm -- "$candidate/$missing" ;;
        esac
        for step in --shell --bootstrap-owner --owner-setup --finish-install; do
            reject verify "$step" </dev/null
            contains "$errors" 'A complete verification receipt for the recorded alpha is required'
        done
        omits "$log" 'ssh:marker'
        omits "$log" 'owner:'
    done
    verified
    candidate=$(jq -er '.candidate' "$record")
    printf 'modified evidence\n' >>"$candidate/release-evidence.json"
    reject verify --bootstrap-owner
    omits "$log" 'owner:bootstrap'

    receipt=$candidate/verified-candidate.json
    receipt_sha=$(sha256sum <"$candidate/release-evidence.json")
    jq --arg sha "${receipt_sha%% *}" ".assets[\"release-evidence.json\"] = \$sha" "$receipt" >"$receipt.next"
    cat "$receipt.next" >"$receipt"
    reject verify --bootstrap-owner
    omits "$log" 'owner:bootstrap'
}
case_smoke() {
    installed
    record_is '.stages[-1] == "credentials" and .ai_admin.principal_id == 81 and
      (.script_credentials | map(.id)) == [91,92]'
    [[ $(stat -c %a "$work/staging-operator.token") == 600 ]] || fail 'operator token permissions'
    contains "$work/staging-rclone.conf" 'provider = DigitalOcean'
    contains "$state/remote-rclone.conf" 'remote = spaces:conch-staging-'
    contains "$state/remote-backup.env" 'CONCH_BACKUP_RCLONE_DEST=conch-crypt:conch'
    FIXTURE_MARKER=production reject smoke-record --restart
    omits "$log" 'restart:conch'
    succeed smoke-record --restart
    contains "$log" 'restart:conch'
    FIXTURE_BACKUP_FAIL=1 reject smoke-record
    record_is '.stages[-1] == "credentials"'
    succeed smoke-record
    record_is '.stages[-1] == "smoke"'
    contains "$output" 'copied off-site'
    reject smoke-record
}
case_staged_teardown() {
    installed
    succeed smoke-record
    : >"$log"
    CONCH_TOKEN=ambient FIXTURE_DRAIN_PROVIDER=yes succeed teardown <<<yes
    check_events "revoke:script:91
revoke:script:92
revoke:ai:81
stop:conch
delete:version:first
delete:version:second
delete:upload:upload1
delete:spaces:backup
delete:bucket
delete:spaces:probe
delete:dns:63
delete:dns:62
delete:dns:61
delete:firewall:$firewall
delete:droplet:41
delete:ssh-key:51"
    contains "$output" 'Teardown: smoke'
    contains "$output" 'Teardown checks passed.'
    contains "$log" 'ssh:marker'
    [[ -f $state/staging-kept && -f $state/production-droplet && -f $state/production-dns ]] ||
        fail 'unrelated resource removed'
    jq -e 'any(.[]; .id == 90 and .revoked_at == null)' "$state/credentials" >/dev/null ||
        fail 'unrelated credential revoked'
    contains "$work/staging-credentials-revoked.json" '"droplet_id":41'
    omits "$log" 'unexpected:'
}
case_stage_order_record() {
    provisioned
    edit_record '.stages |= reverse'
    reject teardown <<<yes
    contains "$errors" 'Invalid staging stage order'
    check_no_writes
}
case_recorded_only() {
    new_fixture
    FIXTURE_DNS_WITHOUT_RECEIPT=turn reject provision <<<$'yes\n192.0.2.0/24\nyes\nyes'
    work=$(jq -er '.work' "$record")
    record_is '.stages[-1] == "firewall" and .dns == {alpha:61,livekit:62}'
    # Alpha is recoverable from its surviving receipt. Turn has no usable receipt.
    edit_record 'del(.dns.alpha)'
    : >"$log"
    succeed teardown <<<yes
    record_is '.dns == {alpha:61,livekit:62}'
    contains "$output" 'Skipping dns: stage never completed.'
    contains "$log" 'delete:dns:61'
    contains "$log" 'delete:dns:62'
    omits "$log" '/records/63'
    omits "$log" 'delete:dns:63'
    [[ -f $state/dns-63 && -f $state/staging-kept ]] || fail 'unrecorded DNS changed'
}
case_exact_identity() {
    local change f filter
    for change in 'droplet|.name = "conch-staging-other"' 'firewall|.droplet_ids = [10]' \
        'ssh-key|.fingerprint = "other"' 'dns-61|.data = "192.0.2.10"'; do
        provisioned
        f=${change%%|*} filter=${change#*|}
        jq "$filter" "$state/$f" >"$state/next"
        mv "$state/next" "$state/$f"
        reject teardown <<<yes
        check_no_writes
    done
    provisioned
    FIXTURE_RECHECK_MISMATCH=dns-63 reject teardown <<<yes
    contains "$log" "lookup:/domains/$stage_zone/records/63"
    omits "$log" 'delete:dns:'
    omits "$log" 'delete:droplet:'
    provisioned
    FIXTURE_DELETE_RETAINS=dns-63 reject teardown <<<yes
    contains "$log" 'delete:dns:63'
    omits "$log" 'delete:dns:62'
    omits "$log" 'delete:droplet:'
}
case_delete_confirmation() {
    provisioned
    FIXTURE_RECHECK_MISMATCH=firewall reject teardown <<<no
    contains "$errors" 'Confirmation required to continue'
    [[ $(grep -c "^lookup:/firewalls/$firewall$" "$log") == 1 ]] || fail 'firewall rechecked before consent'
    check_no_writes
    [[ ! -e $work/production-before ]] || fail 'teardown began before consent'
    : >"$log"
    succeed teardown <<<yes
    contains "$log" "delete:firewall:$firewall"
    contains "$log" 'delete:dns:61'
    contains "$log" 'delete:droplet:41'
    contains "$log" 'delete:ssh-key:51'
    omits "$log" 'unexpected:'
}
case_compute_drift() {
    local resource path
    for resource in firewall droplet ssh-key; do
        provisioned
        case "$resource" in
            firewall) path=/firewalls/$firewall ;;
            droplet) path=/droplets/41 ;;
            ssh-key) path=/account/keys/51 ;;
        esac
        FIXTURE_RECHECK_MISMATCH=$resource reject teardown <<<yes
        [[ $(grep -c "^lookup:$path$" "$log") == 2 ]] || fail "$resource was not rechecked"
        omits "$log" "delete:$resource:"
        omits "$output" 'Teardown checks passed.'
    done
}
case_compute_delete_retained() {
    local resource
    for resource in firewall droplet ssh-key; do
        provisioned
        FIXTURE_DELETE_RETAINS=$resource reject teardown <<<yes
        contains "$log" "delete:$resource:"
        [[ -e $state/$resource ]] || fail "fixture removed $resource"
        omits "$output" 'Teardown checks passed.'
        if [[ $resource != ssh-key ]]; then omits "$log" 'delete:ssh-key:'; fi
    done
}
case_partial_install_marker() {
    verified
    succeed verify --shell </dev/null
    record_is '.install_started == true and .stages[-1] == "keys" and .ai_admin == null'
    : >"$log"
    FIXTURE_MARKER=production reject teardown <<<yes
    contains "$log" 'ssh:marker'
    omits "$log" 'loopback:'
    check_no_writes
    succeed resume <<<yes
    contains "$log" 'stop:conch'
}
case_pinned_revocation() {
    installed
    FIXTURE_MARKER_AFTER_LIST=production reject teardown <<<yes
    contains "$log" 'loopback:GET:/v1/principals/81/credentials'
    omits "$log" 'loopback:DELETE:'
    check_no_writes
    : >"$log"
    FIXTURE_CONCH_LISTEN=192.0.2.41:8080 reject resume <<<yes
    omits "$log" 'loopback:'
    check_no_writes
    succeed resume <<<yes
    contains "$log" 'loopback:DELETE:/v1/credentials/91'
    contains "$log" 'revoke:script:91'
    contains "$log" 'revoke:ai:81'
    contains "$log" 'stop:conch'
}
case_interrupted_ai_create() {
    verified
    succeed verify --bootstrap-owner
    succeed verify --owner-setup
    FIXTURE_INTERRUPT=ai reject verify --finish-install
    record_is '.stages[-1] == "install" and .ai_admin == null'
    [[ -s $work/staging-mcp.json && -s $work/created-ai-admin.log ]] || fail 'AI create receipts missing'
    : >"$log"
    FIXTURE_AI_NAME=unrelated reject teardown <<<yes
    contains "$log" 'loopback:GET:/v1/principals?kind=agent'
    record_is '.ai_admin == {name:"staging-admin", principal_id:81}'
    check_no_writes
    succeed resume <<<yes
    [[ $(events | sed -n '1,2p') == $'revoke:ai:81\nstop:conch' ]] || fail 'AI admin survived until service stop'

    verified
    succeed verify --bootstrap-owner
    succeed verify --owner-setup
    FIXTURE_INTERRUPT=ai-principal reject verify --finish-install
    record_is '.stages[-1] == "install" and .ai_admin == null'
    [[ -s $work/created-ai-admin.log && ! -s $work/staging-mcp.json ]] || fail 'expected only a principal receipt'
    succeed teardown <<<yes
    [[ $(events | sed -n '1,2p') == $'revoke:ai:81\nstop:conch' ]] || fail 'partially created principal survived'
}
case_interrupted_script_credential() {
    installed
    FIXTURE_INTERRUPT=credential reject verify --issue-credential interrupted
    record_is '(.script_credentials | map(.id)) == [91,92]'
    succeed teardown <<<yes
    record_is 'any(.script_credentials[]; .id == 93 and .principal_id == 81 and .label == "interrupted")'
    [[ $(events | sed -n '3,5p') == $'revoke:script:93\nrevoke:ai:81\nstop:conch' ]] ||
        fail 'issued script credential survived until service stop'
}
case_interrupted_space_create() {
    new_fixture
    FIXTURE_INTERRUPT=bucket reject provision <<<$'yes\n192.0.2.0/24\nyes\nyes'
    work=$(jq -er '.work' "$record")
    record_is '.stages[-1] == "dns" and .space.create_started == true and .space.created == null'
    [[ -s $work/created-space.json ]] || fail 'Space create receipt missing'
    succeed teardown <<<yes
    record_is '.space.created == true and .space.removed == true'
    contains "$log" 'delete:bucket'
}
case_resume_absence() {
    provisioned
    rm -- "$state/dns-63"
    reject teardown <<<yes
    check_no_writes
    [[ ! -e $work/production-before ]] || fail 'fresh teardown accepted missing DNS'

    installed
    FIXTURE_INTERRUPT=dns-63 reject teardown <<<yes
    contains "$log" 'delete:dns:63'
    omits "$log" 'delete:droplet:'
    [[ -f $work/production-before/SHA256SUMS ]] || fail 'pre-teardown snapshot missing'
    original=$(sha256sum <"$work/production-before/SHA256SUMS")
    : >"$log"
    reject teardown <<<yes
    check_no_writes
    FIXTURE_BAD_ABSENCE=dns-63 reject resume <<<yes
    check_no_writes
    contains "$log" "lookup:/domains/$stage_zone/records/63"
    succeed resume <<<yes
    omits "$log" 'revoke:script:'
    omits "$log" 'delete:dns:63'
    contains "$log" 'delete:dns:62'
    contains "$log" 'delete:droplet:41'
    [[ $(sha256sum <"$work/production-before/SHA256SUMS") == "$original" ]] || fail 'resume rewrote pre-teardown snapshot'
}
case_production_diff() {
    for drift in dns droplet; do
        provisioned
        FIXTURE_PROD_DRIFT=$drift reject teardown <<<yes
        contains "$output" 'production-changed'
        omits "$output" 'Teardown checks passed.'
        omits "$log" 'unexpected:'
        contains "$log" 'delete:droplet:41'
        find "$work" -name "production-${drift/droplet/droplets}.diff" -type f -size +0c |
            grep -q . || fail "missing raw production $drift diff"
    done
    new_fixture
    touch "$state/shared"
    provision
    : >"$log"
    succeed teardown <<<yes
    contains "$output" 'Teardown checks passed.'
    contains "$output" 'conch-staging-'
    [[ -f $state/production-droplet ]] || fail 'shared Compute deleted production'
}
case_credential_scope() {
    installed
    FIXTURE_MARKER=production reject teardown <<<yes
    check_no_writes
    installed
    jq 'map(if .id == 91 then .label = "elsewhere" else . end)' "$state/credentials" >"$state/next"
    mv "$state/next" "$state/credentials"
    reject teardown <<<yes
    contains "$log" 'ssh:marker'
    check_no_writes
    installed
    FIXTURE_SPACE_TEAM=team-production reject teardown <<<yes
    check_no_writes
    provisioned
    sed -i 's/-backup/-other/' "$state/fakebackupkey"
    reject teardown <<<yes
    check_no_writes
}
case_ssh_stdin() {
    installed
    succeed teardown <<<$'yes\nworkstation input that must never reach the revocation SSH command'
    contains "$log" 'ssh:marker'
    contains "$log" 'delete:ssh-key:51'
    omits "$log" 'unexpected:'
}
case_storage_inventory() {
    installed
    FIXTURE_TRUNCATED=true reject teardown <<<yes
    omits "$log" 'delete:version:'
    omits "$log" 'delete:spaces:backup'
    omits "$log" 'delete:bucket'
    installed
    printf '%s\n' '{"Key":"unrelated/file","UploadId":"upload1"}' >"$state/uploads"
    reject teardown <<<yes
    omits "$log" 'delete:version:'
    omits "$log" 'delete:bucket'
    provisioned
    jq '.grants[0].bucket = "production-bucket"' "$state/fakebackupkey" >"$state/next"
    mv "$state/next" "$state/fakebackupkey"
    reject teardown <<<yes
    check_no_writes
}
case_snapshot_seal() {
    provisioned
    FIXTURE_INTERRUPT=dns-63 reject teardown <<<yes
    chmod u+w "$work/production-before/dns.json"
    echo '[]' >"$work/production-before/dns.json"
    : >"$log"
    reject resume <<<yes
    contains "$errors" 'computed checksum did NOT match'
    check_no_writes
}

ran=0
for name in provision arguments zone_labels provision_guards provision_ipv4 verify published_release install_input_gate \
    verification_invalidates verification_receipt smoke staged_teardown stage_order_record recorded_only \
    exact_identity delete_confirmation compute_drift compute_delete_retained partial_install_marker pinned_revocation \
    interrupted_ai_create interrupted_script_credential interrupted_space_create resume_absence production_diff \
    credential_scope ssh_stdin storage_inventory snapshot_seal; do
    if [[ -n $only && $name != "$only" ]]; then continue; fi
    "case_$name"
    ok "$name"
    ran=1
done
(( ran )) || fail "unknown case $only"
