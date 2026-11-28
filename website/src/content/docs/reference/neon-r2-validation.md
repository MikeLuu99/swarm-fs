---
title: Neon and R2 validation
description: Manual remote-storage boundary tests, latency measurement, and fresh-client R2 persistence checks.
---

This manual suite mounts the **existing Neon PostgreSQL + Cloudflare R2 development filesystem** in separate Linux containers. It does not format a volume, migrate metadata, rewrite connection settings, restart the live gateway, or inspect existing project files. It creates a random `swarm-validation-*` directory at the volume root and removes only that directory after the read phase. Normal JuiceFS trash/object-retention policies still apply.

## Measured latency — 2026-11-28

Apple M4, native arm64 OrbStack Linux, the same pinned runsc/JuiceFS versions as the local report. Real Neon PostgreSQL metadata and Cloudflare R2 objects; 3 warmups and **30 measured observations per operation per backend**. Values below are **median / p95 in milliseconds**.

| Operation | Bubblewrap median / p95 | gVisor median / p95 |
| --- | ---: | ---: |
| Task prepare → execute → cleanup | 6168.490 / 6476.263 | 7049.152 / 7370.958 |
| SSH + SFTP session open/close | 2862.922 / 3107.316 | 3787.856 / 4057.102 |
| Stat in an open SFTP session | 0.181 / 2.331 | 0.254 / 2.232 |
| Open/read/close 4 KiB | 50.708 / 97.593 | 55.480 / 101.002 |
| Create/write/close/rename/delete 4 KiB | 2071.713 / 2203.742 | 2545.070 / 2741.193 |

The gVisor median task lifecycle is **0.881 seconds (14.3%)** longer here; session open/close adds **0.925 seconds (32.3%)**, cached 4 KiB read adds **4.77 ms (9.4%)**, and write/rename/delete adds **0.473 seconds (22.8%)**. These are observed differences between sequential runs, including provider/network variation, rather than an isolated measurement of CPU or syscall overhead.

Absolute times are much higher than with local SQLite/file objects: task setup includes trusted path validation, directory creation, and cleanup against the remote filesystem. Reusing an already-open session avoids repeating that setup. The data supports investigating metadata/network round trips before attributing the whole latency to the sandbox; exact attribution requires separate profiling. Backends were not interleaved, and no production contention, cold Neon wakeup, large-file sandbox throughput, or WAN SSH client was benchmarked.

## Remote persistence result

All checks passed against the configured development volume. The combined sandbox boundary suite took **226.09 s**, and the SSH/SFTP, actual SSHFS/Git, and latency suite took **1355.83 s**. Both backends passed grants, private state, revocation, cancellation, resource enforcement and cgroup cleanup; gVisor also passed controller SIGKILL. The no-replace rename compatibility limit remains explicitly tested.

A separate **8 MiB** random-payload probe reported these **single observations**, outside the task sandbox:

| Check | Result |
| --- | ---: |
| Write, sync and close | 4.585 s |
| Read after container replacement, with empty payload caches | 1.101 s |
| R2 object GET byte delta during that read | 8,519,680 bytes |
| Immediate warm read | 137.863 ms |
| Additional R2 object GET bytes on warm read | 0 |

SHA-256 matched across containers: `5fb1046accd48c140d014b5c119cac6b43f301118b8d51cd516947594911ce90`. The payload contained 8,388,608 bytes; the GET counter records actual backend transfer bytes, which can exceed the payload size. This proves the read did not come solely from the first client's caches.

The owned test namespace was removed and its absence verified through the original gateway's mount. The original gateway stayed healthy. Existing project data, roles, connection settings and volume format were unchanged. Ordinary JuiceFS trash/object retention can retain deleted test chunks until normal cleanup.

Raw evidence: [bubblewrap.json](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/benchmarks/2026-11-28-neon-r2-arm64/bubblewrap.json), [gvisor.json](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/benchmarks/2026-11-28-neon-r2-arm64/gvisor.json), [persistence.json](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/benchmarks/2026-11-28-neon-r2-arm64/persistence.json), [environment.json](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/benchmarks/2026-11-28-neon-r2-arm64/environment.json).

