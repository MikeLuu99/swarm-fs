# Filesystem authorization properties

A grant is a set of **(directory, action)** pairs for one identity in one project.
The same identity can read one directory, read and write another, and have no
access to a third. A writable grant includes read access. The effective
authority of an admitted session comes from its assigned roles.

For a successful operation, require
`required(operation) ⊆ authority(identity, project, admitted policy)`.
The directory in a pair is the grant root containing the resolved path.
Reading requires read access. Renaming requires write access at both ends.
For SFTP, rename and hard-link creation also require both paths to be in the
same grant. A synthetic parent in a listing can expose the names leading to
granted directories without granting access to the parent's other contents.

## Invariant checklist

| Property | Expected behavior | Coverage |
| --- | --- | --- |
| Revocation and restoration | After the gateway closes an obsolete worker connection, its handles cannot perform new server-side reads or writes. Restoring an earlier policy lets a fresh connection use the restored grants. | TLA+ connection lifecycle, versioned SFTP, and an existing SSHFS mount with open handles. |
| Private state | Identities with the same project grants still have distinct private state. A reconnect by the same identity can read its previous checkpoint. | The sandbox tests check distinct state roots with identical roles. The Linux fixtures check persisted checkpoints and attempts to read another identity's state. |
| Permission reductions | For a policy that only removes grants, a fresh view's authorized pairs are a subset of the previous view's. A downgrade to read-only retains reads and denies writes. | Exact grant modes in Go and a live downgrade in Linux. A generated sequence of grant removals is a future test. |
| Denied operations preserve protected data | A request rejected by authorization leaves protected data unchanged. An authorized mutation that fails partway can still have effects. | The SFTP test compares file contents after accepted and denied mutations. Linux also checks read-only truncation and stale writes against existing data. |
| Path confinement | Paths through symlinks remain inside their grant. SFTP rename and hard-link endpoints must share a grant, including when both grants are writable. | SFTP path and operation tests, Linux symlink tests, and a TLA+ scenario with two distinct writable grants. |

### Revocation and restoration sequence

The Linux tests open a writable handle, publish a read-only role, and send a
write before the watcher can poll. The gateway rejects the request and closes
the original connection. The tests then check that a fresh SFTP
worker reads the existing file, rejects the earlier revision, and denies a
truncating write. After restoring the original policy, a fresh worker writes
successfully. The original connection and handle still fail, and the file
contains only the fresh write. The SSHFS case repeats the downgrade and restore
on the same mount and checks a descriptor opened before the downgrade.

An exact policy restore can reproduce an earlier policy digest. A revision alias
is a path in an authenticated worker, and the managed mount generates a fresh
nonce when it installs a refreshed view. The fence applies to the old
connection and its handles. It cannot retract bytes an application already
read. See [the mount behavior](mount.md) for client cache details.

## Go property tests

The seed cases run in `make test`. Run the same bounded fuzzing and model
checks as CI with:

```sh
make verify
```

It requires Java 11 or later and verifies the SHA-256 of TLC v1.7.4. Set
`TLA2TOOLS_JAR` to a local copy of that exact release to reuse the download.
The job needs no storage credentials.

- The sandbox test generates role assignments for two identities. It checks
  the exact source, target, and read/write mode of each generated mount against
  the selected identity's grants. An empty role assignment or conflicting access
  modes for the same grant must fail closed.
- The file-worker test sends real SFTP requests to a disposable directory tree
  with similar names, such as `front` and `frontend`. It varies grants,
  operation type, path spelling, and view revision, and checks both the result
  and the resulting file contents.
- The gateway test checks cross-project grant isolation. The publish test
  compares generated writes, retries, and revocations with a reference history.
- The experiment transfer test varies complete, interrupted, oversized, and
  changed byte streams. It checks that only verified files become visible,
  valid retries succeed, and a conflict preserves an existing file.

The portable SFTP fixture checks path authorization. Read-only bind mounts are
enforced by the Linux runner and exercised by `make test-linux`, which also
checks symlink confinement, live revocation, and private state.

## TLA+ model

[`RBAC.tla`](../verification/RBAC.tla) models a single project, two identities,
role-derived grants, and up to two successive connections per identity. TLC
explores the interleavings of policy publication, SSH login, worker admission,
file operations, and session closure. Policy snapshots can repeat earlier
grants, as they do on an exact restore. Connection IDs still advance when a
closed connection is replaced.

The main configuration checks that an admitted worker uses its own snapshot,
rename and link stay within a grant, a new worker starts only with a current
revision, and operations only succeed on the live connection ID when the
published policy still authorizes that worker. A stale worker
that stays stale eventually closes if the watcher gets a chance to run. If the
administrator republishes a matching policy before the watcher observes the
change, the worker can become current again. A closed connection remains
unusable through later publications. The model permits an idle terminal state
after all modeled connections or grants are exhausted.

