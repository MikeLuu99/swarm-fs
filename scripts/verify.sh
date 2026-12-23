#!/usr/bin/env bash
# Run local property tests and model checks without storage credentials.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
tlc_version=v1.7.4
tlc_sha256=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88
jar=$scratch/tla2tools.jar
if ! command -v java >/dev/null; then
    echo 'Verification requires Java 11 or later.' >&2
    exit 1
fi
if [[ -n ${TLA2TOOLS_JAR:-} ]]; then
    cp -- "$TLA2TOOLS_JAR" "$jar"
else
    curl --fail --silent --show-error --location --retry 2 --max-time 60 \
        --proto '=https' --proto-redir '=https' \
        "https://github.com/tlaplus/tlaplus/releases/download/$tlc_version/tla2tools.jar" -o "$jar"
fi
printf '%s  %s\n' "$tlc_sha256" "$jar" | shasum -a 256 -c

# The publish generator also supports a manual remote suite. Verify uses local fixtures.
unset SWARM_PUBLISH_TEST_DIR
fuzz() {
    local package=$1 target=$2 budget=$3
    go test "$package" -run '^$' -fuzz "^$target$" -fuzztime="$budget" -parallel=2 -timeout=2m
}
fuzz ./pkg/sandbox FuzzPolicyGrantAuthority 15s
fuzz ./internal/fileworker FuzzSFTPGrantConfinement 15s
fuzz ./internal/gateway FuzzProjectGrantIsolation 15s
fuzz ./internal/gateway FuzzRunRetention 200x
fuzz ./internal/gateway FuzzSharedCapacity 200x
fuzz ./internal/publishstore FuzzPublishHistory 100x
fuzz ./internal/cli FuzzVerifiedExperimentTransfer 10s
fuzz ./internal/cli FuzzRunManifestDiff 10s
fuzz ./internal/trace FuzzTraceEventDelivery 10s
fuzz ./internal/trace FuzzTraceObservationCommit 10s
fuzz ./internal/trace FuzzTraceExportAuthorization 10s
fuzz ./pkg/telemetry FuzzTraceDatasetEligibility 8s
fuzz ./pkg/telemetry FuzzTraceQueueReplay 10s

cp verification/*.cfg verification/*.tla "$scratch/"
cd "$scratch"

check_model() {
    local model=$1 config=$2 expected_violation=${3:-}
    local log=$config.log result=0
    java -Xmx512m -XX:+UseParallelGC -cp "$jar" tlc2.TLC -workers 1 \
        -metadir "states-$config" -config "$config.cfg" "$model" >"$log" 2>&1 || result=$?
    if [[ -z $expected_violation ]]; then
        if [[ $result == 0 ]] && grep -Fxq 'Model checking completed. No error has been found.' "$log"; then
            printf '%s passed\n' "$config"
            grep 'distinct states found, 0 states left on queue\.' "$log" | tail -1
            return
        fi
    elif [[ $result == 12 ]] && grep -Fxq "Error: Invariant $expected_violation is violated." "$log"; then
        printf '%s reported the expected %s violation\n' "$config" "$expected_violation"
        return
    fi
    printf '%s returned an unexpected TLC result (%s)\n' "$config" "$result" >&2
    cat "$log" >&2
    return 1
}

check_model RBAC RBAC
check_model RBAC RBACPollingOnly WithinCurrentPolicy
check_model Publish Publish
check_model Publish PublishNoCAS VersionChain
check_model Publish PublishNoGrant AuthorizedAtCommit
check_model Experiment Experiment
check_model Experiment ExperimentNoStageDigest VerifiedLocal
check_model Experiment ExperimentNoUploadDigest CheckpointBytes
check_model RunDiff RunDiff
check_model RunDiff RunDiffOneSource AuthorizedDiff
check_model Trace Trace
check_model Trace TraceDuplicate UniqueEvents
check_model Trace TraceEarlyComplete CompleteCoverage
check_model Trace TraceStaleExport AuthorizedExport
check_model Telemetry Telemetry
check_model Telemetry TelemetryStaleView CaptureView
check_model Telemetry TelemetryHiddenTask TaskVisibility
check_model Telemetry TelemetryFixture TrainingProvenance
check_model TraceReply TraceReply
check_model TraceReply TraceReplyBlocking ReplyIndependent
check_model RunRetention RunRetention
check_model RunRetention RunRetentionNoActiveGuard RunPreserved
check_model SharedCapacity SharedCapacity
check_model SharedCapacity SharedCapacityGlobalOnly
check_model SharedCapacity SharedCapacityNoGroupGuard WithinGroupCap
