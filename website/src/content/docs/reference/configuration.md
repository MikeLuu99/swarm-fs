---
title: Configuration reference
description: Fields in gateway.json, policy.json, and the storage environment file.
---

All configuration is administrator-owned. Tasks and clients cannot supply roles, host paths, or commands through these files.

## Gateway configuration (`gateway.json`)

```json title="config/gateway.example.json"
{
  "Listen": "127.0.0.1:2222",
  "HostKeyFile": "/etc/swarm-fs/ssh_host_ed25519_key",
  "WorkerExecutable": "/usr/local/bin/anton-fs",
  "MaxSessionSeconds": 3600,
  "MaxConnections": 64,
  "Runner": { "Type": "gvisor", "Executable": "/usr/local/bin/runsc", "CgroupParent": "/sys/fs/cgroup/juicefs-agents" },
  "Users": { "alice": { "PublicKeys": ["..."], "Projects": { "acme": ["frontend-developer"] } } },
  "Projects": { "acme": { "Root": "...", "Roles": { "frontend-developer": [] } } }
}
```

### Top-level fields

| Field | Meaning |
| --- | --- |
| `Listen` | SSH listener address. The example binds only to localhost. |
| `HostKeyFile` | Absolute path to the private gateway host key. Loaded at startup. |
| `WorkerExecutable` | Executable **inside the sandbox runtime** that supplies the SFTP worker, normally `/usr/local/bin/anton-fs`. |
| `MaxSessionSeconds` | Maximum connection lifetime, from 1 to 86400 seconds. |
| `MaxConnections` | Maximum concurrent SSH connections, including handshakes. Applied at startup. |
| `MaxConnectionsPerIdentity` | Optional cap on authenticated connections per user, across all of that user's projects. Omit or use `0` to apply only `MaxConnections`. Checked when a connection authenticates, so it takes effect without a restart. |
| `RunRetentionSeconds` | Optional age at which the gateway removes finished native run directories from each project's `RunsRoot`. Must exceed `MaxSessionSeconds`. Omit or use `0` to retain every run. Checked at startup and once a minute. |
| `Runner` | Runner type, trusted executable, and delegated cgroup parent. |
| `BoardEnabled` | Optional boolean. `false` disables board forwarding and skips the bundled service on the next worker start; history is retained. |
| `BoardServiceSocket` | Optional private board endpoint, default `/run/anton-fs/board.sock`; excluded from filesystem authorization revisions. |
| `Board` | Legacy bundled storage settings (`Directory`, `Namespace`), owned by the independent service. See [board deployment](/swarm-fs/agents/board/). |
| `Execution` | Optional native execution with explicit `Projects` and `MaxSeconds` and `MaxConcurrent` within gateway limits. `Roles` can restrict execution to selected roles per project. `MaxRunBytes` optionally stops an execution whose `/work` and `/output` grow past this size. `MaxConcurrentPerProject` optionally caps running executions per project. Requires gVisor. See [remote execution](/swarm-fs/agents/client/). |
| `Publish` | Optional versioned artifacts with a private `Directory` and explicit `Projects`. |
| `Users` | Approved public keys and project-to-role memberships. |
| `Projects` | Worker paths, runtime, resource limits, and role grants for each project. |

### Users and projects

- User and project names may contain letters, digits, underscores, and hyphens. They must start with a letter or digit. Limit names to 64 characters.
- Use ordinary SSH public keys without `authorized_keys` options or certificates.
- `Projects` policies must not contain `Agents`. The gateway derives that mapping from the authenticated user's membership.
- A project membership can assign multiple roles. The gateway validates conflicting grants.

| Project field | Meaning |
| --- | --- |
| `Root` | Existing subdirectory of the JuiceFS mount. Never the volume root. |
| `RunsRoot` | Existing directory for private run directories, separate from `Root`. Only native executions create run directories here; file sessions do not. |
| `RuntimeRoot` | Trusted prepared root filesystem. New hosted images use `/srv/agent-runtime` with Bash/Python; see [CPU runtimes](/swarm-fs/agents/runtimes/). |
| `StateRoot` | Optional persistent private per-identity state, separate from data, runs, and runtime. |
| `Identity` | `UID` and `GID` mapped inside the sandbox. |
| `Limits` | `MemoryBytes`, `PIDs`, and `CPUQuota`. |
| `Roles` | Map of role names to directory grant lists. |

