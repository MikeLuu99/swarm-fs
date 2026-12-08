#!/usr/bin/env bash
# Trusted worker startup. Never formats a remote volume or weakens isolation.
set -euo pipefail
umask 077

mode=${1:-serve}
case "$mode" in serve|preflight) ;; *) echo 'usage: entrypoint.sh {serve|preflight}' >&2; exit 1 ;; esac
gateway_config=${ANTONFS_GATEWAY_CONFIG:-/run/anton-fs/gateway.json}
case "$gateway_config" in /run/anton-fs/gateway.json|/run/anton-fs-policy/gateway.secret) ;;
    *) echo 'Unsupported gateway policy location.' >&2; exit 1 ;; esac
cgroup_root=${ANTONFS_CGROUP_ROOT:-/sys/fs/cgroup}
if [[ ! $cgroup_root =~ ^/[a-zA-Z0-9/_-]+$ ]]; then
    echo 'ANTONFS_CGROUP_ROOT must be a clean absolute cgroup v2 path.' >&2
    exit 1
fi
if [[ ! -c /dev/fuse ]]; then
    echo 'Worker cannot start: /dev/fuse is unavailable.' >&2
    exit 1
fi
if [[ $(stat -f -c %T "$cgroup_root") != cgroup2fs ]]; then
    echo 'Worker cannot start: a writable cgroup v2 hierarchy is required.' >&2
    exit 1
fi
controllers=$(cat "$cgroup_root/cgroup.controllers")
for controller in cpu memory pids; do
    if [[ " $controllers " != *" $controller "* ]]; then
        echo "Worker cannot start: cgroup v2 controller $controller is unavailable. No v1 fallback is permitted." >&2
        exit 1
    fi
done

cgroup_parent=$cgroup_root/anton-fs-tasks
demo_id=${ANTONFS_DEMO_ID:-}
team_id=${ANTONFS_TEAM_ID:-}
deployment_id=$demo_id$team_id
if [[ -n $deployment_id ]]; then
    if [[ ! $deployment_id =~ ^[0-9a-f]{32}$ ]]; then
        echo 'Invalid preset deployment identity.' >&2
        exit 1
    fi
    cgroup_parent+=-$deployment_id
fi
probe=/run/anton-fs-preflight
probe_mounted=0
volume_mounted=0
mount_pid=
gateway_pid=
board_pid=
cleanup() {
    trap - EXIT TERM INT
    if [[ -n $gateway_pid ]]; then
        kill -TERM "$gateway_pid" 2>/dev/null || true
        wait "$gateway_pid" 2>/dev/null || true
    fi
    if [[ -n $board_pid ]]; then
        kill -TERM "$board_pid" 2>/dev/null || true
        wait "$board_pid" 2>/dev/null || true
    fi
    if [[ $volume_mounted == 1 ]]; then timeout 15s juicefs umount /srv/juicefs || true; fi
    if [[ -n $mount_pid ]]; then
        kill -TERM "$mount_pid" 2>/dev/null || true
        wait "$mount_pid" 2>/dev/null || true
    fi
    if [[ $probe_mounted == 1 ]]; then timeout 10s juicefs umount "$probe/mount" || true; fi
    rmdir "$cgroup_parent" 2>/dev/null || true
}
# These controls affect this worker VM/delegation, never the physical Fly host.
echo '+cpu +memory +pids' > "$cgroup_root/cgroup.subtree_control"
mkdir "$cgroup_parent"
trap cleanup EXIT
trap 'exit 0' TERM INT
echo '+cpu +memory +pids' > "$cgroup_parent/cgroup.subtree_control"

# The image contains a prepared, credential-free CPU root. Never bind the host
# root or install dependencies during task startup.
for runtime_file in /bin/bash /usr/local/bin/python /usr/local/bin/anton-fs /etc/swarm-fs/runtime.json; do
    if [[ ! -f /srv/agent-runtime$runtime_file ]]; then
        echo 'Prepared CPU runtime is missing; rebuild the hosted worker image.' >&2
        exit 1
    fi
done
mkdir -p "$probe/mount"

