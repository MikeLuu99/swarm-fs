---
title: Local admin dashboard
---

The swarm-fs dashboard manages the gateway's existing RBAC policy. The policy covers SSH public keys, identities, project memberships, roles, and directory grants. Astro builds static assets. The Go CLI serves the UI and its authenticated admin API on loopback. There is no dashboard database or production Node process.

The public documentation site remains in `website/`. The local application is in `dashboard/`. It is not published with the GitHub Pages documentation.

## Start

First configure the local host with `swarm-fs host init`, as described in the [local hosting guide](/swarm-fs/admin/local-docker/). Then run the following from the repository root:

```sh
make dashboard
```

This command builds the Go CLI. It installs the dashboard's locked Node dependencies. It builds Astro and starts `http://127.0.0.1:8787`. Node must satisfy the pinned Astro package's requirements. Node is needed to build the UI. It is not needed to serve the UI.

If an earlier CLI or `make local-up` started the worker, run the current `bin/swarm-fs host up` once. Do this before you apply dashboard changes. That command upgrades the policy mount. It can disconnect existing mounts. The dashboard remains usable for viewing and drafting policy without a worker restart.

The terminal prints a random admin access code. Enter it in the dashboard. The code belongs to this server launch. Keep it private. Leave the command running. Use Ctrl-C to stop it.

Filesystem clients and the Docker worker have independent lifecycles. Closing the dashboard does not stop either one.

After the first build:

```sh
bin/swarm-fs dashboard
# Select a different local deployment or dashboard port:
bin/swarm-fs dashboard --state-dir /absolute/path/to/state --listen 127.0.0.1:8789
```

`--assets /absolute/path/to/dashboard/dist` locates the built frontend. Use it when you run outside the checkout. The server rejects a non-loopback listen address. This prototype is for the trusted administrator of a local development host. Do not expose it through a public reverse proxy or tunnel.

## Manage access

1. **Identities:** add a person or agent by name. Paste one or more SSH **public** keys. Choose the project roles. Editing an identity can add or remove public keys. It can also change memberships. Removing an identity revokes its keys and all project memberships.
2. **Roles & permissions:** select an existing project. Then create or edit a role's relative source directories, sandbox targets, and read-only or read/write modes. Writable targets belong under `/project`. `/memory` and `/inputs` remain read-only. They are not exported through SFTP.
3. **Review changes:** edits stay in the browser as an unpublished draft. Review the summary. Apply it explicitly to save the gateway policy.
4. **Access explorer:** check a saved policy's allow or deny decision for an identity, project, mounted path, and read/write operation. This is a policy preview. It does not access file data or resolve symlinks. The worker performs those checks when a real request is made.

Unassign a role before you delete it. The system rejects role combinations that create overlapping source and target mounts. This matches the sandbox's restrictions. The gateway's SSH parser validates all public keys.

The dashboard edits access to **existing** project directories. It does not create remote directories. It does not provision new storage, change project roots, or format a filesystem. It does not change execution identity, resource limits, runtime images, metadata URLs, R2 configuration, or SSH host private keys. Those settings remain trusted controller configuration.

Session lifetime and connection limits are shown for context. They are not editable in this initial UI.

## Saving and enforcing changes

Policy saves and delivery run in order. A pending worker delivery does not block sign-in, sign-out, policy reads, access checks, or board requests. The dashboard reports the saved revision as pending until delivery finishes. Delivery verifies the read-only mounted policy and prepares its runtime targets; the gateway continues reading that canonical file.

The API uses the same gateway configuration decoder as the SSH server. It validates the entire proposed policy. It rejects unsafe or overlapping grants. It checks the browser's base revision. It replaces the private policy file atomically with mode `600`.

If another browser or an external tool has a newer revision, the API reports a conflict. It does not overwrite that revision silently.

For the default local deployment, the dashboard then confirms delivery to the running Compose gateway. The trusted runtime prepares new grant mount targets. The response distinguishes:

