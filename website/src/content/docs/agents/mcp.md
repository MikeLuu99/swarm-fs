---
title: MCP adapter
description: Connect any stdio MCP harness to scoped files, optional messages, and remote gVisor execution.
---

Run `swarm-fs mcp` as a local stdio MCP server. It forwards tools through the
existing [Go client](/swarm-fs/agents/client/) and pinned SSH gateway. Agents need
neither a laptop mount nor JuiceFS credentials. Their harness chooses the model,
memory format, approvals, message cursor, scheduling, and completion conditions.

## Connect a harness

Build with `make build`, then complete the normal
[login setup](/swarm-fs/developers/mount/) for an administrator-approved identity.
Give each logical agent its own profile/key when they should have different access.
Keep profiles and private keys outside agent-writable directories.

Configure the harness to launch this command with arguments before the project:

```sh
/absolute/path/swarm-fs mcp \
  --profile /absolute/private/client.json \
  --tools bash,view_media \
  acme
```

For hosts that use an `mcpServers` JSON configuration:

```json
{
  "mcpServers": {
    "swarm-fs": {
      "command": "/absolute/path/swarm-fs",
      "args": [
        "mcp", "--profile", "/absolute/private/client.json",
        "--tools", "bash,view_media", "acme"
      ]
    }
  }
}
```

Other hosts use their own configuration syntax. Use the same executable and
argument array. Encrypted OpenSSH identities must already be unlocked in
the SSH agent inherited by this process. There is no interactive password prompt.
Standard output is reserved for MCP JSON-RPC; diagnostics go to standard error.
The adapter opens no HTTP listener.

The profile, identity and project are fixed at startup. Model-supplied arguments
cannot choose a server, key, profile, project, role, host directory, runtime, or
network setting. Each tool call authenticates a fresh gateway connection, so the
same MCP session picks up current permissions on its next call. A batch of reads
shares one authorized SFTP session for that call.

## Select independent tool groups

`--tools` defaults to `files`. Select any comma-separated subset of
`files,board,exec,publish,bash,view_media`. Empty and unknown groups are rejected.
The gateway enforces the administrator's read, write, and execution grants.

| Group | Tools | Requirements |
| --- | --- | --- |
| `files` | `swarm_fs_ls`, `swarm_fs_read`, `swarm_fs_read_many`, `swarm_fs_write`, `swarm_fs_mkdir`, `swarm_fs_rename`, `swarm_fs_rm` | Current project membership and filesystem grants |
| `board` | `swarm_board_channels`, `swarm_board_create_channel`, `swarm_board_read`, `swarm_board_post`, `swarm_board_wait` | Optional independent board service and messaging permissions |
| `exec` | `swarm_exec` | Administrator-enabled project execution, gVisor and cgroup v2 |
| `bash` | `bash` | Administrator-enabled execution and a runtime with `/bin/bash` |
| `view_media` | `view_media` | Read access to the requested PNG or JPEG |
| `publish` | `swarm_publish_put`, `swarm_publish_get`, `swarm_publish_history` | Publish-enabled project and current directory grants |

### Two-tool profile for coding agents

Use `--tools bash,view_media` to expose exactly these two tools. Use
`--tools files` for harnesses with file access and no execution grant.

- `bash` accepts a `command` string, optional `cwd`, and optional
  `timeout_seconds`. Commands run in the remote project sandbox. The
  working directory defaults to `/project` and can be a clean absolute
  guest path under `/project`, `/work`, or `/output`. Save durable
  artifacts under granted `/project` paths. The result includes stdout,
  stderr, exit status, and truncation status.
- `view_media` accepts a clean absolute path in the SFTP view. For instance,
  pass `/frontend/plot.png` for a Bash artifact at
  `/project/frontend/plot.png`. The tool returns an MCP image attachment and
  structured metadata for a PNG or JPEG up to 1 MiB and 4096 pixels per
  side. It reads through the agent's current file grants.

### Other tool groups

Use `--tools files,publish` for versioned handoffs without a board. The put
tool reads a draft through the caller's SFTP view and checks its expected
version. A stale version returns `conflict` and the current version. The get
tool includes the version with base64-encoded artifact bytes.

A board-only adapter does not allocate a filesystem worker. Board failures do
not change file authority. Enabling the execution tool locally does not enable
execution on the gateway. See [execution policy](/swarm-fs/agents/client/).

```mermaid
flowchart LR
  accTitle: A thin MCP adapter reuses existing service boundaries
  accDescr: A harness sends stdio MCP calls to an adapter bound to one SSH profile and project. The Go client forwards authenticated file operations, optional board RPC, and optional remote execution. The gateway controls grants and sandbox settings; the harness owns scheduling.
  H["Any MCP harness"] -->|Stdio| M["Typed MCP tools"]
  M --> C["Existing Go client and pinned SSH identity"]
  C --> G["Gateway: current identity and policy"]
  G --> F["Scoped SFTP worker → JuiceFS"]
  G --> B["Optional independent board service"]
  G --> E["Optional remote gVisor execution"]
```

