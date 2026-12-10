---
title: CPU runtimes and training
description: Prepare dependencies once, run Bash/Python with scoped data, and retain model checkpoints on swarm-fs.
---

The filesystem stores code, dependency declarations, datasets, context, and model
artifacts. An execution runtime supplies the interpreter, system libraries, and
installed packages. These have separate lifetimes: fresh compute can reuse both a
prepared runtime and persistent files.

## Base CPU runtime

New `hosted` worker images include a credential-free runtime at
`/srv/agent-runtime` containing Bash, Python 3.12, pip/venv, Git, and basic file
tools. The guest root is read-only; project grants, private state, `/work`, and
`/output` have the access specified by the controller. The host's JuiceFS client,
cloud credentials, cache, and controller configuration stay outside that root.

The hosted preflight checks both the isolated filesystem worker and Bash/Python
against disposable local JuiceFS storage before reading cloud credentials. No
packages are installed when a task starts. Existing deployments use their current
image until an explicit rebuild/deployment. Native execution still requires the
administrator's `Execution` setting; see [the execution guide](/swarm-fs/agents/client/).

```sh
# Standalone root filesystem image, for operator-managed Linux workers:
make runtime-build
# The hosted worker packages this root and the controller together:
docker build -f deploy/Dockerfile.worker --target hosted -t swarm-fs-hosted:cpu .
```

Runtime images are selected by the operator at build/deployment time. Projects
use a controller-selected `RuntimeRoot`. This first version does not provide a
per-command image registry or runtime catalog.

## Install dependencies once

The base runtime adds no project Python packages. Supply a hash-locked pip
requirements file relative to the build context to prepare an ML environment:

```sh
make runtime-build \
  RUNTIME_IMAGE=swarm-fs-runtime:ml-cpu \
  RUNTIME_REQUIREMENTS=examples/ml-cpu/requirements.lock

# Package the same dependencies in a deployable hosted worker:
docker build -f deploy/Dockerfile.worker --target hosted \
  --build-arg RUNTIME_REQUIREMENTS=examples/ml-cpu/requirements.lock \
  -t swarm-fs-hosted:ml-cpu .
```

The example pins NumPy and wheel hashes for CPython 3.12 on Linux arm64/amd64.
Installation uses pip's `--require-hashes` and `--only-binary=:all:`. Include every
transitive dependency in a custom lockfile. Libraries needing source builds or
additional system packages require a deliberately prepared custom image.
Dependency downloads happen during the operator-initiated image build; task
networking remains disabled. Pretrained weights and tokenizers must likewise be
prepared in advance or placed in granted storage.

`RUNTIME_BASE_IMAGE` can select a compatible Debian-based Python image, including
a digest-pinned reference. Base tags and Debian package repositories can change
between rebuilds; a package lock alone does not make the whole OS reproducible.
Use approved image digests when retaining an exact execution environment matters.
The framework and environment manager remain application choices: custom runtimes
can prepare uv, Conda, PyTorch, or other tools without changing filesystem RBAC.

Every prepared runtime records `/etc/swarm-fs/requirements.lock` and
`/etc/swarm-fs/runtime.json`, including the base reference, Python/architecture,
lock checksum, Python packages, and Debian package versions. The training example
copies this metadata into its metrics; the test also retains the built image ID
beside its checkpoint.

## Project environments

A task can create a virtual environment in `/work` or a writable project/state
directory. `/work` is fresh on the next execution; granted project/state paths
persist. A virtual environment is specific to its Python, OS, and architecture.
Keep dependency declarations with the project and recreate incompatible environments.

For example, a task can use installed runtime packages from its own environment:

```sh
swarm-fs exec PROJECT -- /bin/bash -c \
  'python -m venv --system-site-packages /work/venv && /work/venv/bin/python -c "import numpy; print(numpy.__version__)"'
```

This assumes the NumPy runtime is deployed. Offline wheels can be supplied in a
granted directory and installed with `pip --no-index --find-links=...`. Tasks
cannot modify the read-only system Python. Coordinate changes to any shared
writable environment through your application's normal ownership conventions.

## Train against shared data

The administrator can grant a trainer read-only code/data and writable results,
while giving a reviewer read-only results. Example grant targets:

| Execution path | Source within project data | Trainer | Reviewer |
| --- | --- | --- | --- |
| `/project/code` | `code` | Read-only | Hidden |
| `/project/datasets` | `datasets` | Read-only | Hidden |
| `/project/experiments` | `experiments` | Read/write | Read-only |

