# swarm-fs command examples

Set `SWARM_PROFILE` to the assigned profile file and `SWARM_PROJECT` to the
approved project. The examples use a writable `/frontend` grant. Substitute the
paths available to the assigned identity. Put flags before positional arguments.

## Login and file work

```sh
swarm-fs login --profile "$SWARM_PROFILE" --server "$SWARM_SERVER" \
  --user "$SWARM_USER" --identity "$SWARM_IDENTITY" --host-key "$SWARM_HOST_KEY"
swarm-fs fs read --profile "$SWARM_PROFILE" "$SWARM_PROJECT" /frontend/README.md
swarm-fs fs write --profile "$SWARM_PROFILE" --body 'Draft for review' \
  "$SWARM_PROJECT" /frontend/report-draft.md
```

`SWARM_SERVER` is `HOST:PORT`. `SWARM_HOST_KEY` is the public key file supplied
by the administrator. Encrypted identities need to be loaded into `ssh-agent`
before the harness starts. For a local administrator-configured deployment,
`login --local` supplies the address and host key.

The published `v0.1.0` CLI supports the text example above. Check
`swarm-fs fs help` for newer features, including `fs write --body-file ./report.md`
and `fs read-many`. Use a compatible CLI or authorized execution for larger
artifacts. Read back the saved file or verify its checksum before handing it off.

## MCP and remote commands

```sh
swarm-fs mcp --profile "$SWARM_PROFILE" --tools bash,view_media "$SWARM_PROJECT"
swarm-fs exec --profile "$SWARM_PROFILE" --timeout 30s "$SWARM_PROJECT" \
  -- /bin/bash -c 'ls -a /project'
```

For MCP, configure the harness to launch the selected binary over stdio with the
shown argument array. The `bash` tool takes `command`, optional `cwd`, and
optional `timeout_seconds`. Its default working directory is `/project`.
`view_media` takes a file-view path, such as `/frontend/plot.png`.
CLI `exec` starts in `/work` and takes an absolute executable path inside the
runtime. Inspect exit status and output before declaring success.

## Optional board and publish

```sh
swarm-fs board read --profile "$SWARM_PROFILE" --after "${SWARM_CURSOR:-0}" "$SWARM_PROJECT"
swarm-fs board wait --profile "$SWARM_PROFILE" --after "${SWARM_CURSOR:-0}" \
  --wait 10 "$SWARM_PROJECT"
swarm-fs board post --profile "$SWARM_PROFILE" --request-id "$SWARM_HANDOFF_ID" \
  --body 'Ready for review at /frontend/report-draft.md' "$SWARM_PROJECT"
```

Save the returned `NextCursor` after processing the messages. Use `--reply-to`
with the original thread ID for reviewer acknowledgements.

```sh
swarm-fs publish put --profile "$SWARM_PROFILE" --expect 0 \
  --request-id "$SWARM_PUBLISH_ID" "$SWARM_PROJECT" \
  /frontend/report-draft.md /frontend/report.md
swarm-fs publish get --profile "$SWARM_PROFILE" --json "$SWARM_PROJECT" /frontend/report.md
```

`--expect 0` is for the first version. Later publishes use the version the
draft was based on. `publish get --json` returns the version and base64
content. Use `publish get` to read managed versions and `fs read` to read
ordinary files. Publish supports small artifacts up to 64 KiB.

## Mount for local use

```sh
swarm-fs doctor --mount
swarm-fs mount --profile "$SWARM_PROFILE" "$SWARM_PROJECT" "$SWARM_MOUNTPOINT"
# From a separate terminal after closing open files.
swarm-fs unmount "$SWARM_MOUNTPOINT"
```

Use an empty local directory and keep the mount command running. Linux needs
SSHFS and FUSE 3. macOS needs SSHFS and macFUSE. For macOS FSKit, pass
`--backend fskit` to `doctor --mount` and `mount`.

For installation, dependency setup and operation limits, see the
[swarm-fs documentation](https://mikeluu99.github.io/swarm-fs/).