- **Saved and delivered:** the worker has the policy. The gateway revokes affected sessions within its two-second polling interval. Changes to keys, membership, or grants affect those sessions. New authentication reads the new policy. Current CLI mounts reconnect with fresh authorization on the same local mount. Linux reconnects with current grants; updated macOS FSKit clients switch their managed view automatically. Reopen files and re-enter working directories after a change. Revoked credentials cannot reconnect. Applications must reopen old handles and check interrupted I/O errors.
- **Saved locally:** the worker is stopped, Docker cannot be reached, or delivery failed. The UI reports that enforcement is not confirmed. Start or recreate the local worker before you rely on the change.

The saved-policy banner keeps a failed-delivery warning visible after a page reload. **Deliver saved policy** retries delivery after review. It does not require another edit. On dashboard restart, delivery is marked unverified. The system does not assume the saved policy matches the running worker.

Deployments initialized with the current CLI bind the private configuration directory read-only into the trusted controller. Atomic file replacements stay visible through this directory mount.

For an earlier deployment that only copies a Compose secret, run `swarm-fs host up` once with the current CLI. That command upgrades the generated Compose configuration. It builds the current worker and recreates the container. It can disconnect mounts.

The dashboard does not report delivery to an older worker as successful. That worker's next restart could restore a stale policy. Upgrade first. Then review and deliver the saved policy.

If you previously used `make local-up`, the CLI's private configuration is a copy of the old `bin/local` configuration. After adoption, use the CLI deployment consistently. Do not alternate between independently edited policy copies.

For an explicitly selected policy file, with no Docker delivery:

```sh
bin/swarm-fs dashboard --config /absolute/path/gateway.json
```

The dashboard only saves that file. A separately managed gateway must read that file for permissions to change. The response does not claim Docker delivery.

## Authentication and authorization boundaries

- Admin authentication uses a per-launch random code. An admin session uses an HTTP-only, SameSite=Strict cookie. The session expires after eight hours. It is invalid after logout or dashboard restart. The code is not a filesystem credential.
- The HTTP server binds only to a loopback IP. It checks the Host and Origin. It requires an admin request header for changes. It serves the UI and API from one origin. An unrelated website cannot use the browser's session cookie to change directory access.
- The browser receives public keys, fingerprints, and policy-relative grants. The API does not return storage credentials, host private keys, worker roots, or runner settings. Private keys stay on client machines.
- Filesystem authentication continues to use administrator-approved SSH keys and a pinned server host key. Browser SSO, delegated admin accounts, and remotely shared administration are not implemented.
- Recent changes show saves from this dashboard process only. This is not a durable or tamper-proof audit log. Revoking future access cannot recall data that a user already copied or downloaded.

## Development checks

```sh
make test
make vet
make dashboard-check
npm --prefix dashboard run test:e2e
```

The browser tests build the CLI. They launch a separate server on port `8788` with a temporary policy and a newly generated test public key. They test admin login, identity creation, membership, role edits, policy previews, logout, and desktop and mobile layouts. They do not use Docker, `.env`, Neon, R2, or live project data.

The tests use Chrome by default. To use an installed Playwright Chromium build, set `ANTON_BROWSER_CHANNEL=chromium`. Browser artifacts are Git-ignored.

The Go tests cover unauthenticated requests, cross-origin writes, Host checks, strict request parsing, and public-key validation. They also cover grant confinement, stale and concurrent edits, preserved infrastructure fields, failed delivery, and actual SSH-session revocation after a policy edit.

## Message boards and agent state

The **Message board** page provides project channels, plain-text messages, and threads. The system attributes posts to `local-admin`. SSH clients post as their own verified identity. The embedded SQLite database lives on the worker's separate persistent local volume. See [message boards](/swarm-fs/agents/board/) for CLI commands, backups, and the single-worker limitation.

The trusted project policy sets private agent state with `StateRoot`. This setting is outside role-granted data. The dashboard preserves this infrastructure setting. A browser role edit cannot change the state root. The access explorer recognizes `/state` for members of state-enabled projects. See [stateful agents](/swarm-fs/agents/stateful/) for persistence and restart behavior.
