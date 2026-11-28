#!/usr/bin/env bash
# Install the complete pinned release: runsc requires adjacent gvisor-bin sidecars.
set -euo pipefail
case "$(uname -m)" in
    aarch64|arm64)
        arch=aarch64
        checksum=930967c01eaa8c91a90903ba866070dd165c580d3197287747bb1444ee11dab7350db11d8f90bf00efb2cdcfb2318602d3f329c522c9e9436a86fe6a93c7b7fc ;;
    x86_64|amd64)
        arch=x86_64
        checksum=b8bcf8ebda5a0e3aa43026f26128759c3f74abc94d3f53839963fad01d152b8ec1c2c01cc0c84e8820aa5fb04fbc50df60332911f58884113a7984287737313a ;;
    *) echo 'gVisor requires Linux amd64 or arm64.' >&2; exit 1 ;;
esac
[[ $(uname -s) == Linux ]] || { echo 'Install gVisor inside the Linux worker.' >&2; exit 1; }
destination=${1:-/usr/local/bin}
[[ $destination == /* ]] || { echo 'Destination must be absolute.' >&2; exit 1; }
tempdir=$(mktemp -d)
trap 'rm -rf "$tempdir"' EXIT
curl --fail --silent --show-error --location --retry 3 \
    "https://storage.googleapis.com/gvisor/releases/release/20261123.1/$arch/gvisor.tar.bz2" \
    --output "$tempdir/gvisor.tar.bz2"
printf '%s  %s\n' "$checksum" "$tempdir/gvisor.tar.bz2" | sha512sum --check --status
mkdir "$tempdir/release"
tar -xjf "$tempdir/gvisor.tar.bz2" -C "$tempdir/release"
mkdir -p "$destination"
cp -a "$tempdir/release/runsc" "$tempdir/release/gvisor-bin" "$destination/"
"$destination/runsc" --version
