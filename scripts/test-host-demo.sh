#!/usr/bin/env bash
# Smoke-test the released CLI and worker with an independent reviewer client.
set -euo pipefail
umask 077
if [[ $# -lt 2 || $# -gt 3 ]]; then
    echo 'usage: bash scripts/test-host-demo.sh /path/to/swarm-fs WORKER_IMAGE [/path/to/linux/swarm-fs]' >&2
    exit 1
fi
cli=$1
image=$2
linux_cli=${3:-$cli}
if [[ $(uname -s) != Linux && $# != 3 ]]; then
    echo 'Pass a matching Linux CLI as the third argument when testing from macOS.' >&2
    exit 1
fi
linux_cli=$(python3 -c 'import os,sys; print(os.path.realpath(sys.argv[1]))' "$linux_cli")
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
client_image=swarm-fs-reviewer-test
docker build -f "$repo/deploy/Dockerfile.test" --target client -t "$client_image" "$repo"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/swarm-fs-host-demo.XXXXXX")
state=$scratch/deployment
job=
cleanup() {
    status=$?
    trap - EXIT
    if [[ -n $job ]]; then kill -TERM "$job" 2>/dev/null || true; wait "$job" 2>/dev/null || true; fi
    if [[ -f $state/host.json ]]; then
        if (( status != 0 )); then "$cli" host logs --state-dir "$state" || true; fi
        if "$cli" host down --state-dir "$state"; then
            namespace=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["BoardNamespace"])' "$state/host.json")
            if [[ $namespace =~ ^[a-f0-9]{32}$ ]]; then
                for volume in "swarm-cache-$namespace" "swarm-fs-demo-$namespace"; do
                    if docker volume inspect "$volume" >/dev/null 2>&1; then docker volume rm "$volume" >/dev/null || status=1; fi
                done
            fi
        else
            status=1
        fi
    fi
    rm -rf "$scratch"
    exit "$status"
}
trap cleanup EXIT
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
version=$("$cli" version)
printf 'CLI version %s\n' "$version"
init_args=(--preset demo --state-dir "$state" --port "$port")
if [[ $image != "swarm-fs-worker:$version" || $version == dev ]]; then
    init_args+=(--image "$image")
fi
SECONDS=0
"$cli" host init "${init_args[@]}"
"$cli" host up --state-dir "$state" --build=false
writer=$state/writer.json
reviewer=$state/reviewer.json
"$cli" fs ls --profile "$writer" lab /
"$cli" fs ls --profile "$reviewer" lab /
"$cli" experiment init --profile "$writer" --dataset /datasets/train.csv \
    --seed 42 --checkpoint checkpoint.npz lab /experiments/smoke > "$scratch/run.json"
"$cli" fs read --profile "$reviewer" lab /experiments/smoke/run.json > "$scratch/reviewed-run.json"
cmp "$scratch/run.json" "$scratch/reviewed-run.json"
train='/usr/local/bin/python /project/code/train.py --data /project/datasets/train.csv --output /project/experiments/smoke'
"$cli" exec --profile "$writer" lab -- /bin/bash -c "$train --epochs 20" >/dev/null
printf 'First shared checkpoint in %s seconds with a prepared image.\n' "$SECONDS"

# Keep a command alive after its checkpoint and interrupt the attached client.
"$cli" exec --profile "$writer" lab -- /bin/bash -c "$train --resume --epochs 20 && /bin/sleep 100" > "$scratch/interrupted.log" 2>&1 &
job=$!
checkpoint_ready=false
for ((attempt=0; attempt<30; attempt++)); do
    kill -0 "$job"
    if "$cli" fs read --profile "$reviewer" lab /experiments/smoke/metrics.json > "$scratch/metrics.json" &&
        python3 -c 'import json,sys; sys.exit(json.load(sys.stdin)["epochs"] != 40)' < "$scratch/metrics.json"; then
        checkpoint_ready=true
        break
    fi
    sleep 1
done
if [[ $checkpoint_ready != true ]]; then echo 'Interrupted run did not produce its checkpoint.' >&2; exit 1; fi
kill -TERM "$job"
if wait "$job"; then echo 'Interrupted client unexpectedly succeeded.' >&2; exit 1; fi
job=
"$cli" exec --profile "$writer" lab -- /bin/bash -c "$train --resume --epochs 20" >/dev/null

# Recreate the container and read the resumed metrics from the persisted volume.
"$cli" host down --state-dir "$state"
"$cli" host up --state-dir "$state" --build=false
artifact=/experiments/smoke/metrics.json
"$cli" fs read --profile "$reviewer" lab "$artifact" > "$scratch/after.json"
"$cli" fs read --profile "$reviewer" lab /experiments/smoke/run.json > "$scratch/reopened-run.json"
cmp "$scratch/run.json" "$scratch/reopened-run.json"
python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["resumed"] and d["epochs"] == 60' < "$scratch/after.json"
if "$cli" fs write --profile "$reviewer" --body 'forbidden' lab "$artifact"; then
    echo 'Reviewer could overwrite an artifact.' >&2
    exit 1
fi
"$cli" fs read --profile "$reviewer" lab "$artifact" > "$scratch/verified.json"
cmp "$scratch/after.json" "$scratch/verified.json"

# This client receives only its own identity and the administrator's public pin.
# It starts with a clean home and connects over the deployment's Docker network.
namespace=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["BoardNamespace"])' "$state/host.json")
[[ $namespace =~ ^[a-f0-9]{32}$ ]]
docker run --rm --network "swarm-fs-demo-${namespace}_default" \
    --mount "type=bind,source=$linux_cli,target=/usr/local/bin/swarm-fs,readonly" \
    --mount "type=bind,source=$state/reviewer_key.secret,target=/reviewer_key,readonly" \
    --mount "type=bind,source=$state/host_key.pub,target=/host_key.pub,readonly" \
    "$client_image" sh -eu -c '
        test "$(swarm-fs version)" = "$1"
        swarm-fs login --server gateway:2222 --user reviewer --identity /reviewer_key --host-key /host_key.pub >&2
        swarm-fs projects | grep -qx lab
        if swarm-fs fs write --body forbidden lab "$2" > /dev/null 2> "$HOME/write.err"; then
            echo "Independent reviewer could overwrite an artifact." >&2
            exit 1
        fi
        grep -Eqi "permission denied|read-only file system" "$HOME/write.err"
        swarm-fs fs read lab "$2"
    ' sh "$version" "$artifact" > "$scratch/remote-review.json"
cmp "$scratch/after.json" "$scratch/remote-review.json"
echo 'Demo passed: checkpoint resume, container recreation, and independent reviewer login and access.'
