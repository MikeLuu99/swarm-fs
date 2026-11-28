# Mount an authorized project locally

anton-fs exposes a project through an authenticated SSH/SFTP gateway. The Linux
worker mounts JuiceFS, resolves the user's roles, and starts an SFTP worker inside
a Bubblewrap sandbox. SSHFS makes that view available as a local directory.
PostgreSQL credentials and R2 keys stay on the worker.

This prototype uses administrator-approved SSH public keys. Browser SSO, an admin
web interface, and automatic client installation are future work. Developers
need the anton-fs binary, OpenSSH, SSHFS, and their platform's FUSE support.
When running from a source checkout, use `bin/anton-fs` in place of `anton-fs`,
or install the built binary on your PATH.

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
`.pub` file to developers through a trusted company channel; clients pin this
key rather than trusting an unauthenticated first connection.

Edit the copied configuration:

| Field | Meaning |
| --- | --- |
| `Listen` | SSH listener; the example binds only to localhost |
| `HostKeyFile` | Absolute path to the private host key just generated |
| `WorkerExecutable` | Executable **inside the sandbox runtime**, normally `/usr/local/bin/anton-fs` |
| `MaxSessionSeconds` | Maximum connection lifetime, from 1 to 86400 seconds |
| `MaxConnections` | Maximum concurrent SSH connections, including handshakes |
| `Runner` | Trusted Bubblewrap executable and delegated cgroup parent |
| `Users` | Approved public keys and project-to-role memberships |
| `Projects` | Worker paths, runtime, resource limits, and role grants for each project |

Replace both example public-key placeholders with developers' actual `.pub`
contents, or remove unused users. Use ordinary SSH public keys without
`authorized_keys` options or certificates. `Projects` policies must not contain
`Agents`; the gateway derives that mapping from the authenticated user's
membership. User and project names may contain letters, digits, underscores, and
hyphens, must start with a letter or digit, and are limited to 64 characters.

The example grants Alice frontend read/write access and Bob frontend read-only
plus backend read/write access. A user's project membership can assign multiple
roles, subject to the existing policy validation of conflicting grants.

Set the source/runtime paths and cgroup parent for your worker. Change `Listen`
to an address reachable through your company's private network when ready, then
start the gateway as the trusted controller account:

```sh
make build
bin/anton-fs serve -config "$HOME/.config/anton-fs-server/gateway.json"
```

The service speaks SSH, not HTTP. It accepts only project discovery and SFTP;
remote shells, arbitrary commands, forwarding, PTYs, and agent forwarding are
not provided. The worker uses the controller's existing POSIX access to JuiceFS.
It does not impersonate a developer's host UID.

The worker image also contains the gateway binary. Provision FUSE, namespaces,
and cgroup delegation before using it as a server; its default container command
still only checks storage settings.

## Developer: sign in and mount

Install SSHFS and FUSE once:

