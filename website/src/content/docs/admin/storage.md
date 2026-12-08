---
title: Storage with PostgreSQL and R2
description: Configure a JuiceFS volume backed by PostgreSQL metadata and Cloudflare R2.
---

The agent sandbox runs over an existing JuiceFS mount. Configure JuiceFS with `--storage s3` for Cloudflare R2 and a `postgres://` metadata URL. Both backends already exist. The sandbox policy and runner do not depend on the backend choice.

The trusted worker holds the database password, R2 credentials, and object cache. Agents receive directory mounts through gVisor. Agents use ordinary filesystem operations. The host JuiceFS client sends network requests to PostgreSQL and R2, even though task networking is disabled. The bucket contains JuiceFS objects. It is not a directly browsable copy of the project tree.

:::note[Adding secrets does not migrate a demo]
A demo or test uses SQLite metadata and local file objects. Adding cloud secrets to `.env` does not switch an existing demo to cloud storage. The gateway serves the filesystem under its configured project `Root`.
:::

## Prepare the connection settings

Use an existing R2 bucket. Use an Object Read & Write S3 credential scoped to that bucket. Use the bucket's account endpoint. Include a jurisdiction qualifier if required. See [R2 authentication](https://developers.cloudflare.com/r2/api/tokens/).

Use a dedicated PostgreSQL database and database role for the JuiceFS volume. JuiceFS creates and manages its metadata tables. Keep application RBAC records in separate application tables or a separate database. Never edit JuiceFS metadata tables to implement grants.

Copy the root environment template to `.env`, or to a private location outside agent grants such as `/etc/juicefs-agent/storage.env`:

```sh
cp -n .env.example .env
chmod 600 .env
```

| Variable | Value |
| --- | --- |
| `JUICEFS_BIN` | Absolute path to the worker's compatible JuiceFS executable |
| `META_URL` | `postgres://USER@HOST:5432/DATABASE?sslmode=verify-full` |
| `META_PASSWORD` | PostgreSQL role password, kept out of the URL |
| `R2_ENDPOINT` | Expected account S3 endpoint, without the bucket name or trailing slash |
| `R2_BUCKET` | Expected bucket name |
| `ACCESS_KEY`, `SECRET_KEY` | R2 S3 credentials used when initializing the volume |
| `JUICEFS_VOLUME` | Name for a fresh JuiceFS volume |
| `JUICEFS_MOUNTPOINT` | Worker mountpoint, for example `/srv/juicefs` |
| `JUICEFS_CACHE_DIR` | Cache outside the mount, for example `/var/cache/anton-fs` |

Keep the file private with `chmod 600`. Leave the password out of `META_URL`. The helper sources the environment file as trusted shell code. Tasks must not be able to modify it. JuiceFS reads the password from the environment. This keeps the password out of command arguments.

`ACCESS_KEY`, `SECRET_KEY`, and `JUICEFS_VOLUME` are only used for `format-new`.
The worker bundle uses `META_URL` to select the existing volume and reads its
R2 credentials from the JuiceFS metadata.

The helper does not load `.env` automatically. Pass its absolute path explicitly:

```sh
bash scripts/storage.sh check "$PWD/.env"
```

Only connection settings belong in `META_URL`: `sslmode`, `sslrootcert`, `sslcert`, `sslkey`, `connect_timeout`, `channel_binding`, `application_name`, and `search_path`. Other query parameters, including `password`, are rejected. Keep authentication secrets in `META_PASSWORD`. Set `R2_ENDPOINT` to the bare HTTPS account endpoint; user information, ports, paths, queries, and fragments are rejected. Validation errors do not echo the rejected URLs.

For a managed PostgreSQL service, replace the example metadata URL with the provider's address. Use `sslmode=verify-full` with the provider's CA configuration. The template's `sslmode=disable` is only for the loopback development service.

### Optional local PostgreSQL

The supplied Compose file uses `META_PASSWORD` as the initial database password. It stores metadata in a Docker volume:

