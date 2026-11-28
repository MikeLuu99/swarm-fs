#!/usr/bin/env bash
# Source in trusted setup scripts. Never echo rejected URLs: they may hold secrets.
validate_storage_urls() {
    local base authority query parameter key
    base=${META_URL%%\?*}
    authority=${base#postgres://}
    authority=${authority%%/*}
    if [[ $base != postgres://*/* || $authority != *@* ||
          ${authority%%@*} == *[:/%?#[:space:]]* || -z ${authority%%@*} ||
          ${authority#*@} == *[@?#[:space:]]* || -z ${authority#*@} ||
          $META_URL == *'#'* ]]; then
        echo 'Use a password-free postgres://USER@HOST/DATABASE URL and META_PASSWORD.' >&2
        return 1
    fi
    # Only connection settings belong in argv. Reject unknown/encoded parameter
    # names, including password, rather than attempting to redact credentials.
    if [[ $META_URL == *'?'* ]]; then
        query=${META_URL#*\?}
        while [[ -n $query ]]; do
            parameter=${query%%&*}
            key=${parameter%%=*}
            case "$key" in
                sslmode|sslrootcert|sslcert|sslkey|connect_timeout|channel_binding|application_name|search_path) ;;
                *) echo 'Unsupported META_URL parameter; keep credentials in META_PASSWORD.' >&2; return 1 ;;
            esac
            if [[ $parameter != *=* || $parameter == *';'* ]]; then
                echo 'Invalid META_URL query parameter.' >&2; return 1
            fi
            [[ $query == *'&'* ]] || break
            query=${query#*&}
        done
    fi
    if [[ ! $R2_ENDPOINT =~ ^https://[a-z0-9]+([.-][a-z0-9]+)*\.r2\.cloudflarestorage\.com$ ]]; then
        echo 'R2_ENDPOINT must be an HTTPS R2 account endpoint, without credentials, port, path, query or fragment.' >&2
        return 1
    fi
}
