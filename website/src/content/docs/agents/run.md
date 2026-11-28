---
title: Run an agent
description: Use the trusted local launcher to run agent code in a sandbox with role grants.
---

A local mount carries the signed-in user's access. Every local process that can access it can use those permissions; local execution is outside the worker's Bubblewrap sandbox and cgroups.

To run agent code within the server's execution boundary, use the separate, trusted local launcher on a prepared Linux worker:

```sh
bin/anton-fs -config config/policy.example.json -agent frontend-agent -- \
  /usr/local/bin/python3 -c 'from pathlib import Path; Path("/output/result").write_text("done")'
```

The operator selects the identity. `-agent` is not authentication and must not be exposed to untrusted users as a way to choose their permissions. See the [sandbox boundary](/swarm-file-system/agents/sandbox/) for the enforcement details.

## Launch two agents

First use the [storage setup](/swarm-file-system/admin/storage/) to prepare the shared worker mount. Mount JuiceFS once on the worker at `/srv/juicefs`, using a binary supporting **`--no-internal`**. `--hide-internal` only changes directory listings and is insufficient.

:::danger[Do not grant the mount root]
JuiceFS exposes `.control` inside every directory; its inode-based operations bypass scoped path views. The runner rejects sources exposing `.control` or `.jfs.control`, and rejects a grant of the mount root where the internal `.config` remains available. Grant only subdirectories of the mounted volume.
:::

Keep metadata credentials and the object cache outside agent data. Create the example layout as the controller user:

```sh
mkdir -p /srv/juicefs/agent-data/memory/frontend \
  /srv/juicefs/agent-data/memory/backend \
  /srv/juicefs/agent-data/inputs \
  /srv/juicefs/agent-data/project/frontend \
  /srv/juicefs/agent-data/project/backend \
  /srv/juicefs/agent-runs
go build -o /tmp/anton-fs .
cp config/policy.example.json /tmp/agent-policy.json
```

Adjust the trusted policy paths and delegated cgroup parent to match the worker. Run both processes concurrently from the trusted controller:

```sh
/tmp/anton-fs -config /tmp/agent-policy.json -agent frontend-agent -- \
  /bin/sh -c 'echo frontend > /project/frontend/result; echo done > /output/status' &
/tmp/anton-fs -config /tmp/agent-policy.json -agent backend-agent -- \
  /bin/sh -c 'echo backend > /project/backend/result; echo done > /output/status' &
wait
```

Each invocation prints its run directory on stderr and preserves it for review. The controller owns retention of run directories, including failed runs. The launcher returns a nonzero status for setup, execution, cancellation, or cleanup errors. Task stdout and stderr are streamed to the caller.

## Operator responsibilities

The local task launcher is an operator tool, not an authentication service. In a service, derive the agent identity from authenticated controller state. Tasks must not select `-agent`, edit policy, invoke the host launcher, or submit their own `Spec`.

File tools and MCP subprocesses should execute through the same `Runner`; direct file operations in the trusted service need separate authorization. The [mount gateway](/swarm-file-system/admin/gateway/) authenticates SSH users and runs its SFTP worker through `RunWithInput`, which connects an explicit protocol stream to stdin. Ordinary command runs continue to receive no stdin.

## What is planned

Remote execution APIs, SDK/MCP adapters, delegated agent identities, prepared dependency environments, and a gVisor backend are future work. The launcher does not watch for policy changes; revoking its grants requires terminating affected runs and preparing new specifications. The mount gateway watches its authorization configuration and cancels affected mount sessions automatically.
