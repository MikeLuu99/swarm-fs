---
title: gVisor latency report
description: Reproducible local Bubblewrap and gVisor measurements, boundary validation, and limitations.
---

Measured on **2026-11-28**, Apple M4, macOS 15.7.2, native arm64 OrbStack Linux `7.2.12-orbstack-00394-gbecdd6130068`, Docker 29.8.2. The VM exposes 10 CPUs. Tests used gVisor **release-20261123.1**, systrap, and Debian Bubblewrap **0.8.0-2+deb12u1**, with Go 1.26.1-built workers and pinned upstream JuiceFS `e942619d8d66`.

These measurements use a **real JuiceFS/FUSE mount with disposable SQLite metadata and local file object storage**. They measure sandbox and gateway overhead with warm caches. They do **not** measure Neon/R2 latency, WAN access, a cold image/VM, large-file throughput, production load, or remote write durability. The live development filesystem was not modified.

## Results

Values are **median / p95 in milliseconds**, with 3 warmups followed by **30 samples per operation per backend**. p95 uses nearest rank. Each sandbox has the same 512 MiB memory limit, 256 host-task limit, and one-CPU quota; runtime startup is included in those limits. Two authorized SFTP sessions remain open during each backend's measurements.

| Operation | Bubblewrap median / p95 | gVisor median / p95 |
| --- | ---: | ---: |
| Task prepare → execute → cleanup | 5.816 / 18.869 | 46.343 / 54.786 |
| SSH + SFTP session open/close | 6.498 / 15.752 | 42.744 / 54.172 |
| Stat in an open SFTP session | 0.043 / 3.016 | 0.055 / 0.148 |
| Open/read/close 4 KiB | 4.878 / 11.215 | 5.714 / 13.090 |
| Create/write/close/rename/delete 4 KiB | 3.438 / 8.796 | 3.734 / 9.586 |

The median complete task lifecycle adds **40.5 ms** (about **8.0×**) with gVisor in this run. Session open/close adds **36.2 ms**. Reusing a mounted connection amortizes startup: the measured median 4 KiB read adds **0.84 ms** and write/rename/delete adds **0.30 ms**. Stat medians remain below 0.1 ms. Do not interpret the lower gVisor stat p95 as a speed advantage: the developer VM has scheduler/cache noise, and 30 observations give a coarse tail estimate.

Cancellation through completed cgroup cleanup took **0.268 ms** for Bubblewrap and **11.977 ms** for gVisor in the boundary test. Those are **single observations**, not median/p95 estimates. Both stopped descendants and reclaimed the cgroup. Controller SIGKILL also stopped the gVisor runtime and its task; the test reclaimed the abandoned group.

## What was tested

- Two concurrent identities with different read/write grants; hidden data, read-only denials, symlink escapes, subprocesses, host network denial, namespace/mount changes, memory and process exhaustion, cancellation, normal-exit cleanup, and failed execution.
- Actual SSH/SFTP and SSHFS mounts: private state across reconnects, shared reads, writable paths, Git init/add/commit/status, local ownership mapping, revocation of an open handle, unmount/cancellation, and no leftover task cgroups.
- gVisor controller SIGKILL and a built hosted image's FUSE/gVisor/cgroup/clone3 preflight, using a separate delegated test parent.
- JuiceFS cache cold fetch, warm reuse after container recreation, cache-loss recovery, disk-pressure recovery, and identical content hashes.

The pinned gVisor release rejects `renameat2(RENAME_NOREPLACE)` on shared gofer mounts. The suite verifies that SFTP v3 `Rename` fails without moving the source or creating the destination; it uses `PosixRename` for ordinary replacement-style renames and SSHFS/Git. There is no unsafe no-replace emulation. Review this compatibility constraint before switching an existing worker.

## Reproduce

```sh
make test vet lint test-deploy
SWARM_BENCHMARK_DIR="$PWD/bin/sandbox-latency" make test-linux
```

Use a disposable Linux Docker VM; the boundary suite needs privileged FUSE and cgroup access. It loads no cloud secrets. Runtime bundles and test volumes are temporary. Test deadlines bound failures; latency values are reported without timing thresholds. CI retains the two raw JSON files as the `sandbox-latency` artifact when its runner can execute.

`task_lifecycle_ms` includes policy preparation, launching the static filesystem worker with stdin at EOF, process exit, cgroup cleanup, and run-directory removal. `session_open_close_ms` includes SSH authentication, the SFTP handshake, and client close, but does not wait for asynchronous server cgroup removal. File-operation samples use an existing SFTP connection. Read includes open/read-to-EOF/close and verifies bytes. Write includes create/write/close/POSIX-rename/delete; it does not issue a remote object-store durability probe. Backends run sequentially, Bubblewrap first, with a fresh project directory and warmups for each.

Raw observations and environment details: [bubblewrap.json](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/benchmarks/2026-11-28-orbstack-arm64/bubblewrap.json), [gvisor.json](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/benchmarks/2026-11-28-orbstack-arm64/gvisor.json), [environment.json](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/benchmarks/2026-11-28-orbstack-arm64/environment.json).

For an operational decision, repeat on the intended Linux worker with representative Neon/R2 data, dependency installs, concurrent agents, larger files, and end-to-end model/tool workloads. This local result supports a startup-overhead comparison, not a production capacity or pricing claim.

Follow-up: [Neon/R2 validation and remote latency measurements](/swarm-fs/reference/neon-r2-validation/).
