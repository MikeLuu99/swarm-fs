# anton-fs

A standalone agent sandbox and role-based filesystem access controller. Multiple
agents share a JuiceFS filesystem while receiving different directory views and
read/write permissions. Bubblewrap enforces each task's filesystem view; cgroup
v2 controls its resources and process lifetime.

This repository contains the controller and runner. JuiceFS is an external
executable configured with Cloudflare R2 for object storage and PostgreSQL for
metadata. The Go application uses only the standard library.

## Build and test

```sh
make build
make test
make vet
```

The launcher is `bin/anton-fs`. Unit tests run on macOS and Linux. Sandbox
execution requires a Linux worker with Bubblewrap and delegated cgroup v2.

## Run a task

Create the worker's storage configuration from the root template:

```sh
cp .env.example .env
chmod 600 .env
```

Fill in the PostgreSQL connection, `META_PASSWORD`, and R2 credentials in your
local `.env` copy. Keep the password out of `META_URL`. The `.env` file is
Git-ignored. The storage helper reads it explicitly:

```sh
bash scripts/storage.sh check "$PWD/.env"
```

On macOS, run the storage check in the Linux worker image, which includes the
compatible JuiceFS client:

```sh
make worker-build
make worker-check
```

The image builds a pinned upstream JuiceFS version outside this Go module. Real
environment files are excluded from the build and mounted read-only for checks.

First prepare the [R2 and PostgreSQL storage](docs/storage.md), a trusted Python
runtime, and the source directories described in the [sandbox guide](docs/sandbox.md).
Use a tested JuiceFS binary supporting `--no-internal`; the storage helper checks
the flag. The complete JuiceFS source tree is not needed here.

```sh
bin/anton-fs -config config/policy.example.json -agent frontend-agent -- \
  /usr/local/bin/python3 -c 'from pathlib import Path; Path("/output/result").write_text("done")'
```

The example policy is in [config/policy.example.json](config/policy.example.json).
Adapt its trusted host paths and delegated cgroup parent to the worker. Agent
identity is selected by the trusted launcher; this CLI is not an authentication
service. Networking is disabled for task code, while the host JuiceFS client
communicates with R2 and PostgreSQL outside the sandbox.

## Layout

```text
main.go                 Trusted command launcher
pkg/sandbox/            RBAC policy, Bubblewrap runner, cgroups, boundary tests
config/                 Example policy and storage environment
scripts/storage.sh      Check configuration, initialize a fresh volume, mount
deploy/                 Runtime/test images and local PostgreSQL Compose setup
docs/                   Sandbox and storage guides
```

Run `make test-linux` on a disposable Docker VM to test an actual JuiceFS FUSE
mount and the sandbox boundaries. It uses local SQLite metadata and file objects
inside the test container, with networking disabled and no cloud credentials.
The test container requires privileges for FUSE, namespaces, and cgroup setup.

The runtime-independent runner specification leaves room for gVisor. The current
implementation includes only Bubblewrap; authentication, agent orchestration,
and live permission revocation are future work.

R2 and PostgreSQL use existing JuiceFS backends. A truly new native engine needs
a custom upstream JuiceFS build; an ordinary binary does not load external Go
driver plugins. Such drivers belong outside this controller repository.

Licensed under [Apache 2.0](LICENSE).
