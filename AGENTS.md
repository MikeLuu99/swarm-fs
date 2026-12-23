# AGENTS.md

swarm-fs is a standalone Go agent sandbox and RBAC controller. JuiceFS runs as an
external executable; its source and storage drivers are not part of this module.
The configured storage stack is Cloudflare R2 (S3 API) and PostgreSQL metadata.

## Repository map

- `main.go`: executable entry point for source builds and releases.
- `internal/cli/`: CLI commands, trusted local task launcher, and CLI integration tests.
- `internal/gateway/`, `internal/fileworker/`, `internal/mountclient/`: authenticated
  SSH/SFTP gateway, isolated filesystem worker, and local mount client.
- `pkg/sandbox/`: role grants, runtime-independent specifications, gVisor/Bubblewrap,
  cgroup v2 enforcement, and shared policy / Linux boundary tests.
- `config/`: example policy and worker storage settings; never commit credentials.
- `scripts/`: storage setup, release packaging, and their tests.
- `deploy/`: Python runtime, Linux test image, and optional local PostgreSQL.
- `docs/`: sandbox behavior and storage setup.

## Build and test

```sh
make build           # bin/swarm-fs
make test            # go test -race ./...
make verify          # bounded Go fuzzing and pinned TLC model checks
make vet             # go vet ./...
make lint            # golangci-lint and pinned anti-slop-go checks
make lint-antislop   # run the anti-slop-go checks used by CI
make fmt             # go fmt ./...
make worker-build    # Linux image with the pinned upstream JuiceFS binary
make worker-check    # validate root .env inside the Linux worker
make test-linux      # disposable privileged Linux/FUSE boundary tests
make test-neon-r2    # manual dev-volume test; needs private storage config
```

The Go module requires Go 1.26 and uses `golang.org/x/crypto/ssh` and
`github.com/pkg/sftp`. gVisor, Bubblewrap, cgroup v2, and FUSE tests require Linux.
The default tests run on macOS and Linux; opt-in Linux integration tests are
documented in `docs/sandbox.md` and `docs/mount.md`.

Use a pinned swarm-fs CLI release for swarm collaboration exercises and
end-to-end agent smoke tests. Record the output of `swarm-fs version` with the
run. Use a build from the checkout when verifying changes to swarm-fs itself.
For a swarm-fs exercise, give each agent its own approved profile. Have agents
publish and consume project artifacts through the released CLI or its MCP tools
and use the project board for peer handoffs. Verify the handoff from the board
and filesystem before reporting the exercise as a swarm-fs test.

## Boundaries

- Keep the runner fail-closed. Never fall back to host execution.
- Policies, agent identities, source roots, runtime images, and storage credentials
  belong to the trusted controller. Tasks must not choose roles or host paths.
- Preserve `--no-internal` enforcement and rejection of exposed JuiceFS controls.
  `--hide-internal` is insufficient. Do not grant the JuiceFS mount root.
- Keep networking disabled until explicit policy and enforcement are implemented.
- Apply limits before execution; terminate descendants on cancellation and exit.
- Keep credentials and object caches outside sandbox mounts and environment.
- Behavior changes need focused tests and matching documentation. Add regression
  cases to existing module tests when fixing bugs.
- Add or update property-based and TLA+ checks for each behavior change. Run
  `make verify` before handing it off.
- Do not silently change existing filesystem data or metadata. Get confirmation
  before formatting, migrating, deleting data, or changing live storage settings.
- Keep changes focused. Avoid helpers and abstractions without a concrete need.
- Explain concrete security failure modes and complexity costs before adding
  protection for speculative or unlikely cases.
- Preserve Apache 2.0 license headers on Go files, and format Go changes.
- Do not restore the JuiceFS source tree or dependency graph. Truly custom native
  engines require a separate custom JuiceFS build and source-level integration.
