#!/usr/bin/env bash
# Source in trusted setup scripts. Never echo rejected URLs: they may hold secrets.
validate_storage_urls() {
    local base authority host port query parameter key
    local hostname_pattern='^[^][/:]+(:([0-9]+))?$'
    local ipv6_pattern='^\[[^][]+\](:([0-9]+))?$'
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
    host=${authority#*@}
    if [[ $host =~ $hostname_pattern || $host =~ $ipv6_pattern ]]; then
        port=${BASH_REMATCH[2]:-}
        if [[ -n $port ]]; then
            # Strip leading zeros before checking the length and numeric range.
            port=${port#"${port%%[!0]*}"}
            if [[ -z $port || ${#port} -gt 5 ]] || (( port > 65535 )); then
                echo 'META_URL PostgreSQL port must be between 1 and 65535.' >&2
                return 1
            fi
        fi
    else
        echo 'META_URL requires a PostgreSQL hostname or bracketed IPv6 address and an optional numeric port.' >&2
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
