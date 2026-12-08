#!/bin/sh
# Run on a clean client against a disposable onboarding artifact.
set -eu
umask 077
if [ "$#" -ne 8 ]; then
    echo 'usage: sh scripts/test-host-reviewer.sh VERSION HOST:PORT USER PROJECT IDENTITY HOST_KEY ARTIFACT SHA256' >&2
    exit 1
fi
version=$1
server=$2
user=$3
project=$4
identity=$5
host_key=$6
artifact=$7
expected=$8
printf '%s\n' "$version" | LC_ALL=C grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$'
printf '%s\n' "$expected" | LC_ALL=C grep -Eq '^[0-9a-f]{64}$'

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
export SWARM_FS_INSTALL_DIR=$scratch/releases
export SWARM_FS_BIN_DIR=$scratch/bin
curl --disable --fail --silent --show-error --location --max-time 120 \
    --proto '=https' --proto-redir '=https' \
    "https://github.com/MikeLuu99/swarm-fs/releases/download/$version/install.sh" -o "$scratch/install.sh"
sh "$scratch/install.sh" --version "$version"
cli=$SWARM_FS_BIN_DIR/swarm-fs
profile=$scratch/profile.json
test "$("$cli" version)" = "$version"
"$cli" login --profile "$profile" --server "$server" --user "$user" --identity "$identity" --host-key "$host_key"
"$cli" projects --profile "$profile" | grep -Fxq -- "$project"
"$cli" fs read --profile "$profile" "$project" "$artifact" >"$scratch/artifact"
if command -v sha256sum >/dev/null; then
    printf '%s  %s\n' "$expected" "$scratch/artifact" | sha256sum -c
else
    printf '%s  %s\n' "$expected" "$scratch/artifact" | shasum -a 256 -c
fi

probe="${artifact%/*}/.swarm-reviewer-${scratch##*/}"
if "$cli" fs write --profile "$profile" --body 'read-only onboarding probe' "$project" "$probe" >"$scratch/write.log" 2>&1; then
    echo 'Reviewer unexpectedly had write access.' >&2
    exit 1
fi
if ! grep -Eqi 'permission denied|read-only file system' "$scratch/write.log"; then
    cat "$scratch/write.log" >&2
    exit 1
fi
"$cli" fs read --profile "$profile" "$project" "$artifact" >"$scratch/verified"
cmp "$scratch/artifact" "$scratch/verified"
printf 'Reviewer %s installed %s, verified the artifact digest, and was denied write access.\n' "$user" "$version"
