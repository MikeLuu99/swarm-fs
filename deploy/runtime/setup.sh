#!/usr/bin/env bash
# Image build only. No cloud credentials or project code enter this runtime.
set -euo pipefail
apt-get update
apt-get install -y --no-install-recommends bash ca-certificates coreutils findutils git
rm -rf /var/lib/apt/lists/*
python -m pip install --disable-pip-version-check --no-cache-dir \
    --only-binary=:all: --require-hashes -r /etc/swarm-fs/requirements.lock
python -m pip check
mkdir -p /memory /inputs /project/frontend /project/backend /project/state \
    /project/code /project/datasets /project/experiments /work /output /proc /dev /tmp
python - <<'PY'
import hashlib
import json
import os
import platform
from pathlib import Path
import subprocess
import sys

lock = Path('/etc/swarm-fs/requirements.lock')
manifest = {
    'schema': 1,
    'base_image': os.environ['RUNTIME_BASE_IMAGE'],
    'python': sys.version,
    'architecture': platform.machine(),
    'requirements_sha256': hashlib.sha256(lock.read_bytes()).hexdigest(),
    'system_packages': subprocess.check_output([
        'dpkg-query', '-W', '-f=${binary:Package}=${Version}\n'
    ], text=True).splitlines(),
    'packages': json.loads(subprocess.check_output([
        sys.executable, '-m', 'pip', 'list', '--format=json', '--disable-pip-version-check'
    ])),
}
Path('/etc/swarm-fs/runtime.json').write_text(json.dumps(manifest, indent=2) + '\n')
PY
