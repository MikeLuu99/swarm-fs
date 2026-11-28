---
title: macOS client
description: Install macFUSE and SSHFS 3.7.7+, enable FSKit, and mount a project.
---

The user-space route requires **macOS 15.4+, macFUSE 5+, and SSHFS 3.7.7+**. Install macFUSE and the updated SSHFS client:

```sh
brew install --cask macfuse
brew tap gromgit/fuse
brew install gromgit/fuse/sshfs-mac
export PATH="$(brew --prefix)/bin:$PATH"
command -v sshfs
sshfs --version
```

Verify that the output includes `SSHFS version 3.7.7` or newer. An older `/usr/local/bin/sshfs` can shadow Homebrew's updated binary. The FSKit client rejects older or unrecognized versions: earlier SSHFS releases can make previously listed directories appear empty. See the [SSHFS 3.7.7 fixes](https://github.com/libfuse/sshfs/blob/sshfs-3.7.7/ChangeLog.rst).

Enable **macFUSE** under **System Settings → General → Login Items & Extensions → File System Extensions**. This is the FSKit file-system extension, separate from the kernel extension approval in Privacy & Security. FSKit does not need Recovery Mode or a lower startup security setting. See [macFUSE backends](https://github.com/macfuse/macfuse/wiki/FUSE-Backends).

## Authenticate and mount

Your admin supplies the gateway address, username, project, and host public key. See the [shared setup](/swarm-file-system/developers/mount/#shared-setup-cli-identity-and-login) for key and profile details. Run as your normal user, without `sudo`:

```sh
bin/anton-fs login -server fs.company.com:2222 -user alice \
  -identity "$HOME/.ssh/anton-fs" -host-key ./anton-fs-host-key.pub
bin/anton-fs projects
mkdir -p "$HOME/acme"
bin/anton-fs mount -backend fskit acme "$HOME/acme"
```

Leave the command running. The volume is named **anton** in Finder; its path remains `~/acme`. Open that directory from Finder, an editor, or another terminal.

Omitting `-backend fskit` uses SSHFS's platform default, which can trigger macFUSE kernel-extension approval. Users choosing the kernel backend should follow [macFUSE's kernel setup](https://github.com/macfuse/macfuse/wiki/Getting-Started). The client never switches backends after a failure. FSKit has performance and feature limitations; validate your application's operations before relying on it.

## Unmount

Leave the directory and close open files, then run:

```sh
cd ~
/absolute/path/to/swarm-file-system/bin/anton-fs unmount "$HOME/acme"
```

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| `sshfs` not found | Install the platform package and check `PATH`. |
| Kernel-extension approval prompt | For FSKit, pass `-backend fskit` explicitly. |
| `File system extension not enabled` | Enable macFUSE in General → Login Items & Extensions → File System Extensions. |
| FSKit requires SSHFS 3.7.7+ | Check which `sshfs` your `PATH` selects. |
| Previously listed folders appear empty | Upgrade SSHFS to 3.7.7+ and remount. |
| Permission denied creating at mount root | Work inside a granted writable directory. |
| `Resource busy` during unmount | Run `cd ~` in terminals using the mount and close editor windows. Retry. |
| Connection refused on localhost:2223 | Start OrbStack and run `make local-status` / `make local-up`. |

## Verification

Native checks were performed on macOS 15.7.2 with macFUSE 5.5.0, SSHFS 3.7.7, and FSKit: repeated directory listings, mkdir, file write/readback, and cross-role read/write restrictions against the configured PostgreSQL/R2 volume. Other OS/client versions are not covered.
