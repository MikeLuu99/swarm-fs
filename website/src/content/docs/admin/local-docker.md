---
title: Host locally with Docker / OrbStack
description: Use the swarm-fs CLI to manage the local gateway backed by PostgreSQL and R2.
---

Run the trusted Linux gateway in OrbStack on the Mac. The gateway mounts the existing JuiceFS volume with PostgreSQL and R2. It then serves role-scoped SSH/SFTP at **127.0.0.1:2223**. This is the cloud-backed filesystem, not a SQLite demo.

OrbStack must be running. macFUSE is not required to host the worker or use SFTP. To mount a folder into macOS, you still need macFUSE and SSHFS.

## CLI quick start

### Try a training workspace

The demo uses a dedicated Docker volume with SQLite metadata and local file
objects. It creates a `lab` project with synthetic data and generates separate
writer and reviewer SSH profiles. The gateway binds to loopback on port 2224 by
default. Docker or OrbStack and a source checkout are sufficient to build it.

```sh
demo="$HOME/.swarm-fs-demo"
swarm-fs host init --preset demo --state-dir "$demo"
swarm-fs host up --state-dir "$demo"
swarm-fs fs ls --profile "$demo/writer.json" lab /
swarm-fs exec --profile "$demo/writer.json" lab -- /usr/local/bin/python \
  /project/code/train.py --data /project/datasets/train.csv \
  --output /project/experiments/demo --epochs 20
swarm-fs exec --profile "$demo/writer.json" lab -- /usr/local/bin/python \
  /project/code/train.py --data /project/datasets/train.csv \
  --output /project/experiments/demo --resume --epochs 20
swarm-fs fs read --profile "$demo/reviewer.json" lab /experiments/demo/metrics.json
swarm-fs host down --state-dir "$demo"
```

Run the commands from the checkout, or pass `--source /path/to/checkout` to
`host init`. With a numbered release, download the matching Linux worker archive
for your Docker host architecture, verify it using the release's `SHA256SUMS`,
and load it with `docker load -i ARCHIVE.tar.gz`. The demo picks the image
`swarm-fs-worker:<release-tag>`. Use `--image` to select your own compatible
hosted image with NumPy.
Demo profiles and checkpoints survive `host down`. Use a new state directory
and an unused `--port` for another demo. Keep the generated key files private.
For a demo on a remote Linux host, tunnel its loopback port over SSH.

#### Verify onboarding from a separate client

Use a disposable artifact written by the writer. On the client, provide the
approved reviewer identity, the gateway's public host key, and the SHA-256
reported by the writer. For a loopback-only demo on another machine, use an
approved SSH tunnel and pass its local endpoint as `GATEWAY`.

```sh
sh scripts/test-host-reviewer.sh v0.1.0 "$GATEWAY" reviewer lab \
  "$REVIEWER_KEY" "$GATEWAY_HOST_KEY" /experiments/demo/metrics.json "$ARTIFACT_SHA256"
```

The script installs the pinned release in a temporary directory, signs in
with the supplied host key, verifies artifact bytes, and checks that a write
to the same directory is denied.

### Create a team project on existing storage

The team preset creates a new project on an initialized PostgreSQL/R2 volume
using approved OpenSSH public keys. The first start verifies the configured R2
bucket and creates a dedicated project namespace under `/swarm-projects`.
Each deployment keeps that namespace across restarts.

```sh
team="$HOME/.swarm-fs-team"
swarm-fs host init --preset team --state-dir "$team" --env .env \
  --project lab --writer alice=./alice.pub --reviewer bob=./bob.pub --dry-run
swarm-fs host init --preset team --state-dir "$team" --env .env \
  --project lab --writer alice=./alice.pub --reviewer bob=./bob.pub
swarm-fs host up --state-dir "$team"
```

