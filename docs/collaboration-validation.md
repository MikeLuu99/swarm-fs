# Development collaboration validation

On November 28, 2026 (UTC), three logical Codex identities used the existing Neon/PostgreSQL + R2 development filesystem through the upgraded local gateway. The controller provisioned a new isolated project, `collab-20261128T053449Z-4e11d0`, under `/srv/juicefs/swarm-demos/20261128T053449Z-4e11d0`. The controller retained existing project configuration, identities, grants, and cloud connection settings. The controller did not format or migrate any volume.

This was a **halted exercise**, not a fully completed three-agent task.

| Identity | State loaded by a fresh context | Artifact persisted | Final board status |
| --- | --- | --- | --- |
| Planner | Yes. The nonce, task, and deadline match. Resume count 1. | `planning/plan.md` | READY. Review did not start. |
| Frontend | Yes. The nonce, task, and deadline match. Resume count 1. | `frontend/index.html` | DONE |
| Backend | Yes. The nonce, task, and deadline match. Resume count 1. | `backend/contract.json` | READY. The agent stopped before DONE. |

Each identity first saved `PROFILE.md`, `MEMORY.md`, and `checkpoint.json` under its private `/state`. It posted READY and then exited. Three fresh Codex contexts loaded those files through authenticated SFTP. The controller verified that all three saved nonces, task IDs, and deadlines survived. The new contexts' instructions did not include checkpoint contents or nonces.

The controller also confirmed these denied operations:

- Frontend could not write backend files.
- Backend could not write read-only frontend files.
- Planner could not write read-only frontend files.
- Frontend could not read another identity's state through a parent-path escape.

The task was a static training-job card and a matching JSON API contract. The backend's orchestration wrapper searched all command output for the literal word `BLOCKED`. Ordinary memory text contained that word as part of its halt rules. That appears to have caused a false halt. The wrapper suppressed the triggering command's output. No one could recover the exact triggering step. The controller verified that the backend had saved the contract. It stopped the planner and posted an administrator halt notice. It did not resume or silently restart the exercise. A future adapter must recognize a structured message's `status: "BLOCKED"`. It must not search arbitrary file contents for the word.

The global deadline was **05:39:54 UTC**. The recorded stop was **05:37:57 UTC**. The helper now refuses operations on a controller-stopped exercise and on expired deadlines. No agent remained running after the halt.

The project, state files, and board history remain available for inspection in the local dashboard's project selector. Ignored local evidence (hashes, state verification, denials, and report JSON) is under `bin/collaboration-20261128T053449Z-4e11d0/`. Do not commit the private SSH keys there. The Mac mount was reconnected after the worker upgrade.

The **gateway workers** used Bubblewrap and cgroup v2. Codex's host tool processes were trusted orchestration. The controller did not move them into an OS sandbox. See [stateful agent behavior and halt rules](stateful-agents.md).
