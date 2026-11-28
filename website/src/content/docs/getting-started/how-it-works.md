---
title: How access control works
description: Architecture, role grants, and the enforcement boundary in swarm-file-system.
---

swarm-file-system separates the **trusted controller** from the **filesystem backend**. The controller authenticates users, resolves roles, and creates each process's mount namespace. JuiceFS runs as an external executable; its source and storage engines are maintained upstream.

## Architecture

```text
Developer laptop                     Trusted Linux worker
  swarm-file-system login/projects/mount        Gateway (SSH/SFTP)
  SSHFS with pinned host key            │  key auth → project → roles
         │                               │  config re-read every 2s → revoke
         └────────── SSH/SFTP ────────────┤
                                          ├─ SFTP worker (os.Root per grant)
                                          ├─ Bubblewrap runner (no network, cgroups)
                                          └─ granted subdirectories of a JuiceFS mount
                                                     │
                                    PostgreSQL metadata + Cloudflare R2 objects
```

An admin defines approved SSH public keys, project memberships, and role grants. The gateway derives permissions from the authenticated user. Clients cannot supply their own roles, server paths, or commands.

The [gateway example](https://github.com/MikeLuu99/swarm-file-system/blob/main/config/gateway.example.json) defines these project roles:

| Directory inside a task | Frontend role | Backend role |
| --- | --- | --- |
| `/project/frontend` | Read/write | Read-only |
| `/project/backend` | No access | Read/write |

A local mount exports `/project/frontend` as `frontend/` under the mountpoint. Ungranted directories are absent. Sandboxed command tasks can additionally receive read-only `/memory` and `/inputs`, plus private writable `/work` and `/output`; these directories are not exported through SFTP.

## Role grants

`pkg/sandbox.Policy` maps controller-selected agents to roles. Each role grants a directory under `Root`, its sandbox target, and read or write access. Agents receive all grants from their assigned roles; conflicting or overlapping grants are rejected. Targets must be under `/memory`, `/inputs`, or `/project`. `/memory` and `/inputs` are always read-only. Each preparation also creates unique writable `/work` and `/output` directories under `RunsRoot`.

| Directory | Frontend agent | Backend agent |
| --- | --- | --- |
| Frontend memory | Read | Hidden |
| Backend memory | Hidden | Read |
| Task inputs | Read | Read |
| Project frontend | Read/write | Read |
| Project backend | Hidden | Read/write |
| Work and output | Private per run | Private per run |

The operator selects the agent identity with `-agent`. It is not authentication and must not be exposed to untrusted users as a way to choose their permissions.

## Trust boundary

- Storage credentials and caches remain on the worker, outside every granted directory and outside the task environment.
- Task networking is disabled. The host JuiceFS client communicates with PostgreSQL and R2 even though tasks have no network access.
- Every mount target must already exist as a real directory in the runtime. Host stdin and extra file descriptors are not forwarded.
- The runner requires every namespace explicitly, drops capabilities, clears the environment, creates a new session, and disables nested user namespaces.
- The runner rejects execution if the required isolation cannot be established. There is no unsandboxed fallback.
- Grant subdirectories, never the JuiceFS volume root. Worker mounts must support `--no-internal`; `--hide-internal` is insufficient. JuiceFS otherwise exposes `.control` inside every directory, and its inode-based operations bypass scoped path views.

:::danger[Internal controls]
The runner rejects sources exposing `.control` or `.jfs.control`. It also rejects a grant of the mount root, where the internal `.config` remains available.
:::

## Component responsibilities

| Component | Responsibility |
| --- | --- |
| Agent controller | Authentication, roles, directory grants, task scheduling |
| Sandbox runner | Bubblewrap, namespaces, limits, process lifecycle |
| JuiceFS executable | FUSE filesystem, metadata transactions, object operations |
| PostgreSQL | JuiceFS metadata persistence |
| Cloudflare R2 | JuiceFS object persistence |

This repository contains the controller and runner. It invokes an external, pinned JuiceFS executable and has no dependency on the JuiceFS Go module.

## What is not implemented

- Remote execution APIs, SDK/MCP tools, browser SSO, and an admin web UI.
- Direct S3 access through an RBAC-aware endpoint.
- Per-file audit history. Session logs record the developer, project, public-key fingerprint, run directory, and execution failures, but not a per-file trail.
- POSIX parity with a native JuiceFS mount. See [filesystem semantics](/swarm-file-system/reference/filesystem-semantics/).
