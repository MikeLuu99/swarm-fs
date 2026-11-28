---
title: Configure the gateway
description: Generate a host key, configure users and projects, and start the SSH/SFTP gateway.
---

The gateway exposes a project through an authenticated SSH/SFTP service. The Linux worker mounts JuiceFS, resolves the user's roles, and starts an SFTP worker inside a Bubblewrap sandbox. SSHFS makes that view available as a local directory. PostgreSQL credentials and R2 keys stay on the worker.

This prototype uses administrator-approved SSH public keys. Browser SSO, an admin web interface, and automatic client installation are future work.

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

Keep the private host key readable only by the service account. Distribute its `.pub` file to developers through a trusted company channel; clients pin this key rather than trusting an unauthenticated first connection.

## Edit the configuration

| Field | Meaning |
| --- | --- |
| `Listen` | SSH listener; the example binds only to localhost |
| `HostKeyFile` | Absolute path to the private host key just generated |
| `WorkerExecutable` | Executable **inside the sandbox runtime**, normally `/usr/local/bin/anton-fs` |
| `MaxSessionSeconds` | Maximum connection lifetime, from 1 to 86400 seconds |
| `MaxConnections` | Maximum concurrent SSH connections, including handshakes |
| `Runner` | Trusted Bubblewrap executable and delegated cgroup parent |
| `Users` | Approved public keys and project-to-role memberships |
| `Projects` | Worker paths, runtime, resource limits, and role grants for each project |

Replace both example public-key placeholders with developers' actual `.pub` contents, or remove unused users. Use ordinary SSH public keys without `authorized_keys` options or certificates. `Projects` policies must not contain `Agents`; the gateway derives that mapping from the authenticated user's membership. User and project names may contain letters, digits, underscores, and hyphens, must start with a letter or digit, and are limited to 64 characters.

The example grants Alice frontend read/write access and Bob frontend read-only plus backend read/write access. A user's project membership can assign multiple roles, subject to the existing policy validation of conflicting grants.

Set the source/runtime paths and cgroup parent for your worker. Change `Listen` to an address reachable through your company's private network when ready, then start the gateway as the trusted controller account:

```sh
make build
bin/anton-fs serve -config "$HOME/.config/anton-fs-server/gateway.json"
```

The service speaks SSH, not HTTP. It accepts only project discovery and SFTP; remote shells, arbitrary commands, forwarding, PTYs, and agent forwarding are not provided. The worker uses the controller's existing POSIX access to JuiceFS. It does not impersonate a developer's host UID.

:::note
The worker image also contains the gateway binary. Provision FUSE, namespaces, and cgroup delegation before using it as a server; its default container command still only checks storage settings.
:::

## Configuration lifecycle

The gateway re-reads the configuration when authenticating and every two seconds for active connections. Removing a key, removing project membership, or changing a user's membership or selected project policy disconnects affected sessions and cancels their sandbox workers. An unreadable or invalid configuration disconnects active clients and rejects new authentication. Replace configuration files atomically after editing a separate copy.

Every connection expires after `MaxSessionSeconds`. An approved key can establish a new connection afterward; this is a bounded session, not an expiring SSH key. The client does not reconnect automatically. After expiry or a permission change, unmount and mount again. Changes to the listener, host key, connection cap, or runner provisioning require a gateway restart.

Session logs record the developer, project, public-key fingerprint, run directory, and execution failures. They are not a per-file audit trail. Revocation cannot retract bytes already read or copied to a laptop.

## Hand off to developers

Give each developer the gateway address, their username, project access, and the gateway **host public key**. They supply an approved SSH public key; their private key stays on their laptop. Point them to the [mount guide](/swarm-file-system/developers/mount/) and the [Linux](/swarm-file-system/developers/linux/) or [macOS](/swarm-file-system/developers/macos/) client setup.

For hosted options, see [local Docker / OrbStack](/swarm-file-system/admin/local-docker/) or [Fly.io deployment](/swarm-file-system/admin/fly/).
