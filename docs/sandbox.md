# anton-fs sandbox

This project provides a trusted Go controller and a Bubblewrap runner for agents that work on an already-mounted JuiceFS volume. The controller leaves metadata engines and existing POSIX permissions unchanged. The controller enforces RBAC when it constructs each process's mount namespace.

`pkg/sandbox.Policy` maps controller-selected agents to roles. Each role grants a directory under `Root`, its sandbox target, and read or write access. Agents receive all grants from their assigned roles. The controller rejects conflicting or overlapping grants. Targets must be under `/memory`, `/inputs`, or `/project`. `/memory` and `/inputs` are always read-only. Each preparation also creates unique writable `/work` and `/output` directories under `RunsRoot`.

The [example policy](../config/policy.example.json) shows:

| Directory | Frontend agent | Backend agent |
| --- | --- | --- |
| Frontend memory | Read | Hidden |
| Backend memory | Hidden | Read |
| Task inputs | Read | Read |
| Project frontend | Read/write | Read |
| Project backend | Hidden | Read/write |
| Work and output | Private per run | Private per run |

## Worker requirements

- Linux with user, mount, PID, network, IPC, UTS, and cgroup namespaces enabled.
- Bubblewrap 0.8 or newer, including `--disable-userns` and `--assert-userns-disabled`. Use a maintained distribution security update.
- cgroup v2, `clone3(CLONE_INTO_CGROUP)` (Linux 5.7+), and `cgroup.kill` (Linux 5.14+). The outer runtime must permit these operations.
- An empty cgroup parent that the worker manager delegates to the controller, with `cpu`, `memory`, and `pids` enabled in `cgroup.subtree_control`. The controller must run outside this parent, with permission to create and launch into its child cgroups. Enabling controllers and arranging delegation belong to worker provisioning. The runner does not alter parent settings.
- A trusted, minimal runtime directory with the required executables and libraries, and without host credentials, sockets, or caches. A read-only bind mount exposes the entire runtime directory. Never use the host `/` as this runtime.

Every mount target must already exist as a real directory in the runtime, including `/proc`, `/dev`, `/tmp`, `/work`, and `/output`. The supplied runtime recipe includes Python, a shell, their libraries, and the example mount targets. Build the runtime and export it into a new, empty runtime directory:

```sh
docker build -f deploy/Dockerfile.runtime -t anton-fs-runtime .
runtime_container=$(docker create anton-fs-runtime)
mkdir -p /srv/agent-runtime
docker export "$runtime_container" | tar -x -C /srv/agent-runtime
docker rm "$runtime_container"
```

The resulting Python executable is `/usr/local/bin/python3` inside the sandbox. This preparation uses Docker to build the runtime. Task execution uses Bubblewrap. For a smaller shell-only runtime, static BusyBox is sufficient:

```sh
mkdir -p /srv/agent-runtime/bin /srv/agent-runtime/proc \
  /srv/agent-runtime/dev /srv/agent-runtime/tmp \
  /srv/agent-runtime/work /srv/agent-runtime/output \
  /srv/agent-runtime/memory /srv/agent-runtime/inputs \
  /srv/agent-runtime/project/frontend /srv/agent-runtime/project/backend
cp /bin/busybox /srv/agent-runtime/bin/busybox
ln -s busybox /srv/agent-runtime/bin/sh
ln -s busybox /srv/agent-runtime/bin/cat
```

Use a **statically linked** BusyBox for this alternative. Additional tools need an administrator-built runtime with their libraries and data. The controller's host UID/GID is mapped to `Identity` inside the sandbox. `Identity` does not impersonate another host user. The controller needs POSIX access to the underlying JuiceFS directories. A FUSE mount that another user made must permit the controller's access through the existing JuiceFS mount options.

## Launch two agents

Use the [R2 and PostgreSQL storage setup](storage.md) to prepare the shared worker mount. It uses the existing JuiceFS S3 and PostgreSQL backends.

Mount JuiceFS once on the worker at `/srv/juicefs`, with the existing mount workflow and a binary that supports **`--no-internal`**. `--hide-internal` only changes directory listings and is insufficient. JuiceFS otherwise exposes `.control` inside every directory. Its inode-based operations bypass scoped path views. The runner rejects sources that expose `.control` or `.jfs.control`. It also rejects a grant of the JuiceFS mount root, where the internal `.config` remains available. Grant only subdirectories of the mounted volume. Keep metadata credentials and the object cache outside agent data. Create the example layout as the controller user:

```sh
mkdir -p /srv/juicefs/agent-data/memory/frontend \
  /srv/juicefs/agent-data/memory/backend \
  /srv/juicefs/agent-data/inputs \
  /srv/juicefs/agent-data/project/frontend \
  /srv/juicefs/agent-data/project/backend \
  /srv/juicefs/agent-runs
go build -o /tmp/anton-fs .
cp config/policy.example.json /tmp/agent-policy.json
```

Adjust the trusted policy paths and delegated cgroup parent to match the worker. Run both processes concurrently from the trusted controller:

```sh
/tmp/anton-fs -config /tmp/agent-policy.json -agent frontend-agent -- \
  /bin/sh -c 'echo frontend > /project/frontend/result; echo done > /output/status' &
/tmp/anton-fs -config /tmp/agent-policy.json -agent backend-agent -- \
  /bin/sh -c 'echo backend > /project/backend/result; echo done > /output/status' &
wait
```