- **Linux:** install the distribution's `sshfs`, FUSE 3, and OpenSSH client packages.
- **macOS:** install [macFUSE](https://github.com/macfuse/macfuse/wiki/Getting-Started)
  and a compatible [SSHFS package](https://github.com/macfuse/macfuse/wiki/File-Systems-%E2%80%90-SSHFS).
  The chosen backend determines whether macOS requires kernel-extension approval.

On macOS 15.4 or newer with macFUSE 5+ and **SSHFS 3.7.7 or newer**, you can
select its user-space FSKit backend explicitly. Earlier SSHFS releases can make
directories appear empty after repeated listings. Install the updated client:

```sh
brew tap gromgit/fuse
brew install gromgit/fuse/sshfs-mac
export PATH="$(brew --prefix)/bin:$PATH"
```

Check `command -v sshfs`: an older `/usr/local/bin/sshfs` can shadow the updated
Homebrew binary. The FSKit client rejects older or unrecognized SSHFS versions.
See the [SSHFS 3.7.7 fixes](https://github.com/libfuse/sshfs/blob/sshfs-3.7.7/ChangeLog.rst).

Then mount:

```sh
anton-fs mount -backend fskit acme "$HOME/acme"
```

Enable **macFUSE** under **System Settings → General → Login Items & Extensions
→ File System Extensions** when prompted. This approval is separate from the
kernel extension in Privacy & Security. FSKit does not require enabling kernel
extensions in Recovery Mode. See [macFUSE backends](https://github.com/macfuse/macfuse/wiki/FUSE-Backends)
and [setup](https://github.com/macfuse/macfuse/wiki/Getting-Started).

The default command still uses SSHFS's platform default backend. `-backend fskit`
is accepted only on macOS; failures never trigger a switch to another backend.
FSKit has performance and feature limitations, so test your application's
operations before relying on it. A `File system extension not enabled`
error means the user-space extension needs approval; it does not require lowering
startup security for FSKit.

Use an existing SSH key approved by your admin, or create a dedicated one:

```sh
ssh-keygen -t ed25519 -f "$HOME/.ssh/anton-fs"
```

Send **only the public `.pub` file** to the admin. If the private key is encrypted,
load it into your SSH agent with `ssh-add "$HOME/.ssh/anton-fs"`. Connections use
batch mode and do not prompt for a passphrase or password.

With the gateway host public key supplied by your admin:

```sh
anton-fs login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
anton-fs projects
anton-fs mount acme "$HOME/acme"
```

These commands are implemented. `login` verifies the server key, authenticates,
and saves a mode-0600 profile containing the endpoint, username, public host key,
and private-key **path**. It never copies your private key. The default profile
is `anton-fs/client.json` under the OS user-configuration directory. Use
`-profile /absolute/path/client.json` before positional arguments to select a
separate profile for another identity or gateway.

`mount` stays in the foreground. Leave that terminal open, then use the directory
from your editor, agent, or another terminal:

```sh
ls "$HOME/acme"
cat "$HOME/acme/frontend/package.json"
```

The SFTP export strips `/project`: `/project/frontend` in a role becomes
`frontend/` under the local mount. Only project grants are exported; runtime
files, `/memory`, `/inputs`, `/work`, and `/output` are not exported. Ungranted
directories are absent. The mountpoint must be an empty directory.

The mounted project root is a read-only virtual listing of grants. Create files
and directories **inside a writable grant**, such as `frontend/`, rather than
directly at the mount root. For example, use `mkdir "$HOME/acme/frontend/test"`.

Unmount from another terminal:

```sh
anton-fs unmount "$HOME/acme"
```

Ctrl-C in the foreground mount command also attempts a clean unmount. A failed
unmount is reported; fix applications holding the mount open and retry the
unmount command. Never remove a mountpoint to unmount it.

## Revocation and connection lifecycle

The gateway re-reads the configuration when authenticating and every two seconds
for active connections. Removing a key, removing project membership, or changing
a user's membership or selected project policy disconnects affected sessions and
cancels their sandbox workers. An unreadable or invalid configuration disconnects
active clients and rejects new authentication. Replace configuration files
atomically after editing a separate copy.

Every connection expires after `MaxSessionSeconds`. An approved key can establish
a new connection afterward; this is a bounded session, not an expiring SSH key.
The client does not reconnect automatically. After expiry or a permission change,
unmount and mount again. Changes to the listener, host key, connection cap, or
runner provisioning require a gateway restart.

Session logs record the developer, project, public-key fingerprint, run directory,
and execution failures. They are not a per-file audit trail. As with command
runs, the controller owns retention of run directories. Revocation cannot retract
bytes already read or copied to a laptop.

## Filesystem semantics and agent boundaries

The server's read-only mounts enforce write restrictions regardless of local
SSHFS options. Each granted directory is additionally confined with `os.Root`;
relative symlinks work within a grant. Absolute symlinks, symlinks escaping a
grant, cross-grant hard links, and cross-grant renames are unsupported.

This is an SFTP filesystem view, not complete POSIX parity with a native JuiceFS
mount. Ownership changes, extended attributes, cross-client POSIX file locking,
and the SFTP `fsync` and `statvfs` extensions are unsupported. Some handle-based
attribute updates are rejected. Directory creation uses the worker's default
mode. The client disables metadata caching and uses synchronous writes, but
network latency and application caching still affect collaboration.

Requests that reassert a file's exact existing owner/group are accepted as no-ops
on Unix workers, allowing macOS FSKit to finish creation. Actual ownership
changes remain rejected.

A locally mounted project carries the selected user's permissions. Local agents
that can access that directory share that access. Local commands are not inside
the server's Bubblewrap sandbox or cgroup. Run agents on the Linux worker for
isolated execution, or separately isolate local processes and give each agent
its own approved identity and mount.

## Verification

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
