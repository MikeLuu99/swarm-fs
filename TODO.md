# swarm-fs roadmap and connection timeline

The project will provide **four ways to connect to the same RBAC filesystem**.
This is a proposed milestone order, not a dated delivery commitment.

| Milestone | Connection method | User experience | Current status |
| --- | --- | --- | --- |
| 1 — current | **swarm-fs CLI** | A local filesystem for your application. | Prototype implemented on Linux and macOS through SSH/SFTP + SSHFS. |
| 2 | **swarm-fs SDK** | Read files directly from your application. | Planned; no public application SDK/API yet. |
| 3 | **Kubernetes CSI** | Persistent volumes for your cluster. | Planned; no anton-fs CSI integration yet. |
| 4 | **S3 API** | Connect with your SDK or the AWS CLI. | Planned; no RBAC-aware S3 endpoint yet. |

## Milestone 1: CLI mounts

- [x] Implement SSH-key login, pinned host identity, project discovery, mount,
  and unmount.
- [x] Enforce user/project roles through scoped mounts and sandboxed SFTP workers.
- [x] Support Linux SSHFS/FUSE 3 and macOS SSHFS/macFUSE FSKit.
- [x] Document separate Linux/macOS installation and mounting workflows.
- [x] Add the `anton` CLI name, local Docker host initialization/lifecycle,
  dependency checks, and pinned `login --local` using existing PostgreSQL/R2.
- [x] Verify Linux boundaries automatically and macOS FSKit file operations
  against the configured remote volume.
- [ ] Publish packaged client releases and simplify installation/onboarding.
- [x] Reconnect CLI mounts using fresh authorization; verify Linux same-mount grants, revocation, and old handles.
- [x] Refresh macOS FSKit authorization through revision-bound namespaces and an atomic public-path handoff; validate cached missing paths, grants, revocation/restoration, and one persistent transport. Existing handles/working directories must be reopened.

## Milestone 1.1: Caching and performance — in progress

Caching applies across the four connection methods. Deliver the worker read-cache
milestone before the SDK; evaluate client and multi-worker caching later. See the
[caching design and Archil research](website/src/content/docs/reference/caching.md).

- [ ] C1: Benchmark cold/warm repository reads, agent handoffs, and training data;
  measure latency, R2 requests/bytes, metadata queries, memory, and cache use.
- [x] C1: Add an optional persistent worker cache volume and explicit capacity,
  free-space, buffer, and readahead settings using upstream JuiceFS.
- [x] C1: Test cache loss, disk pressure, container recreation, and RBAC boundaries;
  keep asynchronous writeback disabled.
- [ ] C2: Add role-authorized prefetch, byte/concurrency/deadline budgets,
  cancellation, and admin cache status; preserve `--no-internal`.
- [ ] C3: Define and test freshness profiles for collaboration and immutable
  training data, including changed files and newly created directory entries.
- [ ] C4: Evaluate scoped client caching, refresh/handoff controls, reconnects,
  and revocation behavior; worker caching alone does not remove client RTT.
- [ ] C5: Evaluate shared caching across workers only after measurements justify
  the cost; assess replicated writeback durability separately.

## Milestone 2: Application and agent SDK

- [ ] Add an authenticated file API that derives project roles from the caller.
- [ ] Provide an SDK for file reads and listings, followed by role-authorized
  writes and other supported file operations.
- [ ] Support delegated agent identities and scoped, revocable credentials.
- [ ] Add agent framework/MCP adapters over this access path. These are SDK
  integrations, not a fifth filesystem connection method.
- [ ] Keep command execution inside the worker's sandbox boundary; file access
  must not require a local mount or macFUSE on the application's machine.

## Milestone 3: Kubernetes CSI

- [ ] Evaluate reuse of the upstream JuiceFS CSI driver for trusted node-side
  mounting, with anton-fs enforcing the authorized workload view.
- [ ] Map workload identities and PVC requests to approved projects and roles.
- [ ] Provision read-only/read/write scoped volumes with mount/unmount lifecycle
  handling and revocation behavior.
- [ ] Keep metadata/object-storage credentials out of application pods.
- [ ] Test multiple pods accessing the same project with different permissions.

## Milestone 4: S3-compatible API

- [ ] Expose logical filesystem files through an authenticated S3-compatible
  endpoint, accessible with application SDKs and the AWS CLI.
- [ ] Map credentials and bucket/key requests to project roles and directory grants.
- [ ] Enforce authorized listings, reads, writes, deletes, and multipart operations.
- [ ] Define supported S3 semantics and test client compatibility.
- [ ] Keep direct R2 bucket access restricted to trusted storage components.
  JuiceFS stores internal chunks in R2; those objects are not the filesystem's
  logical filenames. This endpoint must serve the logical filesystem view.

## Requirements shared by all four methods

- [ ] Use one identity/project/role policy model across every access method.
- [ ] Test the same allow/deny directory cases through every supported adapter.
- [ ] Document consistency, session/credential expiry, revocation, and supported
  filesystem or protocol semantics for each method.
- [ ] Add per-file audit history across access methods.

## Additional roadmap

- [x] Local Astro admin dashboard: admin sign-in, SSH keys, identities,
  memberships, directory roles, reviewed policy changes, and access previews.
- [ ] SSO, delegated administrators, and remotely shared administration.
- [x] Project message boards: channels, threads, authenticated authors, local SQLite, cursors, and retry-safe posts.
- [x] Optional persistent private agent state, preserved across new sandbox sessions.
- [ ] Automated agent orchestration, file conflict resolution, and review/merge workflows.
- [ ] Remote sandboxed execution with prepared dependency environments.
- [x] gVisor OCI runner, shared JuiceFS grants, lifecycle tests, and local latency comparison.
- [ ] Validate gVisor on production worker hardware and benchmark Neon/R2 workloads; assess shared-mount syscall compatibility.

Current mounting instructions: [Linux](docs/mount.md#linux-client),
[macOS](docs/mount.md#macos-client), and [local Docker / OrbStack hosting](docs/local-docker.md).
