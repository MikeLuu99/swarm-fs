---
title: Revocation and troubleshooting
description: Connection lifecycle, revocation behavior, filesystem semantics, and common issues.
---

## Revocation and connection lifecycle

The gateway re-reads the configuration when it authenticates a user. It re-reads the configuration every two seconds for active connections. Removing a key or project membership disconnects affected sessions and cancels their sandbox workers. Changing a user's membership or selected project policy has the same effect. An unreadable or invalid configuration disconnects active clients and rejects new authentication. After you edit a separate copy, replace the configuration file atomically.

Every connection expires after `MaxSessionSeconds`. An approved key can establish a new connection afterward. This is a bounded session, not an expiring SSH key. The client does not reconnect automatically. After expiry or a permission change, unmount and mount again. Changes to the listener, host key, connection cap, or runner provisioning require a gateway restart.

:::danger[Revocation has limits]
Session logs are not a per-file audit trail. Revocation cannot retract bytes that a user already read or copied to a laptop. The controller owns retention of run directories.
:::

## Filesystem semantics

The server's read-only mounts enforce write restrictions. Local SSHFS options do not change those restrictions. The server also confines each granted directory with `os.Root`. Relative symlinks work within a grant. Absolute symlinks, symlinks that escape a grant, cross-grant hard links, and cross-grant renames are unsupported.

This is an SFTP filesystem view, not complete POSIX parity with a native JuiceFS mount. The following are unsupported:

- Ownership changes
- Extended attributes
- Cross-client POSIX file locking
- SFTP `fsync` and `statvfs` extensions
- Some handle-based attribute updates

Directory creation uses the worker's default mode. The client disables metadata caching. It uses synchronous writes. Network latency and application caching still affect collaboration.

On Unix workers, a request that restates a file's exact owner and group succeeds as a no-op. This lets macOS FSKit finish creation. Actual ownership changes remain rejected.

See the [full semantics reference](/swarm-file-system/reference/filesystem-semantics/) for details.

## Agent boundaries

A locally mounted project carries the selected user's permissions. Local agents that can access that directory share that access. Local commands are not inside the server's Bubblewrap sandbox or cgroup. Run agents on the Linux worker for isolated execution. Otherwise, isolate local processes separately. Give each agent its own approved identity and mount.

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

Connections expire at the configured session lifetime. After expiry, unmount and mount again. Ctrl-C in the foreground command also attempts a clean unmount. The client reports failed unmounts. Never delete the mountpoint to unmount it.

## Verification

| Client configuration verified | Coverage |
| --- | --- |
| Linux in the Debian test container | Automated JuiceFS/SSHFS mounts, Git operations, two-role boundaries, revocation, cancellation, and unmount. |
| macOS 15.7.2, macFUSE 5.5.0, SSHFS 3.7.7, FSKit | Native repeated directory listings, mkdir, file write/readback, and cross-role read/write restrictions against the configured PostgreSQL/R2 volume. |

```sh
make test
make vet
make test-linux
```

The Linux test creates a disposable JuiceFS volume with SQLite metadata and local file objects. It loads no cloud credentials. Run it only in a disposable Docker VM or dedicated Linux worker.
