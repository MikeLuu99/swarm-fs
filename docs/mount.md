# Mount an authorized project locally

swarm-fs exposes a project through an authenticated SSH/SFTP gateway. The Linux
worker mounts JuiceFS, resolves the user's roles, and starts an SFTP worker inside
a gVisor sandbox. SSHFS makes that view available as a local directory.
PostgreSQL credentials and R2 keys stay on the worker.

This prototype uses administrator-approved SSH public keys. Browser SSO, an admin
web interface, and automatic client installation are future work. Developers
need the swarm-fs binary, OpenSSH, SSHFS, and their platform's FUSE support.
When you run from a source checkout, use `bin/swarm-fs` in place of
`anton-fs`, or install the built binary on your PATH.

## Connection flow

```mermaid
sequenceDiagram
  accTitle: Login, project selection and mounting
  accDescr: The local client verifies the pinned server key and authenticates before saving a profile. The gateway authorizes the selected project and starts a sandboxed SFTP worker. SSHFS exposes that restricted view as a local directory.
  participant Client as Local CLI and SSHFS
  participant Gateway as SSH gateway
  participant Runner as Sandbox runner
  Note over Gateway: Admin has approved the user key and roles
  Note over Client: User runs login with identity and pinned host key
  Client->>Gateway: Verify host key and authenticate
  Gateway-->>Client: Authentication accepted
  Note over Client: Save private connection profile
  Note over Client: User runs projects, then mount
  Client->>Gateway: Discover authorized projects
  Gateway-->>Client: Project names
  Client->>Gateway: Request SFTP as identity+project
  alt Membership and grants accepted
    Gateway->>Runner: Prepare granted view and enforce limits
    Runner-->>Gateway: Restricted SFTP worker
    Gateway-->>Client: Granted filesystem view
    Note over Client: Local directory via SSHFS and FUSE
  else Authorization or isolation fails
    Gateway-->>Client: Reject session
    Note over Client: Mount fails
  end
```


## Administrator: prepare the gateway

1. Follow the [storage guide](storage.md) to prepare the worker's JuiceFS mount.
   Use `--no-internal` and grant subdirectories, never the JuiceFS volume root.
2. Follow the [sandbox guide](sandbox.md) to prepare a runtime, source directories,
   and a delegated cgroup v2 parent. The updated `deploy/Dockerfile.runtime`
   includes `/usr/local/bin/anton-fs`, which supplies the SFTP worker.
3. Create a gateway host key and a private copy of the example configuration:

```sh
mkdir -p "$HOME/.config/anton-fs-server"
chmod 700 "$HOME/.config/anton-fs-server"
ssh-keygen -t ed25519 -N '' \
  -f "$HOME/.config/anton-fs-server/ssh_host_ed25519_key"
cp config/gateway.example.json "$HOME/.config/anton-fs-server/gateway.json"
chmod 600 "$HOME/.config/anton-fs-server/gateway.json"
```

Keep the private host key readable only by the service account. Distribute its
`.pub` file to developers through a trusted company channel. Clients pin this
key instead of trusting an unauthenticated first connection.

Edit the copied configuration:

| Field | Meaning |
| --- | --- |
| `Listen` | SSH listener. The example binds only to localhost. |
| `HostKeyFile` | Absolute path to the private host key just generated |
| `WorkerExecutable` | Executable **inside the sandbox runtime**, normally `/usr/local/bin/anton-fs` |
| `MaxSessionSeconds` | Maximum connection lifetime, from 1 to 86400 seconds |
| `MaxConnections` | Maximum concurrent SSH connections, including handshakes |
| `Runner` | Runner type, trusted executable, and delegated cgroup parent |
| `Users` | Approved public keys and project-to-role memberships |
| `Projects` | Worker paths, runtime, resource limits, and role grants for each project |

Projects may share ordinary data and a trusted runtime. Configure separate run
and private state directories for each project. Grants that overlap protected
directories are rejected at startup and on policy reload.

Replace both example public-key placeholders with developers' actual `.pub`
contents, or remove unused users. Use ordinary SSH public keys without
`authorized_keys` options or certificates. `Projects` policies must not contain
`Agents`. The gateway derives that mapping from the authenticated user's
membership. User and project names may contain letters, digits, underscores, and
hyphens, must start with a letter or digit, and must not exceed 64 characters.

The example grants Alice frontend read/write access and Bob frontend read-only
plus backend read/write access. A user's project membership can assign multiple
roles, subject to the existing policy validation of conflicting grants.

