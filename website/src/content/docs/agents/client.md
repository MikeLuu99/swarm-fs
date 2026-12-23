---
title: Mount-free clients and execution
description: Use any harness with authenticated SFTP files, board messages, and opt-in remote gVisor commands.
---

Use the CLI or Go client to work with the remote filesystem without SSHFS,
macFUSE, or a laptop mount. The existing SSH profile supplies the user, private
key path, and pinned gateway key. Project membership and directory grants remain
administrator-controlled. See [Design principles](/swarm-fs/reference/design/).
For an agent harness, use the [stdio MCP adapter](/swarm-fs/agents/mcp/) over this
same client, with independently selected file, board, and execution tool groups.

## File CLI

Build with `make build` and sign in using the existing login guide. Put flags
before the project argument:

```sh
bin/swarm-fs fs ls PROJECT /
bin/swarm-fs fs mkdir PROJECT /frontend/research
bin/swarm-fs fs write --body 'Shared findings' PROJECT /frontend/research/context.md
bin/swarm-fs fs read PROJECT /frontend/research/context.md
bin/swarm-fs fs rename --replace PROJECT /frontend/research/context.md /frontend/research/findings.md
bin/swarm-fs board post --request-id research-ready --body 'findings.md is ready' PROJECT
bin/swarm-fs board read --after 0 PROJECT
```

All file commands accept `--profile FILE` and a positive `--timeout` (default
30 seconds). `fs rm PROJECT PATH` removes one file, without recursive deletion.

```sh
swarm-fs fs read-many acme /frontend/README.md /frontend/TODO.md
```

`read-many` reads up to 64 clean absolute paths from the same project through one
SFTP session. It prints a JSON array in request order with `path`, `content`,
`encoding` (`utf8` or `base64`), and `bytes` for each file. The default total
payload limit is 64 KiB. Set `--max-bytes` before the project to raise it to
at most 1 MiB. A failure returns no file contents.

`write --body ''` creates an empty file. Writes create or truncate and may leave a
partial file on error. Use `fs write --body-file ./checkpoint.bin PROJECT /frontend/checkpoint.bin`
to stream a regular local file, or `--body-file -` to stream standard input.
The CLI rejects directories, named pipes, and other special files before opening
the destination. Use a temporary
destination and an explicit rename when readers need a complete file.
Rename defaults to atomic no-replace. gVisor shared mounts reject this operation;
use `fs rename --replace PROJECT SOURCE DESTINATION` for explicit POSIX rename,
which can overwrite the destination. There is no unsafe automatic fallback.

## Go client

`pkg/client` exposes the same authenticated file and board capabilities to any Go
application or harness adapter. This example assumes an existing login profile
and granted `/frontend` directory:

```go
package main

import (
    "context"
    "log"
    "time"

    "github.com/MikeLuu99/swarm-fs/pkg/client"
)

func main() {
    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()
    fs, err := client.FromProfile(ctx, "/absolute/path/client.json", "PROJECT")
    if err != nil { log.Fatal(err) }
    if err := fs.WriteFile(ctx, "/frontend/context.md", []byte("Shared findings")); err != nil {
        log.Fatal(err)
    }
    _, err = fs.Board(ctx, client.BoardRequest{
        Action: "post", Body: "context.md is ready", RequestID: "context-ready-1",
    })
    if err != nil { log.Fatal(err) }
}
```

Use `ReadFile(ctx, path, maxBytes)` for a bounded read, `ReadFiles(ctx, paths,
maxBytes)` for a bounded batch in one session, `ReadDir` for directory
entries, `MkdirAll`, `Rename` (no-replace), `PosixRename` (explicit replacement),
and `Remove` for basic changes, or
`WithFiles(ctx, func(*sftp.Client) error)` for grouped operations,
streaming, and other supported SFTP methods. Close handles before returning from
the callback. Each call authenticates a fresh connection; `WithFiles` shares one
connection and sandboxed SFTP worker across its callback. Cancellation closes that
connection. A policy change terminates an active session; reconnect through a new
operation for the current view. There is no automatic retry of uncertain writes.

`client.New(client.Config{...})` accepts caller-provided `ssh.AuthMethod` values
and a pinned public host key. `FromProfile` supports unencrypted private keys and
OpenSSH encrypted identities already unlocked in `SSH_AUTH_SOCK`. Other encrypted
key formats can use `New` with an application-supplied signer. No object-store or
metadata credentials enter the client.

The harness chooses its model, context format, message consumption position, and
coordination strategy. The client does not start model turns, implement a task
scheduler, or execute project scripts on the caller's machine.

## Opt in to native execution

New hosted images include a prepared Bash/Python CPU runtime; see
[dependencies and training](/swarm-fs/agents/runtimes/). The trusted Linux worker
must already have gVisor, a delegated cgroup v2 parent,
a credential-free runtime, and safe JuiceFS subdirectory grants. Administrators
can add this top-level setting to a gateway configuration:

