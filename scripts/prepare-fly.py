#!/usr/bin/env python3
"""Prepare private Fly dashboard secrets. Never connects to cloud services."""

import argparse
import base64
import copy
import json
import os
from pathlib import Path, PurePosixPath
import shlex
import subprocess
from urllib.parse import parse_qsl, urlsplit


STORAGE_KEYS = (
    "META_URL", "META_PASSWORD", "R2_ENDPOINT", "R2_BUCKET",
    "ACCESS_KEY", "SECRET_KEY", "JUICEFS_VOLUME",
)


def make_bundle(env, gateway, host_key):
    for name in (*STORAGE_KEYS, "JUICEFS_MOUNTPOINT"):
        if not env.get(name):
            raise ValueError(f"Missing storage setting: {name}")
    # Reuse the already configured volume. Keep passwords out of process args.
    try:
        url = urlsplit(env["META_URL"])
        valid_meta = (url.scheme == "postgres" and url.hostname and url.username
                      and url.password is None and not url.fragment and ";" not in url.query)
        allowed = {"sslmode", "sslrootcert", "sslcert", "sslkey", "connect_timeout",
                   "channel_binding", "application_name", "search_path"}
        valid_meta = valid_meta and all(key in allowed for key, _ in parse_qsl(url.query, keep_blank_values=True))
        endpoint = urlsplit(env["R2_ENDPOINT"])
        valid_r2 = (endpoint.scheme == "https" and endpoint.hostname
                    and endpoint.hostname.endswith(".r2.cloudflarestorage.com")
                    and endpoint.username is None and endpoint.port is None
                    and not endpoint.path and not endpoint.query and not endpoint.fragment)
    except ValueError:
        valid_meta = valid_r2 = False
    if not valid_meta:
        raise ValueError("Use a password-free postgres:// URL and META_PASSWORD")
    if not valid_r2:
        raise ValueError("Use an HTTPS R2 account endpoint without credentials, port, path, query or fragment")
    source_mount = PurePosixPath(env["JUICEFS_MOUNTPOINT"])
    if not source_mount.is_absolute() or ".." in source_mount.parts or str(source_mount) == "/":
        raise ValueError("JUICEFS_MOUNTPOINT must be an absolute non-root path")
    settings = {name: env[name] for name in STORAGE_KEYS}
    settings.update(JUICEFS_BIN="/usr/local/bin/juicefs", JUICEFS_MOUNTPOINT="/srv/juicefs",
                    JUICEFS_CACHE_DIR="/var/cache/anton-fs")
    for name in ("JUICEFS_CACHE_SIZE_MB", "JUICEFS_CACHE_FREE_SPACE_RATIO", "JUICEFS_BUFFER_SIZE_MB", "JUICEFS_MAX_READAHEAD_MB", "JUICEFS_PREFETCH"):
        if env.get(name):
            settings[name] = env[name]
    storage = "".join(f"{name}={shlex.quote(value)}\n" for name, value in settings.items())
    cfg = copy.deepcopy(gateway)
    if not cfg.get("Users") or not cfg.get("Projects"):
        raise ValueError("Gateway needs configured users and projects")
    for user in cfg["Users"].values():
        if not user.get("PublicKeys") or any("REPLACE_" in key for key in user["PublicKeys"]):
            raise ValueError("Replace example SSH public keys before preparing secrets")
    for project in cfg["Projects"].values():
        if project.get("Agents"):
            raise ValueError("Gateway policies must not define Agents")
        for field in ("Root", "RunsRoot", "StateRoot"):
            if field == "StateRoot" and not project.get(field):
                continue
            path = PurePosixPath(project[field])
            if not path.is_absolute() or ".." in path.parts or str(path) != project[field]:
                raise ValueError(f"Project {field} must be a clean absolute path")
            try:
                relative = path.relative_to(source_mount)
            except ValueError:
                raise ValueError(f"Project {field} must be inside JUICEFS_MOUNTPOINT") from None
            if str(relative) == ".":
                raise ValueError(f"Project {field} must be a subdirectory, never the volume root")
            project[field] = str(PurePosixPath("/srv/juicefs") / relative)
        project["RuntimeRoot"] = "/srv/agent-runtime"
    cfg.update(Listen="0.0.0.0:2222", HostKeyFile="/run/anton-fs/host_key",
               WorkerExecutable="/usr/local/bin/anton-fs")
    cfg["Runner"] = {"Type": "gvisor", "Executable": "/usr/local/bin/runsc", "CgroupParent": "/sys/fs/cgroup/anton-fs-tasks"}
    files = {"storage.secret": storage.encode(),
             "gateway.secret": (json.dumps(cfg, indent=2) + "\n").encode(),
             "host_key.secret": host_key}
    names = {"ANTONFS_STORAGE_ENV": "storage.secret", "ANTONFS_GATEWAY_CONFIG": "gateway.secret",
             "ANTONFS_SSH_HOST_KEY": "host_key.secret"}
    files["dashboard.secret"] = "".join(
        f"{name}={base64.b64encode(files[file]).decode()}\n" for name, file in names.items()
    ).encode()
    return files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--env", default=".env", type=Path, help="trusted shell storage configuration")
    parser.add_argument("--gateway", required=True, type=Path, help="gateway JSON with real public keys")
    parser.add_argument("--host-key", required=True, type=Path, help="existing unencrypted SSH host private key")
    parser.add_argument("--output", default=Path("bin/fly-deploy"), type=Path, help="new private output directory")
    args = parser.parse_args()
    try:
        # Capture everything; never echo source-file output or credentials.
        loaded = subprocess.run(["bash", "-c", 'set -ae; source "$1" >/dev/null; env -0',
                                 "prepare-fly", str(args.env.resolve())],
                                capture_output=True, check=True)
        env = dict(item.split("=", 1) for item in loaded.stdout.decode().split("\0") if "=" in item)
        public = subprocess.run(["ssh-keygen", "-y", "-P", "", "-f", str(args.host_key.resolve())],
                                capture_output=True, check=True)
        files = make_bundle(env, json.loads(args.gateway.read_text()), args.host_key.read_bytes())
        # Exclusive directory creation avoids replacing an existing deployment's key/config.
        args.output.mkdir(mode=0o700, parents=True, exist_ok=False)
        for name, content in {**files, "host_key.pub": public.stdout}.items():
            fd = os.open(args.output / name, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
            with os.fdopen(fd, "wb") as output:
                output.write(content)
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        # Subprocess errors can include arguments; only our fixed validation errors are displayed.
        message = str(error) if type(error) is ValueError and not isinstance(error, json.JSONDecodeError) else type(error).__name__
        parser.exit(1, f"Could not prepare Fly secrets: {message}. Check local inputs/output path.\n")
    print(f"Prepared private files in {args.output}. No cloud connection or volume changes performed.")
    print("Copy the three values from dashboard.secret to Fly app secrets; never commit them.")


if __name__ == "__main__":
    main()
