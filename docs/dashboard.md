# Local Astro dashboard

The swarm-fs dashboard manages the gateway's existing RBAC policy: SSH public keys, identities, project memberships, roles, and directory grants. Astro builds static assets. The Go CLI serves the UI and its authenticated admin API on loopback. There is no dashboard database or production Node process.

The public documentation site remains in `website/`. The local application is in `dashboard/`. It is not published with the GitHub Pages documentation.

## Start

First configure the local host with `swarm-fs host init` as described in the [local hosting guide](local-docker.md). Then, from the repository root:

```sh
make dashboard
```

This builds the Go CLI, installs the dashboard's locked Node dependencies, builds Astro, and starts `http://127.0.0.1:8787`. Node must satisfy the pinned Astro package's requirements. You need Node to build the UI, not to serve it.

If you started your worker with an earlier CLI or `make local-up`, run the current `bin/swarm-fs host up` once before you apply dashboard changes. It upgrades the policy mount and can disconnect existing mounts. The dashboard remains usable for viewing and drafting policy without restarting the worker.

The terminal prints a random admin access code. Enter it in the dashboard. The code belongs to this server launch. Keep it private. Leave the command running and use Ctrl-C to stop it. Filesystem clients and the Docker worker have independent lifecycles. Closing the dashboard does not stop either.

After the first build:

```sh
bin/swarm-fs dashboard
# Select a different local deployment or dashboard port:
bin/swarm-fs dashboard --state-dir /absolute/path/to/state --listen 127.0.0.1:8789
```

`--assets /absolute/path/to/dashboard/dist` locates the built frontend when you run outside the checkout. The server rejects a non-loopback listen address. This prototype is for the trusted administrator of a local development host. Do not expose it through a public reverse proxy or tunnel.

## Manage access

1. **Identities:** Add a person or agent by name, paste one or more SSH **public** keys, and choose its project roles. Editing an identity also adds or removes public keys or changes memberships. Removing an identity revokes its keys and all project memberships.
2. **Roles & permissions:** Select an existing project. Then create or edit a role's relative source directories, sandbox targets, and read-only/read/write modes. Writable targets belong under `/project`. `/memory` and `/inputs` remain read-only. The gateway does not export them through SFTP.
3. **Review changes:** Edits stay in the browser as an unpublished draft. Review the summary and explicitly apply it to save the gateway policy.
4. **Access explorer:** Check a saved policy's allow/deny decision for an identity, project, mounted path, and read/write operation. This is a policy preview. It does not access file data or resolve symlinks. The worker performs those checks when a real request arrives.

You must unassign roles before you delete them. The dashboard rejects role combinations that create overlapping source/target mounts, matching the sandbox's restrictions. The gateway's SSH parser validates all public keys.

The dashboard edits access to **existing** project directories. It does not create remote directories or provision new storage. It does not change project roots or format a filesystem. It does not change execution identity, resource limits, runtime images, metadata URLs, R2 configuration, or SSH host private keys. These settings remain trusted controller configuration. The dashboard shows session lifetime and connection limits for context. You cannot edit them in this initial UI.

## Saving and enforcing changes

Policy saves and delivery run in order. A pending worker delivery does not block sign-in, sign-out, policy reads, access checks, or board requests. The dashboard reports the saved revision as pending until delivery finishes. Delivery verifies the read-only mounted policy and prepares its runtime targets; the gateway continues reading that canonical file.

The API uses the same gateway configuration decoder as the SSH server. It validates the proposed policy and rejects unsafe or overlapping grants. It checks the browser's base revision. It then replaces the private policy file atomically with mode `600`. A newer revision from another browser or an external tool produces a conflict. The API does not silently overwrite the file.

For the default local deployment, the dashboard then confirms delivery to the running Compose gateway. The trusted runtime prepares new grant mount targets. The response distinguishes:

