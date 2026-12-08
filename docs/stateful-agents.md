# Stateful agents

An agent's identity, filesystem state, and compute session have separate lifetimes. The controller authenticates the identity. JuiceFS keeps its files. A sandbox can exit and be recreated. This follows the workspace/compute separation described in [Hello's JuiceFS case study](https://juicefs.com/en/blog/user-stories/hello-builds-stateful-ai-workspace-with-juicefs).

Directory layouts, memory filenames, and the bounded exercises below are application
conventions. Harnesses can choose their own formats and coordination model; see
[the composable design](../website/src/content/docs/reference/design.md).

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

For new swarm exercises, install a pinned CLI release and record
`swarm-fs version` with the run. Give each agent its own approved profile and
connect through the released file and board commands or the stdio MCP adapter.
Have a producer publish its artifact and post its path on the project board.
The consumer reads the post and the artifact with its own profile, then replies
in the same thread with the result. Give each wait a deadline and check the
board's authenticated authors, reply IDs, and artifact contents at the end.
Use a checkout build for regression tests of changes to swarm-fs itself.
[CLI installation guide](https://mikeluu99.github.io/swarm-fs/getting-started/build-and-test/#install-the-cli-from-a-release)

The development exercise uses planner, frontend, and backend identities. The planner can write planning documents and review both implementation directories. Frontend can write frontend files and read the plan. Backend can write backend files and read the plan and frontend contract. Every identity has private state. All file operations use the authenticated SFTP gateway. Board posts use the same SSH identity. The controller provisions the project and keys first.

The explicit halt conditions are:

1. A fixed task ID and a **five-minute global deadline** that survives restarts.
2. A preparation phase saves profiles, memory, and checkpoints. Each identity posts `READY` and exits. Fresh Codex contexts resume the same three identities by reading their saved state. The controller retains the deadline.
3. Frontend writes one agreed artifact. Backend writes one agreed artifact. Each posts `DONE` and exits. Planner reads both, writes its review, posts `DONE`, and exits. The controller generates no follow-on tasks.
4. A structured `status: "BLOCKED"` report or an expired deadline ends the exercise immediately. More than two retries of an operation or more than twelve board polls per identity also ends the exercise.
5. The controller verifies expected files, authenticated authors, checkpoints, role denials, and the three final `DONE` messages, then stops orchestration.

`scripts/collaboration-client.py` is a small client for a private lab directory that the controller prepares. It caps operation durations and rejects operations after the recorded deadline. It supports SFTP read/write and board read/post, with no cloud credentials. It is a test orchestration helper, not a public application SDK or an OS boundary for Codex's host tools. In this exercise the **gateway's filesystem workers** run inside Bubblewrap/cgroups. Codex tool processes remain trusted host-side orchestration. Running arbitrary agent code remotely inside the sandbox is a separate feature.

Live board storage stays on the worker's local disk, even though agent checkpoints and project artifacts persist on JuiceFS. The Hello article's use of application SQLite files does not establish safe cross-host WAL operation for this board.

See the [recorded development exercise](collaboration-validation.md) for that three-agent exercise’s outcome, including its early halt.

## OpenCode HY4 validation

On November 28, 2026, OpenCode 1.19.5 used `opencode-go/hy4-flash-free` against the existing Neon/PostgreSQL and Cloudflare R2 development filesystem. A dedicated identity received read-only inputs, a writable workspace, and private persistent state. A private MCP adapter forwarded bounded file operations through authenticated SFTP; this is a development validation adapter, not a released SDK.

The model wrote a greeting and `PROFILE.md`, `MEMORY.md`, and `checkpoint.json`. A fresh OpenCode session recovered the same task and nonce from those files, verified its artifact, and recorded `DONE` with `resume_count: 1` while preserving the original deadline. The controller verified denied creation in the read-only input directory, denied access to an existing ungranted sentinel, and unchanged input contents. The run used 16 of 24 allowed agent filesystem tool calls and stopped within its single five-minute deadline. No follow-on tasks were generated.

The working provider used the existing normal OpenCode profile. A stripped-down `--pure` profile did not reproduce that authentication. Check an actual model request using the intended provider and profile before concluding that saved credentials need replacement. OpenCode's [V1 permissions](https://opencode.ai/v1/docs/permissions/) configuration was used to deny host shell/file tools and allow only the filesystem adapter's tools.

OpenCode remained trusted host-side orchestration. The running gateway's existing Bubblewrap/cgroup v2 workers enforced the filesystem view; the model process itself was not moved into an OS sandbox. The test retained its project files and private state without restarting the gateway or interrupting the existing Mac mount.

## Four-agent OULAD research exercise

A subsequent development exercise used four concurrent `opencode-go/hy4-flash-free` identities to research an R analysis of the public Open University Learning Analytics Dataset. Their separate lanes covered data quality, group comparisons and confidence intervals, regression, and nonparametric sensitivity checks. Each identity had read-only common inputs and peer views, its own writable approach folder, and private persistent state. The project board recorded authenticated approach and completion messages.

All four identities reached `DONE`, saved their R implementations, result files, notes and checkpoints on the Neon/R2 development filesystem, and stopped. The controller independently recomputed the numerical results and retained all four alternatives with the final R Markdown submission. No follow-on task was generated. The final submission is a three-page report with one research question, confidence intervals, continuous-outcome linear regression, categorical analysis and a rank-based check. The source bundle preserves the longer report and all four alternative approaches. The shared hard deadline was 20 minutes, with 20 model steps, 40 tool calls and four bounded R invocations per role; completion stopped each role earlier.

The R jobs ran in separate offline Linux containers with explicit CPU, memory, PID and runtime limits. They received only prepared public data read-only and their own writable R workspace. Model orchestration remained a trusted host process with only the scoped MCP tools enabled. The running gateway continued enforcing filesystem views through its existing Bubblewrap/cgroup v2 workers. This private validation harness is not a released R execution API or a claim that the OpenCode process runs inside gVisor.

## Collaborative higher-education exercise

A second four-agent HY4 Free exercise uses UCI's [Higher Education Students Performance Evaluation](https://archive.ics.uci.edu/dataset/856/higher+education+students+performance+evaluation) dataset. It adds explicit collaboration rounds to the private research harness:

```mermaid
flowchart LR
    E[Four independent explorations] --> B[Controller barrier]
    B --> P[Read peers and reproduce a claim]
    P --> V[Vote and fix the common question]
    V --> R[Respond to reviews and revise]
    R --> H[Save state, post DONE and halt]
    H --> C[Independent R checks and concise PDF]
```

Each role reads at least two peers' artifacts. A review names the claim checked, observed values and a correction or justified approval; the final response records how the author handled it. A controller barrier starts the next round after all current processes stop, so agents do not poll for each other. The same OpenCode session resumes alongside each identity's private DFS checkpoint and memory. Shared inputs and peer artifacts remain read-only.

The question is selected by a recorded vote for interpretation and sample support, with deterministic tie-breaking. All explored questions, failed R attempts, corrections, reviews and alternative analyses are retained. Ordinal grade codes are not presented as exact marks; the required linear regression is labeled as an approximate score analysis, with rank-based sensitivity checks.

The original deadline is 25 minutes, with 60 tool calls and eight bounded R attempts per identity across all rounds, and 14 model steps per round. Failed attempts consume the budget; a role that exhausts its R allowance can request a calculation from peers and attribute their verified results. Round timeouts preserve work for the next round without resetting the total limits. Final completion saves artifacts and state, posts `DONE` and stops; the controller also terminates unfinished processes and task containers at the deadline. This remains a private development harness, not a released multi-agent orchestration command.

The final coursework handoff contains only a self-contained `.R` file with knitr spin / R Markdown comments and a two-page PDF. Data are embedded in the script; rendering intermediates stay in a temporary directory, and the exploratory research artifacts are archived separately.
