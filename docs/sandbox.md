# swarm-fs sandbox

The trusted Go controller builds a runtime-independent specification from roles and launches each task with **gVisor (`runsc`, systrap)** and cgroup v2. JuiceFS remains an external executable on the trusted worker. New deployment configs select gVisor. Bubblewrap remains an explicitly selectable backend for older deployments and comparisons; execution never falls back between backends.

## Configuration and requirements

```json
"Runner": {
  "Type": "gvisor",
  "Executable": "/usr/local/bin/runsc",
  "CgroupParent": "/sys/fs/cgroup/juicefs-agents"
}
```

- A root Linux worker on amd64 or arm64, user namespaces, and cgroup v2 with `clone3(CLONE_INTO_CGROUP)` and `cgroup.kill` (Linux 5.14+). Both backends need the trusted worker to have `CAP_SYS_ADMIN` in its mount namespace.
- An empty delegated cgroup parent with `cpu`, `memory`, and `pids` enabled. The controller runs outside that parent. The runner never changes parent settings.
- The complete pinned gVisor release, **release-20261123.1**, including `gvisor-bin/` beside `runsc`. The Docker images install it using architecture-specific SHA-512 checksums. Installing only the runsc executable is insufficient for this release.
- A trusted, minimal root filesystem with required executables/libraries and real target directories: `/proc`, `/dev`, `/tmp`, `/work`, `/output`, and each grant target. Never use host `/` as the runtime or include credentials/caches in it.
- A nonzero task UID and GID. Examples use 1000:1000, **512 MiB**, **256 host tasks**, and one CPU. Limits include runsc, its sentry, its filesystem proxy, and application processes. These are example budgets, not a guaranteed minimum or automatic increase to existing limits.

New hosted worker images package Bash, Python, pip/venv, Git, and basic tools.
See [CPU runtimes and dependencies](runtimes.md) for lockfiles and ML training.
For a separately managed Linux worker, build a runtime into a **new, empty** directory:

```sh
docker build -f deploy/Dockerfile.runtime -t anton-fs-runtime .
runtime_container=$(docker create anton-fs-runtime)
mkdir -p /srv/agent-runtime
docker export "$runtime_container" | tar -x -C /srv/agent-runtime
docker rm "$runtime_container"
```

Bash is `/bin/bash`; Python is `/usr/local/bin/python` (also `python3`) inside the sandbox. Static BusyBox is sufficient for shell-only tests. Install gVisor inside a Linux worker with `sudo bash scripts/install-gvisor.sh`, or use the supplied worker image.

Existing configs with no `Runner.Type` keep their historical Bubblewrap behavior. An explicit `"Type": "bubblewrap"` uses its configured trusted executable (normally `/usr/bin/bwrap`). A missing runsc binary, unsupported flag, kernel restriction, or insufficient budget fails execution. Changing the configured runner revokes active gateway sessions.

## Filesystem and isolation

`Policy` maps identities to roles. Grants are relative to `Root`, target `/memory`, `/inputs`, or `/project`, and may not overlap. Memory and inputs are read-only. Every run gets private writable `/work` and `/output`; optional persistent state is private per authenticated identity. Agents cannot select roles, host sources, or the runtime. Source and target ancestors must be real, controller-owned directories. Symlinks inside grants resolve within the sandbox view.

The controller maps its host identity to the task's UID/GID in an outer user namespace. runsc's single-ID rootless mapping preserves that identity for the filesystem proxy's JuiceFS operations. This preserves existing ownership and 0700 run/state directories, including `chmod` behavior, without chowning existing data. The trusted launcher has namespace capabilities during initialization; the guest receives **no capabilities**, `noNewPrivileges`, a cleared environment, and only explicit stdin/stdout/stderr streams. Guest mount and namespace-changing syscalls are denied by OCI seccomp. gVisor also mediates application system calls through its userspace kernel.

The runtime root is read-only, `/proc`, `/dev`, and `/tmp` are private, and binds preserve the granted access mode. Host networking and host Unix-socket/FIFO forwarding are disabled. Network policy remains `disabled`; the trusted controller performs model calls. The sentry uses the filesystem proxy (`directfs=false`). `overlay2=none` makes authorized writes persist to JuiceFS. `file-access-mounts=shared` keeps updates visible between agents instead of assuming exclusive ownership.

**Mount JuiceFS with `--no-internal`; `--hide-internal` is insufficient. Never grant the JuiceFS mount root.** The runner rejects exposed `.control` files and the special root `.config` inode. These controls can bypass the path view. Storage credentials, object cache, metadata client, board database, and control service stay outside task mounts and environment.

Shared gofer mounts have a compatibility limit in the pinned release: `renameat2(RENAME_NOREPLACE)` returns `EINVAL`. Therefore **SFTP v3 `Rename` fails closed** on gVisor, even for an absent destination. Use the supported POSIX rename extension (`PosixRename` in the Go SFTP client); it has ordinary replacement semantics. SSHFS/Git and shell `mv` work in the integration tests. Never emulate no-replace with a separate existence check followed by an overwriting rename: another agent can create the destination between those operations. Applications requiring atomic no-replace must use another supported backend until upstream supports it on shared mounts.

