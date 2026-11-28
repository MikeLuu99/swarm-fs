# Deploy from GitHub to Fly.io

This deploys the SSH/SFTP gateway and its Linux sandbox worker. PostgreSQL and
R2 remain external services. Developers connect to port **2222** using the
anton-fs CLI or SFTP; there is no HTTP website or admin dashboard yet.

**Compatibility status:** the hosted image is tested in a privileged Linux
container, including read-back of existing PostgreSQL/R2 files and denial of
out-of-role operations. It has not been verified on a real Fly Machine. Startup
checks the Machine's capabilities before connecting to cloud storage or serving users.
Fly's guest cgroup configuration must expose writable **cgroup v2** with `cpu`,
`memory`, `pids`, and `cgroup.kill`, plus working `clone3`, user namespaces,
Bubblewrap, and `/dev/fuse`. A Docker image alone cannot supply these kernel
capabilities. If preflight fails, resolve the guest configuration with Fly or
use a compatible Linux worker; the application does not weaken isolation.

## 1. Prepare storage and identities

Use an **existing, initialized** PostgreSQL/R2 JuiceFS volume. See
[storage setup](storage.md) if you have not initialized one. Deployment never
formats or migrates your cloud volume and never substitutes demo storage.

Prepare a gateway JSON based on [the example](../config/gateway.example.json):

- Replace each user's placeholder with their SSH **public** key.
- Assign project memberships and directory roles.
- Set each project's `Root` and `RunsRoot` to existing, separate directories
  under the volume. Granted source directories must already exist. Neither
  field may select the volume root. The hosted process does not create project
  data or choose ownership for you.
- Keep credentials and gateway keys outside granted directories.

Use a stable, unencrypted gateway **host** key. This identifies the server to
clients; it is separate from the users' login keys. Reuse an existing gateway
host key when moving that service, or generate a new one once:

```sh
mkdir -p bin/fly-inputs
chmod 700 bin/fly-inputs
ssh-keygen -t ed25519 -N '' -f bin/fly-inputs/host_key
```

Package your trusted `.env`, gateway JSON, and host key locally. Requires
Python 3, Bash, and `ssh-keygen`; no Fly CLI or Fly login is needed:

```sh
python3 scripts/prepare-fly.py \
  --env .env \
  --gateway /absolute/path/to/gateway.json \
  --host-key bin/fly-inputs/host_key
```

This creates `bin/fly-deploy/` with directory mode `700` and files mode `600`.
It copies only the documented storage settings, maps project paths from the
configured mountpoint to `/srv/juicefs`, and preserves users and role grants.
It makes no cloud connections or volume changes. It refuses to replace an
existing output directory; use `--output bin/fly-deploy-next` for an update.
The gateway still performs its full configuration validation at startup.

## 2. Connect GitHub in Fly's dashboard

1. Choose an available app name and update `app` in the repository's
   [`fly.toml`](../fly.toml) to match. Commit that setting. The default region
   is Seattle (`sea`); choose a region close to your metadata database.