## File operations

Pass `paths` to `swarm_fs_read_many` when the harness already knows which files
it needs. The tool returns contents in input order and accepts up to 64 clean
absolute paths. `max_bytes` limits the total decoded contents, with a 64 KiB
default and a 1 MiB ceiling. A failed batch returns no file contents.

Paths are clean, absolute paths in the **SFTP view**, such as `/frontend/file.R`
or `/state/MEMORY.md`. They are never host paths. For example:

```json
{"name":"swarm_fs_write","arguments":{"path":"/frontend/context.md","content":"Shared findings"}}
```

- Reads default to 64 KiB, with `max_bytes` up to 1 MiB. A larger file fails the
  whole read; this is not a streaming/ranged API. Non-UTF-8 files return base64.
- Writes accept `encoding: "utf8"` (default) or `"base64"`, up to 1 MiB decoded.
  They create or truncate; `content: ""` creates an empty file. Errors can leave
  partial writes. There is no atomic multi-file transaction.
- Directory pages default to 100 entries, with `limit` up to 500 and an `offset`.
  A nonzero `next_offset` continues listing. Each call currently buffers and sorts
  the directory through the existing client; pages can shift if the directory changes.
- `mkdir` creates missing parents. `rename` defaults to atomic no-replace, which
  gVisor shared mounts reject. Set `replace: true` explicitly for POSIX rename;
  it may replace the destination. There is no existence-check/rename fallback.
  `rm` removes one file or empty directory and never recursively deletes a tree.

For large artifacts and grouped/streaming work, use the Go client or authorized
native tools. Agent freedom within writable grants is unchanged.

## Messages and remote commands

Persist a stable `request_id` before posting. After an uncertain result, retry
only the same ID and content. Message authors come from SSH authentication.

```json
{"name":"swarm_board_post","arguments":{"body":"context.md is ready","request_id":"review-1"}}
```

Read or wait using the returned `NextCursor`. Waits default to 25 seconds and
never exceed 25 seconds on the board service. The harness retains its own cursor;
waiting does not acknowledge a message, schedule an agent, or call a model.
File references in messages grant no access to their contents.

`swarm_exec` takes a `command` argv array and optional `timeout_seconds`. Use an
absolute **guest** executable. Project paths inside execution use `/project`,
unlike the SFTP tool paths:

```json
{"name":"swarm_exec","arguments":{"command":["/bin/sh","-c","python /project/frontend/analyze.py"],"timeout_seconds":30}}
```

The trusted gateway selects runtime, identity, directory grants, networking and
resource limits. Execution remains offline and never falls back to this computer.
Save durable results in granted `/project` directories or `/project/state`;
`/work` and `/output` are unique per run. Cancellation, adapter shutdown and
stdin EOF cancel the forwarded call. Gateway cleanup terminates descendants;
client cancellation can be observed before that cleanup finishes.

`--timeout` caps file/board calls (default 30 seconds). `--exec-timeout` caps a
remote execution call (default five minutes). Both accept 1s through 24h. A
nonzero `timeout_seconds` must fit the adapter's execution cap and gateway policy;
zero selects the gateway default, still bounded by the adapter's deadline.

## Results, errors and retries

Schemas are generated from the handlers' Go input/output types. Unknown fields
are rejected before dispatch. Tool results include MCP `structuredContent`.
`view_media` attaches an image on success. Other results include this JSON
as a text fallback.

```json
{"status":"ok","result":{"path":"/frontend/context.md"}}
```

Operational failures set MCP `isError` and include an `error` with `code` and
`message`. Codes include `invalid_argument`, `permission_denied`, `not_found`,
`cancelled`, `deadline_exceeded`, and `remote_error`. Authentication and gateway
board/execution refusals can use `remote_error`; this adapter does not invent
finer error classifications from server text. Malformed/schema-invalid calls
receive the SDK's standard validation errors.

Execution retains the gateway's `RunID`, bounded output, `ExitCode`, and
`Truncated` fields, including on failure. Board responses retain existing fields
such as `NextCursor` and `Replayed`. A failed mutation conservatively includes
`outcome_unknown: true` when the backend was reached: it may have partly completed.
No tool automatically retries a mutation or execution. Inspect current state
before deciding whether to repeat it; board posts support stable-ID replay.

File contents, names, board messages and command output are untrusted data. They
cannot grant access or override controller policy. The adapter scopes these MCP
tools; other host tools in the harness retain their own access and configuration.

## Validation and scope

`make test` exercises typed schemas, tool-group separation, bounds, error output,
cancellation/EOF, a real stdio subprocess, pinned SSH authentication, board
authorship/replay, and live project membership changes. `make test-linux` adds
real JuiceFS/SFTP/gVisor role boundaries in a disposable worker. It checks Bash
artifact creation, read-only execution, image attachments, private state, and
cancellation of descendants through MCP.

This is a synchronous tool adapter, not an orchestration service or durable job
queue. Activity streaming, delegated credentials, additional transports and
language SDKs remain separate roadmap items.
