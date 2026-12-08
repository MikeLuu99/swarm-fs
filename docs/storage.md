# R2 data and PostgreSQL metadata for agent workers

The agent sandbox runs over an existing JuiceFS mount. Configure JuiceFS with
`--storage s3` for Cloudflare R2 and a `postgres://` metadata URL. Both backends
already exist. The sandbox policy and runner do not depend on the backend choice.

The trusted worker holds the database password, R2 credentials, and object cache.
gVisor gives agents directory mounts. Agents use ordinary filesystem
operations. The host JuiceFS client sends network requests to PostgreSQL and R2
even though task networking is off. The bucket contains JuiceFS objects, not a
directly browsable copy of the project tree.

## Prepare the connection settings

Use an existing R2 bucket with an Object Read & Write S3 credential scoped to that
bucket. Use its account endpoint, including a jurisdiction qualifier if required.
See [R2 authentication](https://developers.cloudflare.com/r2/api/tokens/).

Use a dedicated PostgreSQL database and database role for the JuiceFS volume.
JuiceFS creates and manages its metadata tables. Keep application RBAC records in
separate application tables or a separate database. Never edit JuiceFS metadata
tables to implement grants.

Copy the root [environment template](../.env.example) to `.env`, or to a private
location outside agent grants such as `/etc/juicefs-agent/storage.env`. The root
template is for a managed PostgreSQL connection. The
[local development template](../config/storage.env.example) selects the optional
PostgreSQL Compose service instead. Restrict access to the controller user.

Set `META_PASSWORD` to the PostgreSQL role's password in that environment file.
Keep the file private (`chmod 600 .env`) and leave the password out of `META_URL`.
Omit the PostgreSQL port to use the default, or specify a numeric port from 1
through 65535. Enclose IPv6 addresses in brackets, as in `postgres://USER@[::1]:5432/DATABASE`.
The helper sources the environment file as trusted shell code. Tasks must not be
able to modify it.

JuiceFS reads the password from the environment. This keeps it out of command
arguments. You do not need a separate password file.
You supply R2 access keys through the environment when you format a new volume.

Only connection settings belong in `META_URL`: `sslmode`, `sslrootcert`, `sslcert`, `sslkey`, `connect_timeout`, `channel_binding`, `application_name`, and `search_path`. Other query parameters, including `password`, are rejected. Keep authentication secrets in `META_PASSWORD`. Set `R2_ENDPOINT` to the bare HTTPS account endpoint; user information, ports, paths, queries, and fragments are rejected. Validation errors do not echo the rejected URLs.

For a root `.env` file, pass its absolute path to the helper, for example:

```sh
bash scripts/storage.sh check "$PWD/.env"
```

The helper does not load `.env` automatically. In the commands below, replace
`/etc/juicefs-agent/storage.env` with `"$PWD/.env"` if that is your chosen location.

For a managed PostgreSQL service, replace the example metadata URL with the
provider's address and use `sslmode=verify-full` with its CA configuration.
The template's `sslmode=disable` is only for the loopback development service.

For optional local PostgreSQL development, the supplied Compose file uses
`META_PASSWORD` as the initial database password and persists metadata in a Docker
volume:

```sh
docker compose --env-file /etc/juicefs-agent/storage.env \
  -f deploy/compose.storage.yaml up -d --wait
```

It exposes PostgreSQL on `127.0.0.1:15432` and creates the `juicefs` database and
role on first startup. It does not start R2 or the sandbox runner. Changing
`META_PASSWORD` does not rotate a password that PostgreSQL already stores.

## Check, initialize, and mount

The helper uses the external executable that `JUICEFS_BIN` selects:

```sh
bash scripts/storage.sh check /etc/juicefs-agent/storage.env
```

If the executable is missing, build the supplied Linux worker image:

```sh
make worker-build
make worker-check
```

`worker-check` mounts the root `.env` read-only and runs the check inside the
container, where `/usr/local/bin/juicefs` is available. This also works from
macOS with a Linux Docker VM. The worker image includes anton-fs, gVisor,
and FUSE tools. Its default check requests no special privileges and makes no
remote writes. FUSE mounting and sandbox execution still require a Linux
worker with the namespace permissions and cgroup delegation from the sandbox
guide. The Docker image alone does not provision those permissions.

`check` validates local settings and verifies that the executable advertises
`--no-internal`. It does not connect to PostgreSQL or R2, initialize a volume, or
prove cloud connectivity. The binary must include both `postgres` and `s3`. A
minimal build compiled with `nopg` is unsuitable.

Only after approving creation of a **fresh volume** in the selected database and
bucket, explicitly initialize it:

```sh
bash scripts/storage.sh format-new /etc/juicefs-agent/storage.env
```

This invokes `juicefs format --no-update --storage s3` with the R2 bucket URL.
`--no-update` leaves an existing volume unchanged. It does not migrate a volume
or switch its existing storage settings. Formatting a new volume writes metadata
tables and objects to the selected services. Do not run it against existing data
as a migration procedure.

Mount an initialized volume in the foreground under a trusted worker supervisor:

```sh
bash scripts/storage.sh mount /etc/juicefs-agent/storage.env
```

The mount always includes `--no-internal --backup-meta 0` and an external cache
directory. It reads the bucket settings and R2 credentials from the existing
volume metadata. It does not override an existing volume's storage configuration.
It never formats automatically. Use the layout and launcher instructions in the
[sandbox guide](sandbox.md) after the mount is ready.

`ACCESS_KEY`, `SECRET_KEY`, and `JUICEFS_VOLUME` are creation inputs. Packaged
workers omit them and check the actual bucket and internal-control policy before
serving. Run `bash scripts/storage.sh verify-mount /etc/juicefs-agent/storage.env`
to perform the same check on a manual mount.

For an offline two-identity test and the operator-managed mount workflow, see
the [storage guide](../website/src/content/docs/admin/storage.md#try-an-offline-volume).

[Upstream R2 guidance](https://juicefs.com/docs/community/how_to_setup_object_storage/#r2)
warns about listing-order compatibility for maintenance operations and requires
that you disable automatic metadata backups. The helper follows that guidance.
Arrange PostgreSQL backups and explicit metadata exports separately, and validate
maintenance tools against the chosen client and R2 before you rely on them.

## Binaries versus maintaining a JuiceFS fork

Our intended application boundary is:

| Component | Responsibility |
| --- | --- |
| Agent controller | Authentication, roles, directory grants, task scheduling |
| Sandbox runner | gVisor or Bubblewrap, namespaces, limits, process lifecycle |
| JuiceFS executable | FUSE filesystem, metadata transactions, object operations |
| PostgreSQL | JuiceFS metadata persistence |
| Cloudflare R2 | JuiceFS object persistence |

This repository contains the controller and runner. It invokes an external,
pinned JuiceFS executable and has no dependency on the JuiceFS Go module.
Upstream maintains the filesystem core and storage engines.

The executable must support `--no-internal`. `--hide-internal` is insufficient.
Upstream documents `--no-internal` as a v1.5 feature. Pin a tested upstream build
that includes it instead of assuming every stable binary has it. The helper
rejects an executable that lacks the flag.

A service with an S3-compatible API can use the existing S3 backend through
configuration. A genuinely new native object-storage or metadata engine needs
a custom Go build and source-level driver registration. Stock binaries do not
load arbitrary external driver plugins. The registration interfaces are in
[upstream object storage registration](https://github.com/juicedata/juicefs/blob/main/pkg/object/object_storage.go)
and [upstream metadata registration](https://github.com/juicedata/juicefs/blob/main/pkg/meta/interface.go). A driver may live in
a separate module where those interfaces suffice, but core behavior changes
still require an upstream contribution or a maintained patch.

## Existing-volume migrations

Migrating an existing volume needs a separate, approved plan for both metadata
and objects: coordinate writers, preserve volume identity and object keys,
transfer metadata, copy and verify objects, and switch workers together.
Changing the metadata URL or bucket URL alone does not move existing files.
The helper deliberately contains no migration, reset, load, or destroy command.

## Read-cache budgets

The storage helper explicitly disables writeback and open-file metadata caching.
It defaults to `JUICEFS_CACHE_SIZE_MB=1024`,
`JUICEFS_CACHE_FREE_SPACE_RATIO=0.2`, `JUICEFS_BUFFER_SIZE_MB=64`,
`JUICEFS_MAX_READAHEAD_MB=8`, and `JUICEFS_PREFETCH=1`. Change these trusted worker
settings before startup; a buffer budget is not a whole-worker memory cap.
Persist `JUICEFS_CACHE_DIR` on local disk to keep read blocks across recreation.
Neither cache tuning nor cache loss changes the volume's metadata/bucket settings.
