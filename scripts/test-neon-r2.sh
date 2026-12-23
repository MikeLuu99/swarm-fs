#!/usr/bin/env bash
# Manual dev-volume validation. Never formats, migrates, or rewrites live settings.
set -euo pipefail
umask 077

if [[ $# != 1 || $1 != /* || ! -r $1 ]]; then
    echo 'usage: bash scripts/test-neon-r2.sh /absolute/path/storage.secret' >&2
    exit 1
fi
storage_config=$1
suite=${SWARM_REMOTE_SUITE:-full}
case "$suite" in
    full|publish|regressions|batch) ;;
    *) echo 'SWARM_REMOTE_SUITE must be full, publish, regressions, or batch' >&2; exit 1 ;;
esac
arch=$(docker image inspect anton-fs-worker --format '{{.Architecture}}')
case "$arch" in amd64|arm64) ;; *) echo 'unsupported worker architecture' >&2; exit 1 ;; esac

tempdir=$(mktemp -d "${TMPDIR:-/tmp}/swarm-remote-test.XXXXXX")
trap 'rm -rf "$tempdir"' EXIT
results=${SWARM_BENCHMARK_DIR:-$PWD/bin/neon-r2-$(date -u +%Y%m%dT%H%M%SZ)-$$}
mkdir -p "$results"
results=$(cd "$results" && pwd)
namespace=swarm-validation-$(date -u +%Y%m%dT%H%M%SZ)-$$-$RANDOM
printf 'Remote test namespace: %s\nResults: %s\n' "$namespace" "$results"

if [[ $suite == publish ]]; then
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tempdir/suite.test" ./internal/publishstore
else
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tempdir/suite.test" ./pkg/sandbox
fi
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tempdir/mount.test" ./internal/cli
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$tempdir/anton-fs" .
docker run --rm --entrypoint cat anton-fs-worker /usr/local/bin/juicefs > "$tempdir/juicefs"
chmod 755 "$tempdir/juicefs"
docker build -f deploy/Dockerfile.test -t anton-fs-test . > "$results/image-build.private.log" 2>&1

# The second container has no process, FUSE or disk-cache state from the first.
# Only a random test namespace in the existing DFS and a checksum survive.
for phase in write read; do
    echo "Running remote $phase phase (private logs; test deadlines enforced)."
    if ! docker run --rm --privileged --cgroupns=host \
        --mount type=bind,source=/sys/fs/cgroup,target=/sys/fs/cgroup \
        --mount type=bind,source="$storage_config",target=/run/storage.env,readonly \
        --mount type=bind,source="$PWD/scripts/storage-urls.sh",target=/run/storage-urls.sh,readonly \
        --mount type=bind,source="$tempdir/suite.test",target=/suite.test,readonly \
        --mount type=bind,source="$tempdir/mount.test",target=/mount.test,readonly \
        --mount type=bind,source="$tempdir/anton-fs",target=/anton-fs,readonly \
        --mount type=bind,source="$tempdir/juicefs",target=/usr/local/bin/juicefs,readonly \
        --mount type=bind,source="$results",target=/latency \
        -e SWARM_REMOTE_TEST=1 -e SWARM_REMOTE_PHASE="$phase" -e SWARM_REMOTE_RUN="$namespace" -e SWARM_REMOTE_SUITE="$suite" \
        -e SWARM_BENCHMARK_DIR=/latency -e SANDBOX_INTEGRATION=1 \
        -e SANDBOX_CGROUP_PARENT=/sys/fs/cgroup -e SANDBOX_MOUNT_ROOT=/mnt \
        --entrypoint bash anton-fs-test -ec '