These names are examples. Provision source directories deliberately and add the
grants to the existing policy. Keep the JuiceFS mount root ungranted. The hosted
controller creates empty runtime targets from trusted configuration.

Upload `examples/ml-cpu/train.py`, its `requirements.lock`, and a numeric CSV with
features followed by a target column. The optional `make-data.py` generates a
public synthetic dataset for this example. Then, with the runtime and execution
policy deployed:

```sh
swarm-fs exec --timeout 60s ml-project -- /bin/bash -c \
  'python /project/code/train.py --data /project/datasets/train.csv --output /project/experiments/demo'

# New compute, same model checkpoint:
swarm-fs exec --timeout 60s ml-project -- /bin/bash -c \
  'python /project/code/train.py --data /project/datasets/train.csv --output /project/experiments/demo --resume --epochs 20'

swarm-fs fs read ml-project /experiments/demo/metrics.json
```

The program reads ordinary server-side JuiceFS paths; data does not travel through
a laptop mount or require a file SDK call per training batch. The trusted worker
maintains the JuiceFS cache. Checkpoints and metrics are synced before publication
under their final filenames. Metrics include the dataset/code checksums, package
versions, model weights, epoch count, and held-out evaluation. Other authorized
clients can inspect the same outputs.

This is a small CPU example. Current execution stays attached to its client and
ends on disconnect, cancellation, session expiry, revocation, or timeout. Detached
training jobs, GPUs, distributed training coordination, and persistent kernels
remain future compute integrations.

### Record a run manifest

Use `experiment init` to reserve a new output directory and write `run.json`.
The parent directory must already exist and be writable by your profile. Supply
the same profile when you start training.

```sh
run=/experiments/baseline-01
swarm-fs experiment init --code-revision "$(git rev-parse HEAD)" \
  --dataset /datasets/train.csv --lock /code/requirements.lock \
  --seed 42 --checkpoint checkpoint.npz ml-project "$run"
swarm-fs exec --timeout 60s ml-project -- /usr/local/bin/python \
  /project/code/train.py --data /project/datasets/train.csv \
  --output "/project$run"
swarm-fs fs read --profile reviewer.json ml-project "$run/run.json"
```

The CLI prints the manifest after storing it. The manifest records input paths
and SHA-256 digests using the SFTP view. The execution example adds `/project`
when passing paths to the guest. Your training code uses its own flags or reads
`run.json` for the recorded seed, inputs, and checkpoint location. Select an
existing checkpoint and pass `--resume` for the training example above.

For a large dataset, supply its previously computed digest with
`--dataset-sha256` to avoid reading its contents over SFTP during setup. The
manifest labels supplied digests with `verified: false`. For a computed digest,
the client streams the file through an authorized session. Use stable versions
of your inputs so the recorded digests can be checked on a later run.

Each init claims a new directory and atomically links the finished manifest into
place. A duplicate init returns an error. After a lost connection, inspect
`run.json` at the selected path. An interrupted init can leave a reserved
directory. Choose a fresh path if the manifest is absent.

### Hand off a checkpoint

Keep the checkpoint you want to share at an epoch-specific path, such as
`/experiments/baseline-01/checkpoint-420.npz`. Use a separate path for later
checkpoints so readers following an earlier pointer get the same file.
The sample trainer resumes from `checkpoint.npz`, so it can continue writing
that working checkpoint while a reviewer inspects the saved version.

