#!/usr/bin/env bash
# Local by default; an explicit private storage file opts into the existing dev DFS.
# Remote artifacts are retained. No remote format, migration, deletion or config edits.
set -euo pipefail
umask 077
if [[ $# -gt 1 ]]; then echo 'usage: bash scripts/test-ml-cpu.sh [/absolute/path/storage.secret]' >&2; exit 1; fi
storage_config=${1:-}
if [[ -n $storage_config && ( $storage_config != /* || ! -r $storage_config ) ]]; then
    echo 'Remote storage configuration must be a readable absolute file.' >&2; exit 1
fi
runtime_image=${SWARM_ML_RUNTIME_IMAGE:-swarm-fs-runtime:ml-cpu}
results=${SWARM_ML_RESULTS:-$PWD/bin/ml-cpu-$(date -u +%Y%m%dT%H%M%SZ)-$$}
mkdir -p "$results"
results=$(cd "$results" && pwd)
namespace=swarm-ml-$(date -u +%Y%m%dT%H%M%SZ)-$$-$RANDOM
printf 'Training namespace: %s\nResults: %s\n' "$namespace" "$results"
tempdir=$(mktemp -d "${TMPDIR:-/tmp}/swarm-ml.XXXXXX")
runtime_container=
local_data=
cleanup() {
    status=$?
    trap - EXIT
    if [[ -n $runtime_container ]]; then docker rm "$runtime_container" >/dev/null || status=1; fi
    if [[ -n $local_data ]]; then docker volume rm "$local_data" >/dev/null || status=1; fi
    rm -rf "$tempdir" || status=1
    exit "$status"
}
trap cleanup EXIT
docker build -f deploy/Dockerfile.runtime --build-arg RUNTIME_REQUIREMENTS=examples/ml-cpu/requirements.lock \
    -t "$runtime_image" . > "$results/runtime-build.private.log" 2>&1
arch=$(docker image inspect "$runtime_image" --format '{{.Architecture}}')
case "$arch" in amd64|arm64) ;; *) echo 'unsupported CPU runtime architecture' >&2; exit 1 ;; esac
runtime_container=$(docker create "$runtime_image" /bin/true)
mkdir "$tempdir/runtime"
docker cp "$runtime_container":/. "$tempdir/runtime/"
docker image inspect "$runtime_image" --format '{{json .Id}}' > "$results/runtime-image.json"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tempdir/mount.test" .
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$tempdir/anton-fs" .
docker run --rm --entrypoint cat anton-fs-worker /usr/local/bin/juicefs > "$tempdir/juicefs"
chmod 755 "$tempdir/juicefs"
docker build -f deploy/Dockerfile.test -t anton-fs-test . > "$results/test-image-build.private.log" 2>&1
# Dataset preparation is trusted example code inside a disposable image, with no
# network, cloud credentials, or access to any existing user files.
docker run --rm --network none --entrypoint /usr/local/bin/python \
    --mount type=bind,source="$PWD/examples/ml-cpu",target=/example,readonly \
    --mount type=bind,source="$tempdir",target=/fixture \
    "$runtime_image" /example/make-data.py /fixture/train.csv
network=(--network none)
remote=( -e SWARM_REMOTE_TEST=0 )
mounts=()
if [[ -n $storage_config ]]; then
    network=(--network bridge)
    remote=( -e SWARM_REMOTE_TEST=1 )
    mounts+=( --mount type=bind,source="$storage_config",target=/run/storage.env,readonly )
else
    local_data=$(docker volume create --label swarm.test=ml-cpu)
    mounts+=( --mount type=volume,source="$local_data",target=/ml-data )
fi
for phase in prepare train verify; do
    echo "Running $phase phase (bounded; private logs)."
    if ! docker run --rm --privileged --cgroupns=host "${network[@]}" \
        --mount type=bind,source=/sys/fs/cgroup,target=/sys/fs/cgroup \
        --mount type=bind,source="$tempdir/runtime",target=/srv/agent-runtime,readonly \
        --mount type=bind,source="$tempdir/mount.test",target=/mount.test,readonly \
        --mount type=bind,source="$tempdir/anton-fs",target=/anton-fs,readonly \
        --mount type=bind,source="$tempdir/juicefs",target=/usr/local/bin/juicefs,readonly \
        --mount type=bind,source="$PWD/scripts/storage-urls.sh",target=/run/storage-urls.sh,readonly \
        --mount type=bind,source="$PWD/examples/ml-cpu",target=/example,readonly \
        --mount type=bind,source="$tempdir/train.csv",target=/fixture/train.csv,readonly \
        --mount type=bind,source="$results",target=/results \
        "${mounts[@]}" "${remote[@]}" \
        -e SWARM_ML_PHASE="$phase" -e SWARM_ML_RUN="$namespace" \
        -e SWARM_ML_RUNTIME=/srv/agent-runtime -e SWARM_BENCHMARK_DIR=/results \
        -e SANDBOX_CGROUP_PARENT=/sys/fs/cgroup -e ANTONFS_TEST_BINARY=/anton-fs \
        -e SANDBOX_MOUNT_ROOT=/mnt --entrypoint bash anton-fs-test -ec '
set -euo pipefail
mounted=0
cleanup() {
    status=$?
    trap - EXIT
    if [[ $mounted == 1 ]]; then timeout --kill-after=5s 20s juicefs umount /mnt || status=1; fi
    exit "$status"
}
trap cleanup EXIT
if [[ $SWARM_REMOTE_TEST == 1 ]]; then
    set -a
    source /run/storage.env
    set +a
    source /run/storage-urls.sh
    validate_storage_urls
    export SWARM_ML_ROOT=/mnt/swarm-demos/ml-training/$SWARM_ML_RUN
else
    export META_URL=sqlite3:///ml-data/meta.db
    export SWARM_ML_ROOT=/mnt/$SWARM_ML_RUN
    if [[ $SWARM_ML_PHASE == prepare ]]; then
        juicefs --no-agent format --storage file --bucket /ml-data/objects "$META_URL" swarm-ml-local > /results/local-format.private.log 2>&1
    fi
fi
timeout 90s juicefs --no-agent mount -d --no-internal --backup-meta 0 \
    --cache-dir /tmp/swarm-ml-cache --cache-size 64M --buffer-size 16M \
    --max-readahead 0M --prefetch 0 --writeback=false --open-cache=0 \
    --metrics 127.0.0.1:9567 --log /results/mount-$SWARM_ML_PHASE.private.log "$META_URL" /mnt
mounted=1
if [[ $SWARM_REMOTE_TEST == 0 && $SWARM_ML_PHASE == train ]]; then
    mkdir -m 700 /tmp/swarm-runsc-logs
    mv /usr/local/bin/runsc /usr/local/bin/runsc-real
    cat > /usr/local/bin/runsc <<EOF
#!/bin/sh
exec /usr/local/bin/runsc-real --debug --debug-log=/tmp/swarm-runsc-logs/ "\$@"
EOF
    chmod 755 /usr/local/bin/runsc
fi
if ! /mount.test -test.v -test.timeout 5m -test.run "^TestCPUTrainingIntegration$"; then
    if [[ -d /tmp/swarm-runsc-logs ]]; then
        for log in /tmp/swarm-runsc-logs/*; do
            if [[ -f $log ]]; then tail -n 30 "$log"; fi
        done
    fi
    exit 1
fi
' > "$results/$phase.private.log" 2>&1; then
        echo "Training $phase failed. Inspect private logs in $results." >&2
        if [[ -z $storage_config ]]; then
            tail -n 80 "$results/$phase.private.log" >&2
        fi
        exit 1
    fi
done
docker run --rm --network none --entrypoint /usr/local/bin/python \
    --mount type=bind,source="$results",target=/results,readonly "$runtime_image" -c \
    'import json; from pathlib import Path; report=json.loads(Path("/results/training.json").read_text()); assert report["fresh_mount_verified"] and report["metrics"]["resumed"]'
printf 'CPU training, fresh-sandbox resume, RBAC, and fresh-mount persistence passed.\n'
if [[ -n $storage_config ]]; then
    printf 'Remote artifacts retained: /swarm-demos/ml-training/%s\n' "$namespace"
fi
