# swarm-fs

**An RBAC filesystem that uses JuiceFS for teams and AI agents.**

Give each user or agent a controlled view of a shared filesystem. An administrator
assigns directory permissions. Users sign in and mount their project. Agents keep
private state and can collaborate through optional project message boards.

This project started with the purpose of serving my personal as well as the public evaluations and tests of multi-agents systems. Seeing how agents interacts and collaborate to see how they align with the initial goal. 

**[Read the documentation →](https://mikeluu99.github.io/swarm-fs/)**

## Features

- **Directory RBAC:** read-only or read/write grants, SSH-key authentication,
  project memberships, and session revocation.
- **Linux and macOS mounts:** access granted files through SSH/SFTP and SSHFS.
- **Sandboxed workers:** gVisor isolation, cgroup v2 resource limits,
  disabled task networking, and fail-closed execution on Linux.
- **Mount-free tools:** CLI, Go client and stdio MCP with separate file, board,
  and execution tool groups.
- **Optional publishing:** version-checked artifact commits and attributed history.
- **Optional Telemetry and Trace:** shared task timelines, observed model turns, durable
  outcome replay, and validated training rows. [Telemetry and Trace guide](https://mikeluu99.github.io/swarm-fs/agents/traces/)
- **CPU execution:** prepared Bash/Python runtimes with optional locked dependencies.
- **Stateful agents:** private `/state` directories that persist across sessions,
  plus an optional independent message board service backed by local SQLite.
- **Local administration:** an Astro dashboard for identities, SSH keys, roles,
  permissions, and message boards. Host the gateway with Docker or OrbStack.

JuiceFS runs as an external executable. It uses PostgreSQL for metadata and
Cloudflare R2 for file data. Storage credentials stay on the trusted worker.

**Status: early prototype.** CLI mounts, mount-free file commands, a Go client,
stdio MCP, and opt-in remote gVisor execution are available. Additional adapters, Kubernetes CSI,
S3 access, SSO, and optional orchestration integrations are planned. See the
[roadmap](TODO.md).

## Install

Build from the repository with **Go 1.26+**. Add its `bin` directory to
your shell’s `PATH` to run `swarm-fs` from any directory.

```sh
make build
export PATH="$PWD/bin:$PATH"
swarm-fs help
```

Use the curl installer once a stable release includes `install.sh`.
Release bundles support Linux and macOS on amd64 and arm64. [GitHub releases](https://github.com/MikeLuu99/swarm-fs/releases)

```sh
curl -fsSL https://github.com/MikeLuu99/swarm-fs/releases/latest/download/install.sh -o install.sh && sh install.sh
export PATH="$HOME/.local/bin:$PATH"
swarm-fs version
```

The installer verifies the package checksum. For installations managed by
`install.sh`, use `swarm-fs update --check` to check for updates,
`swarm-fs update` to install the latest stable release, or
`swarm-fs update --version TAG` to select a specific release.

## CLI quickstart

Get the gateway address, your username, and the gateway’s public host key from
your admin. Use the private key that matches your approved SSH public key.
Replace `acme` and `/frontend` with a project and directory you can access.

```sh
swarm-fs login --server gateway.example.com:2222 --user alice \
  --identity "$HOME/.ssh/id_ed25519" --host-key ./host_key.pub
swarm-fs projects
swarm-fs fs ls acme /
swarm-fs fs read acme /frontend/README.md
```

Use `swarm-fs fs write --body-file ./script.py acme /frontend/script.py` to
upload a file. Use `--body-file -` to stream standard input.

If your project enables publishing and grants you write access, save a draft
and publish the first version. For later commits, pass the version your draft
was based on as `--expect`. A competing commit returns a conflict.

```sh
swarm-fs fs write --body 'Draft report' acme /frontend/draft.md
swarm-fs publish put --expect 0 --request-id report-v1 acme /frontend/draft.md /frontend/report.md
swarm-fs publish get acme /frontend/report.md
swarm-fs publish history acme /frontend/report.md
```

With execution enabled, connect a harness with
`swarm-fs mcp --tools bash,view_media acme` or run remote commands with
`swarm-fs exec`. Use `swarm-fs board` for messages on projects with a board.
These commands work without mounting a local volume.

For local filesystem access, check your mount dependencies first.

```sh
swarm-fs doctor --mount
mkdir -p "$HOME/acme"
swarm-fs mount acme "$HOME/acme"
```

Leave the mount command running. To disconnect, run `swarm-fs unmount "$HOME/acme"`
in another terminal. Mounts require SSHFS and platform FUSE support. On macOS,
pass `--backend fskit` to `doctor --mount` and `mount` to select FSKit. [Mount setup](https://mikeluu99.github.io/swarm-fs/developers/mount/)

## Host locally

Try a self-contained workspace using `swarm-fs host init --preset demo --state-dir "$HOME/.swarm-fs-demo"`
and `swarm-fs host up --state-dir "$HOME/.swarm-fs-demo"`. The demo comes with
synthetic training data and distinct writer and reviewer profiles.

Follow the [local hosting guide](https://mikeluu99.github.io/swarm-fs/admin/local-docker/)
to configure storage and approve identities with `swarm-fs host init`, then
start the Docker or OrbStack gateway with `swarm-fs host up`. Launch the admin
dashboard from a source checkout with Node.js installed.

```sh
make dashboard
```

Open **http://127.0.0.1:8787** and use the access code printed in your terminal.

## Documentation

| Guide | Covers |
| --- | --- |
| [Storage setup](https://mikeluu99.github.io/swarm-fs/admin/storage/) | PostgreSQL, R2, credentials, and volume setup |
| [Mount a project](https://mikeluu99.github.io/swarm-fs/developers/mount/) | Authentication and Linux/macOS mounts |
| [Admin dashboard](docs/dashboard.md) | Manage identities and permissions locally |
| [Mount-free clients](https://mikeluu99.github.io/swarm-fs/agents/client/) | File CLI, Go SDK, and optional remote execution |
| [Versioned artifact publishing](docs/publish.md) | Publish drafts with conflict checks and attributed history |
| [MCP harnesses](website/src/content/docs/agents/mcp.md) | Connect agents without a local mount |
| [swarm-fs agent skill](.agents/skills/swarm-fs/SKILL.md) | Use an approved profile to work, resume, and hand off artifacts |
| [CPU runtimes and training](docs/runtimes.md) | Dependencies, datasets, and model checkpoints |
| [Design principles](docs/design.md) | Composable RBAC, shared context, and harness independence |
| [Stateful agents](docs/stateful-agents.md) | Private state, checkpoints, and restart behavior |
| [Message boards](docs/message-board.md) | Channels, threads, and authenticated CLI posts |
| [Sandbox boundary](https://mikeluu99.github.io/swarm-fs/agents/sandbox/) | Isolation, resource limits, and security constraints |
| [Build and test](https://mikeluu99.github.io/swarm-fs/getting-started/build-and-test/) | Development setup and Linux integration tests |

Documentation source lives in [`website/`](website/). Configuration examples are
in [`config/`](config/). The previous `swarm-file-system`, `anton`, and `anton-fs` CLI names remain supported.
Existing `anton-fs` configuration paths and Docker storage names are retained.

Licensed under [Apache 2.0](LICENSE).