```sh
docker compose --env-file /etc/juicefs-agent/storage.env \
  -f deploy/compose.storage.yaml up -d --wait
```

It exposes PostgreSQL on `127.0.0.1:15432`. On first startup, it creates the `juicefs` database and role. It does not start R2 or the sandbox runner. Changing `META_PASSWORD` does not rotate a password already stored in PostgreSQL.

## Check, initialize, and mount

The helper uses the external executable selected by `JUICEFS_BIN`:

```sh
bash scripts/storage.sh check /etc/juicefs-agent/storage.env
```

If the executable is missing, build the supplied Linux worker image. Run the check inside the image:

```sh
make worker-build
make worker-check
```

`worker-check` mounts the root `.env` read-only. It runs the check in the container. The container has `/usr/local/bin/juicefs` installed. This also works from macOS with a Linux Docker VM.

The worker image includes swarm-fs, gVisor, and FUSE tools. Its default check requests no special privileges. It performs no remote writes.

`check` validates local settings. It verifies that the executable advertises `--no-internal`. It does not connect to PostgreSQL or R2. It does not initialize a volume or prove cloud connectivity. The binary must include both `postgres` and `s3`. A minimal build compiled with `nopg` is unsuitable.

:::caution[Fresh volumes only]
Only initialize a **fresh volume** after you approve its creation in the selected database and bucket. `format-new` writes metadata tables and objects. Do not run it against existing data. Do not use it as a migration procedure.
:::

```sh
bash scripts/storage.sh format-new /etc/juicefs-agent/storage.env
```

This invokes `juicefs format --no-update --storage s3` with the R2 bucket URL. `--no-update` leaves an existing volume unchanged. It does not migrate a volume. It does not switch existing storage settings.

Mount an initialized volume in the foreground under a trusted worker supervisor:

```sh
bash scripts/storage.sh mount /etc/juicefs-agent/storage.env
```

The mount always includes `--no-internal --backup-meta 0` and an external cache directory. It reads bucket settings and R2 credentials from the existing volume metadata. It does not override an existing volume's storage configuration. It never formats automatically.

Hosted startup verifies the actual bucket and internal-control policy before
launching the gateway. For a manually supervised R2 mount, run the same check
with `bash scripts/storage.sh verify-mount /etc/juicefs-agent/storage.env`.

