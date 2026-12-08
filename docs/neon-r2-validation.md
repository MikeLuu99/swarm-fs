# Neon/R2 validation

This manual suite mounts the **existing Neon PostgreSQL + Cloudflare R2 development filesystem** in separate Linux containers. It does not format a volume, migrate metadata, rewrite connection settings, restart the live gateway, or inspect existing project files. It creates a random `swarm-validation-*` directory at the volume root and removes only that directory after the read phase. Normal JuiceFS trash/object-retention policies still apply.

## Independent provider measurements — 2026-12-06

The probes ran from an OrbStack arm64 Linux container on the development Mac.
Neon is in AWS `us-west-2`. The SQL probe used read-only transactions and
measured the configured pooled endpoint alongside the direct endpoint for the
same database. Each transaction sent `BEGIN READ ONLY`, `SELECT 1`, and
`ROLLBACK` as three successive requests. Connections were reused except for the
new TLS connection series. Neon was active during the run.

The R2 probe used the configured dev bucket over S3, with a reused client and
a fresh key for each PUT followed by GET. It verified each payload by checksum
and deleted all 56 probe objects, including warmups. The table gives the median
and nearest-rank p95 in milliseconds after three warmups per series. The SQL and
S3 probes bypassed JuiceFS, the gateway, and the on-disk cache.

| Operation | Samples | Median (ms) | p95 (ms) |
| --- | ---: | ---: | ---: |
| Neon pooled, `SELECT 1` | 30 | 47.6 | 53.1 |
| Neon direct, `SELECT 1` | 30 | 44.6 | 49.3 |
| Neon pooled, three-request read-only transaction | 30 | 136.3 | 152.1 |
| Neon direct, three-request read-only transaction | 30 | 136.8 | 146.9 |
| Neon pooled, new TLS connection and query | 12 | 342.0 | 363.8 |
| Neon direct, new TLS connection and query | 12 | 338.3 | 362.0 |
| R2, GET 4 KiB | 30 | 153.5 | 327.1 |
| R2, PUT 4 KiB | 30 | 286.4 | 388.7 |
| R2, GET 4 MiB to first byte | 20 | 190.4 | 291.0 |
| R2, GET 4 MiB to completion | 20 | 459.2 | 6981.5 |
| R2, PUT 4 MiB | 20 | 1065.2 | 1187.9 |

These numbers describe the development network path. The 4 MiB GET sample
shows that some transfers slowed after the first byte. It cannot identify
whether the delay was in the service or the network path. At 12 observations,
p95 equals the maximum. The SQL probe measures round trips and does not measure
the database work of a JuiceFS write transaction.

[Raw provider samples](benchmarks/2026-12-06-neon-r2-provider-latency-arm64/providers.json)

### Development volume regression run

The focused suite passed in 204 seconds for the two gateway backends. Both
rejected overlapping private storage on live SFTP sessions and preserved an
existing file when given a directory or named pipe as the upload source. The
structured pre-dispatch error tests passed in the mounted worker. PostgreSQL
port validation passed offline in the worker image, and the real endpoint
mounted successfully.

The 8 MiB persistence probe took 4.55 s to write, sync, and close. It took
1.27 s to read from a fresh client, which fetched all 8 MiB from R2 and matched
the checksum. The immediate warm read took 155 ms and fetched zero R2 bytes.
The suite removed its namespace and the live gateway stayed healthy.
[Raw persistence result](benchmarks/2026-12-06-neon-r2-provider-latency-arm64/persistence.json)

### Which changes to test first