The verification script writes TLC state to a temporary directory and requires
`RBACPollingOnly.cfg` to report the `WithinCurrentPolicy` invariant violation.
This configuration models the old behavior. Alice opens a writable worker,
the administrator makes the grant read-only, and Alice writes before the watcher
closes the worker. The gateway now checks a fresh policy snapshot after reading
each complete SFTP request and before forwarding it to the worker. Unreadable,
invalid, or obsolete policy rejects the request and closes the connection.
An already-admitted operation can finish or be interrupted during cancellation.
Native execution still relies on watcher cancellation for already-running code.

TLC explores this finite model. The Go and Linux integration tests exercise the
implementation. The model treats the policy read as the admission point and
abstracts away path parsing, caches, runtime cleanup latency, and in-flight I/O.

[`Experiment.tla`](../verification/Experiment.tla) models verified staging and
checkpoint handoff with two workers, two payloads, and two pointer versions.
It explores incomplete uploads, competing saves, disconnects, and fresh
workspaces. TLC checks that a published pointer refers to a verified blob and
that local files agree with their expected digests. The two negative
configurations require counterexamples when the corresponding checksum
guard is disabled. The existing publish model covers compare-and-swap and
grant checks on the pointer itself. The Linux CPU training fixture exercises
the CLI, including denied cached reads, stale saves, and restoration of both
current and previous versions.

`FuzzRunManifestDiff` checks that a manifest compared with itself yields no
changes, reversing two manifests swaps sides and add/delete statuses, and
input filters preserve only the selected subtree in sorted order.
[`RunDiff.tla`](../verification/RunDiff.tla) models both manifest reads and
the required source lookups in one authorization session. It checks that a
diff emits changes only after every applicable request passes admission.
The negative configuration permits reporting a modification after checking
one source and must produce an authorization counterexample. The Linux CPU
fixture runs both comparison directions against a reviewer who can read
both manifests and only one source.

## Telemetry and Trace contract

The trace contract covers one episode with two concurrent tool attempts. A
retry of event delivery keeps its original event ID. Repeating that event
leaves history unchanged, even after sealing. Reusing its ID with other
contents is rejected. A new tool attempt uses a new ID.

Passive recording submits a start and outcome together after a tool or
model call. Durable execution idempotency, when explicitly requested,
persists a start before dispatch. The journal can still accept results
for recorded starts while the agent is interrupted. A resumed run keeps
earlier records. A completion marker seals an active episode once every
recorded start has a matching result. The training export requires a sealed
episode and grants to the trace and every referenced source. If any grant
is lost between preflight and read admission, the export returns no records.

The Go property tests under [`internal/trace`](../internal/trace) run the same
generated sequences against the in-memory reference and the durable recorder.
They cover event order, conflicting retries, recovery, sealing, and grant
changes between export preflight and admission. A focused recorder test
revokes a grant after payload loading and checks that the response is empty.

[`Trace.tla`](../verification/Trace.tla) explores interleavings across two
tool attempts and two protected sources. Its negative configurations must
find a duplicate after retry, premature completion with an unresolved
start, and an export admitted using stale grants. It also checks that
earlier events and sealed histories stay immutable. The model abstracts
away disk durability, context contents, and policy enforcement after a
read has already been admitted.

[`Telemetry.tla`](../verification/Telemetry.tla) models a queued completion
whose acknowledgement can be lost, capture view changes, filtered task
metadata, and training provenance. The negative configurations require
counterexamples for a replay under the wrong view, an unauthorized task
episode, and promotion of a fixture into a training dataset.
`FuzzTraceQueueReplay` exercises the on-disk queue through a restart and
lost acknowledgement. `FuzzTraceDatasetEligibility` varies provenance,
schema completeness, fixture flags, and outcome order. Gateway tests
cover reviewer revocation and replay of the trace for a real tool result
after its first acknowledgement was lost.

[`TraceReply.tla`](../verification/TraceReply.tla) checks that a completed
call can reply with its original outcome while the recorder is queued,
dropped, or committed. It also checks the atomicity of the pair and that
observations require both gateway and run opt-in. The
negative configuration requires the reply to wait for storage and must
produce a counterexample. A gateway integration test holds the journal
lock during a call. Another blocks delivery and loses the first receipt.
Replay then commits one paired observation while the tool runs once.
`FuzzTraceObservationCommit` checks atomic pairs under retries, denied
sources, stale views, and malformed attempts. Storage tests cover inline
and separate payloads and metadata-only reads.
