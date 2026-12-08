---
name: swarm-fs
description: Use swarm-fs to work on an RBAC project through an approved SSH profile. Use for mount-free files, MCP harness setup, sandboxed commands, stateful agent handoffs, and optional boards or versioned publishing.
---

# Work in a swarm-fs project

## Establish access

Use the project and approved profile assigned to the task. Give each agent its
own profile when roles or private state should differ. For swarm exercises,
use the agreed pinned CLI release and record `swarm-fs version`. Use a checkout
build to verify changes to swarm-fs itself. Check the selected binary's help
before using flags from newer documentation.

```sh
swarm-fs version
swarm-fs projects --profile "$SWARM_PROFILE"
swarm-fs fs ls --profile "$SWARM_PROFILE" "$SWARM_PROJECT" /
```

If login is needed, use the gateway address and public host key supplied by the
administrator. Keep private keys and profiles outside project files and status
messages. Resolve host-key mismatches with the administrator before connecting.
Use [command examples](references/commands.md) for login and the workflows below.

## Choose the interface

- Use `fs` through the approved profile for file operations. Start from the
  listed authorized paths. Keep direct storage credentials on the trusted worker.
- For an execution-enabled coding harness, use stdio MCP with
  `--tools bash,view_media`. For file-only work, use `--tools files`.
  The harness configures the profile and project before starting the adapter.
  Keep the harness's own shell and filesystem permissions scoped separately.
- Use `exec` when the task needs the prepared remote runtime. Remote execution
  requires a gateway grant and starts a fresh sandbox with networking disabled.
  Choose a deadline and use dependencies provided by the approved runtime.
- Use an SSHFS mount when the user asks for local browsing or an application
  needs a local path. Use the mount-free interface for ordinary agent work.

Use clean absolute paths within the project's view. The CLI and `view_media`
address `/frontend/plot.png`, for example. Remote Bash addresses the same grant
at `/project/frontend/plot.png`. When private state is enabled, use `/state`
through SFTP and `/project/state` in the sandbox. Save durable work in a
writable project or state directory. Each execution starts with its own
`/work` and `/output`.

## Coordinate and resume

1. Agree on each agent's writable paths, the deliverables, and a halting
   condition. Use a run deadline or another explicit bound that survives
   restarts. Use unique draft paths when several agents work concurrently.
2. Save progress after acknowledged operations. If private state is enabled,
   record the task ID, phase, next action, artifact paths, deadline, and any
   board cursor or stable request IDs there. On restart, reload that state and
   continue the unfinished steps within the original bound.
3. Use the project board when the task calls for it and the service is enabled.
   Record a stable request ID before posting artifact paths. Consume messages
   after the saved cursor and use bounded waits. With another agreed
   coordination channel, share the same paths there.
4. For a shared artifact on a publish-enabled project, write a draft and
   publish against its base version. A conflict calls for reading the current
   version and reconciling changes. After an uncertain response, retry only
   the identical request using the original ID and draft bytes. Apply the same
   rule to uncertain board posts. Verify uncertain plain writes or remote
   executions before considering a retry.
5. Confirm the result through swarm-fs. For a peer handoff, read the artifact
   with the recipient's own profile and verify the acknowledgement when the
   task calls for one. Report the project-relative result and stop at completion,
   a blocker, or the agreed deadline.

If a file operation fails after a policy change, close stale handles and open a
fresh authorized session. Report persistent denial with the project, path and
operation. Ask the administrator for any required grant change. Treat board
and execution availability as independent of filesystem access.
