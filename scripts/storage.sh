#!/usr/bin/env bash
# Trusted worker setup; never invoke this helper from an agent sandbox.
set -euo pipefail

if [[ $# != 2 ]]; then
    echo "usage: bash storage.sh {check|format-new|mount|verify-mount} /absolute/path/storage.env" >&2
    exit 1
fi
action=$1
case "$action" in
    check|format-new|mount|verify-mount) ;;
    *) echo "unsupported storage action: $action" >&2; exit 1 ;;
esac
if [[ $2 != /* || ! -r $2 ]]; then
    echo "configuration must be a readable absolute path" >&2
    exit 1
fi

# The environment file is trusted shell configuration, not task input.
set -a
source "$2"
set +a
if [[ $action != format-new ]]; then
    unset ACCESS_KEY SECRET_KEY JUICEFS_VOLUME
fi
for name in JUICEFS_BIN META_URL META_PASSWORD R2_ENDPOINT R2_BUCKET \
    JUICEFS_MOUNTPOINT JUICEFS_CACHE_DIR; do
    if [[ -z ${!name:-} ]]; then
        echo "missing configuration: $name" >&2
        exit 1
    fi
done
source "$(dirname "${BASH_SOURCE[0]}")/storage-urls.sh"
validate_storage_urls
if [[ $JUICEFS_MOUNTPOINT != /* || $JUICEFS_MOUNTPOINT == / || $JUICEFS_CACHE_DIR != /* ]]; then
    echo "mountpoint and cache must be absolute paths; the mountpoint cannot be /" >&2
    exit 1
fi
case "${JUICEFS_CACHE_DIR%/}/" in
    "${JUICEFS_MOUNTPOINT%/}/"*) echo "keep the object cache outside the JuiceFS mount" >&2; exit 1 ;;
esac

# Small-worker defaults. The read cache is disposable; asynchronous writeback
# remains disabled so the cache never becomes the only copy of committed data.
: "${JUICEFS_CACHE_SIZE_MB:=1024}"
: "${JUICEFS_CACHE_FREE_SPACE_RATIO:=0.2}"
: "${JUICEFS_BUFFER_SIZE_MB:=64}"
: "${JUICEFS_MAX_READAHEAD_MB:=8}"
: "${JUICEFS_PREFETCH:=1}"
for name in JUICEFS_CACHE_SIZE_MB JUICEFS_BUFFER_SIZE_MB JUICEFS_MAX_READAHEAD_MB JUICEFS_PREFETCH; do
    value=${!name}
    if [[ ! $value =~ ^(0|[1-9][0-9]{0,8})$ ]]; then
        echo "$name must be a nonnegative decimal integer with at most 9 digits" >&2; exit 1
    fi
done
if [[ $JUICEFS_BUFFER_SIZE_MB == 0 ]] || (( JUICEFS_MAX_READAHEAD_MB > JUICEFS_BUFFER_SIZE_MB || JUICEFS_PREFETCH > 64 )); then
    echo 'Buffer must be positive, readahead must not exceed the buffer, and prefetch must be at most 64.' >&2; exit 1
fi
if [[ ! $JUICEFS_CACHE_FREE_SPACE_RATIO =~ ^0\.[0-9]{1,6}$ || $JUICEFS_CACHE_FREE_SPACE_RATIO =~ ^0\.0+$ ]]; then
    echo 'JUICEFS_CACHE_FREE_SPACE_RATIO must be between 0 and 1, with up to six decimal places' >&2; exit 1
fi
case "$JUICEFS_CACHE_DIR/" in
    /|//|*'/../'*|*'/./'*|*'//'*) echo 'Cache directory must be a clean absolute non-root path.' >&2; exit 1 ;;
esac
case "${JUICEFS_MOUNTPOINT%/}/" in
    "${JUICEFS_CACHE_DIR%/}/"*) echo 'Keep the object cache separate from the JuiceFS mount.' >&2; exit 1 ;;
esac

help=$("$JUICEFS_BIN" mount --help)
if [[ $help != *--no-internal* ]]; then
    echo "JuiceFS must support --no-internal; --hide-internal is insufficient" >&2
    exit 1
fi

case "$action" in
    check)
        echo "Storage configuration and --no-internal support checked; no network connection or volume changes performed."
        ;;
    format-new)
        if [[ -z ${ACCESS_KEY:-} || -z ${SECRET_KEY:-} || -z ${JUICEFS_VOLUME:-} ]]; then
            echo 'format-new requires ACCESS_KEY, SECRET_KEY, and JUICEFS_VOLUME.' >&2
            exit 1
        fi
        # Explicit initialization only. Existing volumes are left unchanged.
        exec "$JUICEFS_BIN" format --no-update --storage s3 \
            --bucket "$R2_ENDPOINT/$R2_BUCKET" "$META_URL" "$JUICEFS_VOLUME"
        ;;
    mount)
        mkdir -p -- "$JUICEFS_MOUNTPOINT" "$JUICEFS_CACHE_DIR"
        # Foreground process for a worker supervisor. R2 credentials and bucket
        # are loaded from the existing volume's metadata, not overridden here.
        exec "$JUICEFS_BIN" mount --no-internal --backup-meta 0 \
            --cache-dir "$JUICEFS_CACHE_DIR" --cache-size "${JUICEFS_CACHE_SIZE_MB}M" \
            --free-space-ratio "$JUICEFS_CACHE_FREE_SPACE_RATIO" \
            --buffer-size "${JUICEFS_BUFFER_SIZE_MB}M" --max-readahead "${JUICEFS_MAX_READAHEAD_MB}M" \
            --prefetch "$JUICEFS_PREFETCH" --writeback=false --open-cache=0 \
            "$META_URL" "$JUICEFS_MOUNTPOINT"
        ;;
    verify-mount)
        if ! mountpoint -q "$JUICEFS_MOUNTPOINT" ||
            ! timeout 10s jq -e -s '
                length == 1 and (.[0] | .NoInternal == true and .Format.Storage == "s3" and
                    ((.Format.Bucket | sub("/+$"; "")) == (env.R2_ENDPOINT + "/" + env.R2_BUCKET)))
            ' "$JUICEFS_MOUNTPOINT/.config" >/dev/null 2>&1; then
            echo 'Mounted JuiceFS does not match the configured R2 bucket or --no-internal policy.' >&2
            exit 1
        fi
        ;;
esac
