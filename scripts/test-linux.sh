#!/usr/bin/env bash
# Disposable Linux/FUSE boundary tests. No .env or cloud credentials are loaded.
set -euo pipefail

arch=$(docker image inspect anton-fs-worker --format '{{.Architecture}}')
case "$arch" in
    amd64|arm64) ;;
    *) echo "unsupported worker architecture: $arch" >&2; exit 1 ;;
esac

tempdir=$(mktemp -d "${TMPDIR:-/tmp}/anton-fs-linux.XXXXXX")
trap 'rm -rf "$tempdir"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tempdir/sandbox.test" ./pkg/sandbox
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tempdir/mount.test" .
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -o "$tempdir/anton-fs" .
docker run --rm --entrypoint cat anton-fs-worker /usr/local/bin/juicefs > "$tempdir/juicefs"
chmod 755 "$tempdir/juicefs"
docker build -f deploy/Dockerfile.test -t anton-fs-test .

# Privileges are for the disposable test container's FUSE/user namespaces and
# task cgroups. Run on a dedicated Linux worker or a disposable Docker VM.
docker run --rm --privileged --network none --cgroupns=host \
    --mount type=bind,source=/sys/fs/cgroup,target=/sys/fs/cgroup \
    --mount type=bind,source="$tempdir/sandbox.test",target=/sandbox.test,readonly \
    --mount type=bind,source="$tempdir/mount.test",target=/mount.test,readonly \
    --mount type=bind,source="$tempdir/anton-fs",target=/anton-fs,readonly \
    --mount type=bind,source="$tempdir/juicefs",target=/usr/local/bin/juicefs,readonly \
    -e SANDBOX_INTEGRATION=1 -e SANDBOX_CGROUP_PARENT=/sys/fs/cgroup \
    -e SANDBOX_DATA_PARENT=/mnt --entrypoint bash anton-fs-test -ec '
juicefs format --storage file --bucket /tmp/anton-fs-objects sqlite3:///tmp/anton-fs-meta.db anton-fs-test
juicefs mount -d --no-internal --cache-dir /tmp/anton-fs-cache --log /tmp/anton-fs-mount.log sqlite3:///tmp/anton-fs-meta.db /mnt
trap "juicefs umount /mnt" EXIT
/sandbox.test -test.v -test.run "^TestBubblewrap"
ANTONFS_TEST_BINARY=/anton-fs /mount.test -test.v -test.run "^TestMountGatewayIntegration$"
'
