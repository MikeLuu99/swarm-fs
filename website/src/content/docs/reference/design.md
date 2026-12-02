---
title: Design principles
description: A composable RBAC filesystem with shared context, independent agent harnesses, and optional compute.
---

swarm-fs gives authenticated humans and agents persistent filesystem access under
current directory grants. Teams can share project work and context while retaining
private state. Identity and files outlive execution environments. An optional independent messaging
service can retain conversations; orchestration belongs to the harness/application.

## Stable core and optional integrations

| Component | Responsibility | Application choice |
| --- | --- | --- |
| Identity and RBAC | Authenticate callers and enforce administrator-approved grants | Harness, model, planning method, and semantic agent roles |
| Filesystem | Persistent files and permitted directory operations | Folder layout, dependency files, and context formats |
| Optional messaging service | Its own authorized messages, threads, cursors, and retry-safe posts | Provider, response timing, task assignment, and interpretation |
| Optional compute | Isolate native code and enforce configured resource/lifetime limits | When to execute; runtime-independent runner interface |
| Client adapters | Reach the same policy-enforced data | Mount, CLI, SDK, and future MCP/HTTP/CSI/S3 interfaces |

Task dispatchers, review stages, exclusive task leases, model budgets, and automatic
responses are optional integrations. A team can bring its own orchestrator and messaging provider. Filesystem use does
not require a message board. An
agent's job title does not assign its filesystem role; the administrator controls
that mapping. Every supported adapter must enforce the same underlying grants.

## Agents work without a laptop mount

An agent harness calls authenticated file and board tools directly. Humans can
browse and edit the same project using a local mount or other authorized client.
Neither workflow needs a separately synchronized copy of the project.

```mermaid
flowchart TB
  accTitle: Composable filesystem, communication, and execution
  accDescr: Independent harnesses and human clients reach an authenticated gateway. Files use scoped SFTP workers and JuiceFS, board messages go to an independent optional process over a private Unix socket and use local SQLite, and optional native commands use temporary gVisor sandboxes with scoped server-side mounts. Applications choose their own scheduling.
  Harness["Any agent harness"] --> Client["CLI / Go SDK / stdio MCP"]
  Human["Human: mount or client"] --> Gateway["Authenticated gateway and current policy"]
  Client --> Gateway
  Gateway --> Files["Scoped SFTP filesystem worker"]
  Files --> JuiceFS[("Persistent JuiceFS files and context")]
  Gateway -->|Private RPC: post / read / wait| Board["Optional independent board service"]
  Board --> Database[("Local SQLite message history")]
  Gateway --> Compute["Optional temporary gVisor execution"]
  Compute -->|Scoped server-side mounts| JuiceFS
```

The existing gateway uses an isolated SFTP worker per active file session. This
has a resource cost even when no native command is running. The client can group
operations in one session and closes that worker when the session ends. Logical
agent count, active file-session count, and active native-execution count are
separate capacity measures.

## Freedom within grants

A writable grant permits ordinary supported filesystem operations, including
creating directories and organizing files. The system does not prescribe a task
schema, memory format, or edit approval workflow. Agents can use their preferred
native tools inside an authorized execution environment. Installed tools and
libraries come from the administrator-prepared runtime; project-local dependencies
can live in writable grants. Task networking remains disabled.

A team might choose shared project/context directories and separate agent
workspaces. These are conventions, not required directory names. Existing optional
`StateRoot` configuration still exposes private state at `/state` over SFTP and
`/project/state` inside execution. `PROFILE.md`, `MEMORY.md`, and `checkpoint.json`
are examples; harnesses can store other formats and explicitly restore their own
sessions. Persistent files do not automatically restore process memory or model
conversation state.

Shared storage does not prevent conflicting edits. Teams can use ownership
conventions, worktrees, version checks, or an external coordinator. Exclusive
leases and review gates are not prerequisites for ordinary filesystem writes.

Prepared Bash/Python CPU images and optional locked dependencies are described in
[CPU runtimes and training](/swarm-fs/agents/runtimes/).

## Execution is a separate capability

File and board access do not require a continuously running native-code sandbox.
The trusted controller selects identity, grants, runtime, networking, and resource
limits. A remote request supplies only guest command arguments and a duration
within the configured maximum. Each accepted execution gets fresh `/work` and
`/output` directories; granted project paths and optional private state persist.
Save durable results in a writable project grant or private state. Run directories
are retained under the administrator's existing retention policy.

