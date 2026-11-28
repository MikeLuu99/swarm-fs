---
title: Storage with PostgreSQL and R2
description: Configure a JuiceFS volume backed by PostgreSQL metadata and Cloudflare R2.
---

The agent sandbox runs over an existing JuiceFS mount. Configure JuiceFS with `--storage s3` for Cloudflare R2 and a `postgres://` metadata URL. Both backends already exist; the sandbox policy and runner do not depend on the backend choice.

The trusted worker holds the database password, R2 credentials, and object cache. Agents receive directory mounts through Bubblewrap and use ordinary filesystem operations. The host JuiceFS client performs network requests to PostgreSQL and R2 even though task networking is disabled. The bucket contains JuiceFS objects, not a directly browsable copy of the project tree.

:::note[Adding secrets does not migrate a demo]
A demo or test uses SQLite metadata and local file objects. Adding cloud secrets to `.env` does not switch an existing demo to cloud storage. The gateway serves whatever filesystem is underneath its configured project `Root`.
:::

## Prepare the connection settings

Use an existing R2 bucket with an Object Read & Write S3 credential scoped to that bucket. Use its account endpoint, including a jurisdiction qualifier if required. See [R2 authentication](https://developers.cloudflare.com/r2/api/tokens/).

Use a dedicated PostgreSQL database and database role for the JuiceFS volume. JuiceFS creates and manages its metadata tables. Keep application RBAC records in separate application tables or a separate database; never edit JuiceFS metadata tables to implement grants.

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
| `R2_ENDPOINT` | Account S3 endpoint, without the bucket name or trailing slash |
| `R2_BUCKET` | Bucket name |
| `ACCESS_KEY`, `SECRET_KEY` | R2 S3 credentials used when initializing the volume |
| `JUICEFS_VOLUME` | Name for a fresh JuiceFS volume |
| `JUICEFS_MOUNTPOINT` | Worker mountpoint, for example `/srv/juicefs` |
| `JUICEFS_CACHE_DIR` | Cache outside the mount, for example `/var/cache/anton-fs` |

Keep the file private (`chmod 600`) and leave the password out of `META_URL`. The helper sources the environment file as trusted shell code; tasks must not be able to modify it. JuiceFS reads the password from the environment, keeping it out of command arguments. No separate password file is required. R2 access keys are supplied through the environment when formatting a new volume.

The helper does not load `.env` automatically. Pass its absolute path explicitly:

```sh
bash scripts/storage.sh check "$PWD/.env"
```

For a managed PostgreSQL service, replace the example metadata URL with the provider's address and use `sslmode=verify-full` with its CA configuration. The template's `sslmode=disable` is only for the loopback development service.

### Optional local PostgreSQL

The supplied Compose file uses `META_PASSWORD` as the initial database password and persists metadata in a Docker volume:

```sh
docker compose --env-file /etc/juicefs-agent/storage.env \
  -f deploy/compose.storage.yaml up -d --wait
```

It exposes PostgreSQL on `127.0.0.1:15432` and creates the `juicefs` database and role on first startup. It does not start R2 or the sandbox runner. Changing `META_PASSWORD` does not rotate a password already stored in PostgreSQL.

## Check, initialize, and mount

The helper uses the external executable selected by `JUICEFS_BIN`:

```sh
bash scripts/storage.sh check /etc/juicefs-agent/storage.env
```

If the executable is missing, build the supplied Linux worker image and run the check inside it:

```sh
make worker-build
make worker-check
```

`worker-check` mounts the root `.env` read-only and runs the check in the container, where `/usr/local/bin/juicefs` is installed. This also works from macOS with a Linux Docker VM. The worker image includes swarm-file-system, Bubblewrap, and FUSE tools; its default check requests no special privileges and performs no remote writes.

`check` validates local settings and verifies that the executable advertises `--no-internal`. It does not connect to PostgreSQL or R2, initialize a volume, or prove cloud connectivity. The binary must include both `postgres` and `s3`; a minimal build compiled with `nopg` is unsuitable.

:::caution[Fresh volumes only]
Only after approving creation of a **fresh volume** in the selected database and bucket, explicitly initialize it. `format-new` writes metadata tables and objects. Do not run it against existing data as a migration procedure.
:::

```sh
bash scripts/storage.sh format-new /etc/juicefs-agent/storage.env
```

This invokes `juicefs format --no-update --storage s3` with the R2 bucket URL. `--no-update` leaves an existing volume unchanged; it does not migrate a volume or switch its existing storage settings.

Mount an initialized volume in the foreground under a trusted worker supervisor:

```sh
bash scripts/storage.sh mount /etc/juicefs-agent/storage.env
```

The mount always includes `--no-internal --backup-meta 0` and an external cache directory. It reads the bucket settings and R2 credentials from the existing volume metadata; it does not override an existing volume's storage configuration. It never formats automatically.

[Upstream R2 guidance](https://juicefs.com/docs/community/how_to_setup_object_storage/#r2) warns about listing-order compatibility for maintenance operations and requires disabling automatic metadata backups. Arrange PostgreSQL backups and explicit metadata exports separately, and validate maintenance tools against the chosen client and R2 before relying on them.

## Prepare the sandbox and gateway

1. Follow the [worker provisioning guide](/swarm-file-system/agents/sandbox/#worker-requirements) to prepare the runtime and delegated cgroup parent.
2. Follow the [gateway setup guide](/swarm-file-system/admin/gateway/) to generate a host key and copy the example configuration.
3. Create the source directories as the controller user. With the example layout:

   | Purpose | Path |
   | --- | --- |
   | Actual JuiceFS mount | `/srv/juicefs` |
   | Project `Root` in configuration | `/srv/juicefs/agent-data` |
   | Frontend grant's source | `/srv/juicefs/agent-data/project/frontend` |
   | Task view | `/project/frontend` |
   | Developer view mounted at `~/acme` | `~/acme/frontend` |

Grant subdirectories, never the JuiceFS volume root. Keep grant roots and their ancestors under controller administration.

## Where your data lives

| What you ran | What to expect |
| --- | --- |
| `make build` or `make worker-build` | Binaries/images only; no volume initialization |
| `check` or `make worker-check` | Local validation only; no cloud connection or writes |
| `make test-linux` or a temporary SQLite/file demo | Data inside the disposable Linux environment; no Neon or R2 data |
| `format-new` with a real cloud configuration | JuiceFS initialization in the selected database and bucket |
| File writes through a gateway serving the real cloud mount | Metadata in PostgreSQL; file data in JuiceFS objects in R2 |

In **Neon**, look for JuiceFS-managed metadata tables in the configured database. The text of a file is not stored as an application document row. In **R2**, expect JuiceFS objects and blocks, not a plain `frontend/hello.txt` object matching the filesystem path. Read files through JuiceFS or the swarm-file-system gateway.

If the cloud services remain empty, first confirm which filesystem is mounted under the gateway's project `Root`. A local SQLite/file demo can have the same project names and roles as the cloud setup while using entirely separate data. Temporary helpers under `bin/mac-demo/`, if present, are Git-ignored and are not part of a fresh checkout.

## Binaries versus maintaining a JuiceFS fork

The executable must support `--no-internal`; `--hide-internal` is insufficient. Upstream documents `--no-internal` as a v1.5 feature. Pin a tested upstream build that includes it rather than assuming every stable binary has it. The helper rejects an executable that lacks the flag.

A service with an S3-compatible API can use the existing S3 backend through configuration. A genuinely new native object-storage or metadata engine needs a custom Go build and source-level driver registration; stock binaries do not load arbitrary external driver plugins. Core behavior changes still require an upstream contribution or a maintained patch.

:::caution[Existing-volume migrations]
Migrating an existing volume needs a separate, approved plan for both metadata and objects: coordinate writers, preserve volume identity and object keys, transfer metadata, copy and verify objects, and switch workers together. Changing the metadata URL or bucket URL alone does not move existing files. The helper deliberately contains no migration, reset, load, or destroy command.
:::
