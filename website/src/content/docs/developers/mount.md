---
title: Mount a project
description: Sign in, discover projects, and mount a role-scoped project directory.
---

The same Go client supports Linux and macOS. It connects to the gateway over SSH/SFTP and launches the platform's SSHFS client. Developers do not need JuiceFS, PostgreSQL credentials, R2 credentials, Bubblewrap, or cgroup setup on their laptop. The trusted Linux worker handles those requirements.

| | Linux client | macOS client |
| --- | --- | --- |
| Filesystem driver | Linux FUSE 3 | macFUSE 5+ |
| SSHFS | Distribution package | SSHFS 3.7.7+ for FSKit |
| Mount backend | Platform default | Explicit `-backend fskit` on macOS 15.4+ |
| Volume label | Normal mounted directory | `anton` in Finder |
| Unmount implementation | `fusermount3 -u` | `/sbin/umount` |

Follow the [Linux client](/swarm-file-system/developers/linux/) or [macOS client](/swarm-file-system/developers/macos/) guide for installation and platform-specific steps. For local hosting, first start the [Docker / OrbStack worker](/swarm-file-system/admin/local-docker/).

## Shared setup: CLI, identity, and login

Run from the repository root. Building requires Go 1.26+:

```sh
make build
```

An admin supplies your gateway address, username, project membership, and **gateway host public key**. Give the admin your login key's **public** `.pub` file. Your private key stays on your machine. After installing your platform's dependencies, create a dedicated key if needed:

```sh
ssh-keygen -t ed25519 -f "$HOME/.ssh/anton-fs"
```

If that key has a passphrase, load it first with `ssh-add "$HOME/.ssh/anton-fs"`. Connections use batch mode and do not prompt for passwords or passphrases.

`login` verifies the pinned host key before saving a mode-0600 profile with the endpoint, username, host public key, and private-key **path**. The default file is `swarm-file-system/client.json` under the OS user-configuration directory. For another identity, use `-profile /absolute/path/client.json` on `login`, `projects`, and `mount`, before positional arguments. Never obtain the host key by blindly trusting the first network connection.

```sh
bin/anton-fs login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
bin/anton-fs projects
mkdir -p "$HOME/acme"
# Linux:
bin/anton-fs mount acme "$HOME/acme"
# macOS with FSKit (use this instead):
bin/anton-fs mount -backend fskit acme "$HOME/acme"
```

Leave the mount command running. In another terminal, read and write files inside a granted directory:

```sh
ls "$HOME/acme"
ls "$HOME/acme/frontend"
printf 'Hello from swarm-file-system\n' > "$HOME/acme/frontend/hello.txt"
cat "$HOME/acme/frontend/hello.txt"
```

To unmount, first leave the mounted directory and close open files, then run:

```sh
cd ~
/absolute/path/to/swarm-file-system/bin/anton-fs unmount "$HOME/acme"
```

Ctrl-C in the foreground command also attempts a clean unmount. Failed unmounts are reported. Never delete the mountpoint to unmount it.

## Expected access

The mountpoint must be an empty real directory. The export strips `/project`: `/project/frontend` becomes `frontend/` under the mount. Only project grants are exported; runtime files, `/memory`, `/inputs`, `/work`, and `/output` are absent.

**The mounted root is read-only.** Create files and directories inside a writable grant, such as `frontend/`. A denied directory is hidden. Mounting does not expand the permissions assigned by your admin.

For the full troubleshooting table, revocation behavior, and filesystem limitations, see [Revocation and troubleshooting](/swarm-file-system/developers/troubleshooting/).

## SFTP without FUSE

If you only need file transfers, SFTP requires no FUSE driver on either platform:

```sh
sftp -P 2222 -i "$HOME/.ssh/anton-fs" alice+acme@fs.company.com
```

Use a trusted, pinned host key for this connection too. The swarm-file-system CLI handles host-key pinning; direct SFTP uses OpenSSH's known-hosts configuration.
