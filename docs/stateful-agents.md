# Stateful agents

An agent's identity, filesystem state, and compute session have separate lifetimes. The controller authenticates the identity. JuiceFS keeps its files. A sandbox can exit and be recreated. This follows the workspace/compute separation described in [Hello's JuiceFS case study](https://juicefs.com/en/blog/user-stories/hello-builds-stateful-ai-workspace-with-juicefs).

## State and compute lifetimes

```mermaid
flowchart TB
  accTitle: Persistent agent state outlives a compute session
  accDescr: Alice saves a checkpoint to her private JuiceFS state directory during the first session. After exit or cancellation, a new authenticated session for Alice reads the same state. The adapter reloads files rather than automatically restoring process or model memory.
  First["Alice: first sandbox session"] -->|Save acknowledged checkpoint| State[("JuiceFS: StateRoot/alice")]
  First -.->|Exit or cancellation| Next["Alice: new authenticated session"]
  State -->|Load memory and checkpoint| Next
  Next --> Check{"Deadline valid and work unfinished?"}
  Check -->|Yes| Resume["Resume bounded work"]
  Check -->|No| Halt["Halt"]
```

Saved files survive a session. The adapter must load them explicitly and preserve the original halt conditions when it resumes.

## Enable private state

An administrator can add an optional `StateRoot` to a project's trusted policy:

```json
"Root": "/srv/juicefs/projects/acme/data",
"RunsRoot": "/srv/juicefs/projects/acme/runs",
"StateRoot": "/srv/juicefs/projects/acme/agent-state",
"RuntimeRoot": "/srv/agent-runtime"
```

Provision those directories explicitly with the trusted storage worker. They must be real directories with no symlink ancestors. StateRoot must be separate from the data, runs, and runtime trees. Do not grant the JuiceFS mount root. Local Docker setup preserves and translates an explicitly configured StateRoot. It does not create remote directories or silently enable state for old projects. The hosted runtime creates the empty `/project/state` mount target automatically. A custom runtime must provide that real directory itself.

When an authenticated identity opens a session, the controller creates or reuses `StateRoot/<identity>` and binds only that directory read/write at `/project/state`. The SFTP/SSHFS view exposes it as `/state`. Role grants may not overlap that reserved target when state is enabled. Two identities with the same role receive different state directories. If you reuse an identity, you share its state intentionally. Issue a distinct identity to each logical agent. Use a separate StateRoot for every project. If you rename an identity, its old state does not move. Retention and deliberate migration belong to the administrator.

Existing per-identity state directories must be owned by the controller account with mode `0700`, without set-ID or sticky bits. An unsafe directory causes session preparation to fail. The controller does not change existing ownership, permissions, or contents. An administrator must inspect and explicitly repair the directory before retrying.

State survives disconnects, cancellation, and new task runs. `/work` and `/output` remain unique per run and do not replace persistent state. A stateful session still needs normal project membership and valid role grants. When the controller revokes access, it does not delete saved state. Multiple sessions of the same identity can access the same state. Checkpoint versioning/locking and conflict resolution remain application responsibilities.

Suggested contents (ordinary files that the agent creates):

```text
/state/PROFILE.md         purpose and operating conventions
/state/MEMORY.md          durable facts and short observable action summaries
/state/checkpoint.json    task ID, phase, board cursor, next action, deadline
```

Persist a checkpoint after an acknowledged operation. Persist stable request IDs before you post a board result. A restarted process can then safely repeat an uncertain post. On restart, load the checkpoint, check its original deadline, read board messages after the saved cursor, and perform only unfinished work. Saved files do not automatically restore an LLM conversation. The agent adapter must read those files explicitly and build its next context. Do not store credentials, hidden reasoning, or privileged controller instructions in memory. Agent-writable state and board posts cannot grant roles or change controller policy.

## Bounded three-agent exercise

The development exercise uses planner, frontend, and backend identities. The planner can write planning documents and review both implementation directories. Frontend can write frontend files and read the plan. Backend can write backend files and read the plan and frontend contract. Every identity has private state. All file operations use the authenticated SFTP gateway. Board posts use the same SSH identity. The controller provisions the project and keys first.

The explicit halt conditions are:

1. A fixed task ID and a **five-minute global deadline** that survives restarts.
2. A preparation phase saves profiles, memory, and checkpoints. Each identity posts `READY` and exits. Fresh Codex contexts resume the same three identities by reading their saved state. The controller retains the deadline.
3. Frontend writes one agreed artifact. Backend writes one agreed artifact. Each posts `DONE` and exits. Planner reads both, writes its review, posts `DONE`, and exits. The controller generates no follow-on tasks.
4. A structured `status: "BLOCKED"` report or an expired deadline ends the exercise immediately. More than two retries of an operation or more than twelve board polls per identity also ends the exercise.
5. The controller verifies expected files, authenticated authors, checkpoints, role denials, and the three final `DONE` messages, then stops orchestration.

`scripts/collaboration-client.py` is a small client for a private lab directory that the controller prepares. It caps operation durations and rejects operations after the recorded deadline. It supports SFTP read/write and board read/post, with no cloud credentials. It is a test orchestration helper, not a public application SDK or an OS boundary for Codex's host tools. In this exercise the **gateway's filesystem workers** run inside Bubblewrap/cgroups. Codex tool processes remain trusted host-side orchestration. Running arbitrary agent code remotely inside the sandbox is a separate feature.

Live board storage stays on the worker's local disk, even though agent checkpoints and project artifacts persist on JuiceFS. The Hello article's use of application SQLite files does not establish safe cross-host WAL operation for this board.

See the [recorded development exercise](collaboration-validation.md) for the latest actual outcome, including its early halt.
