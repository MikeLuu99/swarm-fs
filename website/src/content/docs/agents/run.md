---
title: Run an agent
description: Use the trusted local launcher to run agent code in a sandbox with role grants.
---

A local mount carries the access of the signed-in user. Every local process that can reach the mount uses those permissions. Local execution stays outside the worker's gVisor sandbox and cgroups.

To run agent code within the server's execution boundary, use the separate trusted local launcher on a prepared Linux worker:

```sh
bin/swarm-fs -config config/policy.example.json -agent frontend-agent -- \
  /usr/local/bin/python3 -c 'from pathlib import Path; Path("/output/result").write_text("done")'
```

The operator selects the identity. `-agent` is not authentication. Do not expose it to untrusted users as a way to choose their permissions. See the [sandbox boundary](/swarm-fs/agents/sandbox/) for the enforcement details.

## Launch two agents

First use the [storage setup](/swarm-fs/admin/storage/) to prepare the shared worker mount. Mount JuiceFS once on the worker at `/srv/juicefs` with a binary that supports **`--no-internal`**. `--hide-internal` only changes directory listings and is not enough.

:::danger[Do not grant the mount root]
JuiceFS exposes `.control` inside every directory. Its inode-based operations bypass scoped path views. The runner rejects sources that expose `.control` or `.jfs.control`. It also rejects a grant of the mount root where the internal `.config` stays available. Grant only subdirectories of the mounted volume.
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

Each invocation prints its run directory on stderr and keeps it for review. The controller retains run directories, including failed runs. The launcher returns a nonzero status for setup, execution, cancellation, or cleanup errors. The launcher streams task stdout and stderr to the caller.

The launcher does not expire run directories. A gateway that serves the same `RunsRoot` with `RunRetentionSeconds` removes every `run-*` directory older than that age, so keep launcher runs shorter than the retention or give the launcher its own `RunsRoot`.

## Operator responsibilities

The local task launcher is an operator tool, not an authentication service. In a service, derive the agent identity from authenticated controller state. Do not let tasks select `-agent`, edit policy, invoke the host launcher, or submit their own `Spec`.

File tools and MCP subprocesses should run through the same `Runner`. Direct file operations in the trusted service need separate authorization. The [mount gateway](/swarm-fs/admin/gateway/) authenticates SSH users and runs its SFTP worker through `RunWorker`. `RunWorker` connects an explicit protocol stream to stdin and provides no `/work` and `/output` run directories. Ordinary command runs still receive no stdin.

## What is planned

The [mount-free Go client and opt-in remote gVisor execution](/swarm-fs/agents/client/) use the authenticated gateway. MCP adapters, delegated agent identities, and detached/persistent execution remain planned. [Prepared CPU runtimes](/swarm-fs/agents/runtimes/) supply Bash/Python and build-time locked dependencies. The launcher does not watch for policy changes. To revoke its grants, terminate affected runs and prepare new specifications. The mount gateway watches its authorization configuration and cancels affected mount sessions automatically.
