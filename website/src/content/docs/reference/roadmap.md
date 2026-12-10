---
title: Roadmap
description: The four connection methods and proposed milestone order.
---

swarm-fs will provide **four ways to connect to the same RBAC filesystem**. This is a proposed milestone order, not a dated delivery commitment.

| Milestone | Connection method | User experience | Current status |
| --- | --- | --- | --- |
| 1 — current | **swarm-fs CLI** | A local filesystem for your application. | Prototype on Linux and macOS through SSH/SFTP + SSHFS. |
| 2 | **swarm-fs SDK** | Read files directly from your application. | Go SDK over SSH/SFTP; HTTP API and further adapters planned. |
| 3 | **Kubernetes CSI** | Persistent volumes for your cluster. | Planned. No swarm-fs CSI integration yet. |
| 4 | **S3 API** | Connect with an SDK or the AWS CLI. | Planned. No RBAC-aware S3 endpoint yet. |

## Milestone 1: CLI mounts

- [x] SSH-key login, pinned host identity, project discovery, mount, and unmount.
- [x] The gateway enforces user/project roles through scoped mounts and sandboxed SFTP workers.
- [x] Linux SSHFS/FUSE 3 and macOS SSHFS/macFUSE FSKit support.
- [x] Separate Linux and macOS installation and mounting workflows.
- [x] Local host CLI lifecycle, dependency checks, and pinned local login.
- [x] Linux boundary tests and macOS FSKit file-operation checks.
- [ ] Packaged client releases and simplified installation/onboarding.
- [x] Reconnect using fresh authorization; Linux same-mount grants and revocation tests.
- [x] Managed FSKit authorization views: revision-bound namespaces, atomic path handoff, and native grant/revocation tests without replacing the FUSE volume.

## Milestone 1.1: Caching and performance — in progress

Caching supports all four access methods. Use the existing JuiceFS worker cache, measure workloads alongside SDK development,
then evaluate client and multi-worker caching. See
[caching design and Archil research](/swarm-fs/reference/caching/).

- [ ] C1: Cold/warm benchmarks for code, agent handoffs, and training inputs.
- [x] C1: Persistent worker cache, capacity/free-space limits, buffer/readahead
  budgets, and disk-pressure/recreation tests. Writeback remains disabled.
- [ ] C2: Authorized prefetch with bounded work, cancellation, and admin status;
  preserve the isolation of JuiceFS controls.
- [ ] C3: Measured freshness profiles for collaboration and immutable datasets.
- [ ] C4: Client caching and explicit refresh/handoff controls, with identity,
  content-version, reconnect, and revocation tests.
- [ ] C5: Shared caching across workers when measurements justify its cost;
  assess durable writeback as separate work.

## Milestone 2: Application and agent SDK — in progress

Follow the [composable design](/swarm-fs/reference/design/): shared storage and current
RBAC are core; harness memory formats, task scheduling, and review workflows are
application choices. Agents do not need a laptop mount.

- [x] Reusable Go client for scoped SFTP files and authenticated board RPC, using
  existing SSH identities; grouped file operations avoid a session per request.
- [x] Mount-free file CLI and opt-in synchronous remote gVisor execution, with
  policy rechecks, bounded concurrency, and cancellation on disconnect/revocation.
- [x] Independent optional board process, private service API, cursor waits, and
  current messaging authorization; board changes/outages do not revoke file views.
- [ ] Optional durable per-consumer acknowledgments and richer subscriptions.
- [ ] **Next:** add one thin MCP/framework adapter over the same client; keep orchestration
  and model calls independent of the filesystem service.
- [ ] Add HTTP access and additional language SDKs when integration needs justify
  another transport. Preserve the same policy and filesystem semantics.
- [ ] Delegated identities and scoped, revocable credentials beyond approved SSH keys.
- [ ] Benchmark grouped client calls, cold/warm reads, and execution startup.
- [ ] Durable execution queues and persistent task compute as optional extensions.

## Milestone 3: Kubernetes CSI

- [ ] Evaluate reuse of the upstream JuiceFS CSI driver for trusted node-side mounting.
- [ ] Map workload identities and PVC requests to approved projects and roles.
- [ ] Provision read-only/read/write scoped volumes with mount lifecycle and revocation.
- [ ] Keep metadata/object-storage credentials out of application pods.
- [ ] Test multiple pods that access the same project with different permissions.

## Milestone 4: S3-compatible API

- [ ] Authenticated S3-compatible endpoint for logical filesystem files.
- [ ] Map credentials and bucket/key requests to project roles and directory grants.
- [ ] Enforce authorized listings, reads, writes, deletes, and multipart operations.
- [ ] Define supported S3 semantics and test client compatibility.
- [ ] Keep direct R2 bucket access restricted to trusted storage components.

JuiceFS stores internal chunks in R2. Those objects are not the filesystem's logical filenames. This endpoint must serve the logical filesystem view.

## Shared requirements

- [ ] One identity/project/role policy model across every access method.
- [ ] The same allow/deny directory cases through every supported adapter.
- [ ] Documented consistency, session/credential expiry, revocation, and protocol semantics for each method.
- [ ] Per-file audit history across access methods.
- [x] Telemetry and Trace for agent runs, with MCP and gateway correlation
      and RBAC-checked training export.
- [x] Shared task timelines, durable outcome replay, and supervised export
      from observed model turns.
- [ ] OpenTelemetry export and a dashboard trace viewer.

## Additional roadmap

- [x] Local Astro admin dashboard for identities, SSH keys, memberships, roles,
  reviewed policy changes, delivery status, and access previews.
- [ ] SSO, delegated administrators, and remotely shared administration.
- [ ] Optional collaboration, write coordination, and review/merge integrations.
- [x] Opt-in synchronous remote gVisor execution using prepared runtimes.
- [x] Prepared Bash/Python CPU runtimes, build-time hashed dependencies, and runtime provenance.
- [x] CPU training/resume example with scoped datasets/results and fresh-mount persistence validation.
- [ ] Optional detached/persistent execution, GPU integration, and automated dependency builds.
- [x] gVisor OCI runner, shared JuiceFS grants, lifecycle tests, and local latency comparison.
- [ ] Validate gVisor on production worker hardware and benchmark Neon/R2 workloads; assess shared-mount syscall compatibility.
