# Deploy from GitHub to Fly.io

This deploys the SSH/SFTP gateway and its Linux sandbox worker. PostgreSQL and
R2 remain external services. Developers connect to port **2222** with the
swarm-fs CLI or SFTP. This deployment does not expose the separate
local admin dashboard over HTTP.

**Compatibility status:** We tested the hosted image in a privileged Linux
container. The test reads existing PostgreSQL/R2 files and denies out-of-role
operations. We have not verified the image on a real Fly Machine. At startup,
the worker checks the Machine's capabilities before it connects to cloud storage
or serves users.

Fly's guest cgroup configuration must expose writable **cgroup v2**
with `cpu`, `memory`, `pids`, and `cgroup.kill`. It must also provide working
`clone3`, user namespaces, gVisor, and `/dev/fuse`. A Docker image alone
cannot supply these kernel capabilities. If preflight fails, resolve the guest
configuration with Fly or use a compatible Linux worker. The application does
not weaken isolation.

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

Use a stable, unencrypted gateway **host** key. This key identifies the server
to clients. It is separate from the users' login keys. Reuse an existing gateway
host key when you move that service, or generate a new key once:

```sh
mkdir -p bin/fly-inputs
chmod 700 bin/fly-inputs
ssh-keygen -t ed25519 -N '' -f bin/fly-inputs/host_key
```

Package your trusted `.env`, gateway JSON, and host key locally. This step
requires Python 3, Bash, and `ssh-keygen`. You do not need the Fly CLI or a Fly
login:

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
existing output directory. Use `--output bin/fly-deploy-next` for an update.
The gateway still performs its full configuration validation at startup.

## 2. Connect GitHub in Fly's dashboard

1. Choose an available app name and update `app` in the repository's
   [`fly.toml`](../fly.toml) to match. Commit that setting. The default region
   is Seattle (`sea`). Choose a region close to your metadata database.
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
   encryption. Treat the entire file as credentials.

   | Fly app secret | Decoded file on the Machine |
   | --- | --- |
   | `ANTONFS_STORAGE_ENV` | `/run/anton-fs/storage.env` |
   | `ANTONFS_GATEWAY_CONFIG` | `/run/anton-fs/gateway.json` |
   | `ANTONFS_SSH_HOST_KEY` | `/run/anton-fs/host_key` |

5. Deploy or redeploy after saving all three secrets. If launch starts before
   you can enter the secrets, the first attempt will fail closed. Add the secrets
   and redeploy. Enable deploy-on-push if desired. This dashboard flow needs no
   GitHub Actions workflow and no GitHub-stored Fly API token.
6. Check Machines/scale and keep **one** running Machine for this prototype.
   `min_machines_running` does not cap the Machine count. Fly may initially
   create more than one. Keep autostop off to preserve active mount sessions.

Fly's [GitHub launch flow](https://fly.io/changelog/experimental-deployments-api/)
uses an existing config. The [configuration reference](https://docs.fly.io/reference/configuration)
documents the Docker target and secret-backed file settings used here.
App secrets are runtime settings. Do not put them in Docker build arguments,
the repository, or `fly.toml`.

## 3. Check startup and networking

Logs must report:

```text
Worker preflight passed: FUSE, gVisor, cgroup v2, clone3, and cleanup.
anton-fs gateway listening on [::]:2222
```

The listener's address may instead appear as `0.0.0.0:2222`. Before serving, the
worker probes a disposable **local** SQLite/file-backed FUSE volume. It runs a
sandbox with actual resource controls. It then unmounts the probe. After that,
it mounts your existing PostgreSQL/R2 volume with `--no-internal`. The gateway
starts only after that mount is ready.

Loss of either required process stops the worker. Cloud mount logs remain in
`/run/anton-fs/juicefs.log` on the Machine
because upstream errors may contain connection details. Do not paste them publicly.

For IPv4 clients, allocate a **dedicated IPv4** address for the app in Fly's
networking/IP settings. Raw SSH cannot use Fly's shared IPv4 HTTP/TLS routing.
A dedicated IPv6 address also works for clients with IPv6 connectivity. Keep
the port's handlers empty: adding HTTP, TLS termination, or PROXY protocol will
break this SSH server. See [Fly public services](https://docs.fly.io/networking/services).
Dedicated IPv4 and the running Machine incur Fly charges.

No Fly Volume is needed for the current gateway. File data and run directories
live on JuiceFS, and metadata lives in PostgreSQL. The worker cache is ephemeral.
The sandbox runtime contains only the static SFTP worker and empty grant mount
targets. This deployment does not provide an interactive shell or Python tasks.

## 4. Connect from a laptop

Give each approved user their assigned username, project name, app hostname,
and the **public** `bin/fly-deploy/host_key.pub` through a trusted channel. Users
keep their own approved SSH private keys locally:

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

Use the actual project name and a local empty mountpoint. macOS mounts still
require macFUSE and SSHFS. See [client setup and plain SFTP](mount.md) for both.
Clients never need the PostgreSQL or R2 credentials. Verify both an allowed
operation and a denied operation before onboarding more users.

## Updates and local checks

Code changes can deploy through the dashboard's GitHub connection. Policy or
storage-secret changes require a new private bundle, new Fly secrets, and a
restart or redeploy. Retain the host key and its backup across deployments. When
you update policies this way, active mounts disconnect. Reconnect afterward. Do
not change volume identity or initialize storage as a deploy step.

Local checks, without cloud credentials:

```sh
python3 scripts/test-prepare-fly.py
docker build --target hosted -f deploy/Dockerfile.worker -t anton-fs-fly .
docker run --rm --privileged --cgroupns=host --network none \
  --mount type=bind,source=/sys/fs/cgroup,target=/sys/fs/cgroup \
  anton-fs-fly preflight
```

Run the privileged check only in a disposable Linux VM or development container
host. It enables controllers and creates/removes a dedicated cgroup parent. It
validates that environment, not the capability of a future Fly Machine.

## Delegated cgroup roots and optional state

Set `ANTONFS_CGROUP_ROOT` only when the Linux worker has a different writable cgroup v2 delegation. The entrypoint uses `<root>/anton-fs-tasks` for both preflight and the served gateway. Its trusted `serve -cgroup-parent PATH` override remains in effect when the policy reloads; the source policy file is not rewritten.

The secret packager remaps an optional nonempty `StateRoot` into `/srv/juicefs`, with the same scope checks as `Root` and `RunsRoot`. Omitted or empty state roots stay disabled. A project without roles can remain provisioned but grants no filesystem access until an administrator assigns a role and membership.
