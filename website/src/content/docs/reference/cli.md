---
title: CLI reference
description: Host locally, manage access in the dashboard, authenticate, mount, and run sandboxed tasks.
---

The primary command is **`swarm-fs`**. `make build` also provides `bin/swarm-file-system`, `bin/anton`, and `bin/anton-fs` as compatible aliases. Existing profiles, configuration directories, Docker project names, and worker executable paths retain their legacy names. The project rename does not migrate storage.

```text
swarm-fs host init|up|down|status|logs
swarm-fs doctor [--mount [--backend fskit]]
swarm-fs dashboard [--state-dir DIR] [--listen 127.0.0.1:8787]
swarm-fs serve --config gateway.json
swarm-fs login --local --user NAME --identity KEY
swarm-fs login --server HOST:PORT --user NAME --identity KEY --host-key HOST_KEY.pub
swarm-fs projects [--profile FILE]
swarm-fs mount [--profile FILE] [--backend fskit] PROJECT LOCAL_DIRECTORY
swarm-fs unmount LOCAL_DIRECTORY
swarm-fs fs ls|read|mkdir|rm [--profile FILE] PROJECT PATH
swarm-fs fs read-many [--profile FILE] [--max-bytes 65536] PROJECT PATH [PATH...]
swarm-fs fs write [--profile FILE] (--body TEXT | --body-file FILE) PROJECT PATH
swarm-fs fs rename [--profile FILE] [--replace] PROJECT SOURCE DESTINATION
swarm-fs publish put|get|history
swarm-fs trace start|record|interrupt|resume|seal|show|export|dataset [OPTIONS] PROJECT RUN
swarm-fs trace task [--json] PROJECT TASK
swarm-fs trace flush [--spool DIR] PROJECT [RUN]
swarm-fs exec [--profile FILE] [--timeout 30s] [--json] [--trace RUN [--trace-attempt ID]] PROJECT -- COMMAND [ARGS...]
swarm-fs experiment init|stage|save|restore [OPTIONS] PROJECT RUN_DIRECTORY
swarm-fs diff [--profile FILE] [--name-status | --json] PROJECT FROM_RUN TO_RUN [-- INPUT_PATH...]
swarm-fs mcp [--profile FILE] [--tools GROUPS] [--trace RUN [--trace-content [--trace-view REV]] [--trace-spool DIR]] PROJECT
swarm-fs -config policy.json -agent NAME [-timeout 5m] -- COMMAND [ARGS...]
```

The CLI supports single- and double-dash flags. Put flags before positional
arguments. `diff` also accepts flags after the run directories.

