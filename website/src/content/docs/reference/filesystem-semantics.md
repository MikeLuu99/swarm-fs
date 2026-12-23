---
title: Filesystem semantics
description: What the SFTP view supports, what it does not, and why.
---

swarm-fs exposes an SSHFS-mounted **SFTP filesystem view**, not complete POSIX parity with a native JuiceFS mount. The gateway's worker enforces grants on the server side regardless of local SSHFS options.

## Grants and paths

- The mountpoint must be an empty real directory.
- The export strips `/project`: `/project/frontend` becomes `frontend/` under the mount.
- The export includes only project grants. Runtime files, `/memory`, `/inputs`, `/work`, and `/output` are absent.
- The mounted root is read-only. Create files and directories inside a writable grant.
- The gateway hides a denied directory instead of showing it as empty or denied.
- The worker confines each granted directory with `os.Root`.

## Symlinks and links

| Operation | Support |
| --- | --- |
| Relative symlinks inside a grant | They work within the grant's sandbox view. |
| Absolute symlinks | Unsupported. |
| Symlinks escaping a grant | The runner rejects them at preparation and launch. |
| Cross-grant hard links | Unsupported. |
| Cross-grant renames | Unsupported. |
| Source or target path components containing symlinks | The runner rejects them. |

A read-only grant is a live view, not a snapshot. Updates from authorized writers remain visible.

## Rename behavior

gVisor shared mounts reject atomic no-replace rename (`renameat2(RENAME_NOREPLACE)`). SFTP v3 `Rename` therefore fails closed. Use the POSIX rename extension for ordinary replacement-style renames; SSHFS and Git use supported operations. No existence-check/rename fallback is used because another writer could create the destination in between. See the sandbox guide for backend compatibility.

## Unsupported features

- Ownership changes. On Unix workers, the gateway accepts requests that reassert a file's exact existing owner/group as no-ops. This lets macOS FSKit finish creation. The gateway still rejects actual changes.
- Extended attributes.
- Cross-client POSIX file locking.
- SFTP `fsync` and `statvfs` extensions.
- Some handle-based attribute updates.

Directory creation uses the worker's default mode. The client disables metadata caching and uses synchronous writes. Network latency and application caching still affect collaboration. Shared writes need coordination or a review/merge workflow.

## Sandbox-side semantics

Directory grants expose all objects within them. Keep service sockets, device nodes, and hard links to private data out of granted trees. A network namespace does not prevent communication through an exposed filesystem socket.

cgroups limit CPU, memory, and process counts, not persistent JuiceFS capacity. The gateway measures each native run's `/work` and `/output` and stops the run when it passes `Execution.MaxRunBytes`; writes to granted project directories are limited only by the volume's capacity. `RunRetentionSeconds` removes finished run directories. See [remote execution](/swarm-fs/agents/client/#run-retention-and-disk-limit).

:::note
For plugins that need richer filesystem behavior, a direct JuiceFS mount by a trusted process is outside this SFTP view and outside the role grants. Authorize such access separately.
:::