Set the source/runtime paths and cgroup parent for your worker. Change `Listen`
to an address reachable through your company's private network when ready, then
start the gateway as the trusted controller account:

```sh
make build
bin/swarm-fs serve -config "$HOME/.config/anton-fs-server/gateway.json"
```

The service speaks SSH, not HTTP. It accepts project discovery, scoped SFTP,
board RPC, and explicitly enabled structured remote gVisor execution. SSH shells,
unstructured command strings, forwarding, PTYs, and agent forwarding are rejected.
See [mount-free clients](../website/src/content/docs/agents/client.md). The worker uses the controller's existing POSIX access to JuiceFS.
It does not impersonate a developer's host UID.

The worker image also contains the gateway binary. Provision FUSE, namespaces,
and cgroup delegation before you use the image as a server. Its default container
command still only checks storage settings.

## Developer: sign in and mount

The same Go client supports Linux and macOS. It connects to the gateway over
SSH/SFTP and launches the platform's SSHFS client. Developers do not need
JuiceFS, PostgreSQL credentials, R2 credentials, gVisor, or cgroup setup on
their laptop. The trusted Linux worker handles those requirements.

| | Linux client | macOS client |
| --- | --- | --- |
| Filesystem driver | Linux FUSE 3 | macFUSE 5+ |
| SSHFS | Distribution package | SSHFS 3.7.7+ for FSKit |
| Mount backend | Platform default | Explicit `-backend fskit` on macOS 15.4+ |
| Volume label | Normal mounted directory | `anton` in Finder |
| Unmount implementation | `fusermount3 -u` | `/sbin/umount` |

