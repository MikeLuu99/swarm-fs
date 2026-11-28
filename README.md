# anton-fs

**An RBAC filesystem built on top of JuiceFS for teams and AI agents.**

anton-fs gives each user or agent a controlled view of a shared filesystem.
An admin assigns roles that grant read-only or read/write access to directories.
Linux workers enforce those grants with Bubblewrap and limit execution with
cgroups v2. JuiceFS provides the underlying distributed filesystem.

The intended onboarding flow is: **admin assigns a role → developer signs in →
mounts a project or connects an agent → works within the granted directories.**

**Status: early prototype.** SSH authentication, project memberships, directory
roles, local mounts, sandboxed command execution, resource limits, and mount
session revocation are implemented. Admins currently manage a JSON configuration.
Browser SSO, an admin web UI, SDK/MCP tools, and agent orchestration are planned.

## Start here

| What you want to do | Guide |
| --- | --- |
| Build the CLI and run disposable tests | [Build and test](#build-and-test) |
| Use Neon/PostgreSQL and R2 for real persistence | [Admin: connect real storage](#admin-connect-real-storage) |
| Connect a developer's laptop | [Developer: sign in and mount](#developer-sign-in-and-mount) |
| Host locally in Docker / OrbStack with real cloud storage | [Local hosting](docs/local-docker.md) |
| Host the gateway through Fly's GitHub connection | [Fly.io deployment](docs/fly.md) |
| Run agent code inside a sandbox | [Agent execution](#agent-execution) |
| Understand why Neon or R2 is empty | [Where is my data?](#where-is-my-data) |

## Ways to connect

The roadmap has four access methods for the same role-scoped filesystem:

| Method | Purpose | Status |
| --- | --- | --- |
| **anton-fs CLI** | A local filesystem for your application. | Prototype implemented for Linux and macOS. |
| **anton-fs SDK** | Read files directly from your application. | Planned. |
| **Kubernetes CSI** | Persistent volumes for your cluster. | Planned. |
| **S3 API** | Connect with your SDK or the AWS CLI. | Planned. |

See the [TODO timeline](TODO.md) for milestones and remaining work. SDK, CSI, and
S3 access will enforce the same project roles; they are not implemented yet.

## Choose your storage setup

**A demo or test does not use Neon or R2. Adding secrets to `.env` does not
switch an existing demo to cloud storage.**

| Setup | Metadata | File data | Uses cloud secrets? | Persistence |
| --- | --- | --- | --- | --- |
| `make test-linux` | SQLite in the test container | Local file objects in the test container | No | Disposable; removed after the test |
| Temporary `anton-fs-mac-demo`, if created locally | SQLite in the demo container | Local file objects in the demo container | No | Lost when the disposable container is removed |
| Configured cloud worker | PostgreSQL, such as Neon | Cloudflare R2 | Yes, on the trusted worker | Stored in your database and bucket |

The gateway serves whatever filesystem is underneath its configured project
`Root`. It does not mount JuiceFS, initialize a volume, or load storage secrets
when you run `serve`, `login`, or `mount`.

For real persistence, an admin must mount the intended PostgreSQL/R2-backed
JuiceFS volume on the Linux worker, then point the gateway's project paths at
subdirectories of that mount. Demo files are not imported automatically.

## Architecture and access control

```mermaid
flowchart TB
    Dev["Developer laptop<br/>anton-fs login · projects · mount · unmount<br/>SSHFS with pinned host key"]
    Admin["Admin / trusted controller<br/>SSH keys, users, projects, roles, limits"]

    subgraph Worker["Trusted Linux worker"]
        GW["Gateway: SSH/SFTP<br/>key auth → project → roles<br/>config re-read every 2s → revoke sessions"]
        Launcher["Trusted local launcher<br/>anton-fs -config policy.json -agent NAME -- CMD"]
        BW["Bubblewrap runner<br/>cgroup v2 limits, no network, fail-closed"]
        SFTP["SFTP worker<br/>os.Root confinement per grant"]
        Cmd["Agent command<br/>/project, /memory, /inputs, /work, /output"]
        JFS["JuiceFS mount: --no-internal<br/>grant subdirectories only"]
    end

    subgraph Storage["Storage"]
        PG[("PostgreSQL<br/>metadata")]
        R2[("Cloudflare R2<br/>file data")]
    end

    Dev -->|"SSH / SFTP"| GW
    Admin -->|"gateway.json, policy.json"| GW
    Admin -->|"policy.json, agent identity"| Launcher
    GW -->|"isolated session"| BW
    Launcher -->|"sandboxed task"| BW
    BW -->|"gateway sessions"| SFTP
    BW -->|"local tasks"| Cmd
    SFTP <-->|"granted directories"| JFS
    Cmd <-->|"granted directories"| JFS
    JFS <--> PG
    JFS <--> R2
```

An admin defines approved SSH public keys, project memberships, and role grants.
The gateway derives permissions from the authenticated user. Clients cannot
supply their own roles, server paths, or commands.

The [gateway example](config/gateway.example.json) defines these project roles:

| Directory inside a task | Frontend role | Backend role |
| --- | --- | --- |
| `/project/frontend` | Read/write | Read-only |
| `/project/backend` | No access | Read/write |

A local mount exports `/project/frontend` as `frontend/` under the mountpoint.
Ungranted directories are absent. Sandboxed command tasks can additionally
receive read-only `/memory` and `/inputs`, plus private writable `/work` and
`/output`; these directories are not exported through SFTP.

Storage credentials and caches remain on the worker. Task networking is
disabled; the host JuiceFS client communicates with PostgreSQL and R2. The
runner rejects execution if the required isolation cannot be established.

This repository contains the access-control and execution layer. JuiceFS runs
as an external executable. Its source and storage engines are maintained
upstream; PostgreSQL and R2 use existing JuiceFS backends.

## Build and test

Run commands from the repository root. Building requires **Go 1.26 or newer**:

```sh
make build
make test
make vet
bin/anton-fs help
```

The executable is `bin/anton-fs`. Unit tests run on macOS and Linux. Running
sandboxed tasks requires Linux with Bubblewrap, namespaces, and delegated
cgroup v2 controllers.

For an automated test against a real, disposable JuiceFS FUSE mount:

```sh
make test-linux
```

On macOS this runs in a Linux Docker VM. It exercises filesystem operations,
two-user permissions, actual SSHFS mounts, Git commits, revocation, cancellation,
and cgroup cleanup. It needs a privileged container on a disposable Docker VM
or dedicated worker. **It loads no `.env` and makes no writes to Neon or R2.**
No macOS FUSE installation is needed to run this container-based test.

## Admin: connect real storage

Do this once for the shared Linux worker. Developers do not need database or
object-storage credentials.

### 1. Configure PostgreSQL and R2

Copy the template only if you do not already have a `.env`:

```sh
cp -n .env.example .env
chmod 600 .env
```

Fill in the [environment template](.env.example):

| Variable | Value |
| --- | --- |
| `JUICEFS_BIN` | Absolute path to the worker's compatible JuiceFS executable |
| `META_URL` | `postgres://USER@HOST:5432/DATABASE?sslmode=verify-full` |
| `META_PASSWORD` | PostgreSQL role password, kept out of the URL |
| `R2_ENDPOINT` | Account S3 endpoint, without the bucket name or trailing slash |
| `R2_BUCKET` | Bucket name |
| `ACCESS_KEY`, `SECRET_KEY` | R2 S3 credentials used when initializing the volume |
| `JUICEFS_VOLUME` | Name for a fresh JuiceFS volume |
| `JUICEFS_MOUNTPOINT` | Worker mountpoint, for example `/srv/juicefs` |
| `JUICEFS_CACHE_DIR` | Cache outside the mount, for example `/var/cache/anton-fs` |

`.env` is Git-ignored and is trusted shell configuration. Keep it outside all
directories granted to users or agents. The helper reads it only when explicitly
passed its absolute path. Provider TLS/CA requirements and optional local
PostgreSQL setup are covered in the [storage guide](docs/storage.md).

### 2. Validate, initialize if needed, and mount JuiceFS

On the prepared Linux worker, with the external JuiceFS executable installed:

```sh
bash scripts/storage.sh check "$PWD/.env"
```

Alternatively, build the supplied Linux image and check the root `.env` there:

```sh
make worker-build
make worker-check
```

**Both checks validate settings and `--no-internal` flag support only.** They do
not connect to Neon or R2, initialize a volume, or start a gateway. The worker
image includes a pinned JuiceFS binary; its default action is only a check.

If the selected database and bucket are intended for an approved **fresh
volume**, initialize it explicitly on the Linux worker:

```sh
# Fresh-volume initialization only: writes to PostgreSQL and R2.
bash scripts/storage.sh format-new "$PWD/.env"
```

For an existing volume, skip initialization. Changing `.env` does not migrate an
existing filesystem or replace the bucket configuration stored in its metadata.

Mount the initialized volume on the Linux worker:

```sh
bash scripts/storage.sh mount "$PWD/.env"
```

This runs in the foreground; leave it under a supervisor or in its own terminal.
The helper uses `--no-internal --backup-meta 0` and reads the existing volume's
object-storage settings from its metadata. See the [storage guide](docs/storage.md)
for initialization, mount, backup, and migration details.

### 3. Prepare the sandbox and start the gateway

Follow the [worker provisioning guide](docs/sandbox.md#worker-requirements) to
prepare the runtime and delegated cgroup parent. The supplied
[runtime image](deploy/Dockerfile.runtime) includes the SFTP worker executable.
The worker image alone does not provision the required privileges or delegation.

Follow the [gateway setup guide](docs/mount.md#administrator-prepare-the-gateway)
to generate a host key and copy [gateway.example.json](config/gateway.example.json)
to an administrator-owned location. Configure:

- `HostKeyFile`: the private gateway host key; distribute only its public key.
- `Users`: developers' public keys and project-to-role memberships.
- `Projects`: the mounted data paths, roles, runtime, identity, and resource limits.
- `Runner`: Bubblewrap executable and delegated cgroup parent.
- `Listen`: reachable gateway address; the example binds only to localhost.

Create the source directories as the controller user. With the example layout,
the paths line up as follows:

| Purpose | Path |
| --- | --- |
| Actual JuiceFS mount | `/srv/juicefs` |
| Project `Root` in gateway configuration | `/srv/juicefs/agent-data` |
| Frontend grant's source | `/srv/juicefs/agent-data/project/frontend` |
| Task view | `/project/frontend` |
| Developer view when mounted at `~/acme` | `~/acme/frontend` |

Grant subdirectories, never the JuiceFS volume root. Worker mounts must support
`--no-internal`; `--hide-internal` is insufficient. Keep grant roots and their
ancestors under controller administration.

Start the gateway on that Linux worker, using the path to your configured file:

```sh
bin/anton-fs serve -config /etc/anton-fs/gateway.json
```

The service speaks SSH/SFTP. It provides project discovery and filesystem access;
it does not provide remote shells or arbitrary remote command execution.

## Developer: sign in and mount

Your admin supplies a gateway address, username, project access, and the gateway
host public key. You supply an approved SSH public key; your private key stays
on your laptop.

Choose the platform guide for installation, login, mount, and unmount:

- [Linux](docs/mount.md#linux-client): OpenSSH, SSHFS, and FUSE 3.
- [macOS](docs/mount.md#macos-client): macFUSE 5+, SSHFS 3.7.7+, and the FSKit
  backend on macOS 15.4+. Includes extension approval and PATH setup.

You do not install JuiceFS or configure Neon/R2 on the laptop when connecting
through this gateway.

Using the built binary from this checkout:

```sh
bin/anton-fs login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
bin/anton-fs projects
# Linux:
bin/anton-fs mount acme "$HOME/acme"
# macOS with FSKit (run this instead of the Linux mount command):
bin/anton-fs mount -backend fskit acme "$HOME/acme"
```

These are example connection values; replace them with your admin's settings.
`login` verifies the host key and saves a private client profile. It uses SSH-key
authentication, not browser SSO. To select another profile, pass `-profile FILE`
before positional arguments.

Leave the mount command running. In another terminal, read and write files:

```sh
ls "$HOME/acme"
printf 'Hello from anton-fs\n' > "$HOME/acme/frontend/hello.txt"
cat "$HOME/acme/frontend/hello.txt"
```

Unmount when finished:

```sh
bin/anton-fs unmount "$HOME/acme"
```

Connections expire after the configured lifetime. The server checks for key and
permission changes every two seconds and cancels affected mount sessions.
Already downloaded or copied data cannot be retracted. See the
[mount guide](docs/mount.md) for lifecycle and SFTP compatibility limits.

## Agent execution

A local mount carries the signed-in user's access. Every local process that can
access it can use those permissions; local execution is outside the worker's
Bubblewrap sandbox and cgroups.

To run agent code within the server's execution boundary, use the separate,
trusted local launcher on a prepared Linux worker:

```sh
bin/anton-fs -config config/policy.example.json -agent frontend-agent -- \
  /usr/local/bin/python3 -c 'from pathlib import Path; Path("/output/result").write_text("done")'
```

The operator selects the identity. `-agent` is not authentication and must not
be exposed to untrusted users as a way to choose their permissions. See the
[sandbox guide](docs/sandbox.md) for the two-agent walkthrough. Remote execution
APIs, SDK/MCP tools, and delegated agent identities are planned.

## Where is my data?

| What you ran | What to expect |
| --- | --- |
| `make build` or `make worker-build` | Binaries/images only; no volume initialization |
| `check` or `make worker-check` | Local validation only; no cloud connection or writes |
| `make test-linux` or a temporary SQLite/file demo | Data inside the disposable Linux environment; no Neon or R2 data |
| `format-new` with a real cloud configuration | JuiceFS initialization in the selected database and bucket |
| File writes through a gateway serving the real cloud mount | Metadata in PostgreSQL; file data in JuiceFS objects in R2 |

In **Neon**, look for JuiceFS-managed metadata tables in the configured database.
The text of a file is not stored as an application document row. In **R2**, expect
JuiceFS objects and blocks, not a plain `frontend/hello.txt` object matching the
filesystem path. Read files through JuiceFS or the anton-fs gateway.

If the cloud services remain empty, first confirm which filesystem is mounted
under the gateway's project `Root`. A local SQLite/file demo can have the same
project names and roles as the cloud setup while using entirely separate data.
Supplying a `.env` file does not reconnect that demo. Copying demo files into a
real mounted volume is a separate operation.

Temporary helpers under `bin/mac-demo/`, if present from a local session, are
Git-ignored and are not part of a fresh checkout or a persistent deployment.

## Limits and roadmap

Current limits include SSH-key-only onboarding, manual worker provisioning,
SFTP filesystem semantics, and session-level logging rather than per-file audit
history. Shared writes need coordination or review/merge workflows. Bubblewrap
uses the host kernel directly; the replaceable runner interface leaves room
for a future gVisor backend.

Planned work: admin UI and SSO, delegated agent identities, remote agent tools,
per-file audit history, packaged mount clients, and collaboration workflows.
The [TODO timeline](TODO.md) tracks the four connection methods and their order.
Automated integration tests currently use local backends and do not verify your
Neon/R2 connection.

## Repository layout

```text
main.go / mount_commands.go  CLI and trusted task launcher
internal/gateway/           SSH authentication, project roles, session lifecycle
internal/fileworker/        SFTP worker confined to granted project directories
internal/mountclient/       Pinned host identity, profiles, SSHFS lifecycle
pkg/sandbox/                Role grants, Bubblewrap runner, cgroups, boundary tests
config/                     Example gateway, task policy, and storage settings
scripts/storage.sh          Explicit validation, initialization, and mount
scripts/test-linux.sh       Disposable local-backend integration tests
deploy/                     Worker, runtime, test images; optional PostgreSQL
docs/                       Detailed storage, mounting, and sandbox guides
```

Licensed under [Apache 2.0](LICENSE).
