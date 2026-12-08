#!/usr/bin/env bash
# Smoke-test the released client and worker on a new, isolated Docker volume.
set -euo pipefail
umask 077
if [[ $# != 2 ]]; then
    echo 'usage: bash scripts/test-host-demo.sh /path/to/swarm-fs WORKER_IMAGE' >&2
    exit 1
fi
cli=$1
image=$2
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
python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["resumed"] and d["epochs"] == 60' < "$scratch/after.json"
if "$cli" fs write --profile "$reviewer" --body 'forbidden' lab "$artifact"; then
    echo 'Reviewer could overwrite an artifact.' >&2
    exit 1
fi
"$cli" fs read --profile "$reviewer" lab "$artifact" > "$scratch/verified.json"
cmp "$scratch/after.json" "$scratch/verified.json"
echo 'Demo passed: separate SSH profiles, checkpoint resume, container recreation, and read-only review.'
