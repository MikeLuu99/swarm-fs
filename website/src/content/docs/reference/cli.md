---
title: CLI reference
description: Host locally, manage access in the dashboard, authenticate, mount, and run sandboxed tasks.
---

The primary command is **`swarm-file-system`**. `make build` also provides `bin/anton` and `bin/anton-fs` as compatible aliases. Existing profiles, configuration directories, Docker project names, and worker executable paths retain their legacy names. The project rename does not migrate storage.

```text
swarm-file-system host init|up|down|status|logs
swarm-file-system doctor [--mount [--backend fskit]]
swarm-file-system dashboard [--state-dir DIR] [--listen 127.0.0.1:8787]
swarm-file-system serve --config gateway.json
swarm-file-system login --local --user NAME --identity KEY
swarm-file-system login --server HOST:PORT --user NAME --identity KEY --host-key HOST_KEY.pub
swarm-file-system projects [--profile FILE]
swarm-file-system mount [--profile FILE] [--backend fskit] PROJECT LOCAL_DIRECTORY
swarm-file-system unmount LOCAL_DIRECTORY
swarm-file-system -config policy.json -agent NAME [-timeout 5m] -- COMMAND [ARGS...]
```

The CLI supports single- and double-dash flags. Put flags before positional arguments.

## Local hosting

```sh
swarm-file-system host init --env .env --gateway /absolute/path/gateway.json --host-key /absolute/path/host_key
swarm-file-system host up
swarm-file-system host status
swarm-file-system host logs --follow
swarm-file-system host down
```

All host commands accept `--state-dir DIR`. `init` requires a gateway policy, an existing PostgreSQL/R2 configuration, and already provisioned project directories. It creates private configuration and never formats or migrates storage. Omit `--host-key` only when you create a new gateway identity.

| Flag | Command | Meaning |
| --- | --- | --- |
| `--env FILE` | init | Trusted storage shell configuration. It defaults to `.env`. |
| `--gateway FILE` | init | Gateway policy with approved keys, memberships, and roles. |
| `--host-key KEY` | init | Existing unencrypted gateway host private key. |
| `--source CHECKOUT` | init | Checkout to build. It defaults to the current directory. |
| `--image IMAGE` | init | Compatible hosted image instead of a source build. |
| `--port PORT` | init | Localhost SSH/SFTP port. It defaults to 2223. |
| `--build=false` | up | Reuse the worker image instead of building. |
| `--follow` | logs | Stream worker lifecycle logs. |

`up` also upgrades older generated Compose configurations for persistent policy reloads. It can recreate the worker and disconnect existing mounts. `down` retains keys and PostgreSQL/R2 data. See [local hosting](/swarm-file-system/admin/local-docker/).

## Local dashboard

```sh
make dashboard
# After building, start without rebuilding:
bin/swarm-file-system dashboard
```

Open `http://127.0.0.1:8787` and enter the access code from the terminal. `--state-dir DIR` selects the local deployment. `--listen IP:PORT` selects a loopback address. `--assets PATH` selects built Astro assets (default `dashboard/dist`). `--config FILE` saves to an explicit standalone gateway policy without Docker delivery.

The dashboard manages SSH public keys, identities, memberships, roles, and directory grants. Drafts require review before you apply them. The dashboard reports saved policy and confirmed gateway delivery separately. Storage settings, runtime paths, execution identities, and resource limits remain controller configuration. See [dashboard authentication and authorization](/swarm-file-system/admin/dashboard/).

## Dependency checks

```sh
swarm-file-system doctor
swarm-file-system doctor --mount
swarm-file-system doctor --mount --backend fskit
```

The default checks Docker and Compose. `--mount` checks client tools instead. FSKit requires macOS and SSHFS 3.7.7+. Checks do not install packages, approve extensions, connect to cloud storage, or mount filesystems. Actual worker startup and mounts verify kernel and platform capabilities.

## Sign in and discover projects

```sh
swarm-file-system login --local --user alice --identity ~/.ssh/id_ed25519
swarm-file-system login --server fs.company.com:2222 --user alice --identity ~/.ssh/id_ed25519 --host-key ./host_key.pub
swarm-file-system projects
```

`--local` uses the local deployment's port and pinned public host key. Do not combine it with `--server` or `--host-key`. `--state-dir DIR` selects another local deployment. `--identity` defaults to `~/.ssh/id_ed25519`. Encrypted keys need `ssh-agent`. `login`, `projects`, and `mount` accept `--profile FILE`.

The dashboard admin code is not a filesystem credential. SSH keys still identify users, and project memberships determine their filesystem roles.

## Mount and unmount

```sh
# Linux:
swarm-file-system mount YOUR_PROJECT ~/swarm-workspace
# macOS with FSKit:
swarm-file-system mount --backend fskit YOUR_PROJECT ~/swarm-workspace
swarm-file-system unmount ~/swarm-workspace
```

Use your OS's mount command. The mountpoint must be an empty real directory. The CLI can create it. Keep the mount process running. Close open files and leave the directory before you unmount it. See [Linux](/swarm-file-system/developers/linux/) and [macOS](/swarm-file-system/developers/macos/) setup.

## Gateway and sandboxed tasks

```sh
swarm-file-system serve --config /etc/anton-fs/gateway.json
swarm-file-system -config policy.json -agent frontend-agent -timeout 5m -- COMMAND [ARGS...]
```

These require a prepared Linux worker. `serve` accepts project discovery and SFTP, not remote shells, arbitrary commands, forwarding, or PTYs. For the trusted task launcher, `-agent` is controller input, not authentication. The command executable must be an absolute path inside the prepared runtime.

`sftp-worker` is an internal sandbox command. The compatible worker executable path remains `/usr/local/bin/anton-fs`.

## Collaboration

```sh
swarm-file-system board channels PROJECT
swarm-file-system board create-channel --channel builds PROJECT
swarm-file-system board post --request-id task-1-plan --body 'Plan ready' PROJECT
swarm-file-system board read --after 0 --limit 50 PROJECT
swarm-file-system board post --reply-to 1 --request-id task-1-result --body 'DONE' PROJECT
```

Every board command accepts `--profile FILE`. Flags go before PROJECT. Authors come from SSH authentication. See [message boards](/swarm-file-system/agents/board/) and [persistent state](/swarm-file-system/agents/stateful/) for deployment and bounded collaboration behavior.