Both backends open each grant source without following symlinks, inspect JuiceFS controls relative to the open directory, and bind that directory under a staging path in a private mount namespace. A rename after the open cannot redirect the runtime to a different directory. The worker drops unrelated SSHFS client mounts from that namespace so a co-located Linux client can unmount independently. Keep grant roots and ancestors under controller ownership so each new session opens the intended source. Directory grants expose their contents, including hard links. Keep private data and service endpoints out of granted trees. Disk usage and captured output need separate quotas. Local commands accessing a laptop's mount remain outside the server sandbox.

## Limits and lifecycle

```mermaid
flowchart TB
  accTitle: Fail-closed sandbox startup and cleanup
  accDescr: The controller validates the specification, configures cgroup limits, then starts runsc. Invalid policy or missing limits reject execution. Startup failures, task exit and cancellation enter cleanup. Cleanup failures are reported rather than treated as success.
  Spec["Controller-generated sandbox specification"] --> Valid{"Paths, grants and JuiceFS controls safe?"}
  Valid -->|No| Reject["Reject execution"]
  Valid -->|Yes| Limits{"Cgroup limits configured?"}
  Limits -->|No| Reject
  Limits -->|Yes| Start["Start runsc inside the cgroup"]
  Start -->|Isolation established| Task["Run task with approved mounts and no network"]
  Start -->|Startup failed| Stop["Kill remaining descendants"]
  Task -->|Exit, timeout or cancellation| Stop
  Stop --> Clean{"Cleanup succeeded and cgroup empty?"}
  Clean -->|Yes| Remove["Remove cgroup and temporary runtime bundle"]
  Remove --> Result["Return task result"]
  Clean -->|No| Error["Return cleanup error and diagnostic path"]
```

This diagram covers controlled startup, exit and cancellation. On abrupt controller SIGKILL, parent-death signals stop the runtime; the worker manager must reclaim abandoned resources.

Before any runtime code executes, the controller creates a cgroup, sets `memory.max`, `memory.swap.max=0`, `memory.oom.group=1`, `pids.max`, and `cpu.max`, then starts runsc atomically inside it. `CPUQuota` is CPU microseconds per 100000-microsecond period. gVisor also receives the budgets in OCI; a hard `RLIMIT_NPROC` limits guest processes. The host PID limit includes runtime threads and can be reached before the guest limit. No controller is optional.

Cancellation, timeout, exit, and execution failure use `cgroup.kill` and wait for the task group to empty before removing it. If the kill write fails, the controller freezes the task cgroup to stop forks and signals its members through PID descriptors after rechecking membership. Cleanup errors propagate. The controller detaches staging mounts during cleanup and removes the runtime bundle after cgroup cleanup succeeds. The launcher sets a parent-death signal, and attached runsc ties the sentry and gofer to the launcher. A SIGKILL integration test confirms the task stops after controller death. The kernel drops staging mounts when the task's mount namespace is destroyed. After abrupt controller death, the worker manager must reclaim abandoned empty cgroups, staging directories, temporary bundles, and retained run directories.

The local launcher does not watch policy files; terminate affected runs to revoke them. The gateway watches authorization configuration and cancels changed/revoked sessions. It also rechecks policy before forwarding each SFTP request. Already-running native commands rely on watcher cancellation. Browser SSO, detached/persistent execution, and optional model/task orchestration remain future work.

## Validation and latency

See [filesystem authorization properties](rbac-verification.md) for the Go
property tests and TLA+ model of permission changes and session revocation.

```sh
make test vet lint test-deploy
SWARM_BENCHMARK_DIR="$PWD/bin/sandbox-latency" make test-linux
```

The disposable Linux suite uses fresh local SQLite metadata and local object storage behind a real JuiceFS/FUSE mount. It loads no `.env` or cloud credentials. Both backends run the same directory/RBAC, symlink, subprocess, networking, mount/namespace, memory, PID, cancellation, and cleanup cases. gVisor additionally tests controller SIGKILL. SSH/SFTP and actual SSHFS cover private state, shared reads, read-only denials, Git, revocation, unmount, and cancellation. Persistent cache tests cover restart, cache loss, disk pressure, and content hashes.

Latency JSON contains raw observations, medians, and nearest-rank p95 values: 3 warmups and 30 measured samples per backend/operation. Each observation is bounded by the suite timeout; individual task lifecycle runs have a 10-second deadline. CI uploads only those JSON files. Results are informational rather than a timing-based pass/fail test. See [the latency report](gvisor-latency.md) for the measured environment and limits.

References: [gVisor OCI](https://gvisor.dev/docs/user_guide/quick_start/oci/), [filesystem sharing and overlays](https://gvisor.dev/docs/user_guide/filesystem/), [installation](https://gvisor.dev/docs/user_guide/install/), [shared-mount no-replace implementation](https://github.com/google/gvisor/blob/release-20261123.1/pkg/sentry/fsimpl/gofer/filesystem.go), and [cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html).