1. **Place a gateway worker near Neon and reuse file sessions.** The two Neon
   endpoints were close in this run. A three-request transaction still took
   about 136 ms. Substantial savings are more likely to come from reducing the
   network distance and avoiding repeated session setup. Agent harnesses can
   batch operations with `WithFiles`. The gateway still checks authorization
   on each operation and ends obsolete sessions. [Neon region guidance](https://neon.com/docs/introduction/regions)
2. **Keep R2 and preserve the block cache for repeated reads.** Measure cold
   reads and write completion separately in a colocated worker. If cold reads
   still miss the latency target, compare the same workload with regional S3
   and keep the metadata engine fixed during the comparison. R2 location hints
   apply at bucket creation and are best effort. [R2 data location](https://developers.cloudflare.com/r2/reference/data-location/) · [JuiceFS caching](https://juicefs.com/docs/community/guide/cache/)
3. **Compare metadata engines only after controlling placement.** A nearby
   managed or self-hosted PostgreSQL is the simplest provider comparison under
   the current configuration. Colocated Redis is worth testing if directory and
   small-file workloads remain slow. Compare with equivalent durability and
   test namespace mutations as well as reads. A Redis migration can retain the
   object store, but needs a metadata migration and changes to the PostgreSQL-
   specific setup. Another object store needs its own data migration and a
   change to the R2-specific validation. [JuiceFS metadata benchmark](https://juicefs.com/docs/community/metadata_engines_benchmark/) · [Metadata backup and recovery](https://juicefs.com/docs/community/metadata_dump_load/)

### Batch reads from the OrbStack worker

Three warm 4 KiB file reads over gVisor took a median of **14.36 s** using
three separate SDK calls and **4.87 s** in one SFTP session. That is **66% less
elapsed time** for this workload. The test ran five measured pairs in
alternating order after one warmup pair. It measured session startup and reads
from the local OrbStack worker against Neon/R2. This is the baseline for a
worker in Oregon. [Raw batch samples](benchmarks/2026-12-06-neon-r2-batch-arm64/batch-reads.json)

## Measured latency — 2026-11-28

See the [December 6 Firecracker comparison](firecracker-latency.md) for
newer Neon/R2 measurements alongside Bubblewrap and gVisor.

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

Raw evidence: [bubblewrap.json](benchmarks/2026-11-28-neon-r2-arm64/bubblewrap.json), [gvisor.json](benchmarks/2026-11-28-neon-r2-arm64/gvisor.json), [persistence.json](benchmarks/2026-11-28-neon-r2-arm64/persistence.json), [environment.json](benchmarks/2026-11-28-neon-r2-arm64/environment.json).

## Run it

```sh
SWARM_BENCHMARK_DIR="$PWD/bin/neon-r2-validation" \
make test-neon-r2 REMOTE_STORAGE_CONFIG="$PWD/bin/local/storage.secret"
```

For the focused gateway regressions and fresh-client persistence check, set
`SWARM_REMOTE_SUITE=regressions`. It exercises cross-project policy rejection
on live SFTP sessions, upload source handling on both sandbox backends, and
structured CLI errors before dispatch. The full suite also runs the broader
sandbox and SSHFS checks and collects end-to-end latency samples.

Use `SWARM_REMOTE_SUITE=batch` to test CLI batch reads on both backends and
measure three separate SDK reads against a single authenticated SFTP session
with gVisor. For a region comparison, run the same command from a trusted
Linux worker in AWS `us-west-2` with Go, make, Docker, FUSE, and cgroup v2.
The command starts a disposable gateway with a loopback client and writes to
its own dev-volume namespace. Use the same private storage settings and record
the worker region alongside the public `batch-reads.json` and `persistence.json`.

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

The public JSON results are `bubblewrap.json`, `gvisor.json`, `batch-reads.json`, and `persistence.json`, depending on the suite. Review them before publishing. `*.private.log` files can contain provider addresses or mount diagnostics and must remain private. A failed or interrupted run may need its uniquely named test namespace reclaimed after confirming it belongs to that run.

## Compatibility

gVisor's shared gofer mounts still reject `RENAME_NOREPLACE`: SFTP v3 `Rename` fails closed, while the POSIX rename extension, SSHFS and Git are supported. The remote test checks the same distinction as the local suite. Networking, grant semantics, and resource enforcement are unchanged for remote storage.