- **Saved and delivered:** The worker has the policy. The gateway revokes existing sessions affected by changes to keys, membership, or grants within its two-second polling interval. New authentication reads the new policy. Current CLI mounts reconnect with fresh authorization on the same local mount. Linux reconnects with current grants; updated macOS FSKit clients switch their managed view automatically. Reopen files and re-enter working directories after a change. Revoked credentials cannot reconnect. Applications must reopen old handles and check interrupted I/O errors.
- **Saved locally:** The worker is stopped, Docker cannot be reached, or delivery failed. The UI explicitly reports that enforcement has not been confirmed. Start or recreate the local worker before you rely on the change.

The saved-policy banner keeps a failed-delivery warning visible after a page reload. **Deliver saved policy** retries delivery after review, without requiring another edit. On dashboard restart, the dashboard marks delivery as unverified. It does not assume the saved policy matches the running worker.

Deployments initialized with the current CLI bind the private configuration directory read-only into the trusted controller. Atomic file replacements stay visible through this directory mount. For an earlier deployment that only copies a Compose secret, run `swarm-fs host up` once with the current CLI. This upgrades the generated Compose configuration, builds the current worker, and recreates the container. It can disconnect mounts. The dashboard does not report delivery to an older worker as successful. Its next restart could restore a stale policy. Upgrade first, then review and deliver the saved policy.

If you previously used `make local-up`, the CLI's private configuration is a copy of the old `bin/local` configuration. Use the CLI deployment consistently after adoption. Do not alternate between independently edited policy copies.

For an explicitly selected policy file, without Docker delivery:

```sh
bin/swarm-fs dashboard --config /absolute/path/gateway.json
```

The dashboard only saves that file. A separately managed gateway must actually read it for permissions to change. The response does not claim Docker delivery.

## Authentication and authorization boundaries

- Admin authentication uses a per-launch random code. An admin session uses an HTTP-only, SameSite=Strict cookie, expires after eight hours, and is invalid after logout or dashboard restart. The code is not a filesystem credential.
- The HTTP server binds only to a loopback IP. It checks the Host and Origin. It requires an admin request header for changes. It serves the UI and API from one origin. An unrelated website cannot use the browser's session cookie to change directory access.
- The browser receives public keys/fingerprints and policy-relative grants. The API does not return storage credentials, host private keys, worker roots, or runner settings. Private keys stay on client machines.
- Filesystem authentication continues to use administrator-approved SSH keys and a pinned server host key. The system does not implement Browser SSO, delegated admin accounts, or remotely shared administration.
- Recent changes show saves from this dashboard process only. This is not a durable or tamper-proof audit log. Revoking future access cannot recall data that you already copied or downloaded.

## Development checks

```sh
make test
make vet
make dashboard-check
npm --prefix dashboard run test:e2e
```

The browser tests build the CLI and launch a separate server on port `8788` with a temporary policy and a newly generated test public key. They test admin login, identity creation, membership, role edits, policy previews, logout, and desktop/mobile layouts. They do not use Docker, `.env`, Neon, R2, or live project data. The tests use Chrome by default. Set `ANTON_BROWSER_CHANNEL=chromium` to use an installed Playwright Chromium build instead. Git ignores browser artifacts.

The Go tests cover unauthenticated requests, cross-origin writes, Host checks, and strict request parsing. They also cover public-key validation, grant confinement, stale edits, concurrent edits, preserved infrastructure fields, failed delivery, and SSH-session revocation after a policy edit.

## Message boards and agent state

The **Message board** page provides project channels, plain-text messages and threads. The dashboard attributes posts to `local-admin`. SSH clients post as their own verified identity. Its embedded SQLite database lives on the worker's separate persistent local volume. See [message boards](message-board.md) for CLI commands, backups, and the single-worker limitation.

The trusted project policy configures private agent state with `StateRoot`, outside role-granted data. The dashboard preserves this infrastructure setting. It does not let a browser role edit change the state root. The access explorer recognizes `/state` for members of state-enabled projects. See [stateful agents](stateful-agents.md) for persistence and restart behavior.