## Run it

```sh
SWARM_BENCHMARK_DIR="$PWD/bin/neon-r2-validation" \
make test-neon-r2 REMOTE_STORAGE_CONFIG="$PWD/bin/local/storage.secret"
```

`REMOTE_STORAGE_CONFIG` is a trusted private shell configuration file. It needs the existing password-free `META_URL`, separate `META_PASSWORD`, `R2_ENDPOINT`, and `R2_BUCKET`. The default is `bin/local/storage.secret` from this checkout’s local deployment. For a CLI deployment elsewhere, supply its private `storage.secret` path explicitly. R2 access credentials come from the existing volume's metadata. The mount validates that its format matches the configured R2 bucket and that internal JuiceFS controls are disabled.

This target deliberately uses network access for the trusted JuiceFS client; both task backends keep their own network namespaces and disabled networking. The suite verifies that database and object credentials are absent from task environments. Do not add this target to ordinary CI or point it at a production volume.

The isolated cloud client uses a 64 MiB read cache, 16 MiB buffer, disabled readahead/prefetch, `writeback=false`, and `open-cache=0`. Task budgets are identical for both backends: 512 MiB, 256 host tasks, and one CPU. SSH/SFTP clients run on container loopback; the measurements include the worker-to-Neon/R2 network path, rather than a WAN connection between the mounting client and gateway.

## Checks and measurements

1. Verify the configured Neon metadata URL and active mount's R2 format without printing connection strings or credentials. Write, sync and close a random 8 MiB payload and save its SHA-256.
2. Run both Bubblewrap and gVisor through the same two-agent RBAC, shell/filesystem, read-only denial, escape, resource-limit, cancellation, descendant-cleanup and failure tests. gVisor also checks controller SIGKILL.
3. Exercise SSH/SFTP and real SSHFS, private state across reconnects, shared reads, Git, revocation and cleanup. Measure the same five latency operations as the local report: 3 warmups and 30 samples per backend/operation, reporting median and nearest-rank p95.
4. Unmount and destroy that container. A second container mounts the same volume with **empty process, kernel/FUSE and disk caches**. Read the payload, verify its checksum, and require at least 8 MiB of object GET traffic in JuiceFS metrics. Read it again and require no additional object GET bytes.
5. Remove the owned test namespace and unmount. The live gateway remains running.

Mount validation and ownership checks warm some directory metadata before readback. “Fresh” refers to a new client and empty payload caches, not a cold Neon database.

Fresh-client persistence timings are single observations on the trusted JuiceFS client, outside the task sandbox. Warm 4 KiB SFTP reads measure cache-assisted operations rather than a new R2 GET per sample. Write timings include close and metadata operations; only the separate persistence probe explicitly performs sync and a fresh-client R2 readback.

The remote suite uses bounded deadlines suitable for network I/O: 60 seconds for the multi-command filesystem case, at least 30 seconds for other task execution contexts, 10 minutes for the shell boundary suite, and 30 minutes for the SFTP/latency suite. The fresh-client phases each have a 3-minute test deadline; mount attempts are capped at 90 seconds and cleanup is bounded. Local test deadlines are unchanged. Benchmark task lifecycle execution has a 30-second remote deadline after policy preparation; its preparation and directory removal remain inside the measured operation and the overall suite deadline.

Only `bubblewrap.json`, `gvisor.json`, and `persistence.json` are suitable for publishing after review. `*.private.log` files can contain provider addresses or mount diagnostics and must remain private. The published harness source and numeric/checksum results contain no storage passwords or object keys. A failed/interrupted run may need its uniquely named test namespace reclaimed after confirming it belongs to that run.

## Compatibility

gVisor's shared gofer mounts still reject `RENAME_NOREPLACE`: SFTP v3 `Rename` fails closed, while the POSIX rename extension, SSHFS and Git are supported. The remote test checks the same distinction as the local suite. Networking, grant semantics, and resource enforcement are unchanged for remote storage.