# Probe FUSE with disposable LOCAL storage before reading cloud credentials.
juicefs --no-agent format --storage file --bucket "$probe/objects" \
    "sqlite3://$probe/meta.db" anton-fs-preflight > "$probe/fuse.log" 2>&1
juicefs --no-agent mount -d --no-internal --backup-meta 0 \
    --cache-dir "$probe/cache" --log "$probe/mount.log" \
    "sqlite3://$probe/meta.db" "$probe/mount" >> "$probe/fuse.log" 2>&1
probe_mounted=1
mkdir -p "$probe/mount/data" "$probe/mount/runs"
printf 'ready\n' > "$probe/mount/data/check"
[[ $(cat "$probe/mount/data/check") == ready ]]
cat > "$probe/policy.json" <<JSON
{
  "Policy": {
    "Root": "$probe/mount",
    "RunsRoot": "$probe/mount/runs",
    "RuntimeRoot": "/srv/agent-runtime",
    "Identity": {"UID": 1000, "GID": 1000},
    "Limits": {"MemoryBytes": 536870912, "PIDs": 256, "CPUQuota": 100000},
    "Agents": {"preflight": ["preflight"]},
    "Roles": {"preflight": [{"Path": "data", "Target": "/project"}]}
  },
  "Runner": {"Type": "gvisor", "Executable": "/usr/local/bin/runsc", "CgroupParent": "$cgroup_parent"}
}
JSON
# Exercises namespace creation, FUSE binds, clone3 placement, and cgroup cleanup.
if ! /usr/local/bin/anton-fs -config "$probe/policy.json" -agent preflight -- \
    /usr/local/bin/anton-fs sftp-worker . > "$probe/runner.log" 2>&1 < /dev/null; then
    echo 'Worker sandbox preflight failed:' >&2
    cat "$probe/runner.log" >&2
    exit 1
fi
if ! /usr/local/bin/anton-fs -config "$probe/policy.json" -agent preflight -- \
    /bin/bash -c 'set -euo pipefail; test "$(cat /project/check)" = ready; git --version; python -c "import ssl, sqlite3; print(\"CPU runtime ready\")"' \
    >> "$probe/runner.log" 2>&1; then
    echo 'Prepared CPU runtime preflight failed:' >&2
    cat "$probe/runner.log" >&2
    exit 1
fi
juicefs umount "$probe/mount"
probe_mounted=0
echo 'Worker preflight passed: FUSE, gVisor, cgroup v2, clone3, Bash/Python, and cleanup.'
if [[ $mode == preflight ]]; then exit 0; fi

for file in /run/anton-fs/storage.env /run/anton-fs/host_key; do
    if [[ ! -s $file ]]; then echo "Missing required runtime secret file: $file" >&2; exit 1; fi
    chmod 600 "$file"
done
if [[ ! -s $gateway_config ]]; then echo 'Missing gateway policy file.' >&2; exit 1; fi
# Only this fixed mountpoint is supervised below. The file is trusted shell
# configuration, as with scripts/storage.sh; do not accept it from task code.
if [[ -z $demo_id ]]; then
    (
        source /run/anton-fs/storage.env
        [[ $JUICEFS_BIN == /usr/local/bin/juicefs && $JUICEFS_MOUNTPOINT == /srv/juicefs ]]
    ) || { echo 'Hosted storage must use /usr/local/bin/juicefs and /srv/juicefs.' >&2; exit 1; }
