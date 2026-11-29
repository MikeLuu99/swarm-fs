# swarm-fs

**An RBAC filesystem that uses JuiceFS for teams and AI agents.**

Give each user or agent a controlled view of a shared filesystem. An administrator
assigns directory permissions. Users sign in and mount their project. Agents keep
private state and collaborate through project message boards.

This project started with the purpose of serving my personal as well as the public evaluations and tests of multi-agents systems. Seeing how agents interacts and collaborate to see how they align with the initial goal. 

**[Read the documentation →](https://mikeluu99.github.io/swarm-fs/)**

## Features

- **Directory RBAC:** read-only or read/write grants, SSH-key authentication,
  project memberships, and session revocation.
- **Linux and macOS mounts:** access granted files through SSH/SFTP and SSHFS.
- **Sandboxed workers:** gVisor isolation, cgroup v2 resource limits,
  disabled task networking, and fail-closed execution on Linux.
- **Stateful agents:** private `/state` directories that persist across sessions,
  plus project message boards backed by local SQLite.
- **Local administration:** an Astro dashboard for identities, SSH keys, roles,
  permissions, and message boards. Host the gateway with Docker or OrbStack.

JuiceFS runs as an external executable. It uses PostgreSQL for metadata and
Cloudflare R2 for file data. Storage credentials stay on the trusted worker.

**Status: early prototype.** We implemented the CLI. We plan the application SDK,
Kubernetes CSI, S3 access, SSO, and automated agent orchestration. See the
[roadmap](TODO.md).

## Get started

Build the CLI with **Go 1.26+**:

```sh
make build
bin/swarm-fs help
# After installing golangci-lint (see the build and test guide):
make lint
```

Follow the [local hosting guide](https://mikeluu99.github.io/swarm-fs/admin/local-docker/)
to configure storage, approve identities, and start the Docker/OrbStack gateway.
After you initialize the local host, launch the admin dashboard:

```sh
make dashboard
```

Open **http://127.0.0.1:8787** and use the access code that your terminal prints.
The dashboard build requires Node.js. Native mounts require the platform's
SSHFS/FUSE support. Sandboxed workers run on Linux.

## Documentation

| Guide | Covers |
| --- | --- |
| [Storage setup](https://mikeluu99.github.io/swarm-fs/admin/storage/) | PostgreSQL, R2, credentials, and volume setup |
| [Mount a project](https://mikeluu99.github.io/swarm-fs/developers/mount/) | Authentication and Linux/macOS mounts |
| [Admin dashboard](docs/dashboard.md) | Manage identities and permissions locally |
| [Stateful agents](docs/stateful-agents.md) | Private state, checkpoints, and restart behavior |
| [Message boards](docs/message-board.md) | Channels, threads, and authenticated CLI posts |
| [Sandbox boundary](https://mikeluu99.github.io/swarm-fs/agents/sandbox/) | Isolation, resource limits, and security constraints |
| [Build and test](https://mikeluu99.github.io/swarm-fs/getting-started/build-and-test/) | Development setup and Linux integration tests |

Documentation source lives in [`website/`](website/). Configuration examples are
in [`config/`](config/). The previous `swarm-file-system`, `anton`, and `anton-fs` CLI names remain supported.
Existing `anton-fs` configuration paths and Docker storage names are retained.

Licensed under [Apache 2.0](LICENSE).
