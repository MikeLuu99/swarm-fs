---
title: How access control works
description: Architecture, role grants, and the enforcement boundary in swarm-fs.
---

swarm-fs separates the **trusted controller** from the **filesystem backend**. The controller authenticates users, resolves roles, and creates each process's mount namespace. JuiceFS runs as an external executable. Upstream maintainers maintain its source and storage engines.

See [Design principles](/swarm-fs/reference/design/) for harness independence,
shared context, and the storage/compute lifecycle.

## Architecture

```mermaid
flowchart TB
  accTitle: swarm-fs architecture and trust boundary
  accDescr: A client reaches the trusted SSH gateway. The gateway starts a role-scoped SFTP worker inside gVisor. Filesystem requests use the host JuiceFS client, which alone connects to PostgreSQL and R2. Board requests use an independent optional service over a private Unix socket.
  Client["Developer or agent: CLI and SSHFS"] -->|SSH with pinned host key| Gateway
  subgraph Worker["Trusted Linux worker"]
    Policy["Approved keys, memberships and roles"] --> Gateway["SSH gateway: authenticate and authorize"]
    Gateway -->|Approved sandbox specification| Runner["Controller: enforce limits and start runsc"]
    subgraph Sandbox["Task boundary: gVisor and cgroup v2"]
      Files["SFTP worker: os.Root per grant"] --> View["Granted project paths and optional state"]
    end
    Runner --> Files
    View -->|Filesystem I/O| JuiceFS["Host JuiceFS mount and read cache"]
    Gateway -->|Authenticated private RPC| Board["Optional board process"]
    Board --> DB[("Local SQLite message history")]
  end
  JuiceFS -->|Metadata| Postgres[("PostgreSQL / Neon")]
  JuiceFS -->|File blocks| R2[("Cloudflare R2")]
```

An admin defines approved SSH public keys, project memberships, and role grants. The gateway derives permissions from the authenticated user. Clients cannot supply their own roles, server paths, or commands.

The [gateway example](https://github.com/MikeLuu99/swarm-fs/blob/main/config/gateway.example.json) defines these project roles:

| Directory inside a task | Frontend role | Backend role |
| --- | --- | --- |
| `/project/frontend` | Read/write | Read-only |
| `/project/backend` | No access | Read/write |

A local mount exports `/project/frontend` as `frontend/` under the mountpoint. Directories without a grant are absent. Sandboxed command tasks can also receive read-only `/memory` and `/inputs`, plus private writable `/work` and `/output`. SFTP does not export these directories.

## Role grants

```mermaid
flowchart LR
  accTitle: Two agents with different directory permissions
  accDescr: Alice has the frontend role and can read and write frontend files. Bob has the backend role and can read frontend files and read and write backend files. Alice has no backend grant.
  Alice["Alice: frontend role"] -->|Read and write| Frontend["/project/frontend"]
  Bob["Bob: backend role"] -->|Read only| Frontend
  Bob -->|Read and write| Backend["/project/backend"]
```

Alice has no backend grant, so `/project/backend` is absent from her view. Both agents can work on the same underlying frontend data with different access modes.

`pkg/sandbox.Policy` maps controller-selected agents to roles. Each role grants a directory under `Root`, its sandbox target, and read or write access. Agents receive all grants from their assigned roles. The system rejects conflicting or overlapping grants. Targets must be under `/memory`, `/inputs`, or `/project`. `/memory` and `/inputs` are always read-only. Each native run also creates unique writable `/work` and `/output` directories under `RunsRoot`. File sessions use the same grants without run directories.

| Directory | Frontend agent | Backend agent |
| --- | --- | --- |
| Frontend memory | Read | Hidden |
| Backend memory | Hidden | Read |
| Task inputs | Read | Read |
| Project frontend | Read/write | Read |
| Project backend | Hidden | Read/write |
| Work and output | Private per run | Private per run |

The operator selects the agent identity with `-agent`. This flag is not authentication. Do not expose it to untrusted users as a way to choose their permissions.

## Trust boundary

- Storage credentials and caches remain on the worker, outside every granted directory and outside the task environment.
- The runner disables task networking. The host JuiceFS client communicates with PostgreSQL and R2 even though tasks have no network access.
- Every mount target must already exist as a real directory in the runtime. The runner does not forward host stdin or extra file descriptors.
- The runner requires every namespace explicitly, drops capabilities, clears the environment, creates a new session, and disables nested user namespaces.
- The runner rejects execution if it cannot establish the required isolation. There is no unsandboxed fallback.
- Grant subdirectories, never the JuiceFS volume root. Worker mounts must support `--no-internal`. `--hide-internal` is not enough. Otherwise, JuiceFS exposes `.control` inside every directory. Its inode-based operations bypass scoped path views.

:::danger[Internal controls]
The runner rejects sources that expose `.control` or `.jfs.control`. It also rejects a grant of the mount root. The internal `.config` remains available at the mount root.
:::

## Component responsibilities

| Component | Responsibility |
| --- | --- |
| Agent controller | Authentication, roles, directory grants, sandbox specifications |
| Sandbox runner | gVisor, namespaces, limits, process lifecycle |
| JuiceFS executable | FUSE filesystem, metadata transactions, object operations |
| PostgreSQL | JuiceFS metadata persistence |
| Cloudflare R2 | JuiceFS object persistence |

This repository contains the controller and runner. The code invokes an external, pinned JuiceFS executable. The code has no dependency on the JuiceFS Go module.

## What is not implemented

- HTTP APIs, MCP adapters, browser SSO, and delegated administration. The Go client
  and opt-in synchronous SSH execution are described in [mount-free clients](/swarm-fs/agents/client/).
- Direct S3 access through an RBAC-aware endpoint.
- Per-file audit history. Session logs record the developer, project, public-key fingerprint, run directory, and execution failures. They do not record a per-file trail.
- POSIX parity with a native JuiceFS mount. See [filesystem semantics](/swarm-fs/reference/filesystem-semantics/).