Run from a checkout that includes the team preset so the CLI can build its
matching worker. Repeat `--writer` and `--reviewer` for additional members.
Writers can manage `/code`, `/datasets`, and `/experiments`. Reviewers can
read `/experiments`. Both roles get private `/state` directories. Add
`--execute` to enable sandboxed commands for writers or `--no-board` for a
deployment without messaging. Use the [dashboard](/swarm-fs/admin/dashboard/)
with the same state directory to manage memberships after startup.

For a team on another machine, run the gateway on your Linux host and forward
port 2225 over SSH. Give each member the gateway's `host_key.pub` through a
trusted channel. They sign in with their existing private key and a separate
local profile.

```sh
ssh -N -L 2225:127.0.0.1:2225 operator@research-host
# In another terminal on the client
swarm-fs login --profile "$HOME/lab.json" --server 127.0.0.1:2225 \
  --user alice --identity "$HOME/.ssh/id_ed25519" --host-key ./host_key.pub
swarm-fs fs ls --profile "$HOME/lab.json" lab /
```

For a first experiment, a writer can upload a local script to `/code` and data
to `/datasets` using `swarm-fs fs write --body-file`. With execution enabled,
run the script via `swarm-fs exec` using its `/project/code` path. Write outputs
and checkpoints under `/project/experiments` so reviewers can read them via
`/experiments`. See the [training guide](/swarm-fs/agents/runtimes/) for
dependency locks and checkpoint resume.

For an existing project layout, use the explicit gateway policy workflow below.

### Supply your own project policy

The local host is the gateway process, not local-only storage. It uses the existing PostgreSQL/R2 volume. These commands do not install Archil. They do not use Archil tokens. They do not require a Fly account. The swarm-fs CLI currently authenticates users with administrator-approved SSH keys.

Build `bin/swarm-fs` and the compatible `bin/swarm-file-system`, `bin/anton`, and `bin/anton-fs` aliases from the checkout:

```sh
make build
export PATH="$PWD/bin:$PATH"
swarm-fs doctor
```

`doctor` checks the Linux Docker daemon and Compose. It does not connect to storage. Startup also verifies actual FUSE mounts, gVisor, cgroup v2 resource limits, `clone3`, and cleanup. A successful dependency check alone does not prove those kernel capabilities.

Initialize a **new** private deployment directory with the existing storage configuration and gateway policy:

```sh
swarm-fs host init --dry-run --env .env --gateway /absolute/path/gateway.json \
  --host-key /absolute/path/host_key
swarm-fs host init --env .env --gateway /absolute/path/gateway.json \
  --host-key /absolute/path/host_key
swarm-fs host up
swarm-fs host status
```

The gateway JSON must contain real approved user public keys, memberships, and directory grants. Project roots, run storage, and granted source directories must already exist on the initialized volume. For a fresh installation, see [storage setup](/swarm-fs/admin/storage/) and [gateway setup](/swarm-fs/admin/gateway/). `host init` does not create a project or grant a role. It does not connect to cloud services, initialize a volume, or migrate metadata.

For hosted setup, `Users` and `Projects` can stand on their own. Each project
still supplies its data and runs roots, task identity, resource limits, and
roles. The CLI supplies `Listen`, `HostKeyFile`, `WorkerExecutable`, `Runner`, and
each project's `RuntimeRoot`. Omitted session limits default to 3,600 seconds
and 64 connections. Project paths and any `Publish.Directory` under the configured
`JUICEFS_MOUNTPOINT` are translated to the worker's `/srv/juicefs` mount.

`--dry-run` checks the resulting policy, including conflicting grants in an
identity's combined roles, without writing deployment files or starting Docker.
Directory existence and symlinks in the mounted volume are checked on the worker.

Pass `--no-board` to omit messaging and its Docker volume on a new deployment.
Filesystem access, publishing, and the read cache still work.

`--host-key` preserves the gateway's existing identity. Omit it only when you create a new gateway. The CLI then generates an Ed25519 host key. Users of a replacement gateway must trust its new public key explicitly.

The default state directory is:

| Platform | Directory |
| --- | --- |
| macOS | `~/Library/Application Support/anton-fs/local` |
| Linux | `${XDG_CONFIG_HOME:-~/.config}/anton-fs/local` |

