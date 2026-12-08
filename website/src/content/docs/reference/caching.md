---
title: Caching and performance
description: Persistent worker read-cache setup, budgets, validation, and future caching milestones.
---

Caching is **milestone 1.1**, after the CLI baseline and before the application
SDK. Persistent worker read caching and explicit budgets are implemented.
Authorized warmup jobs, UI status, client caching, and shared caching across
workers remain planned. Broader workload benchmarks are still needed.

## Read path

```mermaid
flowchart TB
  accTitle: Authorized file reads and the worker cache
  accDescr: A task can read only through its granted filesystem view. JuiceFS uses cached metadata and data when available, fetches missing metadata from PostgreSQL and missing blocks from R2, and may admit fetched blocks to the worker read cache outside task mounts.
  View["Authorized filesystem view"] --> Read["Host JuiceFS read"]
  Read -->|Metadata lookup as needed| Meta[("PostgreSQL metadata")]
  Read --> Hit{"Required data already cached?"}
  Hit -->|Yes| Return["Return file data through the granted view"]
  Hit -->|No| Fetch["Fetch missing blocks from R2"]
  Fetch --> Return
  Fetch -->|Eligible blocks| Cache[("Worker read cache outside task mounts")]
  Cache -.->|Serve later reads| Hit
```

Cache hits reuse data after the filesystem view has been authorized. They do not grant access to another role’s files. Kernel and application caches may satisfy a read earlier than the worker block cache shown here. Cache admission and eviction depend on the configured budgets.

## Enable the worker read cache

New `host init` deployments automatically use a dedicated named Docker volume at
`/var/cache/anton-fs`. To opt an existing CLI-managed deployment into persistence:

```sh
make build
bin/swarm-fs host up --cache
```

This explicitly recreates the worker and can disconnect existing mounts. The
volume is named `swarm-cache-<deployment namespace>`; repeated starts reuse it,
and `host down` retains it. It is separate from the board's SQLite volume.
Custom cache paths or conflicting mounts are refused rather than replaced.
The previous container's ephemeral cache is not migrated; reads refill the new
cache. The command does not format storage or change the R2/PostgreSQL volume.

For new deployments, set budgets in `.env` before initialization. For existing
ones, edit only these keys in the private deployment's `storage.secret`, then
restart with `host up`. Editing the original `.env` does not update an existing
private copy. An updated worker image uses these defaults when keys are omitted:

| Setting | Default | Meaning |
| --- | --- | --- |
| `JUICEFS_CACHE_SIZE_MB` | `1024` | Disk read-cache target in MiB; `0` disables this disk cache. |
| `JUICEFS_CACHE_FREE_SPACE_RATIO` | `0.2` | Reserve 20% free space on the underlying cache filesystem. |
| `JUICEFS_BUFFER_SIZE_MB` | `64` | JuiceFS shared read/write buffer budget in MiB. |
| `JUICEFS_MAX_READAHEAD_MB` | `8` | Maximum readahead per read session in MiB; `0` disables it. |
| `JUICEFS_PREFETCH` | `1` | Concurrent block prefetch; `0` disables it. |

Integer settings accept nonnegative decimal values (up to nine digits). The
buffer must be positive; readahead must not exceed it; prefetch is capped at 64.
The free-space ratio must be strictly between zero and one, with at most six
decimal places. These are conservative prototype defaults, not workload-tuned
performance recommendations. The helper validates settings before starting a mount.
During `host init` and cache opt-in, the CLI identifies the invalid setting
without printing its value.

Disk cache limits are upstream admission/eviction targets and can temporarily
overshoot; they are not filesystem quotas. The buffer is not a cap on the whole
worker's RSS or kernel page cache. Keep cache storage outside agent grants and
apply whole-worker limits separately from task cgroups.

The mount explicitly sets `--writeback=false --open-cache=0`. Cached blocks are
reusable read data, rather than pending durable writes. Existing SSHFS freshness
settings and RBAC enforcement stay in place. Standalone `storage.sh` and Fly
workers receive the same budgets; persistence outside local Docker requires an
operator-provisioned cache disk/volume. The legacy `make local-up` Compose file
also mounts a dedicated retained read-cache volume.

## What Archil does