### Role grants

| Grant field | Meaning |
| --- | --- |
| `Path` | Source directory relative to `Root`. |
| `Target` | Sandbox target, under `/memory`, `/inputs`, or `/project`. |
| `Writable` | When true, grant read/write access. Otherwise, grant read-only access. Omit for read-only. |

The gateway rejects conflicting or overlapping grants. `/memory` and `/inputs` are always read-only. The controller creates `/work` and `/output` unique and writable for each native run.

Projects can share ordinary data directories and a trusted runtime. Give each
project separate run and private state directories. A grant may not overlap any
project's run, state, or runtime directory, even through a read-only grant.
The gateway checks this layout on startup and after policy edits.

## Task policy (`policy.json`)

```json title="config/policy.example.json"
{
  "Policy": {
    "Root": "/srv/juicefs/agent-data",
    "RunsRoot": "/srv/juicefs/agent-runs",
    "RuntimeRoot": "/srv/agent-runtime",
    "Identity": { "UID": 1000, "GID": 1000 },
    "Limits": { "MemoryBytes": 536870912, "PIDs": 256, "CPUQuota": 100000 },
    "Agents": { "frontend-agent": ["frontend-developer"] },
    "Roles": { "frontend-developer": [] }
  },
  "Runner": { "Type": "gvisor", "Executable": "/usr/local/bin/runsc", "CgroupParent": "/sys/fs/cgroup/juicefs-agents" }
}
```

The `Policy` object uses the same `Root`, `RunsRoot`, `RuntimeRoot`, `Identity`, `Limits`, and `Roles` fields as a gateway project. It also contains `Agents`. `Agents` maps operator-selected agent names to roles. The top-level `Runner` object configures the backend and delegated cgroup parent. Set `Type` to `gvisor` and `Executable` to `/usr/local/bin/runsc`. Omitting `Type` retains legacy Bubblewrap behavior; there is no runtime fallback. See [sandbox requirements and compatibility](/swarm-fs/agents/sandbox/).

:::caution[Agent selection is not authentication]
The `-agent` flag is an operator input. Do not expose it to untrusted users as a way to choose their permissions.
:::

## Storage environment

The helper reads the environment file only when you pass its absolute path. Keep it private (`chmod 600`) and outside every granted directory.

| Variable | Value |
| --- | --- |
| `JUICEFS_BIN` | Absolute path to a compatible JuiceFS executable supporting `--no-internal`. |
| `META_URL` | `postgres://USER@HOST:5432/DATABASE?sslmode=verify-full`. The port is optional and must be 1–65535 when supplied. Put IPv6 hosts in brackets. |
| `META_PASSWORD` | PostgreSQL role password, kept out of `META_URL` and command arguments. |
| `R2_ENDPOINT` | Expected account S3 endpoint, without bucket name or trailing slash. |
| `R2_BUCKET` | Expected bucket name. |
| `ACCESS_KEY`, `SECRET_KEY` | R2 S3 credentials that the helper uses when it formats a new volume. |
| `JUICEFS_VOLUME` | Name for a fresh JuiceFS volume. |
| `JUICEFS_MOUNTPOINT` | Worker mountpoint, e.g. `/srv/juicefs`. |
| `JUICEFS_CACHE_DIR` | Cache directory outside the mount, e.g. `/var/cache/anton-fs`. |
| `JUICEFS_CACHE_SIZE_MB` | Disk read-cache target in MiB; default `1024`. |
| `JUICEFS_CACHE_FREE_SPACE_RATIO` | Minimum free-space fraction; default `0.2`. |
| `JUICEFS_BUFFER_SIZE_MB` | JuiceFS shared read/write buffer in MiB; default `64`. |
| `JUICEFS_MAX_READAHEAD_MB` | Maximum readahead per session in MiB; default `8`. |
| `JUICEFS_PREFETCH` | Concurrent block prefetch, 0–64; default `1`. |

`META_URL` selects the existing volume. The worker verifies its bucket against
`R2_ENDPOINT` and `R2_BUCKET` before serving. See the [storage guide](/swarm-fs/admin/storage/) for `check`, `format-new`, `mount`, and `verify-mount`.

See [caching](/swarm-fs/reference/caching/) for persistence, validation, and resource limits.