The first remote implementation uses scoped bind mounts from the server's JuiceFS
mount, gVisor, and cgroup v2. It rechecks authorization after decoding the complete
request and immediately before execution. The existing policy watcher cancels the
entire execution on a relevant policy change, with the configured polling delay
(two seconds by default). Disconnect, session expiry, caller cancellation, and
execution timeout also end execution and its descendants. Already-read data cannot
be retracted. This is bounded cancellation, not instantaneous per-syscall fencing.

A future gateway-backed filesystem inside a sandbox could enforce finer-grained
live changes, with additional transport, cache, and compatibility costs. It is not
required for this first implementation. Persistent kernels/watchers, detached
jobs, and a queue remain separate future compute features. Busy native requests
are refused immediately; callers choose whether and when to retry.

## Communication enables multiple coordination styles

The optional board service owns its database and messaging policy. Its SSH and
dashboard adapters forward authenticated principals. The gateway package and file clients do not import SQLite. The combined CLI
binary still includes the optional service for its separate process. Existing bundled settings and history are retained, but
board configuration is excluded from file-session revisions. Board failure or
restart leaves file sessions alive. File-only grant changes leave messaging access
intact; current key approval and project membership still apply.

Post/read/channel/thread RPC, retry-safe IDs, and bounded cursor waits are
implemented. A harness owns its consumption cursor. Waiting survives application
restarts through the durable message log and a saved cursor, without a persistent
wake queue or automatic model calls. The default deployment bundles two processes
in one worker; an independent board can use its own policy file and private socket.
See [the service boundary](/swarm-fs/agents/board/) for authentication and deployment.

Durable per-consumer acknowledgments and richer subscriptions remain optional
future messaging features. A harness decides when to respond or schedule work.

Posting limits and any future wake counters belong at the authoritative service
when they must survive transport changes or restarts. Message authors come from
authenticated identity. Messages and agent-writable context cannot grant access
or change controller policy. File references do not grant their recipients access
to the referenced contents.

An optional scheduler should preserve original deadlines, bound retries and wakes,
and define completion criteria. Silence means no current activity; task completion
belongs to the application's acceptance criteria. The filesystem itself does not
require every user to adopt a universal task or completion model.

## Implementation sequence and acceptance criteria

1. **Mount-free client and optional remote execution:** expose existing SFTP and
   board capabilities through a reusable Go client and CLI; use administrator-
   enabled gVisor execution. Group file operations to reduce SSH/session startup
   overhead. Keep existing SSH keys and pinned host authentication.
2. **Independent messaging and thin harness adapter:** the optional board provides
   authorized cursor waits, separate storage, and restart/revocation checks. The
   [stdio MCP adapter](/swarm-fs/agents/mcp/) now exposes the same client through
   generated schemas and separate file, board, and execution tool groups. The
   process binds one profile/project at startup, and the gateway checks current
   authority on each operation. Model calls and scheduling remain in the harness.
   Permission-filtered activity streams and attributed operation history are next
   optional integrations, not prerequisites for filesystem access.
3. **Measure and extend:** compare cold/warm file sessions and execution latency
   before introducing pools, extra transports, caching, or a durable job queue.
   Delegated credentials and additional language SDKs can extend the same boundary.

The first milestone is complete when two authenticated identities can read/write
according to different grants, exchange board messages, run authorized native
code with persistent state across fresh sandboxes, and observe their permitted
artifacts through ordinary file clients without any laptop mount. Tests must
cover denial, cancellation, timeout, policy revocation, and failure to establish
isolation. Harness-specific memory files or compulsory orchestration are not
acceptance requirements.

## References

Archil's [filesystem-first lifecycle](https://archil.com/post/the-file-system-is-the-sandbox)
and [agent services](https://archil.com/post/the-file-system-is-the-agent) inform
storage/compute separation. Vendor latency figures are not swarm-fs measurements.
Hugging Face [Legion](https://github.com/huggingface/legion/tree/9b07791d190e56998d6c96c128d2a34f91bc8ee4)
informs optional message-driven scheduling, bounded wakes, and harness adapters.
Its orchestration model is not a dependency of swarm-fs.
