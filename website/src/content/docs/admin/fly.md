---
title: Deploy to Fly.io
description: Deploy the SSH/SFTP gateway and sandbox worker from a GitHub connection.
---

This procedure deploys the SSH/SFTP gateway and its Linux sandbox worker. PostgreSQL and R2 remain external services. Developers connect to port **2222** with the swarm-fs CLI or SFTP. This deployment does not expose the separate [local admin dashboard](/swarm-fs/admin/dashboard/) over HTTP.

:::caution[Compatibility status]
Tests check the hosted image in a privileged Linux container. They read existing PostgreSQL/R2 files. They deny out-of-role operations. No test covers a real Fly Machine. At startup, the worker checks the Machine's capabilities before it connects to cloud storage or serves users.

Fly's guest cgroup configuration must expose writable **cgroup v2** with `cpu`, `memory`, `pids`, and `cgroup.kill`. The configuration must also provide working `clone3`, user namespaces, gVisor, and `/dev/fuse`. If preflight fails, resolve the guest configuration with Fly or use a compatible Linux worker. The application does not weaken isolation.
:::

## 1. Prepare storage and identities

Use an **existing, initialized** PostgreSQL/R2 JuiceFS volume. If you have not initialized a volume, see the [storage setup](/swarm-fs/admin/storage/). Deployment never formats or migrates the cloud volume. Deployment never substitutes demo storage.