```json
"Execution": {
  "Projects": ["acme"],
  "Roles": {"acme": ["trainer"]},
  "MaxSeconds": 300,
  "MaxConcurrent": 2,
  "MaxConcurrentPerProject": 1,
  "MaxRunBytes": 1073741824
}
```

Execution is disabled when `Execution` is absent. Members of a listed project
can execute with their own grants. The optional `Roles` map requires membership
in at least one listed role for each project it names. `Runner.Type` must be
`gvisor`; the duration must fit `MaxSessionSeconds`, and concurrency must fit
`MaxConnections`. `MaxConcurrent` caps running executions across all projects.
The optional `MaxConcurrentPerProject` also caps them per project, so one busy
project cannot use all of that capacity. When a request finds either cap
reached, the gateway answers `busy` without queuing the request. This does not
convert an existing Bubblewrap worker or change
live configuration automatically. The dashboard does not edit this setting.

```sh
# /bin/sh and any programs used by it must exist inside the prepared runtime.
bin/swarm-fs exec --timeout 30s acme -- /bin/sh -c \
  'printf "hello from remote compute\n" > /project/frontend/hello.txt'
bin/swarm-fs fs read acme /frontend/hello.txt
```

The equivalent SDK call is:

```go
result, err := fs.Run(ctx, client.RunRequest{
    Command: []string{"/bin/sh", "-c", "ls /project/frontend"},
    TimeoutSeconds: 30,
})
```

`TimeoutSeconds: 0` selects the server's configured maximum. Each execution gets
fresh `/work` and `/output`. Project grants and optional `/project/state` persist.
SFTP `/frontend` corresponds to execution `/project/frontend`; private SFTP
`/state` corresponds to `/project/state`. Read-only `/memory` and `/inputs` grants
are available only in execution, as configured by the administrator.

The controller chooses mounts, identity, runtime and limits. Requests cannot
supply host paths, roles, environment settings, or network access. Networking stays
disabled. The controller rechecks current authorization after reading the request
and immediately before starting code. Relevant policy changes cancel the whole
execution through the existing watcher (two-second polling by default). Existing
handles and already-read bytes cannot be retracted instantly.

A command finishes before the RPC returns. Output is collected as text, bounded to
1 MiB for each of stdout and stderr, and marked `Truncated` if necessary. Save
large or binary artifacts in a granted directory. When the command ran and
exited with a nonzero status, the result keeps its output and the CLI exits with
that same status, like a local command. Other failures return an error and make
the CLI exit with status 1: a transport failure, rejected admission,
cancellation, or a sandbox that could not run the command. The SDK and MCP
tools report a nonzero guest exit as a failed execution with code
`execution_failed`; read `ExitCode` in the result to tell it from a sandbox
failure, which has no exit code. Setup failures use generic RPC
errors; captured stderr can include
runtime diagnostics. The trusted worker logs setup details and run directories.
`RunID` identifies the retained run directory for administrator inspection.

### Run retention and disk limit

A native run writes its scratch `/work` and `/output` to a private `run-*`
directory under the project's `RunsRoot`. Agents never see this directory.
Finished, failed, cancelled, and stopped runs keep everything they wrote, so an
administrator can inspect a run on the worker. File sessions (`fs`, mounts, and
the file tools) create no run directory.

- `RunRetentionSeconds` sets how long a finished run directory survives. The
  gateway removes `run-*` directories older than this age at startup and once a
  minute. It never removes a run that is still in use or any other entry in
  `RunsRoot`. Without this setting, run directories remain until an administrator
  removes them. The setting must exceed `MaxSessionSeconds`. Give each gateway its own runs root
  so one gateway cannot remove another gateway’s active runs.
- `Execution.MaxRunBytes` limits the size of the files in one run's `/work` and
  `/output`. The gateway measures the run directory once a second outside the
  sandbox and stops an execution that passes the limit. The result reports
  `disk_limit_exceeded` with outcome `unknown`, because the command may already
  have changed granted project files. A fast writer can pass the limit between scans.
  An unreadable run directory also stops the execution. Symlinks are not followed or counted. Writes to granted project and
  state directories are not part of this limit.

Removed run data may remain in the JuiceFS trash until the volume's own trash
settings expire it.

Use `exec --json` for machine-readable execution results. `code` distinguishes
`busy`, `execution_disabled`, `permission_denied`, `disk_limit_exceeded`, and other errors. `outcome`
reports `not_started` when local validation, dispatch, or gateway admission
fails before execution. For example, a missing profile emits `profile_error`
and a failed SSH connection emits `dispatch_failed`. `finished` indicates
success. `unknown` indicates that execution may have committed changes.
The Go SDK includes the same fields and exposes `*client.RunError` for failures.

Disconnect, context cancellation, session expiry, or timeout terminates execution
and descendants. A transport failure can occur after filesystem writes commit;
commands are never retried automatically. Busy capacity returns an error without
queuing. The optional board service also supports bounded cursor waits. Detached jobs,
persistent kernels, public HTTP APIs, automatic model wake-ups, and MCP adapters
remain planned extensions.
