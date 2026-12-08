---
title: Configure the gateway
description: Generate a host key, configure users and projects, and start the SSH/SFTP gateway.
---

The gateway exposes a project through an authenticated SSH/SFTP service. The Linux worker mounts JuiceFS. It resolves the user's roles. It starts an SFTP worker inside a gVisor sandbox. SSHFS makes that view available as a local directory. PostgreSQL credentials and R2 keys stay on the worker.

This prototype uses administrator-approved SSH public keys. The [local admin dashboard](/swarm-fs/admin/dashboard/) manages keys, memberships, and directory roles through reviewed policy changes. Browser SSO, delegated administrators, and automatic client installation remain future work.

## Prerequisites

1. Follow the [storage guide](/swarm-fs/admin/storage/) to prepare the worker's JuiceFS mount. Use `--no-internal` and grant subdirectories, never the JuiceFS volume root.
2. Follow the [sandbox guide](/swarm-fs/agents/sandbox/#worker-requirements) to prepare a runtime, source directories, and a delegated cgroup v2 parent. The supplied `deploy/Dockerfile.runtime` includes `/usr/local/bin/anton-fs`, which supplies the SFTP worker.

## Create the host key and configuration

```sh
mkdir -p "$HOME/.config/anton-fs-server"
chmod 700 "$HOME/.config/anton-fs-server"
ssh-keygen -t ed25519 -N '' \
  -f "$HOME/.config/anton-fs-server/ssh_host_ed25519_key"
cp config/gateway.example.json "$HOME/.config/anton-fs-server/gateway.json"
chmod 600 "$HOME/.config/anton-fs-server/gateway.json"
```

Keep the private host key readable only by the service account. Distribute its `.pub` file to developers through a trusted company channel. Clients pin this key. Clients do not trust an unauthenticated first connection.

## Edit the configuration

| Field | Meaning |
| --- | --- |
| `Listen` | SSH listener. The example binds only to localhost. |
| `HostKeyFile` | Absolute path to the private host key just generated |
| `WorkerExecutable` | Executable **inside the sandbox runtime**, normally `/usr/local/bin/anton-fs` |
| `MaxSessionSeconds` | Maximum connection lifetime, from 1 to 86400 seconds |
| `MaxConnections` | Maximum concurrent SSH connections, including handshakes |
| `MaxConnectionsPerIdentity` | Optional cap on connections per user; omit to apply only `MaxConnections` |
| `RunRetentionSeconds` | Optional. Removes finished native run directories older than this age; must exceed `MaxSessionSeconds`. Omit to retain every run. |
| `Runner` | Runner type, trusted executable, and delegated cgroup parent |
| `Users` | Approved public keys and project-to-role memberships |
| `Projects` | Worker paths, runtime, resource limits, and role grants for each project |

Replace both example public-key placeholders with the developers' actual `.pub` contents. Remove unused users. Use ordinary SSH public keys without `authorized_keys` options or certificates. `Projects` policies must not contain `Agents`. The gateway derives that mapping from the authenticated user's membership.

User and project names may contain letters, digits, underscores, and hyphens. They must start with a letter or digit. They are limited to 64 characters.

The example grants Alice read/write access to frontend. It grants Bob read-only access to frontend and read/write access to backend. A user's project membership can assign multiple roles. The existing policy validation rejects conflicting grants.

Set the source and runtime paths and the cgroup parent for the worker. When the worker is ready, change `Listen` to an address on the company's private network. Then start the gateway as the trusted controller account:

```sh
make build
bin/swarm-fs serve -config "$HOME/.config/anton-fs-server/gateway.json"
```

The service speaks SSH, not HTTP. It accepts project discovery, scoped SFTP, board RPC, and explicitly enabled structured remote gVisor execution. SSH shells, unstructured command strings, forwarding, PTYs, and agent forwarding are rejected. See [mount-free clients and execution](/swarm-fs/agents/client/). The worker uses the controller's existing POSIX access to JuiceFS. It does not impersonate a developer's host UID.

:::note
The worker image also contains the gateway binary. Before you use the image as a server, provision FUSE, namespaces, and cgroup delegation. The default container command still only checks storage settings.
:::

## Configuration lifecycle

The gateway re-reads the configuration when it authenticates a user and every
two seconds for active connections. It also checks key and membership before
accepting a new SSH session channel and rechecks grants before starting a file
worker. Removing the active key or changing grants
for the selected project disconnects affected file sessions. Membership changes
in a different project and execution settings leave valid file sessions active.
Changes to execution permission or limits also cancel affected native runs.
An unreadable or invalid configuration disconnects active clients and rejects
new authentication. After editing a separate copy, replace the file atomically.

Every connection expires after `MaxSessionSeconds`. Changes to the listener, host key, connection cap, or runner provisioning require a gateway restart. `MaxConnectionsPerIdentity` is read when each connection authenticates, so a change applies to new connections without a restart. For host key rotation, distribute the new public pin over a trusted channel before restarting. Users then sign in with the new pin and recreate any existing mounts.

The CLI reconnects automatically on the same local mount after a policy change
or session expiry. Every reconnect reauthenticates the same SSH identity against
the current policy and creates a new sandbox view. Linux tests verify new grants,
removed directories, and read-only changes without a manual remount. FSKit uses
the managed-view handoff below. Revoked keys, revoked project membership, and invalid
policy reject reconnects; the server denies remote operations. If the same access is restored,
later operations can reconnect.

The gateway checks the current policy before forwarding each complete SFTP
request. An obsolete worker connection closes without receiving the new request.
The policy watcher also closes idle connections. Operations admitted before
the change can still be in flight during cancellation.

Close and reopen file and directory handles from the old connection. Interrupted
reads or writes can fail and are not replayed; applications must check write and
close errors. Reconnection occurs on filesystem activity and may take longer if
the network is unavailable. SSHFS is configured with disabled directory/metadata
caches, `direct_io` to bypass kernel file-data caching, `no_readahead`, and
synchronous writes. Whether the backend honors these controls is platform-dependent.
Metadata timeouts alone do not prevent cached handles from satisfying I/O after
remote revocation. Direct I/O adds network round trips and can limit `mmap`;
test applications that depend on it. The shared JuiceFS worker cache remains
enabled. Revocation cannot retract bytes already cached by an
application or copied locally. See the [SSHFS reconnect documentation](https://github.com/libfuse/sshfs/blob/master/sshfs.rst).

After rebuilding with `make build`, mounts started by an older CLI need one clean
unmount/mount to enable reconnect. Later authorization changes need no remount
on the verified Linux backend.
Changing a profile's pinned host key or identity file still requires a new mount.
This prototype uses SSH keys for both people and agents; bearer tokens remain
future work.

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


Session logs record the developer, project, public-key fingerprint, run directory, and execution failures. They are not a per-file audit trail. Revocation cannot retract bytes already read or copied to a laptop.

## Hand off to developers

Give each developer the gateway address, that developer's username, project access, and the gateway **host public key**. Each developer supplies an approved SSH public key. That developer's private key stays on the laptop. Point the developer to the [mount guide](/swarm-fs/developers/mount/) and the [Linux](/swarm-fs/developers/linux/) or [macOS](/swarm-fs/developers/macos/) client setup.

For hosted options, see [local Docker / OrbStack](/swarm-fs/admin/local-docker/) or [Fly.io deployment](/swarm-fs/admin/fly/).
