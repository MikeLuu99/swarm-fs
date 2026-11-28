---
title: Linux client
description: Install OpenSSH, SSHFS, and FUSE 3, then mount a project on Linux.
---

On Debian/Ubuntu, install the client dependencies:

```sh
sudo apt-get update
sudo apt-get install -y openssh-client sshfs fuse3
command -v sshfs
command -v fusermount3
```

For other distributions, install the equivalent packages. `/dev/fuse` must be available. These instructions assume a Linux host. To mount inside another container, that container must also have FUSE device and mount permissions.

## Authenticate and mount

The admin supplies the gateway address, username, project, and host public key. See the [shared setup](/swarm-file-system/developers/mount/#shared-setup-cli-identity-and-login) for key and profile details.

```sh
bin/anton-fs login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
bin/anton-fs projects
mkdir -p "$HOME/acme"
bin/anton-fs mount acme "$HOME/acme"
```

Leave the command running. From another terminal, use a granted directory:

```sh
ls "$HOME/acme"
ls "$HOME/acme/frontend"
```

Linux uses the platform default backend. Do not pass `-backend fskit`.

## Unmount

First leave the mounted directory. Close open files. Then run:

```sh
cd ~
/absolute/path/to/swarm-file-system/bin/anton-fs unmount "$HOME/acme"
```

If the mount is busy, close terminals and editor windows that use the mount. Then retry. Never delete the mountpoint to unmount it. See [troubleshooting](/swarm-file-system/developers/troubleshooting/) for the full table.

## Verification

The Debian test container verifies Linux mounts. The tests cover automated JuiceFS/SSHFS mounts, Git operations, two-role boundaries, revocation, cancellation, and unmount. Run `make test-linux` to reproduce these checks locally in a disposable environment.