2. In [Fly's dashboard](https://fly.io/dashboard), launch an app from GitHub.
   Connect this repository and select the intended branch.
3. Use repository root as the working directory and `fly.toml` as the config
   path. Keep the existing config: it selects `deploy/Dockerfile.worker`, build
   target `hosted`, raw TCP port `2222`, and a 2 GB / 2 shared CPU Machine.
   Do not replace it with generated HTTP settings or provision another database.
4. In the app's Secrets screen, add the following three names. Open
   `bin/fly-deploy/dashboard.secret` in your local editor and copy the value
   after each `=` into the matching field. These are **single-line base64
   values**, including any trailing `=` characters. Base64 is encoding, not
   encryption; treat the entire file as credentials.

   | Fly app secret | Decoded file on the Machine |
   | --- | --- |
   | `ANTONFS_STORAGE_ENV` | `/run/anton-fs/storage.env` |
   | `ANTONFS_GATEWAY_CONFIG` | `/run/anton-fs/gateway.json` |
   | `ANTONFS_SSH_HOST_KEY` | `/run/anton-fs/host_key` |

5. Deploy or redeploy after saving all three secrets. If launch starts before
   secrets can be entered, the first attempt will fail closed; add the secrets
   and redeploy. Enable deploy-on-push if desired. No GitHub Actions workflow
   or GitHub-stored Fly API token is required for this dashboard flow.
6. Check Machines/scale and keep **one** running Machine for this prototype.
   `min_machines_running` does not cap the Machine count; Fly may initially
   create more than one. Autostop is disabled to preserve active mount sessions.

Fly's [GitHub launch flow](https://fly.io/changelog/experimental-deployments-api/)
uses an existing config. The [configuration reference](https://docs.fly.io/reference/configuration)
documents the Docker target and secret-backed file settings used here.
App secrets are runtime settings; do not put them in Docker build arguments,
the repository, or `fly.toml`.

## 3. Check startup and networking

Logs must report:

```text
Worker preflight passed: FUSE, Bubblewrap, cgroup v2, clone3, and cleanup.
anton-fs gateway listening on [::]:2222
```

The listener's address may instead appear as `0.0.0.0:2222`. Before serving, the
worker probes a disposable **local** SQLite/file-backed FUSE volume, runs a
sandbox with actual resource controls, then unmounts the probe. It then mounts
your existing PostgreSQL/R2 volume with `--no-internal`. The gateway starts only
after that mount is ready. Loss of either required process stops the worker.
Cloud mount logs remain in `/run/anton-fs/juicefs.log` on the Machine because
upstream errors may contain connection details; do not paste them publicly.

For IPv4 clients, allocate a **dedicated IPv4** address for the app in Fly's
networking/IP settings. Raw SSH cannot use Fly's shared IPv4 HTTP/TLS routing.
A dedicated IPv6 address also works for clients with IPv6 connectivity. Keep
the port's handlers empty: adding HTTP, TLS termination, or PROXY protocol will
break this SSH server. See [Fly public services](https://docs.fly.io/networking/services).
Dedicated IPv4 and the running Machine incur Fly charges.

No Fly Volume is needed for the current gateway: file data and run directories
live on JuiceFS, and metadata lives in PostgreSQL. The worker cache is ephemeral.
The sandbox runtime contains only the static SFTP worker and empty grant mount
targets; this deployment does not provide an interactive shell or Python tasks.

## 4. Connect from a laptop

Give each approved user their assigned username, project name, app hostname,
and the **public** `bin/fly-deploy/host_key.pub` through a trusted channel. Users
keep their own approved SSH private keys locally:

```sh
make build
bin/anton-fs login \
  -server YOUR_APP.fly.dev:2222 \
  -user alice \
  -identity ~/.ssh/id_ed25519 \
  -host-key /path/from/admin/host_key.pub
bin/anton-fs projects
bin/anton-fs mount acme ~/anton-workspace
```

Use the actual project name and a local empty mountpoint. macOS mounts still
require macFUSE and SSHFS; [client setup and plain SFTP](mount.md) cover both.
Clients never need the PostgreSQL or R2 credentials. Verify both an allowed
operation and a denied operation before onboarding more users.

## Updates and local checks

Code changes can deploy through the dashboard's GitHub connection. Policy or
storage-secret changes require a new private bundle, updating the appropriate
Fly secrets, and a restart/redeploy. Retain the host key and its backup across
deployments. Updating policies this way disconnects active mounts; reconnect
afterward. Do not change volume identity or initialize storage as a deploy step.

Local checks, without cloud credentials:

```sh
python3 scripts/test-prepare-fly.py
docker build --target hosted -f deploy/Dockerfile.worker -t anton-fs-fly .
docker run --rm --privileged --cgroupns=host --network none \
  --mount type=bind,source=/sys/fs/cgroup,target=/sys/fs/cgroup \
  anton-fs-fly preflight
```

Run the privileged check only in a disposable Linux VM or development container
host: it enables controllers and creates/removes a dedicated cgroup parent. It
validates that environment, not the capability of a future Fly Machine.
