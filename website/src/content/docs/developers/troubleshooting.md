---
title: Revocation and troubleshooting
description: Connection lifecycle, revocation behavior, filesystem semantics, and common issues.
---

## Mount diagnostics

Run `swarm-fs doctor --mount` before connecting. On Linux, the CLI checks for
`fusermount3` and a `/dev/fuse` device. In a container, the host must expose that
device. The mount command prints SSHFS errors and returns a failure status when
it cannot mount.

On macOS, the default backend warns that macFUSE can require approval in
Privacy & Security and a restart. With `-backend fskit`, the CLI checks the
SSHFS version and warns about local caching. Reopen files after a permission
change and check write and close errors. If the FSKit extension is disabled,
enable macFUSE in System Settings under General → Login Items & Extensions →
File System Extensions. [macFUSE backends](https://github.com/macfuse/macfuse/wiki/FUSE-Backends)

## Revocation and connection lifecycle

The gateway re-reads the configuration when it authenticates a user. It re-reads the configuration every two seconds for active connections. Removing a key or project membership disconnects affected sessions and cancels their sandbox workers. Changing a user's membership or selected project policy has the same effect. An unreadable or invalid configuration disconnects active clients and rejects new authentication. After you edit a separate copy, replace the configuration file atomically.

Every connection expires after `MaxSessionSeconds`. This bounds each connection, not the lifetime of an approved SSH key. Changes to the listener, host key, connection cap, or runner provisioning require a gateway restart.

The CLI reconnects automatically on the same local mount after a policy change
or session expiry. Every reconnect reauthenticates the same SSH identity against
the current policy and creates a new sandbox view. Linux tests verify new grants,
removed directories, and read-only changes without a manual remount. FSKit uses
the managed-view handoff below. Revoked keys, revoked project membership, and invalid
policy reject reconnects; the server denies remote operations. If the same access is restored,
later operations can reconnect.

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


## Filesystem semantics

The server's read-only mounts enforce write restrictions. Local SSHFS options do not change those restrictions. The server also confines each granted directory with `os.Root`. Relative symlinks work within a grant. Absolute symlinks, symlinks that escape a grant, cross-grant hard links, and cross-grant renames are unsupported.

This is an SFTP filesystem view, not complete POSIX parity with a native JuiceFS mount. The following are unsupported:

- Ownership changes
- Extended attributes
- Cross-client POSIX file locking
- SFTP `fsync` and `statvfs` extensions
- Some handle-based attribute updates

Directory creation uses the worker's default mode. The client requests disabled metadata/file caches and uses synchronous writes. FSKit uses the managed-view handoff above. Network latency and application caching still affect collaboration.

On Unix workers, a request that restates a file's exact owner and group succeeds as a no-op. This lets macOS FSKit finish creation. Actual ownership changes remain rejected.

See the [full semantics reference](/swarm-fs/reference/filesystem-semantics/) for details.

## Agent boundaries

A locally mounted project carries the selected user's permissions. Local agents that can access that directory share that access. Local commands are not inside the server's gVisor sandbox or cgroup. Run agents on the Linux worker for isolated execution. Otherwise, isolate local processes separately. Give each agent its own approved identity and mount.

## Common issues

| Symptom | What to check |
| --- | --- |
| `sshfs` not found | Install the platform package and check `PATH`. |
| Kernel-extension approval prompt on macOS | For FSKit, pass `-backend fskit` explicitly. |
| `File system extension not enabled` | Enable macFUSE in General → Login Items & Extensions → File System Extensions. |
| FSKit requires SSHFS 3.7.7+ | Check which `sshfs` your `PATH` selects. |
| Previously listed folders appear empty | Upgrade SSHFS to 3.7.7+ and remount. |
| Permission denied creating at mount root | Work inside a granted writable directory. |
| `Resource busy` during unmount | Run `cd ~` in terminals that use the mount. Close files and editor windows. Retry a normal unmount. |
| Connection refused on localhost:2223 | Start OrbStack and run `make local-status` / `make local-up`. |
| Cloud services remain empty | Confirm which filesystem is mounted under the gateway's project `Root`. A demo can use the same project names with separate data. |

Connections expire at the configured session lifetime. The client reconnects if the same identity is still authorized. Ctrl-C in the foreground command also attempts a clean unmount. The client reports failed unmounts. Never delete the mountpoint to unmount it.

## Verification

| Client configuration verified | Coverage |
| --- | --- |
| Linux in the Debian test container | Automated JuiceFS/SSHFS mounts, Git operations, two-role boundaries, same-mount grant additions/removals, read-only changes, key/membership revocation and restoration, old-handle rejection, cancellation, and unmount for gVisor and Bubblewrap. |
| macOS 15.7.2, macFUSE 5.5.0, SSHFS 3.7.7, FSKit | Native repeated directory listings, mkdir, file write/readback, and cross-role read/write restrictions against the configured PostgreSQL/R2 volume. Managed authorization-view handoff is validated separately below. |

```sh
make test
make vet
make test-linux
```

The Linux test creates a disposable JuiceFS volume with SQLite metadata and local file objects. It loads no cloud credentials. Run it only in a disposable Docker VM or dedicated Linux worker.
