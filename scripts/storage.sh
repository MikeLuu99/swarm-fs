#!/usr/bin/env bash
# Trusted worker setup; never invoke this helper from an agent sandbox.
set -euo pipefail

if [[ $# != 2 ]]; then
    echo "usage: bash storage.sh {check|format-new|mount} /absolute/path/storage.env" >&2
    exit 1
fi
action=$1
case "$action" in
    check|format-new|mount) ;;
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
for name in JUICEFS_BIN META_URL META_PASSWORD R2_ENDPOINT R2_BUCKET \
    JUICEFS_VOLUME JUICEFS_MOUNTPOINT JUICEFS_CACHE_DIR; do
    if [[ -z ${!name:-} ]]; then
        echo "missing configuration: $name" >&2
        exit 1
    fi
done
if [[ $META_URL != postgres://* ]]; then
    echo "META_URL must select the postgres metadata engine" >&2
    exit 1
fi
# Keep the database password out of process arguments; JuiceFS reads META_PASSWORD.
authority=${META_URL#postgres://}
userinfo=${authority%%@*}
if [[ $authority != *@* || $userinfo == *:* ]]; then
    echo "use a password-free postgres://user@host/database URL and META_PASSWORD" >&2
    exit 1
fi
case "$R2_ENDPOINT" in
    https://*.r2.cloudflarestorage.com) ;;
    *) echo "R2_ENDPOINT must be an HTTPS R2 S3 endpoint without a trailing slash" >&2; exit 1 ;;
esac
if [[ $JUICEFS_MOUNTPOINT != /* || $JUICEFS_MOUNTPOINT == / || $JUICEFS_CACHE_DIR != /* ]]; then
    echo "mountpoint and cache must be absolute paths; the mountpoint cannot be /" >&2
    exit 1
fi
case "${JUICEFS_CACHE_DIR%/}/" in
    "${JUICEFS_MOUNTPOINT%/}/"*) echo "keep the object cache outside the JuiceFS mount" >&2; exit 1 ;;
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
        if [[ -z ${ACCESS_KEY:-} || -z ${SECRET_KEY:-} ]]; then
            echo "format-new requires ACCESS_KEY and SECRET_KEY for the R2 bucket" >&2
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
            --cache-dir "$JUICEFS_CACHE_DIR" "$META_URL" "$JUICEFS_MOUNTPOINT"
        ;;
esac