fi
# Create empty mount targets for administrator-approved grants in the prepared
# runtime. Guest processes see its read-only root and only their scoped mounts.
targets=$(jq -r '[(.Projects[].Roles[]?[]? | .Target), (.Projects[] | select(.StateRoot != null and .StateRoot != "") | "/project/state")] | unique | .[]' "$gateway_config")
while IFS= read -r target; do
    [[ -z $target ]] && continue
    case "$target" in /project|/project/*|/memory|/memory/*|/inputs|/inputs/*) ;;
        *) echo 'Invalid runtime mount target in gateway configuration.' >&2; exit 1 ;; esac
    case "$target/" in *'/../'*|*'/./'*|*'//'*) echo 'Runtime mount targets must be clean paths.' >&2; exit 1 ;; esac
    mkdir -p -- "/srv/agent-runtime$target"
done <<< "$targets"
if mountpoint -q /srv/juicefs; then
    echo 'Refusing to replace an existing mount at /srv/juicefs.' >&2
    exit 1
fi
# Format only a fresh database in the dedicated demo volume. Cloud deployments
# always use the existing configured filesystem.
if [[ -n $demo_id ]]; then
    demo_storage=/var/lib/swarm-demo
    if ! mountpoint -q "$demo_storage"; then
        echo 'Demo requires its dedicated Docker volume.' >&2
        exit 1
    fi
    demo_meta=sqlite3://$demo_storage/meta.db
    if [[ ! -e $demo_storage/meta.db ]]; then
        juicefs --no-agent format --no-update --storage file --bucket "$demo_storage/objects" \
            "$demo_meta" "swarm-demo-$demo_id" > /run/anton-fs/demo-format.log 2>&1
    fi
    mkdir -p /srv/juicefs /var/cache/anton-fs
    juicefs --no-agent mount --no-internal --backup-meta 0 \
        --cache-dir /var/cache/anton-fs --cache-size 128M --writeback=false --open-cache=0 \
        "$demo_meta" /srv/juicefs > /run/anton-fs/juicefs.log 2>&1 &
else
    bash /opt/anton-fs/storage.sh mount /run/anton-fs/storage.env > /run/anton-fs/juicefs.log 2>&1 &
fi
mount_pid=$!
for ((attempt=0; attempt<240; attempt++)); do
    if mountpoint -q /srv/juicefs; then volume_mounted=1; break; fi
    if ! kill -0 "$mount_pid" 2>/dev/null; then
        echo 'JuiceFS mount failed. Inspect the private /run/anton-fs/juicefs.log.' >&2
        exit 1
    fi
    sleep 0.5
done
if [[ $volume_mounted != 1 ]]; then echo 'JuiceFS mount readiness timed out.' >&2; exit 1; fi
if [[ -n $demo_id ]]; then
    if ! timeout 10s jq -e -s --arg id "swarm-demo-$demo_id" --arg bucket "$demo_storage/objects" '
        length == 1 and (.[0] | .NoInternal == true and .Format.Name == $id and
            .Format.Storage == "file" and (.Format.Bucket | sub("/+$"; "")) == $bucket)
    ' /srv/juicefs/.config >/dev/null; then
        echo 'Demo volume does not match this deployment.' >&2
        exit 1
    fi
    lab=/srv/juicefs/lab
    # The gVisor task identity maps to host UID/GID 0 on the gofer.
    install -d -m 0755 "$lab/code" "$lab/datasets" "$lab/experiments" /srv/juicefs/task-runs
    if [[ ! -e $lab/code/train.py ]]; then
        install -m 0444 /opt/anton-fs/demo/train.py "$lab/code/train.py"
    fi
    if [[ ! -e $lab/datasets/train.csv ]]; then
        seed=$(mktemp -d "$lab/datasets/.seed.XXXXXX")
        /srv/agent-runtime/usr/local/bin/python /opt/anton-fs/demo/make-data.py "$seed/train.csv"
        chmod 0444 "$seed/train.csv"
        mv -- "$seed/train.csv" "$lab/datasets/train.csv"
        rmdir -- "$seed"
    fi
else
    bash /opt/anton-fs/storage.sh verify-mount /run/anton-fs/storage.env
    if [[ -n $team_id ]]; then
        /usr/local/bin/anton-fs team-provision "$team_id"
    fi
fi
# Messaging is an optional independent process. Its exit does not stop the
# filesystem gateway or JuiceFS mount; only required processes are supervised below.
if jq -e '.BoardEnabled != false and .Board != null' "$gateway_config" >/dev/null; then
    env -i PATH=/usr/local/bin:/usr/bin:/bin /usr/local/bin/anton-fs board serve --config "$gateway_config" > /run/anton-fs/board.log 2>&1 &
    board_pid=$!
fi
/usr/local/bin/anton-fs serve -config "$gateway_config" -cgroup-parent "$cgroup_parent" &
gateway_pid=$!
wait -n "$mount_pid" "$gateway_pid" || true
echo 'A required worker process exited; shutting down the worker.' >&2
exit 1