Archil documents two distinct layers: a per-mount memory cache and a shared server
cache. The latter stores committed writes redundantly across Availability Zones
before `fsync` returns, then synchronizes them to object storage. That makes it a
durability service as well as a read accelerator; an ordinary local cache does
not provide the same guarantee. See [Archil architecture](https://docs.archil.com/details/architecture).

Its client caches file contents and metadata. It exposes cache size limits,
prefetching, sequential readahead, expiration settings, and explicit invalidation.
Prefetch can target either a mounted client's memory or the shared service via an
API. These are useful product controls to adapt. See
[Archil client caching](https://docs.archil.com/details/caching).

Freshness is separate from durability. Current Archil documentation says opening
a file revalidates its contents (client v0.8.29+), while attributes can remain
cached for 30 seconds and directory listings for five minutes. A writer must get
its changes to the service, and a reader must stop using older cached state,
before a handoff is visible. See [Archil consistency](https://docs.archil.com/details/consistency).

This is a comparison of documented behavior, not a source-level audit of Archil's
implementation. Vendor latency and durability claims are not measurements or
guarantees for swarm-fs.

## What we already have

Applications reach the RBAC gateway through SSHFS/SFTP. The isolated worker
accesses the JuiceFS mount, which handles PostgreSQL metadata and reads R2 file
blocks through its worker-side cache.


- `scripts/storage.sh` configures the read cache and resource budgets using the
  settings above, preserving `--no-internal` and disabled writeback.
- New generated deployments persist the cache through container recreation;
  older deployments opt in with `host up --cache`.
- SSHFS uses `cache=no`, zero attribute/entry/negative-entry timeouts,
  `direct_io`, `no_readahead`, and synchronous writes. Client file-data caching
  is requested disabled so handles reach current authorization. Linux tests
  verify this behavior. macOS FSKit uses a fresh revision-bound namespace and
  atomically switches the public path after authorization changes; see
  [managed FSKit views](/swarm-fs/developers/troubleshooting/#macos-fskit-managed-authorization-views).
  Cache controls alone do not provide FSKit coherence, and open handles retain
  their prior view.
  Direct I/O costs network round trips and can limit memory-mapped I/O. It does not
  disable the worker's JuiceFS cache or copies already held by applications.
- Mounts reconnect after policy changes and session expiry, authenticating again
  against current policy. Old handles must be reopened. Revoked keys and
  membership deny reconnects; interrupted writes are not replayed.
- Cache directories stay outside all granted mounts. The worker's JuiceFS
  process and its buffers are outside individual task cgroups.

JuiceFS already supplies block caching, readahead, prefetch, cache capacity and
free-space controls. It uses new block IDs for modified contents; metadata still
has to identify the current blocks. Enabling its open metadata cache changes
freshness semantics. Its optional writeback mode can lose pending data if the
local cache is lost before upload. See the
[JuiceFS cache guide](https://juicefs.com/docs/community/guide/cache/).

**A worker cache hit still crosses SSH from a laptop.** It reduces repeated R2
fetches, not the network round trip for each filesystem operation. Small-file
workloads need separate latency measurements from model or dataset streaming.

## Distributed caching: edition boundary

Our pinned Community Edition binary supports `--cache-dir` and `--cache-size`,
but not `--cache-group`, `--no-sharing`, or `--second-group` (checked against its
mount help). The cache implementation here configures upstream JuiceFS; it does
not introduce a second storage engine. All agents using one worker already share
that worker's single JuiceFS mount and its cache.

Native cache groups are a Cloud Service/Enterprise feature; dedicated clusters
are [explicitly unavailable in Community Edition](https://juicefs.com/docs/csi/guide/cache/#dedicated-cache-cluster).
They use consistent hashing to locate blocks on peers, metadata-backed discovery,
and object-storage reads on misses or peer failure. Stable dedicated cache nodes
can serve clients that do not contribute cache. See
[distributed cache architecture](https://juicefs.com/docs/cloud/guide/distributed-cache/).
That service's listeners have no authentication, so keep them on the trusted
worker network, outside agent access. Cache membership does not enforce directory
RBAC. Assess metadata/storage compatibility and `--no-internal` before changing
editions; no existing volume is migrated by this implementation.

Community Edition also documents [NFS/SMB shared cache directories](https://juicefs.com/docs/community/guide/cache/#shared-folders).
This adds a file-server/network dependency; a hung shared mount can stall reads.
For the current single-worker prototype, use the shared local SSD/Docker cache.
Evaluate cross-worker caching when there are multiple storage workers to benefit.

## Delivery order

| Stage | Planned work | Completion evidence |
| --- | --- | --- |
| C1 — worker cache implemented; workload benchmarks pending | Bound and persist the existing worker read cache; configure disk capacity, minimum free space, buffers, and readahead. | Lower R2 bytes/requests on repeated reads; warm cache survives container recreation; correctness tests pass. |
| C2 | Add authorized warmup jobs and admin cache status. | Only granted files can be warmed; jobs have byte/concurrency/deadline limits, cancellation, and reported completion. |
| C3 | Define measured profiles for collaborative edits and immutable training inputs. | Two agents see changed files and new directory entries within each profile's documented freshness behavior. |
| C4 | Evaluate client data caching and refresh/handoff controls through the SDK or a richer mount protocol. | Remote latency improves; content versions, reconnects, identity changes, and revocation tests pass. |
| C5 — later | Evaluate cache sharing across multiple workers. | Shared-cache gains exceed operational cost; worker failure and recovery behavior are documented and tested. |

C1 uses upstream JuiceFS configuration and a dedicated local
SSD/Docker volume. It needs no new Redis service or custom JuiceFS storage engine.
Only clean read data is disposable. Keep asynchronous writeback out of this first
milestone; replicating dirty writes safely would require recovery, durable commit,
and failure-handling machinery beyond a read cache.

For C2, start with bounded reads through the existing authorized filesystem view.
The pinned upstream [`warmup` implementation](https://github.com/juicedata/juicefs/blob/e942619d8d66/cmd/warmup.go)
uses the JuiceFS control interface. Evaluate compatibility with `--no-internal`
separately. Never expose controls or the mount root to make warmup work. Cache
status must come from trusted worker instrumentation, outside agent views.

Profiles must not simply increase every TTL. Collaborative code, checkpoints,
and board-driven handoffs favor freshness; immutable, versioned datasets can
favor reuse. Prefetching beyond the useful working set wastes bandwidth and can
evict useful blocks. Warmup success means data is available in cache at that
point; it does not promise permanent residency.

C4 also needs defined cache namespaces for server identity, project, authenticated
identity, policy/session, and content version. Cached bytes do not grant new
permissions. Specify disconnect, invalidation, and revocation semantics before
enabling local reuse. Data a user already copied cannot be recalled.

## Validation and budgets

Measure cold and warm runs for repository traversals, repeated small-file reads,
three-agent artifact handoffs, and sequential/sparse training-data access.
Report p50/p95/p99 latency, throughput, R2 request counts and bytes, metadata
queries, memory, disk use, and evictions. Separate laptop-to-gateway latency from
worker-to-storage latency. Tune the initial defaults after collecting representative workload baselines.

Use disposable fixtures for cold-cache and cache-loss tests. Verify overwrite,
rename, delete/recreate, negative lookups, symlink escapes, cross-role access,
policy revocation, disk pressure, and worker recreation. Read-cache failures must
preserve authorization and either fetch authorized data again or report an error.
Account for the whole worker's memory and disk use, not only task limits.

The SFTP gateway currently has no `fsync` extension. `sshfs_sync` is not evidence
of Archil-style replicated durability. Define and test a flush acknowledgment
before adding asynchronous write caching or advertising an end-to-end `fsync`
guarantee. The board's local SQLite database is durable application state, not a
cache, and is outside cache eviction and cleanup.

## Reproduced cache test

`make test-linux` now creates two fresh Docker volumes: one for disposable SQLite
metadata/file-backed objects and one for cached blocks. It runs cold and warm
phases in **different containers**, then removes only those test volumes.

For the 8 MiB fixture, the cold read fetched **8,388,608 object-backend bytes**;
after container recreation, the warm read fetched **0 backend bytes** and recorded
block-cache hits. A fresh empty cache and a low-free-space scenario both read the
same content by fetching the object data again. Hashes were checked in every case.
Existing Linux boundary tests also verify that warming a private file does not
make it accessible to another role, including symlink and revocation cases.

This validates reuse and recovery with the pinned JuiceFS binary. It is not an
R2 throughput/latency benchmark or a guarantee about all workloads.
