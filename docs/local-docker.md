# Host locally with Docker / OrbStack

Run the trusted Linux gateway in OrbStack on your Mac. It mounts the existing
JuiceFS volume with PostgreSQL and R2. It then serves role-scoped SSH/SFTP at
**127.0.0.1:2223**. This is the cloud-backed filesystem, not a SQLite demo.

OrbStack must be running. You do not need macFUSE to host the worker or use SFTP.
Mounting a folder into macOS still requires macFUSE and SSHFS.

## CLI quick start

The local host is the gateway process, not local-only storage: it uses the
existing PostgreSQL/R2 volume. These commands do not install Archil, use Archil
tokens, or require a Fly account. The swarm-fs CLI currently authenticates users
with administrator-approved SSH keys.

Build `bin/swarm-fs` and the compatible `bin/swarm-file-system`, `bin/anton`, and `bin/anton-fs`
aliases from the checkout:

```sh
make build
export PATH="$PWD/bin:$PATH"
swarm-fs doctor
```

`doctor` checks the Linux Docker daemon and Compose, without connecting to
storage. Startup also verifies actual FUSE mounts, gVisor, cgroup
v2 resource limits, `clone3`, and cleanup. A successful dependency check alone
does not prove those kernel capabilities.

Initialize a **new** private deployment directory with your existing storage
configuration and gateway policy:

```sh
swarm-fs host init --dry-run --env .env --gateway /absolute/path/gateway.json \
  --host-key /absolute/path/host_key
swarm-fs host init --env .env --gateway /absolute/path/gateway.json \
  --host-key /absolute/path/host_key
swarm-fs host up
swarm-fs host status
```