The system retains these existing `anton-fs` paths and the Docker project name for compatibility. The project rename does not move secrets, profiles, mounts, or filesystem data.

The directory has mode `700`. Generated files have mode `600`. The directory contains `storage.secret`, `gateway.secret`, `host_key.secret`, `host_key.pub`, `host.json`, and `compose.json`. Keep private files outside granted paths. Back up the host identity.

Initialization refuses to overwrite an existing directory. All host commands and `login --local` accept `--state-dir DIR`. When you select a non-default deployment, use the same path consistently.
Lifecycle commands check which state directory started the Docker worker.
To switch deployments, run `swarm-fs host down` with the current worker's
state directory before starting the next one.

The storage `.env` is trusted shell configuration, as with `storage.sh`. Initialization normalizes the in-container paths. It preserves users, role grants, and project subdirectories. It captures shell errors without displaying credentials. Docker receives secret file paths, not credentials in arguments or Compose environment interpolation.

By default, `init` records the current checkout as the worker build context. To run initialization elsewhere, supply `--source /absolute/path/to/swarm-fs`. Alternatively, `--image YOUR_HOSTED_WORKER_IMAGE` uses an existing compatible image. This option removes the need for the source checkout or Go during startup. No official prebuilt image or install script is available yet.

The CLI manages Compose directly. After building, it does not need Python or Make.

## Connect and verify

Authenticate with a user key that the gateway policy already approves:

```sh
swarm-fs login --local --user alice --identity ~/.ssh/id_ed25519
swarm-fs projects
```

`--local` reads the localhost port and public host key from the private state directory. It still verifies the pinned key. It authenticates before it saves a client profile. You cannot combine it with `--server` or `--host-key`. Remote login remains available through those explicit options. `--profile FILE` selects a separate client profile when needed.

For a local POSIX mount, check the client tools. Follow the platform guide:

```sh
# Linux (OpenSSH, SSHFS, and FUSE 3):
swarm-fs doctor --mount
swarm-fs mount YOUR_PROJECT ~/anton-workspace

# macOS with macFUSE 5+, SSHFS 3.7.7+, and the enabled FSKit extension:
swarm-fs doctor --mount --backend fskit
swarm-fs mount --backend fskit YOUR_PROJECT ~/anton-workspace
```

Use the command pair for the operating system. On macOS, make sure the current Homebrew SSHFS precedes an older `/usr/local/bin/sshfs` on `PATH`. See the [macOS guide](/swarm-fs/developers/macos/).

Client checks do not install packages. They do not approve extensions. They do not mount anything. A real mount verifies FUSE setup.

Keep the mount command running. In a second terminal, run `ls ~/anton-workspace`. Read a known file inside an allowed directory. If the role allows writes, create a new file there. Verify its contents.

The mounted root is read-only. Ungranted directories are absent. A healthy container checks only the SSH listener. `login`/`projects` verify authentication. Actual file operations verify the filesystem and role permissions.

```sh
swarm-fs unmount ~/anton-workspace
swarm-fs host logs
swarm-fs host logs --follow
swarm-fs host down
```

Unmount clients before stopping the host. `down` stops the Compose deployment and disconnects remaining sessions. It retains private configuration and all PostgreSQL/R2 data. `host up` builds the recorded source and waits for readiness. `--build=false` reuses the existing image. The Mac and OrbStack must stay running.

`host init --port 2223` selects the localhost port. Port 2223 is the default. It does not enable LAN access. The controller container is privileged inside the Docker Linux host so it can use FUSE and cgroups. Individual file sessions still use the existing restricted sandbox. Use a trusted development Docker host.

## Existing bin/local deployment

The earlier `make local-*` commands continue to work. To prepare the same storage, grants, and host identity for CLI management, run from the checkout:

```sh
swarm-fs host init --env bin/local/storage.secret \
  --gateway bin/local/gateway.secret --host-key bin/local/host_key.secret
```

Both methods address the same Compose project, `anton-fs-local`. Only one worker is supported per Docker host. The cgroup parent is fixed.

