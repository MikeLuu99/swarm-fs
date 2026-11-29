---
title: Roadmap
description: The four connection methods and proposed milestone order.
---

swarm-fs will provide **four ways to connect to the same RBAC filesystem**. This is a proposed milestone order, not a dated delivery commitment.

| Milestone | Connection method | User experience | Current status |
| --- | --- | --- | --- |
| 1 — current | **swarm-fs CLI** | A local filesystem for your application. | Prototype on Linux and macOS through SSH/SFTP + SSHFS. |
| 2 | **swarm-fs SDK** | Read files directly from your application. | Planned. No public application SDK/API yet. |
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

Caching supports all four access methods. Start with the existing JuiceFS worker
cache before the SDK, then evaluate client and multi-worker caching. See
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

## Milestone 2: Application and agent SDK

- [ ] Authenticated file API that derives project roles from the caller.
- [ ] SDK for file reads and listings, followed by role-authorized writes.
- [ ] Delegated agent identities and scoped, revocable credentials.
- [ ] Agent framework/MCP adapters over this access path.
- [ ] Keep command execution inside the worker sandbox. File access must not require a local mount or macFUSE.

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

## Additional roadmap

- [x] Local Astro admin dashboard for identities, SSH keys, memberships, roles,
  reviewed policy changes, delivery status, and access previews.
- [ ] SSO, delegated administrators, and remotely shared administration.
- [ ] Agent collaboration, write coordination, and review/merge workflows.
- [ ] Remote sandboxed execution with prepared dependency environments.
- [x] gVisor OCI runner, shared JuiceFS grants, lifecycle tests, and local latency comparison.
- [ ] Validate gVisor on production worker hardware and benchmark Neon/R2 workloads; assess shared-mount syscall compatibility.