Use `experiment init` once to record the run, then use `experiment stage`
on each worker that needs its inputs. Use `experiment save` and
`experiment restore` for checkpoint handoffs when versioned publishing is
enabled. See [Run on another machine](/swarm-fs/agents/runtimes/#run-on-another-machine).

Use `swarm-fs mcp --tools bash,view_media PROJECT` for the two-tool harness
profile. See the [MCP adapter guide](/swarm-fs/agents/mcp/) for all tool groups.

See [Telemetry and Trace](/swarm-fs/agents/traces/) to configure the private journal,
inspect runs, and export a completed episode.

## Compare runs

```sh
swarm-fs diff lab /experiments/run-a /experiments/run-b --name-status
swarm-fs diff --json lab /experiments/run-a /experiments/run-b -- code/ data/train.csv
```

`diff` compares two `run.json` manifests in the same project. It reports
added (`A`), deleted (`D`), and modified (`M`) inputs and run settings.
The default shows before and after values. Use `--name-status` for a
compact list or `--json` for a sorted array. No differences produce an
empty list and a successful exit. Put input names or directory prefixes
after `--` to filter the comparison. These filters match legacy dataset
and lock entries by basename.

The login needs read access to both manifests and visibility of each
changed input source in the result. A missing or inaccessible source
causes the command to fail before printing any changes. The comparison
uses recorded digests and checks source metadata. The checkpoint entry
represents its configured location relative to the run directory.

## Local hosting

```sh
swarm-fs host init --env .env --gateway /absolute/path/gateway.json --host-key /absolute/path/host_key
swarm-fs host init --preset team --env .env --project lab --writer alice=./alice.pub --reviewer bob=./bob.pub --state-dir "$HOME/.swarm-fs-team"
swarm-fs host up
# Opt an existing deployment into persistent worker caching:
swarm-fs host up --cache
swarm-fs host status
swarm-fs host logs --follow
swarm-fs host down
```

All host commands accept `--state-dir DIR`. `init` requires a gateway policy, an existing PostgreSQL/R2 configuration, and already provisioned project directories. It creates private configuration and never formats or migrates storage. Omit `--host-key` only when you create a new gateway identity.

| Flag | Command | Meaning |
| --- | --- | --- |
| `--env FILE` | init | Trusted storage shell configuration. It defaults to `.env`. |
| `--gateway FILE` | init | Gateway policy with approved keys, memberships, and roles. |
| `--dry-run` | init | Validate the effective configuration before creating deployment files. |
| `--no-board` | init | Omit the optional board service and its Docker volume. |
| `--host-key KEY` | init | Existing unencrypted gateway host private key. |
| `--source CHECKOUT` | init | Checkout to build. It defaults to the current directory. |
| `--image IMAGE` | init | Compatible hosted image instead of a source build. |
| `--port PORT` | init | Localhost SSH/SFTP port. It defaults to 2223. |
| `--build=false` | up | Reuse the worker image instead of building. |
| `--follow` | logs | Stream worker lifecycle logs. |

`up` also upgrades older generated Compose configurations for persistent policy reloads. It can recreate the worker and disconnect existing mounts. `down` retains keys and PostgreSQL/R2 data. See [local hosting](/swarm-fs/admin/local-docker/).

## Local dashboard

```sh
make dashboard
# After building, start without rebuilding:
bin/swarm-fs dashboard
```

Open `http://127.0.0.1:8787` and enter the access code from the terminal. `--state-dir DIR` selects the local deployment. `--listen IP:PORT` selects a loopback address. `--assets PATH` selects built Astro assets (default `dashboard/dist`). `--config FILE` saves to an explicit standalone gateway policy without Docker delivery.

The dashboard manages SSH public keys, identities, memberships, roles, and directory grants. Drafts require review before you apply them. The dashboard reports saved policy and confirmed gateway delivery separately. Storage settings, runtime paths, execution identities, and resource limits remain controller configuration. See [dashboard authentication and authorization](/swarm-fs/admin/dashboard/).

## Dependency checks

```sh
swarm-fs doctor
swarm-fs doctor --mount
swarm-fs doctor --mount --backend fskit
```

The default checks Docker and Compose. `--mount` checks client tools instead. FSKit requires macOS and SSHFS 3.7.7+. Checks do not install packages, approve extensions, connect to cloud storage, or mount filesystems. Actual worker startup and mounts verify kernel and platform capabilities.

## Sign in and discover projects

```sh
swarm-fs login --local --user alice --identity ~/.ssh/id_ed25519
swarm-fs login --server fs.company.com:2222 --user alice --identity ~/.ssh/id_ed25519 --host-key ./host_key.pub
swarm-fs projects
```

`--local` uses the local deployment's port and pinned public host key. Do not combine it with `--server` or `--host-key`. `--state-dir DIR` selects another local deployment. `--identity` defaults to `~/.ssh/id_ed25519`. Encrypted keys need `ssh-agent`. `login`, `projects`, and `mount` accept `--profile FILE`.

The dashboard admin code is not a filesystem credential. SSH keys still identify users, and project memberships determine their filesystem roles.

## Mount and unmount

```sh
# Linux:
swarm-fs mount YOUR_PROJECT ~/swarm-workspace
# macOS with FSKit:
swarm-fs mount --backend fskit YOUR_PROJECT ~/swarm-workspace
swarm-fs unmount ~/swarm-workspace
```

Use your OS's mount command. The mountpoint must be an empty real directory. The CLI can create it. Keep the mount process running. Close open files and leave the directory before you unmount it. See [Linux](/swarm-fs/developers/linux/) and [macOS](/swarm-fs/developers/macos/) setup.

## Gateway and sandboxed tasks

```sh
swarm-fs serve --config /etc/anton-fs/gateway.json
swarm-fs -config policy.json -agent frontend-agent -timeout 5m -- COMMAND [ARGS...]
```

These require a prepared Linux worker. `serve` accepts project discovery, SFTP, board RPC, and explicitly enabled structured gVisor execution. SSH shells, unstructured command strings, forwarding, and PTYs are rejected. See [mount-free clients and execution](/swarm-fs/agents/client/). For the trusted task launcher, `-agent` is controller input, not authentication. The command executable must be an absolute path inside the prepared runtime.

`sftp-worker` is an internal sandbox command. The compatible worker executable path remains `/usr/local/bin/anton-fs`.

## Optional messaging

```sh
swarm-fs board channels PROJECT
swarm-fs board create-channel --channel builds PROJECT
swarm-fs board post --request-id task-1-plan --body 'Plan ready' PROJECT
swarm-fs board read --after 0 --limit 50 PROJECT
swarm-fs board wait --after CURSOR --wait 25 PROJECT
swarm-fs board post --reply-to 1 --request-id task-1-result --body 'DONE' PROJECT
```

Board client commands accept `--profile FILE`. `swarm-fs board serve --config FILE` starts the independent private service. Hosted deployment bundles it as a separate process by default. Flags go before PROJECT. Authors come from SSH authentication. See [message boards](/swarm-fs/agents/board/) and [persistent state](/swarm-fs/agents/stateful/) for deployment and bounded collaboration behavior.

`host init` enables persistent worker read caching for new deployments. Older deployments opt in with `host up --cache`. See [cache settings](/swarm-fs/reference/caching/).
