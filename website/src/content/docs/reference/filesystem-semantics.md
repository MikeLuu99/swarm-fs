---
title: Filesystem semantics
description: What the SFTP view supports, what it does not, and why.
---

swarm-file-system exposes an SSHFS-mounted **SFTP filesystem view**, not complete POSIX parity with a native JuiceFS mount. The gateway's worker enforces grants on the server side regardless of local SSHFS options.

## Grants and paths

- The mountpoint must be an empty real directory.
- The export strips `/project`: `/project/frontend` becomes `frontend/` under the mount.
- Only project grants are exported. Runtime files, `/memory`, `/inputs`, `/work`, and `/output` are absent.
- The mounted root is read-only. Create files and directories inside a writable grant.
- A denied directory is hidden rather than shown as empty or denied.
- Each granted directory is confined with `os.Root`.

## Symlinks and links

| Operation | Support |
| --- | --- |
| Relative symlinks inside a grant | Work within the grant's sandbox view. |
| Absolute symlinks | Unsupported. |
| Symlinks escaping a grant | Rejected at preparation and launch. |
| Cross-grant hard links | Unsupported. |
| Cross-grant renames | Unsupported. |
| Source or target path components containing symlinks | Rejected. |

A read-only grant is a live view, not a snapshot. Updates from authorized writers remain visible.

## Unsupported features

- Ownership changes. Requests that reassert a file's exact existing owner/group are accepted as no-ops on Unix workers so macOS FSKit can finish creation; actual changes remain rejected.
- Extended attributes.
- Cross-client POSIX file locking.
- SFTP `fsync` and `statvfs` extensions.
- Some handle-based attribute updates.

Directory creation uses the worker's default mode. The client disables metadata caching and uses synchronous writes, but network latency and application caching still affect collaboration. Shared writes need coordination or a review/merge workflow.

## Sandbox-side semantics

Directory grants expose all objects within them. Keep service sockets, device nodes, and hard links to private data out of granted trees, because a network namespace does not prevent communication through an exposed filesystem socket.

Disk usage and captured output storage need controller-side quotas. cgroups limit CPU, memory, and process counts, not persistent JuiceFS capacity. Retention of run directories is owned by the controller.

:::note
For plugins that need richer filesystem behavior, a direct JuiceFS mount by a trusted process is outside this SFTP view and outside the role grants. Such access must be authorized separately.
:::