Write a JSON draft that records the saved checkpoint's SFTP path, SHA-256
digest, and epoch. Publish it using the current version of the shared pointer.
Use `--expect 0` for the first publication and include the version when you hand
it off to a reviewer. [Enable publishing for a project](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/publish.md#enable-for-a-project)

```sh
swarm-fs fs write --profile writer.json --body-file ./checkpoint-420.json \
  ml-project /experiments/baseline-01/checkpoint-420.json
swarm-fs publish put --profile writer.json --expect 0 --request-id baseline-420 \
  ml-project /experiments/baseline-01/checkpoint-420.json /experiments/best-checkpoint.json
swarm-fs publish get --profile reviewer.json --version 1 \
  ml-project /experiments/best-checkpoint.json
```

The reviewer can fetch the named checkpoint with ordinary file permissions
and compare its digest. If publishing returns a conflict, inspect the current
pointer before deciding whether to update it. Use the message board or your
usual communication channel to share the pointer and its version.

## Run on another machine

A worker with the swarm-fs CLI and its own approved SSH profile can stage
pinned inputs in local scratch. The worker's environment starts the trainer
and supplies its dependencies. Grant workers read access to the inputs and
give only checkpoint writers write access to the run directory.

Create a run with a JSON array of named input files. Names are relative to
the worker's staging directory. An input can include a precomputed
`sha256`; otherwise, initialization calculates it through SFTP. Inputs
specified by `--dataset` or `--lock` stage under their basenames.

```sh
cat > inputs.json <<'EOF'
[
  {"name":"data/shard-001.npz","path":"/datasets/shard-001.npz"},
  {"name":"code/train.py","path":"/code/train.py"}
]
EOF

run=/experiments/gpu-01
swarm-fs experiment init --inputs inputs.json --lock /code/requirements.lock \
  --checkpoint latest.json ml-project "$run"
swarm-fs experiment stage --profile worker.json --to ./scratch ml-project "$run"
```

Staging checks the worker's read access and verifies each file before making
it visible locally. On retry, it reuses files whose bytes match the
manifest. Choose a fresh destination if an existing file has different
bytes. A failed batch can leave the files it already verified available for
the next attempt.

With [versioned publishing enabled](https://github.com/MikeLuu99/swarm-fs/blob/main/docs/publish.md),
save a complete local checkpoint and restore it on another worker:

```sh
swarm-fs experiment save --profile worker.json --file ./scratch/step-100.npz \
  --expect 0 --request-id step-100 ml-project "$run"
swarm-fs experiment restore --profile replacement.json --to ./step-100.npz \
  ml-project "$run"
```

`save` streams the checkpoint into the run's `.checkpoints` directory and
verifies its contents before committing the small pointer at `latest.json`.
Only one save can advance an expected version. Retry an uncertain save with
the same file contents, expected version, and request ID. A verified blob
uploaded before a failed pointer commit can be reused by a retry.

`restore` verifies the chosen checkpoint before exposing it on local disk.
Use `--version N` to restore a prior version. It prints the published event
as JSON, which includes the version to use as `--expect` on the next save.
Restart training with the application's resume option and the restored
local file.

Use [`swarm-fs diff`](/swarm-fs/reference/cli/#compare-runs) to see which
recorded inputs and settings changed between two runs.

## Validate locally or against the dev filesystem

```sh
# Disposable local JuiceFS with SQLite metadata and local objects:
make test-ml-cpu
# Explicit existing Neon/R2 dev volume; no formatting or live settings changes:
make test-ml-neon-r2 REMOTE_STORAGE_CONFIG=/absolute/path/storage.secret
```

Each test builds the locked runtime, prepares a synthetic dataset, and creates
the run manifest. It cancels an attached gVisor execution after epoch 401,
checks cgroup cleanup, and resumes from that checkpoint to epoch 420. The
reviewer reads both published checkpoint versions and receives the version 2
handoff on the board. Stale writer and read-only reviewer updates are rejected.
A third fresh mount checks the manifest, metrics, and both published versions
against their checkpoint digests.
The remote run additionally verifies Neon/R2 configuration and cold R2 GET bytes.

Local test volumes are disposable. Remote artifacts are retained under a unique
`/swarm-demos/ml-training/swarm-ml-...` namespace, within the existing development
area. No previous project data are overwritten or deleted. SSH test identities,
policy files, and the live SQLite board stay on the disposable worker, outside
JuiceFS. The existing development gateway policy and storage settings are unchanged.

Set `SWARM_ML_RESULTS=/absolute/path` to put reports outside the checkout. Public
reports are `training.json`, `inputs.json`, and `runtime-image.json`; logs marked
`private` may contain infrastructure details and should remain private. These
single-run timings are functional checks, not general training benchmarks.

## Recorded development check

On November 29, 2026, the arm64 OrbStack Linux worker completed this 512-row
synthetic regression example using gVisor, a 512 MiB memory limit, 256 host tasks,
and one CPU. Both executions used fresh compute; the second resumed the saved
model to reach 420 total epochs. Test MSE was **0.002929**, with R² **0.999794**.

| Storage in this check | First execution | Resume execution | Fresh-mount verification |
| --- | --- | --- | --- |
| Local SQLite metadata / local objects | 0.334 s | 0.243 s | Passed |
| Neon PostgreSQL / R2 objects | 13.658 s | 12.262 s | Passed |

The cold remote training request fetched **44,109 bytes** from R2. The test also
verified read-only training inputs, reviewer restrictions, authenticated board
communication, disabled guest networking, and runtime credential separation.
The packaged hosted worker passed its Bash/Python and isolated FUSE preflight.
These are single functional observations including request setup, sandbox startup,
and filesystem I/O; they are not throughput or large-model benchmarks. Detailed
attribution of the remote/local latency difference requires separate profiling.
