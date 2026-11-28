---
title: Configure the gateway
description: Generate a host key, configure users and projects, and start the SSH/SFTP gateway.
---

The gateway exposes a project through an authenticated SSH/SFTP service. The Linux worker mounts JuiceFS. It resolves the user's roles. It starts an SFTP worker inside a Bubblewrap sandbox. SSHFS makes that view available as a local directory. PostgreSQL credentials and R2 keys stay on the worker.

This prototype uses administrator-approved SSH public keys. The [local admin dashboard](/swarm-file-system/admin/dashboard/) manages keys, memberships, and directory roles through reviewed policy changes. Browser SSO, delegated administrators, and automatic client installation remain future work.

## Prerequisites

1. Follow the [storage guide](/swarm-file-system/admin/storage/) to prepare the worker's JuiceFS mount. Use `--no-internal` and grant subdirectories, never the JuiceFS volume root.
2. Follow the [sandbox guide](/swarm-file-system/agents/sandbox/#worker-requirements) to prepare a runtime, source directories, and a delegated cgroup v2 parent. The supplied `deploy/Dockerfile.runtime` includes `/usr/local/bin/anton-fs`, which supplies the SFTP worker.

## Create the host key and configuration

```sh
mkdir -p "$HOME/.config/anton-fs-server"
chmod 700 "$HOME/.config/anton-fs-server"
ssh-keygen -t ed25519 -N '' \
  -f "$HOME/.config/anton-fs-server/ssh_host_ed25519_key"
cp config/gateway.example.json "$HOME/.config/anton-fs-server/gateway.json"
chmod 600 "$HOME/.config/anton-fs-server/gateway.json"
```

Keep the private host key readable only by the service account. Distribute its `.pub` file to developers through a trusted company channel. Clients pin this key. Clients do not trust an unauthenticated first connection.

## Edit the configuration

| Field | Meaning |
| --- | --- |
| `Listen` | SSH listener. The example binds only to localhost. |
| `HostKeyFile` | Absolute path to the private host key just generated |
| `WorkerExecutable` | Executable **inside the sandbox runtime**, normally `/usr/local/bin/anton-fs` |
| `MaxSessionSeconds` | Maximum connection lifetime, from 1 to 86400 seconds |
| `MaxConnections` | Maximum concurrent SSH connections, including handshakes |
| `Runner` | Trusted Bubblewrap executable and delegated cgroup parent |
| `Users` | Approved public keys and project-to-role memberships |
| `Projects` | Worker paths, runtime, resource limits, and role grants for each project |

Replace both example public-key placeholders with the developers' actual `.pub` contents. Remove unused users. Use ordinary SSH public keys without `authorized_keys` options or certificates. `Projects` policies must not contain `Agents`. The gateway derives that mapping from the authenticated user's membership.

User and project names may contain letters, digits, underscores, and hyphens. They must start with a letter or digit. They are limited to 64 characters.

The example grants Alice read/write access to frontend. It grants Bob read-only access to frontend and read/write access to backend. A user's project membership can assign multiple roles. The existing policy validation rejects conflicting grants.

Set the source and runtime paths and the cgroup parent for the worker. When the worker is ready, change `Listen` to an address on the company's private network. Then start the gateway as the trusted controller account:

```sh
make build
bin/anton-fs serve -config "$HOME/.config/anton-fs-server/gateway.json"
```

The service speaks SSH, not HTTP. It accepts only project discovery and SFTP. It does not provide remote shells, arbitrary commands, forwarding, PTYs, or agent forwarding. The worker uses the controller's existing POSIX access to JuiceFS. It does not impersonate a developer's host UID.

:::note
The worker image also contains the gateway binary. Before you use the image as a server, provision FUSE, namespaces, and cgroup delegation. The default container command still only checks storage settings.
:::

## Configuration lifecycle

The gateway re-reads the configuration when it authenticates a user. It re-reads the configuration every two seconds for active connections. Removing a key or project membership disconnects affected sessions and cancels their sandbox workers. Changing a user's membership or selected project policy has the same effect. An unreadable or invalid configuration disconnects active clients and rejects new authentication. After you edit a separate copy, replace the configuration file atomically.

Every connection expires after `MaxSessionSeconds`. An approved key can establish a new connection afterward. This is a bounded session, not an expiring SSH key. The client does not reconnect automatically. After expiry or a permission change, unmount and mount again. Changes to the listener, host key, connection cap, or runner provisioning require a gateway restart.

Session logs record the developer, project, public-key fingerprint, run directory, and execution failures. They are not a per-file audit trail. Revocation cannot retract bytes already read or copied to a laptop.

## Hand off to developers

Give each developer the gateway address, that developer's username, project access, and the gateway **host public key**. Each developer supplies an approved SSH public key. That developer's private key stays on the laptop. Point the developer to the [mount guide](/swarm-file-system/developers/mount/) and the [Linux](/swarm-file-system/developers/linux/) or [macOS](/swarm-file-system/developers/macos/) client setup.

For hosted options, see [local Docker / OrbStack](/swarm-file-system/admin/local-docker/) or [Fly.io deployment](/swarm-file-system/admin/fly/).
