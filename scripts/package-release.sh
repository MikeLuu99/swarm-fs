#!/usr/bin/env bash
# Build client packages in a fresh output directory. No cloud access or secrets.
set -euo pipefail

version=${1:?usage: package-release.sh vMAJOR.MINOR.PATCH [OUTPUT_DIRECTORY]}
if [[ ! $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$ ]]; then
    echo 'Release version must be vMAJOR.MINOR.PATCH, optionally with a prerelease suffix.' >&2
    exit 1
fi
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$repo_root"
if [[ ! -s dashboard/dist/index.html ]]; then
    echo 'Build dashboard assets first: make dashboard-build' >&2
    exit 1
fi
output=${2:-"$repo_root/bin/releases/$version"}
mkdir -p "$(dirname "$output")"
# Refuse to overwrite an existing release's assets.
mkdir "$output"
output=$(cd "$output" && pwd)
package_temp=$(mktemp -d)
trap 'rm -rf "$package_temp"' EXIT

for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
    target_os=${target%/*}
    target_arch=${target#*/}
    package="swarm-fs_${version}_${target_os}_${target_arch}"
    stage="$package_temp/$package"
    mkdir -p "$stage/dashboard"
    CGO_ENABLED=0 GOOS="$target_os" GOARCH="$target_arch" \
        go build -mod=readonly -buildvcs=false -trimpath -ldflags "-s -w -X main.releaseVersion=$version" \
        -o "$stage/swarm-fs" .
    cp LICENSE "$stage/LICENSE"
    cp scripts/install.sh "$stage/install.sh"
    cp -R dashboard/dist "$stage/dashboard/dist"
    tar -czf "$output/$package.tar.gz" -C "$package_temp" "$package"
done
(
    cd "$output"
    if command -v sha256sum >/dev/null; then
        sha256sum ./*.tar.gz
    else
        shasum -a 256 ./*.tar.gz
    fi
) > "$output/SHA256SUMS"
cp scripts/install.sh "$output/install.sh"
echo "Release packages: $output"