The gateway JSON must contain real approved user public keys, memberships, and
directory grants. Project roots, run storage, and granted source directories
must already exist on the initialized volume. See [storage setup](storage.md)
and [gateway setup](mount.md#administrator-prepare-the-gateway) for a fresh
installation. `host init` does not create a project, grant a role, connect to
cloud services, initialize a volume, or migrate metadata.

For hosted setup, `Users` and `Projects` can stand on their own. Projects
supply their data and runs roots, task identities, resource limits, and roles.
The CLI supplies the gateway listener, host key and executable paths, gVisor
runner, and runtime root. Omitted session limits default to 3,600 seconds and
64 connections. Project paths and any `Publish.Directory` under
`JUICEFS_MOUNTPOINT` are translated to `/srv/juicefs` inside the worker.

The dry run validates the resulting policy, including each identity's combined
role grants, before storing deployment files. Checking directory existence and
symlinks requires access to the mounted volume on the worker.

Pass `--no-board` to omit messaging and its Docker volume on a new deployment.

`--host-key` preserves the gateway's existing identity. Omit it only when you
create a new gateway. The CLI then generates an Ed25519 host key. Users of a
replacement gateway must explicitly trust its new public key.

The default state directory is:

| Platform | Directory |
| --- | --- |
| macOS | `~/Library/Application Support/anton-fs/local` |
| Linux | `${XDG_CONFIG_HOME:-~/.config}/anton-fs/local` |

We retain these existing `anton-fs` paths and the Docker project name for
compatibility. The project rename does not move secrets, profiles, mounts,
or filesystem data.

The directory has mode `700`. Generated files have mode `600`. It contains
`storage.secret`, `gateway.secret`, `host_key.secret`, `host_key.pub`,
`host.json`, and `compose.json`. Keep private files outside granted paths and
back up the host identity.

Initialization refuses to overwrite an existing directory. All host commands and `login --local` accept `--state-dir DIR`.
Use the same path consistently when you select a non-default deployment.
Lifecycle commands check which state directory started the Docker worker.
To switch deployments, run `swarm-fs host down` with the current worker's
state directory before starting the next one.

The storage `.env` is trusted shell configuration, just as with `storage.sh`.
Initialization normalizes the in-container paths and preserves users, role
grants, and project subdirectories. It captures shell errors without displaying
credentials. Docker receives secret file paths, not credentials in arguments
or Compose environment interpolation.

By default, `init` records the current checkout as the worker build context.
To run initialization elsewhere, supply `--source /absolute/path/to/swarm-fs`.
Alternatively, `--image YOUR_HOSTED_WORKER_IMAGE` uses an existing compatible
image without the source checkout or Go for subsequent startup. We have not
published an official prebuilt image or install script yet. The CLI manages
Compose directly and does not need Python or Make after the build.

## Connect and verify

Authenticate with a user key that the gateway policy already approves:

```sh
swarm-fs login --local --user alice --identity ~/.ssh/id_ed25519
swarm-fs projects
```

`--local` reads the localhost port and public host key from the private state
directory. It still verifies the pinned key and authenticates before it saves a
client profile. It cannot be combined with `--server` or `--host-key`. Remote
login remains available through those explicit options. `--profile FILE`
selects a separate client profile when needed.

For a local POSIX mount, check client tools and follow your platform guide:

```sh
# Linux (OpenSSH, SSHFS, and FUSE 3):
swarm-fs doctor --mount
swarm-fs mount YOUR_PROJECT ~/anton-workspace

# macOS with macFUSE 5+, SSHFS 3.7.7+, and the enabled FSKit extension:
swarm-fs doctor --mount --backend fskit
swarm-fs mount --backend fskit YOUR_PROJECT ~/anton-workspace
```

Use the command pair for your OS. On macOS, make sure the current Homebrew SSHFS
precedes an older `/usr/local/bin/sshfs` on `PATH`. See the
[macOS guide](mount.md#macos-client). Client checks do not install packages,
approve extensions, or mount anything. A real mount verifies FUSE setup.

Keep the mount command running. In a second terminal, run `ls ~/anton-workspace`
and read a known file inside an allowed directory. If your role allows writes,
create a new file there and verify its contents. The mounted root is read-only,
and ungranted directories are absent.

A healthy container checks only the SSH listener. `login`/`projects` verify authentication. Actual file operations
verify the filesystem and role permissions.

```sh
swarm-fs unmount ~/anton-workspace
swarm-fs host logs
swarm-fs host logs --follow
swarm-fs host down
```

Unmount clients before stopping the host. `down` stops the Compose deployment
and disconnects remaining sessions. It retains private configuration and all
PostgreSQL/R2 data. `host up` builds the recorded source and waits for readiness.
`--build=false` reuses the existing image. Your Mac and OrbStack must stay running.

`host init --port 2223` selects the localhost port (2223 is the default). It does
not enable LAN access. The controller container is privileged inside the Docker
Linux host so it can use FUSE and cgroups. Individual file sessions still use
the existing restricted sandbox. Use a trusted development Docker host.

## Existing bin/local deployment

The earlier `make local-*` commands continue to work. To prepare the same
storage, grants, and host identity for CLI management, run from the checkout:

```sh
swarm-fs host init --env bin/local/storage.secret \
  --gateway bin/local/gateway.secret --host-key bin/local/host_key.secret
```

Both methods use the same Compose project, `anton-fs-local`. After initializing
the CLI deployment, unmount active clients and stop the Make-managed worker with
`make local-down`. Then start the CLI-managed worker with `swarm-fs host up`.
Use the CLI state directory for future policy changes and lifecycle commands.

## Troubleshooting

- Docker unavailable: start OrbStack or the Linux Docker daemon, then run
  `swarm-fs doctor` again.
- State directory already exists: use the existing deployment or choose a new
  `--state-dir`. The CLI will not replace its keys or settings automatically.
- Initialization rejects paths: project `Root` and `RunsRoot` must be clean
  subdirectories of the configured JuiceFS mountpoint, never its root.
- Startup fails: run `swarm-fs host logs`. Isolation failures reject
  execution. The worker does not fall back to host execution or local demo storage.
- A cloud mount fails: logs identify the private container log location.
  Connection errors there may contain credentials. Do not share that log.
- Port 2223 is occupied: inspect `host status` and older local deployments.
  A different port does not permit a second worker with the same cgroup parent.
- `mkdir` at the mount root is denied: write inside a granted directory where
  the configured role permits writes.

## Earlier Make/Compose setup

### One-time configuration

Keep a configured `.env`, gateway JSON with actual user public keys, and a
stable SSH host private key locally. Project `Root`, `RunsRoot`, and granted
source directories must already exist on the initialized JuiceFS volume.
Use [storage setup](storage.md) and the [gateway configuration](mount.md) if you
set up a new volume. Normal startup never formats or migrates storage.

Prepare private worker files:

```sh
python3 scripts/prepare-fly.py \
  --env .env \
  --gateway /absolute/path/to/gateway.json \
  --host-key /absolute/path/to/ssh_host_key \
  --output bin/local
```

The packager is shared with the Fly deployment, but local hosting requires no
Fly account or CLI. It preserves users, grants, and project subdirectories,
normalizes worker paths, and writes private files under Git-ignored `bin/local/`.
Local hosting does not use `dashboard.secret`. Keep the source host key and
storage configuration backed up. The packager refuses to overwrite an existing
output.

### Start and stop

Run from the repository root:

```sh
make local-up
make local-status
make local-logs
make local-down
```

`local-up` builds the hosted worker and waits for its SSH listener. Startup
first tests local FUSE, gVisor, and cgroup v2, then mounts the cloud volume
with `--no-internal`. Missing isolation or a failed cloud mount rejects startup.
The container restarts unless you stop it explicitly, provided OrbStack is
running. The health check confirms the listener. Use a real SFTP operation to
check storage access and permissions.

The Compose worker has privileged access inside the OrbStack Linux VM to mount
FUSE and manage task cgroups. Run this development setup on a trusted machine.
Individual sessions receive scoped mounts, no network, and CPU/memory/PID limits.
The worker supports one instance per Docker host with its fixed cgroup parent.
Stop any earlier gateway that uses localhost port 2223 before you start it.

We mount credentials as secret files and keep them outside sandbox views. The
cache is disposable. Persistent files and session directories live on JuiceFS.
Stopping or recreating the container leaves PostgreSQL/R2 data intact. Cloud
mount errors stay in the private container file `/run/anton-fs/juicefs.log`.

### Connect

Give each user their assigned username/project and `bin/local/host_key.pub`.
They use the private login key matching their approved public key:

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

On macOS 15.4+ with macFUSE 5+ and SSHFS 3.7.7+, add `-backend fskit` before
`YOUR_PROJECT` to request the user-space backend. Enable macFUSE in **General → Login Items &
Extensions → File System Extensions**. This avoids the kernel backend's Recovery
Mode setup. See [FSKit setup and compatibility status](mount.md#developer-sign-in-and-mount).

The mounted root lists granted directories and is read-only. Work inside a
writable grant such as `~/anton-workspace/frontend`, where your role permits it.

Create an empty local mountpoint first and leave the mount command running.
See the [Linux client guide](mount.md#linux-client) or
[macOS client guide](mount.md#macos-client) for dependencies, login, unmounting,
and troubleshooting. The alternative SFTP client works without FUSE.

Port 2223 binds only to localhost. Other laptops cannot connect directly.
Sharing over a LAN/VPN requires an explicit networking configuration change.
Your Mac and OrbStack must stay running for clients to remain connected.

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

See [cache settings and validation](../website/src/content/docs/reference/caching.md).

## Upgrading an existing Bubblewrap worker

New `host init` deployments select gVisor. Existing private deployment configs and the running worker are not rewritten automatically. Before upgrading, review the project's limits (examples use 512 MiB, 256 PIDs, one CPU) and set `Runner.Type` to `gvisor`, `Runner.Executable` to `/usr/local/bin/runsc`, retaining the delegated `CgroupParent`. Rebuild the hosted image and restart during a maintenance window: changing the runner revokes active sessions. The image includes the pinned runsc release and its required sidecars. No storage format, metadata migration, or ownership change is required.

The gVisor shared-mount backend supports ordinary POSIX rename, including SSHFS, but rejects atomic no-replace rename (SFTP v3 `Rename`). Review application compatibility before changing the live worker.

A failed `host up --cache` validates cache paths, budgets, and volume conflicts before saving the persistent-cache opt-in. Fix the reported configuration before retrying. A previously cache-disabled deployment keeps that setting after a failed opt-in, so an ordinary `host up` remains available. The command does not move existing cache or cloud data.

## Agent and administrator mount views

A mount exposes one authorized project through its SSH identity's role grants. A frontend identity therefore sees only its granted folders. Dashboard administrator sign-in and filesystem SSH identity are separate: opening the dashboard does not expand an existing mount's permissions.

For an operator who needs to browse all project trees, explicitly provision a separate administrator SSH identity and an administrator-view project with approved subdirectory grants. This can include swarm workspaces and checkpoints. Grant individual data directories, never the JuiceFS volume root or internal controls, and keep credentials and object caches outside the view. A read-only administrator view permits inspection without expanding research-agent grants.

Two mounted views can both be named `anton`; they point to the same backing filesystem and do not duplicate its data. A terminal or OpenCode session whose working directory is inside a mount can prevent a clean unmount. Leave that directory and close the session before unmounting. An independent administrator mount can remain available while the original view is busy.
