---
title: Mount a project
description: Sign in, discover projects, and mount a role-scoped project directory.
---

The same Go client supports Linux and macOS. It connects to the gateway over SSH/SFTP. It launches the platform's SSHFS client. Developers do not need JuiceFS, PostgreSQL credentials, R2 credentials, gVisor, or cgroup setup on the laptop. The trusted Linux worker handles those requirements.

| | Linux client | macOS client |
| --- | --- | --- |
| Filesystem driver | Linux FUSE 3 | macFUSE 5+ |
| SSHFS | Distribution package | SSHFS 3.7.7+ for FSKit |
| Mount backend | Platform default | Explicit `-backend fskit` on macOS 15.4+ |
| Volume label | Normal mounted directory | `anton` in Finder |
| Unmount implementation | `fusermount3 -u` | `/sbin/umount` |

Follow the [Linux client](/swarm-fs/developers/linux/) or [macOS client](/swarm-fs/developers/macos/) guide for installation and platform-specific steps. For local hosting, first start the [Docker / OrbStack worker](/swarm-fs/admin/local-docker/).

## Connection flow

```mermaid
sequenceDiagram
  accTitle: Login, project selection and mounting
  accDescr: The local client verifies the pinned server key and authenticates before saving a profile. The gateway authorizes the selected project and starts a sandboxed SFTP worker. SSHFS exposes that restricted view as a local directory.
  participant Client as Local CLI and SSHFS
  participant Gateway as SSH gateway
  participant Runner as Sandbox runner
  Note over Gateway: Admin has approved the user key and roles
  Note over Client: User runs login with identity and pinned host key
  Client->>Gateway: Verify host key and authenticate
  Gateway-->>Client: Authentication accepted
  Note over Client: Save private connection profile
  Note over Client: User runs projects, then mount
  Client->>Gateway: Discover authorized projects
  Gateway-->>Client: Project names
  Client->>Gateway: Request SFTP as identity+project
  alt Membership and grants accepted
    Gateway->>Runner: Prepare granted view and enforce limits
    Runner-->>Gateway: Restricted SFTP worker
    Gateway-->>Client: Granted filesystem view
    Note over Client: Local directory via SSHFS and FUSE
  else Authorization or isolation fails
    Gateway-->>Client: Reject session
    Note over Client: Mount fails
  end
```

The platform driver changes between Linux and macOS; authentication and the server-side permission boundary stay the same. Local processes that can reach the mounted folder use its signed-in identity.

## Shared setup: CLI, identity, and login

Run from the repository root. Building requires Go 1.26+:

```sh
make build
```

An admin supplies the gateway address, username, project membership, and **gateway host public key**. Give the admin the login key's **public** `.pub` file. The private key stays on the machine. After you install the platform's dependencies, create a dedicated key if needed:

```sh
ssh-keygen -t ed25519 -f "$HOME/.ssh/anton-fs"
```

If that key has a passphrase, first load it with `ssh-add "$HOME/.ssh/anton-fs"`. Connections use batch mode. They do not prompt for passwords or passphrases.

`login` verifies the pinned host key before it saves a mode-0600 profile. The profile holds the endpoint, username, host public key, and private-key **path**. The default file is `anton-fs/client.json` under the OS user-configuration directory. For another identity, use `-profile /absolute/path/client.json` on `login`, `projects`, and `mount`. Place it before positional arguments. Never get the host key by trusting the first network connection blindly.

```sh
bin/swarm-fs login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
bin/swarm-fs projects
mkdir -p "$HOME/acme"
# Linux:
bin/swarm-fs mount acme "$HOME/acme"
# macOS with FSKit (use this instead):
bin/swarm-fs mount -backend fskit acme "$HOME/acme"
```

Leave the mount command running. In another terminal, read and write files inside a granted directory:

```sh
ls "$HOME/acme"
ls "$HOME/acme/frontend"
printf 'Hello from swarm-fs\n' > "$HOME/acme/frontend/hello.txt"
cat "$HOME/acme/frontend/hello.txt"
```

To unmount, first leave the mounted directory. Close open files. Then run:

```sh
cd ~
/absolute/path/to/swarm-fs/bin/swarm-fs unmount "$HOME/acme"
```

Ctrl-C in the foreground command also attempts a clean unmount. The client reports failed unmounts. Never delete the mountpoint to unmount it.

## Expected access

At startup, the mountpoint must be an empty real directory. FSKit replaces it with a managed symlink while the CLI runs and restores it on shutdown. The export strips `/project`. `/project/frontend` becomes `frontend/` under the mount. The export includes only project grants. Runtime files, `/memory`, `/inputs`, `/work`, and `/output` are absent.

**The mounted root is read-only.** Create files and directories inside a writable grant, such as `frontend/`. The export hides a denied directory. Mounting does not expand the permissions that the admin assigned.

For the full troubleshooting table, revocation behavior, and filesystem limitations, see [Revocation and troubleshooting](/swarm-fs/developers/troubleshooting/).

## SFTP without FUSE

If you only need file transfers, SFTP needs no FUSE driver on either platform:

```sh
sftp -P 2222 -i "$HOME/.ssh/anton-fs" alice+acme@fs.company.com
```

Use a trusted, pinned host key for this connection too. The swarm-fs CLI handles host-key pinning. Direct SFTP uses OpenSSH's known-hosts configuration.

Malformed SFTP OPEN and SETSTAT attributes return `SSH_FX_BAD_MESSAGE` before changing any files. The isolated worker keeps the session usable for subsequent valid requests.
