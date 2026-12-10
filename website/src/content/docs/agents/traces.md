---
title: Telemetry and Trace
description: Inspect authenticated agent runs and retain complete episodes for training.
---

A trace is an episode owned by one project identity. It keeps an ordered
history of MCP calls, native execution outcomes, and events submitted by
the harness. Each agent keeps its own episode. A shared task ID links
episodes across harnesses and message boards.

## Enable tracing

Telemetry and trace are off by default. To record an episode, enable trace
for the project in the gateway and explicitly pass `--trace RUN` to
`mcp` or `exec`. Harnesses can also submit events through `trace record`.

The gateway administrator creates a private directory on the trusted
worker with mode `0700`. Keep it outside every project data, run, state, and
runtime root. For Docker hosting, use a subdirectory of the configured
JuiceFS mount. The setup translates this path into the container.

Add the following section to the gateway configuration and substitute your
project and approved reviewer:

```json
"Trace": {
  "Directory": "/srv/juicefs/private-traces",
  "Projects": ["lab"],
  "Readers": {"lab": ["reviewer"]}
}
```

An opted-in episode records metadata by default. Set `CaptureContent` to
`true` and opt in when starting the episode to allow payloads. Only the
original identity can retrieve payloads. Reviewers see timeline metadata through
`trace show --owner NAME`. Payload reads check the current gateway grants
for each declared source and require the same effective filesystem view
under which the payload was captured. This also protects content from
opaque Bash scripts, whose file dependencies may be unknown.

The journal uses an episode lock and synchronized atomic commits.
It can live on JuiceFS, which provides BSD locks and atomic rename.
Each episode is limited to 512 records, 96 KiB per payload, and 4 MiB of
captured payload data. Payloads up to 2 KiB can share the journal commit,
with a 32 KiB inline budget per episode. Other payloads are stored in
separate digest-verified files. The worker administrator manages storage
quotas and retention for trace directories.

## Record and inspect a run

```sh
swarm-fs trace start lab agent-run-01
swarm-fs mcp --tools bash,view_media --trace agent-run-01 lab
```

Configure the harness to start the MCP command. Use a separate terminal
to inspect the timeline while it runs:

```sh
swarm-fs trace show lab agent-run-01
swarm-fs exec --trace agent-run-01 lab -- /bin/sh -c 'printf hello'
swarm-fs trace seal lab agent-run-01
```

The MCP adapter and gateway submit completed calls to bounded background
queues. A tool can start and return its result while the trace sink is
unavailable. File authorization and sandbox setup still apply before the
tool runs. The trace correlates native execution with the gateway's
sandbox run ID, exit code, and status. Each recorder commits its start
and result together. Record order reflects delivery for concurrent calls.

The CLI's MCP adapter stages observations in a private local spool in
the background. The uploader reuses the same event IDs after a
disconnect. Use the same pinned profile and project to retry delivery:

```sh
swarm-fs trace flush lab agent-run-01
```

The default spool is under `swarm-fs/trace-spool` in your user configuration
directory. If you set `mcp --trace-spool DIR`, pass that directory to
`trace flush --spool DIR` or `trace seal --spool DIR`. To finish an
episode, stop submitting work and close the harness adapter gracefully
so it can stage completed calls. Sealing drains the matching local spool
and waits for pending native observations on the gateway that receives
the seal request. For capture used in training, verify the expected
attempts before sealing. Saturation or a process crash can lose
observations that have yet to reach the spool or journal.

For full capture, pass `mcp --trace-content --trace-view REV`, where
`REV` is `view_revision` from `trace start --capture-content`. The adapter
also refreshes the current view in the background. If no view is known
at dispatch, it records a content gap. The gateway checks the original
view when a queued payload is uploaded. If the view has changed, the
spool retains the rejected payload. When an episode reaches its payload
budget, the gateway records a content gap. An episode with a content
gap is ineligible for training export.

Use `exec --trace RUN --trace-attempt ID` when a caller needs durable
duplicate-dispatch protection for a specific execution attempt. That
explicit execution option waits for its admission record. The gateway
refuses to dispatch an already admitted attempt again. The result is
still delivered to the journal asynchronously.

On interruption, use `trace interrupt --id EVENT` and later
`trace resume --id EVENT`, with a distinct event ID for each state change.
Use the same ID and contents for a delivery retry. Start a new attempt
only when the underlying action should actually run again. An episode
can seal after its recorded tool and model starts have results, including
recorded failures.

## Follow a task across agents

```sh
swarm-fs trace start --task report-42 lab draft-run
swarm-fs trace start --profile reviewer.json --task report-42 lab review-run
swarm-fs trace record --id handoff-1 --kind handoff --target-owner reviewer \
  --target-run review-run lab draft-run
swarm-fs trace task --profile reviewer.json lab report-42
```

Project trace reviewers see metadata for the task's visible episodes.
Ordinary members see their own episodes. The merged timeline includes a
handoff link when its target episode is visible in the same result. It
returns up to 32 episodes and 2,048 events and flags truncation in the
human and JSON output.

## Capture a training episode