Review the shared setup, then follow the [Linux](#linux-client) or
[macOS](#macos-client) section for installation, login, mount, and unmount.
For local hosting, first start the
[Docker / OrbStack worker](local-docker.md). Its endpoint is `127.0.0.1:2223`
and the project in our prepared local environment is `remote`. The examples
below use `fs.company.com:2222` and `acme`. Substitute your actual values.

### Shared setup: CLI, identity, and login

Run from the repository root. The build requires Go 1.26+:

```sh
make build
```

An admin supplies your gateway address, username, project membership, and
**gateway host public key**. Give the admin your login key's **public** `.pub`
file. Your private key stays on your machine. After you install your platform's
dependencies below, create a dedicated key if needed:

```sh
ssh-keygen -t ed25519 -f "$HOME/.ssh/anton-fs"
```

If that key has a passphrase, load it first with
`ssh-add "$HOME/.ssh/anton-fs"`. Connections use batch mode and do not prompt
for passwords or passphrases.

`login` verifies the pinned host key before it saves a mode-0600 profile with the
endpoint, username, host public key, and private-key **path**. The default file
is `anton-fs/client.json` under the OS user-configuration directory. For another
identity, use `-profile /absolute/path/client.json` on `login`, `projects`, and
`mount`, before positional arguments. Never get the host key by blindly trusting
the first network connection.

### Linux client

On Debian/Ubuntu, install the client dependencies:

```sh
sudo apt-get update
sudo apt-get install -y openssh-client sshfs fuse3
command -v sshfs
command -v fusermount3
```

For other distributions, install the equivalent packages. `/dev/fuse` must be
available. These instructions assume a Linux host. Mounting inside another
container also requires that container to have FUSE device/mount permissions.

Authenticate, list projects, and mount as your normal user:

```sh
bin/swarm-fs login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
bin/swarm-fs projects
mkdir -p "$HOME/acme"
bin/swarm-fs mount acme "$HOME/acme"
```

Leave the command running. From another terminal, use a granted directory:

```sh
ls "$HOME/acme"
ls "$HOME/acme/frontend"
```

To unmount, first leave the mounted directory and close open files, then run:

```sh
cd ~
/absolute/path/to/swarm-fs/bin/swarm-fs unmount "$HOME/acme"
```

Linux uses the platform default backend. Do not pass `-backend fskit`.

### macOS client

The user-space route requires **macOS 15.4+, macFUSE 5+, and SSHFS 3.7.7+**.
Install macFUSE and the updated SSHFS client:

```sh
brew install --cask macfuse
brew tap gromgit/fuse
brew install gromgit/fuse/sshfs-mac
export PATH="$(brew --prefix)/bin:$PATH"
command -v sshfs
sshfs --version
```

Verify that the output includes `SSHFS version 3.7.7` or newer. An older
`/usr/local/bin/sshfs` can shadow Homebrew's updated binary. The FSKit client
rejects older or unrecognized versions: earlier SSHFS releases can make
previously listed directories appear empty. See the
[SSHFS 3.7.7 fixes](https://github.com/libfuse/sshfs/blob/sshfs-3.7.7/ChangeLog.rst).

Enable **macFUSE** under **System Settings → General → Login Items & Extensions
→ File System Extensions**. This is the FSKit file-system extension, separate
from the kernel extension approval in Privacy & Security. FSKit does not need
Recovery Mode or a lower startup security setting. See
[macFUSE backends](https://github.com/macfuse/macfuse/wiki/FUSE-Backends).

Authenticate, list projects, and mount as your normal user, without `sudo`:

```sh
bin/swarm-fs login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
bin/swarm-fs projects
mkdir -p "$HOME/acme"
bin/swarm-fs mount -backend fskit acme "$HOME/acme"
```

Leave the command running. Finder names the volume **anton**. Its path remains
`~/acme`. Open that directory from Finder, an editor, or another terminal.
To unmount, leave the directory and close open files, then run:

```sh
cd ~
/absolute/path/to/swarm-fs/bin/swarm-fs unmount "$HOME/acme"
```

Omitting `-backend fskit` uses SSHFS's platform default, which can trigger
macFUSE kernel-extension approval. Users who choose the kernel backend should
follow [macFUSE's kernel setup](https://github.com/macfuse/macfuse/wiki/Getting-Started).
The client never switches backends after a failure. FSKit has performance and
feature limitations. Validate your application's operations before you rely on it.

### Expected access and troubleshooting

At startup, the mountpoint must be an empty real directory. FSKit replaces it with a managed symlink while the CLI runs and restores it on shutdown. The export strips `/project`:
`/project/frontend` becomes `frontend/` under the mount. The export includes only
project grants. Runtime files, `/memory`, `/inputs`, `/work`, and `/output` are
absent.

**The mounted root is read-only.** Create files and directories inside a writable
grant, such as `frontend/`. With the example frontend role:

```sh
cd "$HOME/acme/frontend"
mkdir my-test
```

A denied directory stays hidden. The backend role can read frontend but cannot
write there. Mounting does not expand the permissions that your admin assigns.

| Symptom | What to check |
| --- | --- |
| `sshfs` not found | Install the platform package and check `PATH`. |
| Kernel-extension approval prompt on macOS | For FSKit, pass `-backend fskit` explicitly. |
| `File system extension not enabled` | Enable macFUSE in General → Login Items & Extensions → File System Extensions. |
| FSKit requires SSHFS 3.7.7+ | Check which `sshfs` your `PATH` selects. |
| Previously listed folders appear empty | Upgrade SSHFS to 3.7.7+ and remount. |
| Permission denied creating at mount root | Work inside a granted writable directory. |
| `Resource busy` during unmount | Run `cd ~` in terminals using the mount and close files/editor windows. Retry a normal unmount. |
| Connection refused on localhost:2223 | Start OrbStack and run `make local-status` / `make local-up`. |

Ctrl-C in the foreground command also attempts a clean unmount. The client
reports failed unmounts. Never delete the mountpoint to unmount it. Connections
expire at the configured session lifetime. The client reconnects automatically
when the same identity is still authorized.

If you only need file transfers, SFTP requires no FUSE driver on either platform:

```sh
sftp -P 2222 -i "$HOME/.ssh/anton-fs" alice+acme@fs.company.com
```

Use a trusted, pinned host key for this connection too. The swarm-fs CLI already
handles host-key pinning. Direct SFTP uses OpenSSH's known-hosts configuration.

## Revocation and connection lifecycle

The gateway re-reads the configuration during authentication and every two
seconds for active connections. It checks key and membership before opening a
session channel and checks the grants again before starting the SFTP worker.
The gateway checks current policy after receiving each complete SFTP request
and before forwarding it to the worker. A request
under an obsolete revision closes the connection without reaching the worker.
Invalid or unreadable policy fails closed. An operation admitted before a change
can still be in flight when the gateway cancels the worker. Replace configuration
files atomically after you edit a separate copy.

Every connection expires after `MaxSessionSeconds`. An approved key can establish
a new connection afterward. This is a bounded session, not an expiring SSH key.
The CLI enables SSHFS reconnect. After expiry or a permission change, the next
filesystem operation reconnects with the same identity and pinned host key. The
gateway authenticates again, reads the current policy, and constructs a fresh
sandbox view. Linux tests verify new grants, removed directories, and read-only
changes on the **same local mount**. FSKit uses the managed-view handoff below.
Humans and agents follow the same identity and role rules; this prototype authenticates SSH keys, not bearer tokens.

If the key or project membership was revoked, reconnect is rejected and remote
operations are denied; the server never falls back to the previous view. Restoring the
same key and membership lets later operations reconnect. Invalid configuration
also denies reconnects. An unavailable gateway can delay operations until the
SSH connection timeout or keepalive failure is detected.

SSHFS is configured with disabled directory/metadata caches, `direct_io` to
bypass kernel file-data caching, and `no_readahead` to disable SSHFS readahead.
Whether a FUSE backend honors these controls is platform-dependent. Metadata timeouts alone do
not prevent a cached file handle from satisfying reads or accepting buffered
writes after its remote session is revoked. Direct I/O adds network round trips
and can limit memory-mapped I/O; test applications that require `mmap` against
this SFTP mount. The worker's shared JuiceFS read cache stays enabled.

Open file and directory handles from the old connection must be closed and
reopened. Operations interrupted by revocation can fail; synchronous writes are
not an offline queue, and the client does not replay interrupted writes. An
application must check write/close results before retrying. See the
[SSHFS reconnect documentation](https://github.com/libfuse/sshfs/blob/master/sshfs.rst).

Rebuild the CLI with `make build`. Mounts started by an older CLI need one clean
unmount/mount to enable this behavior; later role changes need no remount on the
verified Linux backend.
Connection profile changes, including a new pinned host key or identity file,
require a new mount. Listener, host key, connection cap, or runner provisioning
changes require a gateway restart. For host key rotation, distribute the new
public pin over a trusted channel before restarting and have users sign in with
that pin. A connection cap change applies to the restarted listener.

Session logs record the developer, project, public-key fingerprint, run directory,
and execution failures. They are not a per-file audit trail. As with command
runs, the controller owns retention of run directories. Revocation cannot retract
bytes already read or copied to a laptop.

```mermaid
sequenceDiagram
  accTitle: Refresh authorization on an existing mount
  accDescr: A delivered policy change cancels the previous worker. SSHFS reconnects on the same local mount. The gateway either creates a new sandbox from the current grants or rejects access.
  participant Admin
  participant Gateway
  participant Worker as Sandboxed SFTP worker
  participant Client as Existing SSHFS mount
  Admin->>Gateway: Deliver updated identity or role policy
  Note over Gateway: Check on the next request or watcher poll
  Gateway->>Worker: Cancel obsolete sandbox
  Gateway-->>Client: Close old SSH connection
  Client->>Gateway: Reconnect on next operation with same credential
  alt Credential and membership remain approved
    Gateway->>Worker: Start new sandbox with current grants
    Gateway-->>Client: Current filesystem view on same mount
  else Access revoked or policy invalid
    Gateway-->>Client: Reject reconnect; remote operations denied
  end
  Note over Client: Reopen old handles; check interrupted I/O
```

### macOS FSKit: managed authorization views

FSKit can retain missing paths and old file data after an SSH reconnect, even
with cache controls disabled. The CLI now uses a **stable local symlink backed
by one hidden FSKit mount**. The mount command stays the same:

```sh
bin/swarm-fs mount -backend fskit acme "$HOME/acme"
```


```mermaid
flowchart LR
  accTitle: Managed FSKit authorization views
  accDescr: A local symlink selects a fresh revision-bound namespace inside one hidden FSKit transport. A separate authenticated watch hides or switches the symlink when authorization changes.
  App["Application uses normal project path"] --> Link["Local symlink"]
  Link --> View["Fresh namespace in one hidden FSKit mount"]
  View --> Worker["SFTP worker bound to current policy"]
  Watch["Pinned SSH policy watch"] -->|Hide on disconnect| Link
  Watch -->|Probe new namespace then switch| Link
  Worker --> Grants["Only granted JuiceFS directories"]
```

An additional pinned SSH connection watches the authenticated identity's policy
revision. The trusted gateway binds the SFTP worker to that revision. The CLI
probes a new, random namespace within the existing transport, then atomically
switches the local symlink to it. Each change gets a fresh namespace, including
when an earlier role assignment is restored. A new revision cannot accidentally
resolve against the old worker. These aliases are cache keys, not credentials;
they cannot select roles or host paths.

When the watch disconnects, the public path points to a deliberately invalid
location until authentication and the new view succeed. Revoked keys or project
membership therefore leave the path unavailable. There is no offline directory
for writes. The CLI retries authorization once per second and keeps the same
FUSE volume and SSHFS process. Each managed mount needs two gateway connection
slots: the policy watch and SFTP transport.

**Upgrade both the CLI and worker.** Run `make build` and, for the local Docker
host, `bin/swarm-fs host up`. The worker upgrade disconnects existing sessions
once. Older gateways do not support managed views; the client fails setup instead
of falling back to an unsupervised FSKit view. An existing mount made with an
older CLI needs one clean unmount/mount to adopt this behavior.

New operations through the normal path use the refreshed view. Open handles,
canonical paths, editor watches, and process working directories still refer to
their old view. Reopen files and re-enter the normal path after a change, for
example `cd "$HOME/acme"`. The CLI cannot move another process's working directory
or retract bytes already read. A buffered write through an old FSKit handle can
still report local success; check write/close errors. The native test verified
that such a stale write did not change server data. This addresses authorization
changes, not general cross-client content-cache coherence within one revision.

Unmount through the CLI so it can find the hidden transport, including while the
public path is unavailable:

```sh
bin/swarm-fs unmount "$HOME/acme"
```

The original empty directory is restored on normal shutdown. Cleanup never
recursively removes the hidden mount: a failed unmount is reported and leaves
its private metadata for inspection, rather than risking deletion of remote
files. Do not delete a mounted directory or its private transport folder.

Native validation used macOS 15.7.2, macFUSE 5.5.0, SSHFS 3.7.7, and a disposable
JuiceFS/gVisor gateway with SQLite metadata and local file objects. Added/removed
grants, read-only changes, key/membership revocation and restoration all passed
on one SSHFS process, including a previously cached missing path. Observed
transitions took 0.8–2.1 seconds with the default two-second server poll; this is
one local validation run, not a cloud-latency guarantee. macFUSE's underlying
[FSKit limitations](https://github.com/macfuse/macfuse/wiki/FUSE-Backends) still
apply to open handles and other filesystem behavior.


## Filesystem semantics and agent boundaries

The server's read-only mounts enforce write restrictions regardless of local
SSHFS options. The server also confines each granted directory with `os.Root`.
Relative symlinks work within a grant. Absolute symlinks, symlinks escaping a
grant, cross-grant hard links, and cross-grant renames are not supported.

This is an SFTP filesystem view, not complete POSIX parity with a native JuiceFS
mount. Ownership changes, extended attributes, cross-client POSIX file locking,
and the SFTP `fsync` and `statvfs` extensions are not supported. The server
rejects some handle-based attribute updates. Directory creation uses the worker's
default mode. The client requests disabled metadata/file caches and synchronous
writes. Backend limitations, network latency, and application caches still affect
collaboration.

Unix workers accept requests that reassert a file's exact existing owner/group
as no-ops. This lets macOS FSKit finish creation. The server still rejects actual
ownership changes.

A locally mounted project carries the selected user's permissions. Local agents
that can access that directory share that access. Local commands are not inside
the server's gVisor sandbox or cgroup. Run agents on the Linux worker for
isolated execution, or isolate local processes separately and give each agent
its own approved identity and mount.

## Verification

| Client configuration verified | Coverage |
| --- | --- |
| Linux in the Debian test container | Automated JuiceFS/SSHFS mounts, Git operations, two-role boundaries, revocation, cancellation, and unmount. |
| macOS 15.7.2, macFUSE 5.5.0, SSHFS 3.7.7, FSKit | Native repeated directory listings, mkdir, file write/readback, and cross-role read/write restrictions against the configured PostgreSQL/R2 volume. |

Those native checks do not cover other OS/client versions. For automated
checks, run:

```sh
make test
make vet
make test-linux
```

The Linux test creates a disposable JuiceFS volume with SQLite metadata and local
file objects. It exercises concurrent users, writable and read-only grants,
hidden directories, symlinks, actual SSHFS mounting, Git initialization, unmount,
cancellation, active-handle revocation, and cgroup cleanup. It loads no cloud
credentials. Run it only in a disposable Docker VM or dedicated Linux worker.

## gVisor rename compatibility

gVisor shared mounts reject atomic no-replace rename (`renameat2(RENAME_NOREPLACE)`). SFTP v3 `Rename` therefore fails closed. Use the POSIX rename extension for ordinary replacement-style renames; SSHFS and Git use supported operations. No existence-check/rename fallback is used because another writer could create the destination in between. See the sandbox guide for backend compatibility.

## Malformed requests

Malformed SFTP OPEN and SETSTAT attributes return `SSH_FX_BAD_MESSAGE` before any file changes. The isolated worker keeps the session usable for subsequent valid requests.