After initializing the CLI deployment, unmount active clients and stop the
Make-managed worker with `make local-down`. Then start the CLI-managed worker
with `swarm-fs host up`. Use the CLI state directory for future policy changes
and lifecycle commands.

## Troubleshooting

- Docker unavailable: start OrbStack or the Linux Docker daemon, then run
  `swarm-fs doctor` again.
- State directory already exists: use the existing deployment. You can also choose a new
  `--state-dir`. The CLI does not replace its keys or settings automatically.
- Initialization rejects paths. Project `Root` and `RunsRoot` must be clean
  subdirectories of the configured JuiceFS mountpoint. They cannot use the mountpoint root.
- Startup fails: run `swarm-fs host logs`. Isolation failures reject execution.
  The worker does not fall back to host execution or local demo storage.
- A cloud mount fails: logs identify the private container log location.
  Connection errors there may contain credentials. Do not share that log.
- Port 2223 is occupied: inspect `host status` and older local deployments.
  A different port does not permit a second worker with the same cgroup parent.
- `mkdir` at the mount root is denied: write inside a granted directory where
  the configured role permits writes.

## Earlier Make/Compose setup

### One-time configuration

Keep a configured `.env`, a gateway JSON with actual user public keys, and a stable SSH host private key on the local machine. Project `Root`, `RunsRoot`, and granted source directories must already exist on the initialized JuiceFS volume. If you configure a new volume, see [storage setup](/swarm-fs/admin/storage/) and the [gateway configuration](/swarm-fs/developers/mount/). Normal startup never formats or migrates storage.

Prepare private worker files:

```sh
python3 scripts/prepare-fly.py \
  --env .env \
  --gateway /absolute/path/to/gateway.json \
  --host-key /absolute/path/to/ssh_host_key \
  --output bin/local
```

The packager is shared with the Fly deployment. Local hosting requires no Fly account or CLI. The packager preserves users, grants, and project subdirectories. It normalizes worker paths. It writes private files under Git-ignored `bin/local/`.

`dashboard.secret` is unused locally. Back up the source host key and storage configuration. The packager refuses to overwrite an existing output.

### Start and stop

Run from the repository root:

```sh
make local-up
make local-status
make local-logs
make local-down
```

`local-up` builds the hosted worker and waits for its SSH listener. Startup first tests local FUSE, gVisor, and cgroup v2. It then mounts the cloud volume with `--no-internal`. Missing isolation or a failed cloud mount rejects startup.

The container restarts unless you stop it explicitly, provided OrbStack is running. The health check confirms the listener. Use a real SFTP operation to check storage access and permissions.

The Compose worker has privileged access inside the OrbStack Linux VM. It uses that access to mount FUSE and manage task cgroups. Run this development setup on a trusted machine. Individual sessions receive scoped mounts, no network, and CPU/memory/PID limits. The worker supports one instance per Docker host because its cgroup parent is fixed. Before you start the worker, stop any earlier gateway on localhost port 2223.

Credentials are mounted as secret files. They stay outside sandbox views. The cache is disposable. Persistent files and session directories live on JuiceFS. Stopping or recreating the container leaves PostgreSQL/R2 data intact. Cloud mount errors stay in the private container file `/run/anton-fs/juicefs.log`.

### Connect

Give each user the assigned username and project, plus `bin/local/host_key.pub`. Each user signs in with the private login key that matches the approved public key:

```sh
make build
bin/swarm-fs login \
  -server 127.0.0.1:2223 \
  -user alice \
  -identity ~/.ssh/id_ed25519 \
  -host-key bin/local/host_key.pub
bin/swarm-fs projects
# Linux:
bin/swarm-fs mount YOUR_PROJECT ~/anton-workspace
# macOS with FSKit (use this instead):
bin/swarm-fs mount -backend fskit YOUR_PROJECT ~/anton-workspace
```

