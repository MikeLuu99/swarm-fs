#!/bin/sh
# Install or select an official swarm-fs release in user-owned directories.
set -eu
umask 077

repo=https://github.com/MikeLuu99/swarm-fs

die() { printf '%s\n' "swarm-fs install: $*" >&2; exit 1; }
usage() { printf '%s\n' 'Usage: sh install.sh [--check | --version vMAJOR.MINOR.PATCH]'; }

tag=
check=false
while [ "$#" -gt 0 ]; do
    case "$1" in
        --check) check=true ;;
        --version)
            [ "$#" -ge 2 ] && [ -z "$tag" ] && [ -n "$2" ] || die 'pass one release tag after --version'
            tag=$2
            shift ;;
        -h|--help) usage; exit 0 ;;
        *) usage >&2; die "unknown option: $1" ;;
    esac
    shift
done
[ "$check" = false ] || [ -z "$tag" ] || die 'choose --check or --version'

valid_tag() {
    case "$1" in
        *[!a-zA-Z0-9.-]*) return 1 ;;
    esac
    printf '%s\n' "$1" | LC_ALL=C grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$'
}
download() {
    curl --disable --fail --silent --show-error --location \
        --proto '=https' --proto-redir '=https' \
        --connect-timeout 10 --max-time 120 "$@"
}

case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) die 'supported platforms are Linux and macOS' ;;
esac
case "$(uname -m)" in
    x86_64|amd64) arch=amd64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) die 'supported architectures are amd64 and arm64' ;;
esac

: "${HOME:?set HOME to your user directory}"
data_dir=${SWARM_FS_INSTALL_DIR:-${XDG_DATA_HOME:-$HOME/.local/share}/swarm-fs}
bin_dir=${SWARM_FS_BIN_DIR:-$HOME/.local/bin}
case "$data_dir" in /*) ;; *) die 'the install directory must be absolute' ;; esac
case "$bin_dir" in /*) ;; *) die 'the bin directory must be absolute' ;; esac

if [ -d "$data_dir" ]; then data_dir=$(cd -P "$data_dir" && pwd -P); fi
if [ -d "$bin_dir" ]; then bin_dir=$(cd -P "$bin_dir" && pwd -P); fi
releases=$data_dir/releases
link=$bin_dir/swarm-fs
installed=
read_installed() {
    installed=
    if [ -L "$link" ]; then
        destination=$(readlink "$link")
        case "$destination" in
            "$releases/"*/swarm-fs)
                installed=${destination#"$releases/"}
                installed=${installed%/swarm-fs}
                valid_tag "$installed" || die "installation link is unmanaged: $link" ;;
            *) die "installation link is unmanaged: $link" ;;
        esac
    elif [ -e "$link" ]; then
        die "refusing to replace an unmanaged file: $link"
    fi
}
read_installed

if [ -z "$tag" ]; then
    latest=$(download -o /dev/null -w '%{url_effective}' "$repo/releases/latest") ||
        die 'could not find a published release'
    case "$latest" in
        "$repo/releases/tag/"*) tag=${latest#"$repo/releases/tag/"} ;;
        *) die 'could not find a published stable release' ;;
    esac
fi
valid_tag "$tag" || die "invalid release tag: $tag"

if [ "$check" = true ]; then
    printf 'Installed version: %s\nLatest published version: %s\n' "${installed:-none}" "$tag"
    exit 0
fi

mkdir -p "$releases" "$bin_dir"
data_dir=$(cd -P "$data_dir" && pwd -P)
bin_dir=$(cd -P "$bin_dir" && pwd -P)
releases=$data_dir/releases
link=$bin_dir/swarm-fs
lock=$data_dir/.install-lock
mkdir "$lock" 2>/dev/null || die "could not lock $data_dir. Check for an active installer or an abandoned .install-lock directory."
stage=
link_stage=
cleanup() {
    if [ -n "$stage" ]; then rm -rf "$stage"; fi
    if [ -n "$link_stage" ]; then rm -rf "$link_stage"; fi
    rmdir "$lock"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
read_installed

package=swarm-fs_${tag}_${os}_${arch}
release_dir=$releases/$tag
if [ ! -d "$release_dir" ]; then
    stage=$(mktemp -d "$releases/.install.XXXXXXXX")
    base=$repo/releases/download/$tag
    download -o "$stage/SHA256SUMS" "$base/SHA256SUMS" || die "could not fetch checksums for $tag"
    download -o "$stage/$package.tar.gz" "$base/$package.tar.gz" || die "could not fetch $package.tar.gz"
    expected=$(awk -v file="$package.tar.gz" '
        $2 == "./" file || $2 == file {
            if ($1 ~ /^[a-fA-F0-9]+$/ && length($1) == 64 && NF == 2) {
                print tolower($1)
                found++
            } else { exit 1 }
        }
        END { if (found != 1) exit 1 }
    ' "$stage/SHA256SUMS") || die "missing or ambiguous checksum for $package.tar.gz"
    if command -v sha256sum >/dev/null 2>&1; then
        actual=$(sha256sum < "$stage/$package.tar.gz")
    elif command -v shasum >/dev/null 2>&1; then
        actual=$(shasum -a 256 < "$stage/$package.tar.gz")
    else
        die 'install sha256sum or shasum to verify the download'
    fi
    [ "${actual%% *}" = "$expected" ] || die 'download checksum mismatch'
    tar -xzf "$stage/$package.tar.gz" -C "$stage"
    [ -x "$stage/$package/swarm-fs" ] &&
        [ -f "$stage/$package/install.sh" ] &&
        [ -s "$stage/$package/dashboard/dist/index.html" ] ||
        die 'the archive is missing the executable, installer, or dashboard'
    [ "$("$stage/$package/swarm-fs" version)" = "$tag" ] || die 'the executable reports a different release version'
    [ ! -e "$release_dir" ] && [ ! -L "$release_dir" ] || die "release path is occupied: $release_dir"
    mv "$stage/$package" "$release_dir"
fi
[ ! -L "$release_dir" ] && [ -x "$release_dir/swarm-fs" ] &&
    [ -f "$release_dir/install.sh" ] && [ -s "$release_dir/dashboard/dist/index.html" ] ||
    die "incomplete or invalid release directory: $release_dir"
[ "$("$release_dir/swarm-fs" version)" = "$tag" ] || die "installed bundle reports the wrong version: $release_dir"

# Stage the link beside the destination so its replacement is one rename.
link_stage=$(mktemp -d "$bin_dir/.swarm-fs.XXXXXXXX")
ln -s "$release_dir/swarm-fs" "$link_stage/swarm-fs"
read_installed
if [ -d "$link" ]; then die "installation link points to a directory: $link"; fi
mv -f "$link_stage/swarm-fs" "$link"
printf 'Installed swarm-fs %s at %s\n' "$tag" "$link"
case ":$PATH:" in
    *":$bin_dir:"*) ;;
    *) printf 'warning: add %s to PATH to run swarm-fs by name\n' "$bin_dir" >&2 ;;
esac