Prepare a gateway JSON from [the example](https://github.com/MikeLuu99/swarm-fs/blob/main/config/gateway.example.json):

- Replace each user's placeholder with that user's SSH **public** key.
- Assign project memberships and directory roles.
- Set each project's `Root` and `RunsRoot` to existing, separate directories under the volume. Granted source directories must already exist. Neither field may select the volume root.
- Keep credentials and gateway keys outside granted directories.

Use a stable, unencrypted gateway **host** key. When you move the service, reuse the existing gateway host key. Otherwise, generate a new key once:

```sh
mkdir -p bin/fly-inputs
chmod 700 bin/fly-inputs
ssh-keygen -t ed25519 -N '' -f bin/fly-inputs/host_key
```

Package the trusted `.env`, gateway JSON, and host key on the local machine. This step requires Python 3, Bash, and `ssh-keygen`. It does not need the Fly CLI or a Fly login:

```sh
python3 scripts/prepare-fly.py \
  --env .env \
  --gateway /absolute/path/to/gateway.json \
  --host-key bin/fly-inputs/host_key
```

The script creates `bin/fly-deploy/` with directory mode `700` and file mode `600`. It copies only the documented storage settings. It maps project paths from the configured mountpoint to `/srv/juicefs`. It preserves users and role grants. It makes no cloud connections or volume changes.

If the output directory already exists, the script refuses to replace it. For an update, use `--output bin/fly-deploy-next`.

## 2. Connect GitHub in Fly's dashboard

1. Choose an available app name. Update `app` in the repository's `fly.toml` to match. Commit that setting. The default region is Seattle (`sea`). Choose a region close to your metadata database.
2. In [Fly's dashboard](https://fly.io/dashboard), launch an app from GitHub. Connect this repository and select the intended branch.
3. Use the repository root as the working directory. Use `fly.toml` as the config path. Keep the existing config. It selects `deploy/Dockerfile.worker`, build target `hosted`, raw TCP port `2222`, and a 2 GB / 2 shared CPU Machine. Do not replace it with generated HTTP settings. Do not provision another database.
4. In the app's Secrets screen, add the following three names. Open `bin/fly-deploy/dashboard.secret` on the local machine. Copy the value after each `=` into the matching field. These are **single-line base64 values**, including any trailing `=` characters. Base64 is encoding, not encryption. Treat the entire file as credentials.

   | Fly app secret | Decoded file on the Machine |
   | --- | --- |
   | `ANTONFS_STORAGE_ENV` | `/run/swarm-fs/storage.env` |
   | `ANTONFS_GATEWAY_CONFIG` | `/run/swarm-fs/gateway.json` |
   | `ANTONFS_SSH_HOST_KEY` | `/run/swarm-fs/host_key` |

5. Deploy or redeploy after saving all three secrets. If launch starts before the secrets can be entered, the first attempt fails closed. Add the secrets and redeploy. Enable deploy-on-push if desired.
6. Check Machines/scale. Keep **one** running Machine for this prototype. `min_machines_running` does not cap the Machine count. Fly may initially create more than one Machine. Autostop is disabled to preserve active mount sessions.

App secrets are runtime settings. Do not put them in Docker build arguments, the repository, or `fly.toml`.

## 3. Check startup and networking

Logs must report:

```text
Worker preflight passed: FUSE, gVisor, cgroup v2, clone3, and cleanup.
swarm-fs gateway listening on [::]:2222
```

Before it serves users, the worker probes a disposable **local** SQLite/file-backed FUSE volume. It runs a sandbox with actual resource controls, then unmounts the probe. It mounts the existing PostgreSQL/R2 volume with `--no-internal`. The gateway starts only after that mount is ready. If either required process stops, the worker stops.

Cloud mount logs stay in `/run/swarm-fs/juicefs.log` on the Machine. Do not paste those logs publicly.

For IPv4 clients, allocate a **dedicated IPv4** address for the app in Fly's networking/IP settings. Raw SSH cannot use Fly's shared IPv4 HTTP/TLS routing. Keep the port's handlers empty. If you add HTTP, TLS termination, or PROXY protocol, this SSH server stops working. Dedicated IPv4 and the running Machine incur Fly charges.

The deployment needs no Fly Volume. File data and run directories live on JuiceFS. Metadata lives in PostgreSQL. The worker cache is ephemeral. The sandbox runtime contains only the static SFTP worker and empty grant mount targets. This deployment does not provide an interactive shell or Python tasks.

## 4. Connect from a laptop

Through a trusted channel, give each approved user the username, project name, app hostname, and **public** `bin/fly-deploy/host_key.pub`.

```sh
make build
bin/swarm-fs login \
  -server YOUR_APP.fly.dev:2222 \
  -user alice \
  -identity ~/.ssh/id_ed25519 \
  -host-key /path/from/admin/host_key.pub
bin/swarm-fs projects
bin/swarm-fs mount acme ~/anton-workspace
```

Use the actual project name and a local empty mountpoint. macOS mounts still require macFUSE and SSHFS. [Client setup and plain SFTP](/swarm-fs/developers/mount/) cover both. Clients never need the PostgreSQL or R2 credentials. Before you onboard more users, verify an allowed operation and a denied operation.

## Updates and local checks

Code changes can deploy through the dashboard's GitHub connection. Policy or storage-secret changes require a new private bundle. Update the appropriate Fly secrets. Restart or redeploy the app.

Retain the host key and its backup across deployments. When you update policies this way, active mounts disconnect. Reconnect them afterward. Do not change volume identity. Do not initialize storage as a deploy step.

Run these local checks without cloud credentials:

```sh
python3 scripts/test-prepare-fly.py
docker build --target hosted -f deploy/Dockerfile.worker -t anton-fs-fly .
docker run --rm --privileged --cgroupns=host --network none \
  --mount type=bind,source=/sys/fs/cgroup,target=/sys/fs/cgroup \
  anton-fs-fly preflight
```

Run the privileged check only in a disposable Linux VM or development container host. It enables controllers. It creates and removes a dedicated cgroup parent.

## Delegated cgroup roots and optional state

Set `ANTONFS_CGROUP_ROOT` only when the Linux worker has a different writable cgroup v2 delegation. The entrypoint uses `<root>/anton-fs-tasks` for both preflight and the served gateway. Its trusted `serve -cgroup-parent PATH` override remains in effect when the policy reloads; the source policy file is not rewritten.

The secret packager remaps an optional nonempty `StateRoot` into `/srv/juicefs`, with the same scope checks as `Root` and `RunsRoot`. Omitted or empty state roots stay disabled. A project without roles can remain provisioned but grants no filesystem access until an administrator assigns a role and membership.
