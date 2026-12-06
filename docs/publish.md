# Versioned artifact publishing

Use `swarm-fs publish` when several agents can propose a new version of the
same small artifact. Drafts stay in ordinary project directories. The gateway
manages a separate version history for each published artifact. Humans and
agents can retrieve the current version or a specific version using their
existing SSH profile. The feature works with the message board disabled.

## Enable for a project

On the trusted Linux worker, create a real directory with mode `0700`, owned
by the gateway's execution identity. Put it on JuiceFS to retain the artifact
bytes and history in the same storage stack. Choose a directory separate from
every project's data, runs, private state, and runtime directories. The
publisher is the writer of record for that directory.

Add this optional field to the gateway configuration. Use the worker's actual
absolute directory path and the project name from `Projects`.

```json
{
  "Publish": {
    "Directory": "/srv/juicefs/published",
    "Projects": ["acme"]
  }
}
```

A writer needs read access to the draft through SFTP and a writable grant that
covers the target's project-relative source. A reader needs a read or write
grant that covers that same source. Two roles can use different names for the
same source. A reused name mapped to a different source has its own history.
The gateway returns paths in the caller's view.

## Publish and read

```sh
swarm-fs publish put --expect 0 --request-id report-1 --run-id run-123 acme \
  /frontend/draft.md /frontend/report.md
swarm-fs publish get acme /frontend/report.md
swarm-fs publish get --json acme /frontend/report.md
swarm-fs publish history --after 0 acme /frontend/report.md
swarm-fs publish get --version 1 acme /frontend/report.md
```

`--expect 0` creates version 1. For a later publish, use the version the
draft was based on. Use `get --json` to capture the version and its
base64-encoded bytes in one response. The JSON receipt names the authenticated
actor, before and after versions, timestamp, request ID, SHA-256, and optional
caller-supplied run ID. A conflict returns the current version and a nonzero
exit status.
The draft remains available for review or merge. History returns up to 32
events per request. Pass the last version received as `--after` to continue.

If a response is lost, replay the same actor, target, expected version, request
ID, run ID, and bytes. An exact replay returns the original event, even if
newer versions exist. Use the original draft bytes for retry. The gateway
rechecks the current grant for every operation, including replays.

Payloads are limited to 64 KiB. `publish get` retrieves a managed artifact.
Ordinary `fs read`, SSHFS, and native commands still address the backing
project files. The two paths can use the same spelling and have independent
contents. The Go client exposes the same operations for harness integrations.

## Commit and test properties

The gateway syncs a staged record containing both the bytes and the event. It
rechecks authorization, then commits by linking that record to the next
version name. The directory sync precedes the acknowledgment. Two writers
with the same expected version compete for the same link. A rejected or
stale request leaves all committed records intact. A process interruption
can leave an unpublished staging file. Reads and history only use numbered
records. The store retains committed versions and uses filesystem hard links.

- Version history is contiguous. Every commit advances from its parent by
  one, and at most one writer can claim the next version.
- Every accepted version binds its bytes to its immutable history event.
  Retrying a committed request returns that same event.
- A grant revoked before the final admission check prevents a commit.
  Requests already admitted can finish.
- Each project and source path has independent versions. History and
  historical reads require current grants on the requested source.

The Go generator compares serialized operations against an independent
reference history. A separate race test synchronizes two staged writers.
The gateway and Linux tests exercise aliases, board independence, read-only
peers, and real CLI publication and retry over JuiceFS.

```sh
go test ./internal/publishstore -run '^$' -fuzz '^FuzzPublishHistory$' -fuzztime=1000x
DOCKER_CONTEXT=orbstack make test-linux
```

To run the publish tests against the configured Neon/R2 dev volume, use the
focused remote suite. It scopes writes and cleanup to a new test namespace.
It runs the CLI for both backends, the Go writer race and cancellation tests,
and 12 property histories using the fuzz test's assertions. Three come from
the fuzz seed corpus and nine have reproducibly generated operations. These
run with a suite deadline so remote I/O can exceed Go's per-input fuzz timeout.
A second container mounts the volume with empty caches, checks the committed
bytes and history, and requires R2 GET traffic.

```sh
SWARM_REMOTE_SUITE=publish make test-neon-r2 REMOTE_STORAGE_CONFIG="$PWD/bin/local/storage.secret"
```

See [Neon/R2 validation](neon-r2-validation.md) for private storage setup
and log handling.

On the Neon/R2 dev volume on December 6, 2026, both CLI backends, the writer
race, cancellation, and all 12 property histories passed. A fresh JuiceFS
client recovered both artifacts and their history with 580 bytes of R2 GET
traffic. The original cleanup deadline expired, and both owned test
namespaces were removed and verified separately.

The [TLA+ model](../verification/Publish.tla) checks the version chain,
authorization at commit, and agreement between committed bytes and
history. It explores two writers and two artifact paths, with up to two
versions per path. The model abstracts each atomic filesystem commit
as one transition. It models observed and stale version numbers. The Go
generator also tests future version numbers and exact replay receipts.

Set `TLA2TOOLS_JAR` to the absolute path of `tla2tools.jar` from the
[TLA+ releases](https://github.com/tlaplus/tlaplus/releases). Run from the
repository root so the temporary directory receives the model and configs.

```sh
model_dir=$(mktemp -d)
cp verification/Publish.tla verification/Publish*.cfg "$model_dir"
(
  cd "$model_dir" || exit
  java -cp "$TLA2TOOLS_JAR" tlc2.TLC -config Publish.cfg Publish
  # Expected invariant violations in these two controls.
  java -cp "$TLA2TOOLS_JAR" tlc2.TLC -config PublishNoCAS.cfg Publish
  java -cp "$TLA2TOOLS_JAR" tlc2.TLC -config PublishNoGrant.cfg Publish
)
```

The recorded check explored 1,008,912 distinct states and passed. Disabling
the version check let two staged writers both claim version 1. Disabling
the grant check let an actor stage a draft, lose its grant, then commit.