[Upstream R2 guidance](https://juicefs.com/docs/community/how_to_setup_object_storage/#r2) warns about listing-order compatibility for maintenance operations. It requires disabling automatic metadata backups. Arrange PostgreSQL backups and explicit metadata exports separately. Before you rely on maintenance tools, validate them against the chosen client and R2.

## Prepare the sandbox and gateway

1. Follow the [worker provisioning guide](/swarm-fs/agents/sandbox/#worker-requirements) to prepare the runtime and delegated cgroup parent.
2. Follow the [gateway setup guide](/swarm-fs/admin/gateway/) to generate a host key and copy the example configuration.
3. Create the source directories as the controller user. Use the example layout:

   | Purpose | Path |
   | --- | --- |
   | Actual JuiceFS mount | `/srv/juicefs` |
   | Project `Root` in configuration | `/srv/juicefs/agent-data` |
   | Frontend grant's source | `/srv/juicefs/agent-data/project/frontend` |
   | Task view | `/project/frontend` |
   | Developer view mounted at `~/acme` | `~/acme/frontend` |

Grant subdirectories. Never grant the JuiceFS volume root. Keep grant roots and their ancestors under controller administration.

## Try an offline volume

From the checkout, run the two-identity test without a cloud configuration.

```sh
make test-linux
```

The test builds the worker and starts disposable Linux containers. The tests run
with networking disabled and create a fresh JuiceFS volume backed by SQLite and
local file objects. They verify a writer and a read-only peer, scoped file views,
and artifact handoffs. Initial image builds may need to download dependencies.

For an interactive experiment, create your own fresh volume on a Linux worker
with JuiceFS and FUSE already available.

```sh
demo=$(mktemp -d)
mkdir "$demo/mount" "$demo/objects" "$demo/cache"
juicefs format --no-update --storage file --bucket "$demo/objects" \
  "sqlite3://$demo/meta.db" swarm-demo
juicefs mount --no-internal --backup-meta 0 --cache-dir "$demo/cache" \
  "sqlite3://$demo/meta.db" "$demo/mount"
```

Keep the mount running. Follow the gateway setup guide to prepare the runtime,
cgroup, and SSH keys. Set the example `gateway.json` project `Root` to
`$demo/mount/data` and `RunsRoot` to `$demo/mount/runs`. Create those directories
and the granted sources `data/project/frontend` and `data/project/backend` on
the mount. Use separate SSH keys for Alice and Bob. Start the gateway with
`swarm-fs serve --config gateway.json`. Alice can write under `/frontend` and
Bob can read those files while writing to `/backend`. [Gateway setup](/swarm-fs/admin/gateway/)

The same operator-managed approach works with a JuiceFS build that includes
your chosen metadata and object-storage drivers. Mount the initialized volume
with `--no-internal` before starting the gateway. For a different filesystem,
validate role isolation and the filesystem operations your workloads use.
Versioned publishing requires atomic hard links and directory sync.

## Where your data lives

| What you ran | What to expect |
| --- | --- |
| `make build` or `make worker-build` | Binaries and images only. No volume initialization |
| `check` or `make worker-check` | Local validation only. No cloud connection or writes |
| `make test-linux` or a temporary SQLite/file demo | Data inside the disposable Linux environment. No Neon or R2 data |
| `format-new` with a real cloud configuration | JuiceFS initialization in the selected database and bucket |
| File writes through a gateway serving the real cloud mount | Metadata in PostgreSQL. File data in JuiceFS objects in R2 |

In **Neon**, look for JuiceFS-managed metadata tables in the configured database. File text is not stored as an application document row. In **R2**, expect JuiceFS objects and blocks. Do not expect a plain `frontend/hello.txt` object that matches the filesystem path. Read files through JuiceFS or the swarm-fs gateway.

If the cloud services remain empty, first confirm which filesystem is mounted under the gateway's project `Root`. A local SQLite/file demo can use the same project names and roles as the cloud setup. Its data is entirely separate. Temporary helpers under `bin/mac-demo/`, if present, are Git-ignored. They are not part of a fresh checkout.

## Binaries versus maintaining a JuiceFS fork

The executable must support `--no-internal`. `--hide-internal` is insufficient. Upstream documents `--no-internal` as a v1.5 feature. Pin a tested upstream build that includes it. Do not assume every stable binary has it. The helper rejects an executable that lacks the flag.

A service with an S3-compatible API can use the existing S3 backend through configuration. A truly new native object-storage or metadata engine needs a custom Go build. It also needs source-level driver registration. Stock binaries do not load arbitrary external driver plugins. Core behavior changes still require an upstream contribution or a maintained patch.

:::caution[Existing-volume migrations]
Migrating an existing volume needs a separate, approved plan for metadata and objects. Coordinate writers. Preserve volume identity and object keys. Transfer metadata. Copy and verify objects. Switch all workers together.

Changing the metadata URL or bucket URL alone does not move existing files. The helper deliberately contains no migration, reset, load, or destroy command.
:::

## Read-cache budgets

The storage helper explicitly disables writeback and open-file metadata caching.
It defaults to `JUICEFS_CACHE_SIZE_MB=1024`,
`JUICEFS_CACHE_FREE_SPACE_RATIO=0.2`, `JUICEFS_BUFFER_SIZE_MB=64`,
`JUICEFS_MAX_READAHEAD_MB=8`, and `JUICEFS_PREFETCH=1`. Change these trusted worker
settings before startup; a buffer budget is not a whole-worker memory cap.
Persist `JUICEFS_CACHE_DIR` on local disk to keep read blocks across recreation.
Neither cache tuning nor cache loss changes the volume's metadata/bucket settings.
