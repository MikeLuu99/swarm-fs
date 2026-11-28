---
title: CLI reference
description: Commands and flags for the swarm-file-system executable.
---

Use `bin/anton-fs` from a source checkout, or `swarm-file-system` when the built binary is on your `PATH`.

```text
swarm-file-system — RBAC filesystem built on JuiceFS

Commands:
  serve    -config gateway.json
  login    -server HOST:PORT -user NAME -identity KEY -host-key HOST_KEY.pub
  projects [-profile FILE]
  mount    [-profile FILE] [-backend fskit] PROJECT LOCAL_DIRECTORY
  unmount  LOCAL_DIRECTORY

Local task launcher:
  swarm-file-system -config policy.json -agent NAME [-timeout 5m] -- COMMAND [ARGS...]
```

## `serve`

Start the SSH/SFTP gateway from an administrator-owned configuration. No positional arguments.

```sh
swarm-file-system serve -config /etc/swarm-file-system/gateway.json
```

The gateway speaks SSH, not HTTP. It accepts project discovery and SFTP only. See [Configure the gateway](/swarm-file-system/admin/gateway/).

## `login`

Verify the pinned host key and save a private client profile (mode 0600).

| Flag | Meaning |
| --- | --- |
| `-server HOST:PORT` | Gateway address. |
| `-user NAME` | Administrator-assigned username. |
| `-identity KEY` | Approved private key file. Encrypted keys need `ssh-agent`. Defaults to `~/.ssh/id_ed25519`. |
| `-host-key HOST_KEY.pub` | Gateway host public key supplied by the admin. |
| `-profile FILE` | Alternate profile path. |

```sh
swarm-file-system login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
```

## `projects`

List the projects available to the signed-in user.

```sh
swarm-file-system projects [-profile FILE]
```

## `mount`

Mount a granted project view as a local directory using SSHFS.

| Flag | Meaning |
| --- | --- |
| `-profile FILE` | Alternate profile path. |
| `-backend fskit` | Request the FSKit backend on macOS. Empty uses the platform default. |

```sh
swarm-file-system mount [-profile FILE] [-backend fskit] PROJECT LOCAL_DIRECTORY
```

The local directory must be an empty real directory. Leave the command running to keep the mount active. See the [Linux](/swarm-file-system/developers/linux/) and [macOS](/swarm-file-system/developers/macos/) guides.

## `unmount`

Unmount a directory previously mounted by `mount`.

```sh
swarm-file-system unmount LOCAL_DIRECTORY
```

Leave the directory and close open files first. Never delete the mountpoint to unmount it.

## Local task launcher

When the first argument starts with `-`, the binary runs a sandboxed task instead of a client command.

| Flag | Meaning |
| --- | --- |
| `-config policy.json` | Trusted controller policy configuration. Required. |
| `-agent NAME` | Controller-selected agent identity. Required; not authentication. |
| `-timeout 5m` | Maximum task duration. Default five minutes; must be positive. |

```sh
swarm-file-system -config config/policy.example.json -agent frontend-agent -- COMMAND [ARGS...]
```

Everything after `--` is the task command. See [Run an agent](/swarm-file-system/agents/run/).

## Internal command

`sftp-worker` is the internal SFTP worker invoked by the gateway inside its sandbox runtime. It is not a user-facing command.