Each invocation prints its run directory on stderr and preserves it for review. The controller retains run directories, including failed runs. The launcher returns a nonzero status for setup, execution, cancellation, or cleanup errors. The launcher streams task stdout and stderr to the caller.

The local task launcher is an operator tool, not an authentication service. In a service, derive the agent identity from authenticated controller state. Tasks must not select `-agent`, edit policy, invoke the host launcher, or submit their own `Spec`. File tools and MCP subprocesses should execute through the same `Runner`. Direct file operations in the trusted service need separate authorization. The [mount gateway](mount.md) authenticates SSH users and runs its SFTP worker through `RunWithInput`. `RunWithInput` connects an explicit protocol stream to stdin. Ordinary command runs continue to receive no stdin.

## Enforced boundary and lifecycle

The runner requires every namespace explicitly, drops capabilities, clears the environment, creates a new session, and disables nested user namespaces. It supplies private `/proc`, `/dev`, and `/tmp`. The runner does not forward host stdin or extra descriptors. The runner disables networking, including access to host loopback. Only `NetworkDisabled` is currently supported. Model requests run in the trusted controller.

Each run gets a fresh cgroup with `memory.max`, swap disabled, `pids.max`, and `cpu.max`. `CPUQuota` is CPU microseconds per 100000-microsecond period, so 100000 allows one CPU. The runner creates the process inside that cgroup atomically, before the process can execute or fork. Missing controllers, insufficient permissions, unsupported flags, or unavailable kernel features reject execution. There is no unsandboxed fallback.

SIGINT, SIGTERM, and the launcher's timeout (five minutes by default) cancel the task. The launcher writes `cgroup.kill` to cancel the task, then waits for the process tree and removes the empty cgroup. Normal and failed exits also kill remaining descendants and remove the cgroup. The launcher returns cleanup errors, including the cgroup path if processes remain. Bubblewrap's `--die-with-parent` also terminates the sandbox when the controller dies. After an abrupt controller death, the worker manager must reclaim abandoned empty cgroups and retained run directories.

Keep policy files, the launcher, runtime, grant roots, run storage, and all source ancestor directories under controller administration. Tasks may modify grant contents, but must not be able to rename or replace a granted source directory through another host process or JuiceFS client. The controller rejects source and target path components that contain symlinks at preparation and launch. Symlinks *inside* grants resolve within the sandbox view. A read-only grant is a live view, not a snapshot. Authorized writers' updates remain visible.

Directory grants expose all objects within them. Keep service sockets, device nodes, and hard links to private data out of granted trees. Network namespaces do not prevent communication through an exposed filesystem socket. Disk usage and captured output storage need controller-side quotas. Cgroups limit CPU, memory, and process counts, not persistent JuiceFS capacity.

This is the first local prototype. Bubblewrap uses the host kernel directly. For arbitrary generated code on shared company workers, gVisor remains the intended next backend behind `sandbox.Runner` and the runtime-independent `sandbox.Spec`. Browser SSO, a model/tool service, and a gVisor implementation remain future work. The local task launcher does not watch for policy changes. To revoke its grants, terminate affected runs and prepare new specifications. The mount gateway watches its authorization configuration and cancels affected mount sessions automatically.

## Tests

For a complete disposable Linux/FUSE test, run:

```sh
make test-linux
```

This builds the worker image and tests the actual JuiceFS mount with local SQLite metadata and local object storage. It covers file creation, copying, renaming, append, hard links, symlinks, permissions, truncation, directory listing, removal, and the agent/cgroup boundaries below. This test container has no network access and loads no cloud credentials.

Policy and validation tests run without Linux services:

```sh
go test -race ./...
```

Linux integration tests are opt-in. When enabled, unavailable isolation is a test failure. Each test launches two agents at the same time. The tests cover read/write grants, hidden directories, symlinks, and subprocesses. They also cover host network denial, namespace attempts, cgroup limits, cancellation, execution failures, and cleanup. They use ordinary directories by default. `SANDBOX_DATA_PARENT` can point to an existing JuiceFS mount to exercise the same boundary on FUSE.

On a dedicated Linux worker with a delegated parent:

```sh
SANDBOX_INTEGRATION=1 \
SANDBOX_CGROUP_PARENT=/sys/fs/cgroup/juicefs-agents \
SANDBOX_DATA_PARENT=/srv/juicefs \
go test -v ./pkg/sandbox
```

A disposable Docker VM can run the kernel boundary tests from macOS as well:

```sh
docker build -f deploy/Dockerfile.test -t anton-fs-test .
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -c -o /tmp/sandbox.test ./pkg/sandbox
docker run --rm --privileged --cgroupns=host \
  -v /sys/fs/cgroup:/sys/fs/cgroup:rw \
  -v /tmp/sandbox.test:/sandbox.test:ro \
  -e SANDBOX_INTEGRATION=1 -e SANDBOX_CGROUP_PARENT=/sys/fs/cgroup \
  anton-fs-test
```

Use `GOARCH=amd64` for an x86 Docker VM. The privileged test container can modify the VM's cgroups. Use a disposable VM, not a shared production worker. The test runtime contains only static BusyBox. The runner requires delegated permissions, rather than a privileged container.

References: [Bubblewrap manual](https://github.com/containers/bubblewrap/blob/main/bwrap.xml), [cgroup v2](https://docs.kernel.org/admin-guide/cgroup-v2.html), and [gVisor security model](https://gvisor.dev/docs/architecture_guide/security/).
