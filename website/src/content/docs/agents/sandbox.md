---
title: Sandbox boundary
description: Worker requirements, isolation guarantees, lifecycle, and boundary tests.
---

This project provides a trusted Go controller and a Bubblewrap runner for agents that work on an already-mounted JuiceFS volume. It leaves metadata engines and existing POSIX permissions unchanged. The controller enforces RBAC when it builds each process's mount namespace.

## Worker requirements

- Linux with user, mount, PID, network, IPC, UTS, and cgroup namespaces enabled.
- Bubblewrap 0.8 or newer, including `--disable-userns` and `--assert-userns-disabled`. Use a maintained distribution security update.
- cgroup v2, `clone3(CLONE_INTO_CGROUP)` (Linux 5.7+), and `cgroup.kill` (Linux 5.14+).
- An empty cgroup parent that the worker manager delegates to the controller, with `cpu`, `memory`, and `pids` enabled in `cgroup.subtree_control`. The controller must run outside this parent. The worker manager enables controllers and arranges delegation during provisioning. The runner does not change parent settings.
- A trusted, minimal runtime directory that contains the required executables and libraries, without host credentials, sockets, or caches. A read-only bind mount exposes the entire runtime directory. Never use the host `/` as this runtime.

Every mount target must already exist as a real directory in the runtime, including `/proc`, `/dev`, `/tmp`, `/work`, and `/output`.

```sh
docker build -f deploy/Dockerfile.runtime -t anton-fs-runtime .
runtime_container=$(docker create anton-fs-runtime)
mkdir -p /srv/agent-runtime
docker export "$runtime_container" | tar -x -C /srv/agent-runtime
docker rm "$runtime_container"
```

The resulting Python executable is `/usr/local/bin/python3` inside the sandbox. For a smaller shell-only runtime, static BusyBox is enough. Use a statically linked BusyBox. Additional tools need an administrator-built runtime with their libraries and data.

The controller's host UID/GID is mapped to `Identity` inside the sandbox. `Identity` does not impersonate another host user. The controller needs POSIX access to the underlying JuiceFS directories. A FUSE mount that another user made must permit that access.

## Enforced boundary

The runner requires every namespace explicitly, drops capabilities, clears the environment, creates a new session, and disables nested user namespaces. It supplies private `/proc`, `/dev`, and `/tmp`. It does not forward host stdin or extra descriptors. The runner disables networking, including access to host loopback. Only `NetworkDisabled` is currently supported. Model requests run in the trusted controller.

Each run gets a fresh cgroup with `memory.max`, swap disabled, `pids.max`, and `cpu.max`. `CPUQuota` is CPU microseconds per 100000-microsecond period, so 100000 allows one CPU. The runner creates the process inside that cgroup atomically, before it can execute or fork. Missing controllers, insufficient permissions, unsupported flags, or unavailable kernel features reject execution. **There is no unsandboxed fallback.**

## Lifecycle

SIGINT, SIGTERM, and the launcher's timeout (five minutes by default) cancel the task. Cancellation writes `cgroup.kill`, waits for the process tree, and removes the empty cgroup. Normal and failed exits also kill remaining descendants and remove the cgroup. The launcher returns cleanup errors, including the cgroup path if processes remain.

Bubblewrap's `--die-with-parent` also terminates the sandbox when the controller dies. After an abrupt controller death, the worker manager must reclaim abandoned empty cgroups and retained run directories.

## Source and directory rules

Keep policy files, the launcher, runtime, grant roots, run storage, and all source ancestor directories under controller administration. Tasks may change grant contents but must not rename or replace a granted source directory through another host process or JuiceFS client. The runner rejects source and target path components that contain symlinks at preparation and launch. Symlinks *inside* grants resolve within the sandbox view. A read-only grant is a live view, not a snapshot. Updates from authorized writers remain visible.

Directory grants expose all objects within them. Keep service sockets, device nodes, and hard links to private data out of granted trees. Network namespaces do not prevent communication through an exposed filesystem socket. Disk usage and captured output storage need controller-side quotas. cgroups limit CPU, memory, and process counts, not persistent JuiceFS capacity.

## Tests

For a complete disposable Linux/FUSE test:

```sh
make test-linux
```

The test builds the worker image and tests the actual JuiceFS mount with local SQLite metadata and local object storage. It covers file creation, copying, renaming, append, hard links, symlinks, permissions, truncation, directory listing, removal, and the agent/cgroup boundaries. The test disables networking and loads no cloud credentials.

Policy and validation tests run without Linux services:

```sh
go test -race ./...
```

See [Build and test](/swarm-file-system/getting-started/build-and-test/) for the opt-in kernel boundary tests and the macOS Docker VM workflow.