set -a
source /run/storage.env
set +a
[[ -n $META_PASSWORD && -n $R2_BUCKET ]]
source /run/storage-urls.sh
validate_storage_urls
[[ $SWARM_REMOTE_RUN =~ ^swarm-validation-[0-9]{8}T[0-9]{6}Z-[0-9]+-[0-9]+$ ]]
export SANDBOX_DATA_PARENT=/mnt/$SWARM_REMOTE_RUN
mounted=0
retain=0
owned=0
cleanup() {
    status=$?
    trap - EXIT
    if [[ $mounted == 1 ]]; then
        if [[ $owned == 1 && $retain == 0 ]]; then
            # Keep the ownership marker until the remote tree has been cleared.
            if ! timeout --kill-after=5s 180s find "$SANDBOX_DATA_PARENT" -mindepth 1 -maxdepth 1 \
                ! -name .validation-owner -exec rm -rf -- {} + ||
                ! timeout 20s rm -f -- "$SANDBOX_DATA_PARENT/.validation-owner" ||
                ! timeout 20s rmdir -- "$SANDBOX_DATA_PARENT" || [[ -e $SANDBOX_DATA_PARENT ]]; then
                printf "Cleanup incomplete for %s\n" "$SWARM_REMOTE_RUN" >&2
                status=1
            fi
        fi
        timeout --kill-after=5s 20s juicefs umount /mnt || status=1
    fi
    exit "$status"
}
trap cleanup EXIT
# Credentials stay on this trusted client. Each sandbox clears its environment,
# has its own network namespace, and receives no credential/cache mounts.
timeout 90s juicefs --no-agent mount -d --no-internal --backup-meta 0 \
    --cache-dir /tmp/swarm-remote-cache --cache-size 64M --buffer-size 16M \
    --max-readahead 0M --prefetch 0 --writeback=false --open-cache=0 \
    --metrics 127.0.0.1:9567 --log /latency/mount-$SWARM_REMOTE_PHASE.private.log \
    "$META_URL" /mnt
mounted=1
if [[ $SWARM_REMOTE_PHASE == write ]]; then
    mkdir -m 700 "$SANDBOX_DATA_PARENT"
    owned=1
    printf "%s\n" "$SWARM_REMOTE_RUN" > "$SANDBOX_DATA_PARENT/.validation-owner"
else
    [[ $(cat "$SANDBOX_DATA_PARENT/.validation-owner") == "$SWARM_REMOTE_RUN" ]]
    owned=1
fi
if [[ $SWARM_REMOTE_SUITE == publish ]]; then
    /mount.test -test.v -test.timeout 3m -test.run "^TestNeonR2PublishPersistenceIntegration$"
    if [[ $SWARM_REMOTE_PHASE == write ]]; then
        ANTONFS_TEST_BINARY=/anton-fs /mount.test -test.v -test.timeout 4m \
            -test.run "^TestMountGatewayIntegration$/^(bubblewrap|gvisor)$/^publish$"
        export SWARM_PUBLISH_TEST_DIR="$SANDBOX_DATA_PARENT"
        /suite.test -test.v -test.timeout 6m -test.parallel 3 \
            -test.run "^(TestConcurrentPublishKeepsSingleWinner|TestPublishCancelsBeforeCommit|TestPublishGeneratedHistories|FuzzPublishHistory)$"
        retain=1
    fi
else
    /mount.test -test.v -test.timeout 3m -test.run "^TestNeonR2PersistenceIntegration$"
    if [[ $SWARM_REMOTE_PHASE == write ]]; then
        if [[ $SWARM_REMOTE_SUITE == regressions ]]; then
            /mount.test -test.v -test.timeout 30s -test.run "^TestRemoteExecutionJSONBeforeDispatch$"
            ANTONFS_TEST_BINARY=/anton-fs /mount.test -test.v -test.timeout 5m \
                -test.run "^TestMountGatewayIntegration$/^(bubblewrap|gvisor)$/^(project-isolation|publish)$"
        elif [[ $SWARM_REMOTE_SUITE == batch ]]; then
            ANTONFS_TEST_BINARY=/anton-fs /mount.test -test.v -test.timeout 8m \
                -test.run "^TestMountGatewayIntegration$/^(bubblewrap|gvisor)$/^batch-reads$"
        else
            /suite.test -test.v -test.timeout 10m -test.run "^Test(Bubblewrap|GVisor|Sandbox|Runner)"
            ANTONFS_TEST_BINARY=/anton-fs /mount.test -test.v -test.timeout 30m -test.run "^TestMountGatewayIntegration$"
        fi
        retain=1
    fi
fi
' > "$results/$phase.private.log" 2>&1; then
        echo "Remote $phase phase failed. Logs are private in the results directory; do not publish them." >&2
        exit 1
    fi
done
if [[ $suite == publish ]]; then
    echo 'Remote publish CLI, property, concurrent-writer, cancellation, and fresh-client readback checks passed.'
elif [[ $suite == regressions ]]; then
    echo 'Remote gateway regressions, fresh-client persistence, and R2-fetch checks passed. Public result: persistence.json'
elif [[ $suite == batch ]]; then
    echo 'Remote batch reads, fresh-client persistence, and R2-fetch checks passed. Public results: batch-reads.json, persistence.json'
else
    printf 'Remote boundary, latency, fresh-client persistence and R2-fetch checks passed.\nPublic result files: bubblewrap.json, gvisor.json, persistence.json\n'
fi