```sh
swarm-fs trace start --capture-content --training --harness my-harness-v1 \
  --policy checkpoint-sha256-0123 --data-file goal.json lab training-01
swarm-fs mcp --tools bash,view_media --trace training-01 --trace-content lab
```

The harness submits its model context, goal updates, memory snapshots,
handoffs, and verifier outcomes through `trace record` or the Go client's
`Trace` method. The filesystem observes its own tool boundaries. The
harness sees the model request and response and must emit those events.
Record the exact permitted messages, model settings, retrieved memory
versions, visible output, and action probabilities when available. Use
`--source PROJECT_PATH` for each input the payload depends on. Keep
credentials and private reasoning out of submitted payloads.

```sh
swarm-fs trace record --id turn-1-input --kind model_request --attempt turn-1 \
  --data-file prompt.json --source /inputs/task.json lab training-01
swarm-fs trace record --id turn-1-output --kind model_response --attempt turn-1 \
  --data-file completion.json lab training-01
swarm-fs trace record --id check-1 --kind reward --data-file score.json lab training-01
swarm-fs trace seal lab training-01
swarm-fs trace export lab training-01 > episode.jsonl
```

Export emits one JSONL record containing the episode header and ordered
events. It requires opt-in, sealing, a captured goal and model turn, and a
reward record. Missing required tool payloads or oversized MCP results
make an episode ineligible for training export. `trace show --content`
can inspect authorized payloads on a run that is still in progress.

The trainer must check whether the recorded behavior policy matches the
rollout policy for the update. Keep reward provenance and artifact
versions with the payload so the trainer can validate the verifier's
result. The gateway attests to native execution outcomes. A harness
submits its own model metadata and scores.

### Prepare supervised training rows

Use `telemetry.ObserveModelTurn` at the harness's model API boundary.
Pass an observer, the final chat body, and the callback that invokes the
model. It submits the request and visible assistant response, finish
reason, and policy revision after the call. The schema also
accepts token IDs and behavior log probabilities when the provider
reports them. Credentials travel through the model client separately.

The [local Ollama example](https://github.com/MikeLuu99/swarm-fs/tree/main/examples/telemetry-chat)
wraps a real non-streaming chat request. Start an episode using the model
checkpoint digest as `--policy`, then run the example from the checkout:

```sh
go run ./examples/telemetry-chat --profile worker.json --project lab \
  --run training-01 --attempt turn-1 --policy checkpoint-sha256-0123 \
  --capture-view "$TRACE_VIEW" --request chat.json
```

Set `TRACE_VIEW` to `view_revision` from the capture-enabled episode's
start response so the first call can capture content immediately.

After recording a verifier score and sealing, use
`swarm-fs trace dataset lab training-01 > examples.jsonl`. The command
validates every observed model pair and the reward before writing
conversational prompt/completion rows. It rejects fixture policies,
missing payloads, malformed model events, and mismatched policy
revisions. Use `trace export` for the raw episode archive, including
marked smoke-test fixtures. Provenance is reported by the harness.

## Measure overhead

Run `make bench-telemetry-neon-r2` from a checkout with the private dev
storage configuration. The benchmark rotates the same MCP Bash command
through tracing off, metadata-only tracing, and full capture. It
measures the time until the client receives the tool result and the time
until the full trace is available on the gateway.

Before moving outcome upload off the response path, the dev run used one
warm-up and eight measured calls per mode on an
OrbStack worker with R2 objects and Neon metadata. Each call ran the same
short Bash command in a fresh gVisor sandbox.

| Mode | p50 | p95 |
| --- | ---: | ---: |
| Tracing off | 5.48 s | 8.29 s |
| Metadata only | 16.99 s | 24.47 s |
| Full capture | 19.07 s | 25.90 s |

These are round-trip times from one worker. With eight samples, the
nearest-rank p95 is the highest observed time for that mode.

The next run used one warm-up and six measured calls per mode. That
implementation moved the MCP outcome upload off the response path. It
still waited for MCP admission and both gateway journal writes.

| Mode | Tool response p50 | Tool response p95 | Full trace visible p50 |
| --- | ---: | ---: | ---: |
| Tracing off | 5.20 s | 5.59 s | — |
| Metadata only | 13.62 s | 13.86 s | 16.52 s |
| Full capture | 13.67 s | 13.99 s | 16.51 s |

The MCP admission RPC alone took 2.73 s at p50 for metadata and 2.83 s
for full capture. That measurement includes SSH, authorization, and the
journal commit. The comparisons are separate development runs of the
same short command, with small samples.

With passive telemetry, the same worker ran one warm-up and three
measured calls per mode. The benchmark polled the journal for both
the harness and gateway pairs after each tool response.

| Mode | Tool response p50 | Full trace visible p50 |
| --- | ---: | ---: |
| Tracing off | 5.31 s | — |
| Metadata only | 5.64 s | 12.69 s |
| Full capture | 5.32 s | 12.33 s |

A second three-sample run measured median replies of 5.21 s with tracing
off, 5.24 s with metadata, and 5.40 s with full capture. The full trace
was visible at 12.73 s median.

See [JuiceFS POSIX compatibility](https://juicefs.com/docs/community/posix_compatibility/)
for the storage semantics used by the recorder.
