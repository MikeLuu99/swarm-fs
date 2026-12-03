# CLI distribution plan

**Status: draft.** This document proposes one installable CLI package for swarm-fs. It does not change code.

## Problem

Users must copy a binary from a source checkout onto `PATH`. The repository builds release archives, but users cannot install them with one command. The CLI also needs a separate dashboard asset directory. A binary on `PATH` cannot serve the dashboard from an arbitrary directory.

## Current state

- `make build` compiles the same source into four binaries: `swarm-fs`, `swarm-file-system`, `anton`, and `anton-fs`. See `Makefile:7-10` and `mount_commands.go:38`.
- `scripts/package-release.sh` builds four tarballs for Linux and macOS. It requires a built `dashboard/dist` directory. It writes `SHA256SUMS` into the output directory.
- CI creates a draft GitHub release on a `v*` tag. It does not publish the release or provide an installer. See `.github/workflows/ci.yml`.
- `dashboardCommand` reads `--assets dashboard/dist` relative to the working directory. See `dashboard_commands.go:44-47`.
- `go install github.com/MikeLuu99/swarm-fs@latest` already works for Go users. It does not include dashboard assets.
- Client machines need SSHFS and FUSE for mounts. Local hosting needs Docker or OrbStack. `doctor` checks these tools. See `host_commands.go:127-157`.

## Goals

- Give users one install command on macOS and Linux.
- Use one canonical command name. Keep the older names as aliases.
- Ship versioned and verified artifacts.
- Avoid a Node requirement for the native install path.
- Keep the dashboard available after install.

## Non-goals

- Windows support. The mount and worker model targets macOS and Linux.
- Changes to RBAC, policy validation, or sandbox behavior.
- Submission to homebrew-core. A personal tap is enough for this plan.

## Options

| Method | User command | Fit |
| --- | --- | --- |
| GoReleaser, install script, and Homebrew cask | `curl … | sh` or `brew install --cask MikeLuu99/tap/swarm-fs` | Best native fit. Homebrew is already part of the client setup. |
| npm package with platform binaries | `npm install -g @swarm-fs/cli` | Good for JavaScript and agent users. It adds Node as a prerequisite and doubles release work. |
| `go install` | `go install github.com/MikeLuu99/swarm-fs@latest` | Keep as a developer path. It needs Go 1.26 and omits dashboard assets. |
| `.deb` and `.rpm` packages | `apt install ./swarm-fs.deb` | Add later for Linux administrators if users request it. |

## Plan

### Phase 1: one self-contained artifact

1. Embed `dashboard/dist` in the Go binary with `go:embed`. This lets `swarm-fs dashboard` run from any directory.
2. Add a `swarm-fs version` command. Set the version with `-X` linker flags in release builds. Users need a version for pinning and support.
3. Keep `swarm-fs` as the canonical command. Install the other three names as compatibility symlinks. Do not build four binaries.

### Phase 2: native install paths

4. Replace `scripts/package-release.sh` with GoReleaser. Build four targets. Produce checksums, an SBOM, and a signed or cosign-verified checksum file.
5. Publish the release on a tag after CI passes. Stop creating draft releases for stable tags.
6. Add `scripts/install.sh`. The script detects the OS and architecture, checks the checksum, and installs the binary. Support `SWARM_FS_VERSION` and `SWARM_FS_BINDIR`.
7. Add a `MikeLuu99/homebrew-tap` repository with a cask. Generate the cask from the same release manifest. A prebuilt binary needs a cask, not a formula. Strip the quarantine attribute in a postflight until the binary has a signature.
8. State that Windows is out of scope.

### Phase 3: npm wrapper

9. Publish `@swarm-fs/cli` with a small JavaScript shim. Add four `optionalDependencies` packages that carry the platform binaries. Generate these packages from the GoReleaser manifest, so each binary is built once.
10. Rely on the embedded dashboard so the npm package stays a single install.

Do this phase only after Phase 2 works. Add it now if JavaScript and agent users are a target.

### Phase 4: documents and checks

11. Add an install page. Cover the install script, Homebrew, npm, `go install`, and release archives. Include update and uninstall steps and version pinning.
12. Document the `doctor` checks and the external tools for each workflow.
13. Add a CI job that installs the packaged binary in a temporary directory. Run `version`, `help`, and `doctor --mount` from that directory.

## Risks and decisions

- A cask and an install script need a published release. The tap needs a token with write access. The repository has no signing key. Keyless cosign with GitHub OIDC avoids key management.
- An install script needs a trusted URL and a checksum check. Do not publish an unverified pipe-to-shell command.
- npm support doubles the release matrix. Generate all channels from one artifact manifest to control that cost.
- The four alias binaries in `Makefile` create `PATH` conflicts. Choose one canonical name before publishing.
- The dashboard build requires Node in CI even when the released binary embeds its output. Keep the dashboard artifact job in CI.

## Verification

- Run `go test -race ./...` and `make vet` before each release tag.
- Run the packaged binary from a temporary directory. Confirm that `dashboard` finds its embedded assets without a checkout.
- Confirm that `version` reports the tag for each release channel.
- Confirm that the install script rejects a bad checksum and installs a pinned version.
- Confirm that the cask installs on macOS 15 without a Gatekeeper warning.

## Decision needed

Choose the first release channel. The recommended order is the install script and Homebrew cask first, then npm.
