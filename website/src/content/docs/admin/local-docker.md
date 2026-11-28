---
title: Host locally with Docker / OrbStack
description: Run the trusted Linux gateway in OrbStack with cloud-backed storage.
---

Run the trusted Linux gateway in OrbStack on your Mac. It mounts the existing JuiceFS volume using PostgreSQL and R2, then serves role-scoped SSH/SFTP at **127.0.0.1:2223**. This is the cloud-backed filesystem, not a SQLite demo.

OrbStack must be running. macFUSE is not required to host the worker or use SFTP; mounting a folder into macOS still requires macFUSE and SSHFS.

## One-time configuration

Keep a configured `.env`, gateway JSON with actual user public keys, and a stable SSH host private key locally. Project `Root`, `RunsRoot`, and granted source directories must already exist on the initialized JuiceFS volume. Use the [storage setup](/swarm-file-system/admin/storage/) and [gateway configuration](/swarm-file-system/admin/gateway/) if setting up a new volume. Normal startup never formats or migrates storage.

Prepare private worker files:

```sh
python3 scripts/prepare-fly.py \
  --env .env \
  --gateway /absolute/path/to/gateway.json \
  --host-key /absolute/path/to/ssh_host_key \
  --output bin/local
```

The packager is shared with the Fly deployment, but local hosting requires no Fly account or CLI. It preserves users, grants, and project subdirectories, normalizes worker paths, and writes private files under Git-ignored `bin/local/`. `dashboard.secret` is unused locally. Keep the source host key and storage configuration backed up. The packager refuses to overwrite an existing output.

## Start and stop

Run from the repository root:

```sh
make local-up
make local-status
make local-logs
make local-down
```

`local-up` builds the hosted worker and waits for its SSH listener. Startup first tests local FUSE, Bubblewrap, and cgroup v2, then mounts the cloud volume with `--no-internal`. Missing isolation or a failed cloud mount rejects startup. The container restarts unless explicitly stopped, provided OrbStack is running. The health check confirms the listener; use a real SFTP operation to check storage access and permissions.

The Compose worker has privileged access inside the OrbStack Linux VM to mount FUSE and manage task cgroups. Run this development setup on a trusted machine. Individual sessions receive scoped mounts, no network, and CPU/memory/PID limits. The worker supports one instance per Docker host with its fixed cgroup parent. Stop any earlier gateway occupying localhost port 2223.

Credentials are mounted as secret files and kept outside sandbox views. The cache is disposable; persistent files and session directories live on JuiceFS. Stopping or recreating the container leaves PostgreSQL/R2 data intact. Cloud mount errors stay in the private container file `/run/swarm-file-system/juicefs.log`.

## Connect

Give each user their assigned username/project and `bin/local/host_key.pub`. They use the private login key matching their approved public key:

```sh
make build
bin/anton-fs login \
  -server 127.0.0.1:2223 \
  -user alice \
  -identity ~/.ssh/id_ed25519 \
  -host-key bin/local/host_key.pub
bin/anton-fs projects
# Linux:
bin/anton-fs mount YOUR_PROJECT ~/anton-workspace
# macOS with FSKit (use this instead):
bin/anton-fs mount -backend fskit YOUR_PROJECT ~/anton-workspace
```

On macOS 15.4+ with macFUSE 5+ and SSHFS 3.7.7+, add `-backend fskit` before `YOUR_PROJECT` to request the user-space backend. Enable macFUSE in **General → Login Items & Extensions → File System Extensions**. See the [macOS client](/swarm-file-system/developers/macos/) for details.

The mounted root lists granted directories and is read-only. Work inside a writable grant such as `~/anton-workspace/frontend`, where your role permits it.

Create an empty local mountpoint first and leave the mount command running. See the [Linux client](/swarm-file-system/developers/linux/) or [macOS client](/swarm-file-system/developers/macos/) for dependencies, login, unmounting, and troubleshooting. The alternative SFTP client works without FUSE.

:::note
Port 2223 is bound only to localhost. Other laptops cannot connect directly; sharing over a LAN/VPN requires an explicit networking configuration change. Your Mac and OrbStack must stay running for clients to remain connected.
:::