On macOS 15.4+ with macFUSE 5+ and SSHFS 3.7.7+, add `-backend fskit` before `YOUR_PROJECT`. This requests the user-space backend. Enable macFUSE in **General → Login Items & Extensions → File System Extensions**. This avoids the kernel backend's Recovery Mode setup. See [FSKit setup and compatibility status](/swarm-fs/developers/macos/).

The mounted root lists granted directories. It is read-only. Work inside a writable grant such as `~/anton-workspace/frontend`. The role must permit the write.

Create an empty local mountpoint first. Leave the mount command running. For dependencies, login, unmounting, and troubleshooting, see the [Linux client guide](/swarm-fs/developers/linux/) or [macOS client guide](/swarm-fs/developers/macos/). The alternative SFTP client works without FUSE.

Port 2223 is bound only to localhost. Other laptops cannot connect directly. To share the host over a LAN or VPN, make an explicit networking configuration change. The Mac and OrbStack must stay running for clients to remain connected.

## Worker read cache

New CLI-managed deployments retain the worker read cache on a dedicated Docker
volume. Older deployments opt in explicitly:

```sh
swarm-fs host up --cache
```

This restarts the worker and can disconnect mounts. It does not format or migrate
the filesystem. Cache data is separate from the message board database and is
retained by `host down`. Custom cache mounts/paths are not replaced automatically.

New defaults are 1024 MiB disk cache, 20% minimum free disk space, a 64 MiB JuiceFS
buffer, 8 MiB maximum readahead, and one block prefetch. Set the five
`JUICEFS_CACHE_*`, `JUICEFS_BUFFER_SIZE_MB`, `JUICEFS_MAX_READAHEAD_MB`, and
`JUICEFS_PREFETCH` options shown in `.env.example` before `host init`, or edit the
cache keys in the existing private `storage.secret` and restart. The original
`.env` is not recopied by `host up`. Updated images apply the defaults when keys
are absent, even if the older deployment retains a container-local cache.

Asynchronous writeback stays disabled. Size controls are soft cache targets,
not total process-memory or filesystem quotas. The worker cache reduces repeated
object-store reads; client operations still cross SSH.

See [cache settings and validation](/swarm-fs/reference/caching/).

## Upgrading an existing Bubblewrap worker

New `host init` deployments select gVisor. Existing private deployment configs and the running worker are not rewritten automatically. Before upgrading, review the project's limits (examples use 512 MiB, 256 PIDs, one CPU) and set `Runner.Type` to `gvisor`, `Runner.Executable` to `/usr/local/bin/runsc`, retaining the delegated `CgroupParent`. Rebuild the hosted image and restart during a maintenance window: changing the runner revokes active sessions. The image includes the pinned runsc release and its required sidecars. No storage format, metadata migration, or ownership change is required.

The gVisor shared-mount backend supports ordinary POSIX rename, including SSHFS, but rejects atomic no-replace rename (SFTP v3 `Rename`). Review application compatibility before changing the live worker.

A failed `host up --cache` validates cache paths, budgets, and volume conflicts before saving the persistent-cache opt-in. Fix the reported configuration before retrying. A previously cache-disabled deployment keeps that setting after a failed opt-in, so an ordinary `host up` remains available. The command does not move existing cache or cloud data.

## Agent and administrator mount views

A mount exposes one authorized project through its SSH identity's role grants. A frontend identity therefore sees only its granted folders. Dashboard administrator sign-in and filesystem SSH identity are separate: opening the dashboard does not expand an existing mount's permissions.

For an operator who needs to browse all project trees, explicitly provision a separate administrator SSH identity and an administrator-view project with approved subdirectory grants. This can include swarm workspaces and checkpoints. Grant individual data directories, never the JuiceFS volume root or internal controls, and keep credentials and object caches outside the view. A read-only administrator view permits inspection without expanding research-agent grants.

Two mounted views can both be named `anton`; they point to the same backing filesystem and do not duplicate its data. A terminal or OpenCode session whose working directory is inside a mount can prevent a clean unmount. Leave that directory and close the session before unmounting. An independent administrator mount can remain available while the original view is busy.
