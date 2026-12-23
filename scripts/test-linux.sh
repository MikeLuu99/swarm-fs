#!/usr/bin/env bash
# Disposable Linux/FUSE boundary tests. No .env or cloud credentials are loaded.
set -euo pipefail

arch=$(docker image inspect anton-fs-worker --format '{{.Architecture}}')
case "$arch" in
    amd64|arm64) ;;
    *) echo "unsupported worker architecture: $arch" >&2; exit 1 ;;
esac

tempdir=$(mktemp -d "${TMPDIR:-/tmp}/anton-fs-linux.XXXXXX")
cache_data=
cache_blocks=
cleanup() {
    local status=$?
    trap - EXIT
    if [[ -n $cache_data ]]; then
        docker volume rm "$cache_data" >/dev/null || { [[ $status != 0 ]] || status=1; }
    fi
    if [[ -n $cache_blocks ]]; then
        docker volume rm "$cache_blocks" >/dev/null || { [[ $status != 0 ]] || status=1; }
    fi
    rm -rf "$tempdir" || { [[ $status != 0 ]] || status=1; }
    exit "$status"
}
trap cleanup EXIT

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tempdir/sandbox.test" ./pkg/sandbox
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tempdir/mount.test" ./internal/cli
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$tempdir/anton-fs" .
docker run --rm --entrypoint cat anton-fs-worker /usr/local/bin/juicefs > "$tempdir/juicefs"
chmod 755 "$tempdir/juicefs"
docker build -f deploy/Dockerfile.test -t anton-fs-test .

benchmark_dir=${SWARM_BENCHMARK_DIR:-$tempdir/latency}
mkdir -p "$benchmark_dir"
benchmark_dir=$(cd "$benchmark_dir" && pwd)

# Privileges are for the disposable test container's FUSE/user namespaces and
# task cgroups. Run on a dedicated Linux worker or a disposable Docker VM.
docker run --rm --privileged --network none --cgroupns=host \
    --mount type=bind,source=/sys/fs/cgroup,target=/sys/fs/cgroup \
    --mount type=bind,source="$tempdir/sandbox.test",target=/sandbox.test,readonly \
    --mount type=bind,source="$tempdir/mount.test",target=/mount.test,readonly \
    --mount type=bind,source="$tempdir/anton-fs",target=/anton-fs,readonly \
    --mount type=bind,source="$tempdir/juicefs",target=/usr/local/bin/juicefs,readonly \
    --mount type=bind,source="$benchmark_dir",target=/latency \
    -e SWARM_BENCHMARK_DIR=/latency \
    -e SANDBOX_INTEGRATION=1 -e SANDBOX_CGROUP_PARENT=/sys/fs/cgroup \
    -e SANDBOX_DATA_PARENT=/mnt --entrypoint bash anton-fs-test -ec '
juicefs format --storage file --bucket /tmp/anton-fs-objects sqlite3:///tmp/anton-fs-meta.db anton-fs-test
juicefs mount -d --no-internal --cache-dir /tmp/anton-fs-cache --log /tmp/anton-fs-mount.log sqlite3:///tmp/anton-fs-meta.db /mnt
trap "juicefs umount /mnt" EXIT
/sandbox.test -test.v -test.timeout 3m -test.run "^Test(Bubblewrap|GVisor|Sandbox|Runner)"
ANTONFS_TEST_BINARY=/anton-fs /mount.test -test.v -test.timeout 5m -test.run "^TestMountGatewayIntegration$"
'

# Fresh, uniquely named test volumes only. The second container has empty process
# and FUSE caches; any hit must come from the persistent read-cache volume.
cache_data=$(docker volume create --label swarm.test=cache-data)
cache_blocks=$(docker volume create --label swarm.test=cache-blocks)
for phase in cold warm; do
    docker run --rm --privileged --network none \
        --mount type=volume,source="$cache_data",target=/cache-test-data \
        --mount type=volume,source="$cache_blocks",target=/cache-test-blocks \
        --mount type=bind,source="$tempdir/mount.test",target=/mount.test,readonly \
        --mount type=bind,source="$tempdir/juicefs",target=/usr/local/bin/juicefs,readonly \
        -e ANTONFS_CACHE_TEST_PHASE="$phase" --entrypoint /mount.test anton-fs-test \
        -test.v -test.timeout 2m -test.run '^TestJuiceFSReadCacheIntegration$'
done
