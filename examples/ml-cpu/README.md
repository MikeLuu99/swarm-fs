# CPU training example

Train a small NumPy regression model on files in swarm-fs, then resume its
checkpoint in a fresh execution. This uses synthetic public data and no GPU,
model downloads, training framework, or particular agent harness.

The full provisioning and dependency guide is
[CPU runtimes and training](../../website/src/content/docs/agents/runtimes.md).

```sh
# Build Python/Bash/Git with the exact NumPy wheel from this lockfile:
make runtime-build RUNTIME_REQUIREMENTS=examples/ml-cpu/requirements.lock RUNTIME_IMAGE=swarm-fs-runtime:ml-cpu
# Run the end-to-end test on a disposable local JuiceFS volume:
make test-ml-cpu
# Explicit dev-volume test: creates and retains a unique synthetic test directory:
make test-ml-neon-r2 REMOTE_STORAGE_CONFIG=/absolute/path/storage.secret
```

An administrator provisions a read-only dataset/code view and a writable
experiment view. Once that runtime and policy are deployed:

```sh
swarm-fs exec --timeout 60s ml-project -- /bin/bash -c \
  'python /project/code/train.py --data /project/datasets/train.csv --output /project/experiments/demo'
swarm-fs exec --timeout 60s ml-project -- /bin/bash -c \
  'python /project/code/train.py --data /project/datasets/train.csv --output /project/experiments/demo --resume --epochs 20'
swarm-fs fs read ml-project /experiments/demo/metrics.json
```

Use `python make-data.py train.csv` to generate the dataset for manual use; upload
it and `train.py` through an administrator-authorized file client. These example
paths are conventions. Your application controls its own layout and environment
manager. The lockfile targets CPython 3.12 on Linux arm64/amd64.
