/*
 * Swarm-FS, Copyright 2026, The Swarm-FS Authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     https://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/telemetry"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

func configureFixtureTrace(t *testing.T, f *gatewayFixture, directory string) {
	t.Helper()
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	f.config.Trace = &gateway.TraceConfig{
		Directory: directory, Projects: []string{"acme"}, CaptureContent: true,
		Readers: map[string][]string{"acme": {"bob"}},
	}
}

func TestTraceRequiresGatewayAndRunOptIn(t *testing.T) {
	f := newGatewayFixture(t)
	f.start(t)
	remote := fixtureClient(t, f, "alice", f.alice)
	const run = "opt-in"
	start := protocol.TraceRequest{Action: "start", Run: run, Event: &protocol.TraceEvent{ID: "start"}}
	if response, err := remote.Trace(t.Context(), start); !isTraceCode(err, "disabled") || response.Receipt != nil {
		t.Fatalf("an unconfigured gateway accepted a trace: %+v %v", response, err)
	}
	configureFixtureTrace(t, f, filepath.Join(f.dir, "traces"))
	f.config.Trace.CaptureContent = false
	f.save(t)
	if _, err := remote.Trace(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	if reply, err := remote.Trace(t.Context(), protocol.TraceRequest{Action: "view", Run: run}); !isTraceCode(err, "denied") || reply.ViewRevision != "" {
		t.Fatalf("capture was enabled without its own opt-in: %+v %v", reply, err)
	}
	session := fixtureMCP(t, remote, mcpserver.Groups{Exec: true})
	command := []string{"/bin/sh", "-c", "true"}
	if result, failed := mcpCall[client.RunResult](t, session, "swarm_exec", mcpserver.ExecutionInput{Command: command}); !failed || result.Error.Code != "execution_disabled" {
		t.Fatalf("default MCP execution changed the gateway result: %+v", result)
	}
	_, err := remote.Run(t.Context(), client.RunRequest{Command: command, Trace: &protocol.TraceLink{Run: run, Attempt: "explicit"}})
	var runErr *client.RunError
	if !errors.As(err, &runErr) || runErr.Code != "execution_disabled" {
		t.Fatalf("traced execution changed the gateway result: %v", err)
	}
	timeline := waitTraceRecords(t, remote, protocol.TraceRequest{Action: "show", Run: run}, 3)
	if len(timeline.Records) != 3 || timeline.Records[1].Event.Attempt != "explicit" || timeline.Records[2].Event.Attempt != "explicit" {
		t.Fatalf("the journal should contain only the explicitly traced attempt: %+v", timeline.Records)
	}
}

func TestAuthenticatedAgentTrace(t *testing.T) {
	f := newGatewayFixture(t)
	for _, dir := range []string{"proc", "dev", "tmp", "work", "output", "project/frontend"} {
		if err := os.MkdirAll(filepath.Join(f.config.Projects["acme"].RuntimeRoot, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	configureFixtureTrace(t, f, filepath.Join(f.dir, "traces"))
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	profile := filepath.Join(f.dir, "trace-profile.json")
	cfg, err := json.Marshal(mountclient.Profile{
		Server: f.address, User: "alice", HostKey: string(ssh.MarshalAuthorizedKey(f.host.PublicKey())), IdentityFile: f.aliceKeyFile,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, cfg, 0600); err != nil {
		t.Fatal(err)
	}
	const run = "test-agents"
	var cliOut bytes.Buffer
	cli := func(action, input string, flags ...string) error {
		cliOut.Reset()
		args := append([]string{action, "--profile", profile}, flags...)
		return traceCommand(t.Context(), append(args, "acme", run), strings.NewReader(input), &cliOut)
	}
	err = cli("start", `{"goal":"private run goal"}`, "--capture-content", "--training", "--harness", "test-v1",
		"--policy", "local-checkpoint", "--data-file", "-")
	if err != nil || strings.Contains(cliOut.String(), "private run goal") {
		t.Fatalf("start did not publish a metadata receipt: %s %v", cliOut.String(), err)
	}
	var opened protocol.TraceResponse
	if err := json.Unmarshal(cliOut.Bytes(), &opened); err != nil {
		t.Fatal(err)
	}
	for _, event := range []protocol.TraceEvent{
		{ID: "prompt", Attempt: "turn-1", Kind: "model_request", Sources: []string{"/frontend/input"}, Data: json.RawMessage(`{"messages":["private input"]}`)},
		{ID: "response", Attempt: "turn-1", Kind: "model_response", Data: json.RawMessage(`{"text":"test command","logprobs":[-0.5]}`)},
		{ID: "memory", Kind: "memory_write", Data: json.RawMessage(`{"value":"private memory"}`)},
		{ID: "reward", Kind: "reward", Data: json.RawMessage(`{"verifier":"fixture-v1","score":0}`)},
	} {
		traceFixtureUpdate(t, alice, run, "record", event)
	}
	if result, err := alice.Trace(t.Context(), protocol.TraceRequest{Action: "record", Run: run,
		Event: &protocol.TraceEvent{ID: "outside", Kind: "artifact", Sources: []string{"/backend/private"}}}); !isTraceCode(err, "denied") || result.Receipt != nil {
		t.Fatalf("ungranted source accepted: %+v %v", result, err)
	}
	if _, err := alice.Trace(t.Context(), protocol.TraceRequest{Action: "record", Run: run,
		Event: &protocol.TraceEvent{ID: "fake", Kind: "tool_result", Attempt: "fake",
			Execution: &protocol.TraceExecution{RunID: "forged"}},
	}); !isTraceCode(err, "invalid_request") {
		t.Fatalf("harness forged a gateway outcome: %v", err)
	}
	session := fixtureMCPWithOptions(t, alice, mcpserver.Options{
		Groups: mcpserver.Groups{Exec: true}, Trace: alice, TraceRun: run, TraceContent: true, TraceRevision: opened.ViewRevision,
	})
	unlock := holdTraceJournal(t, f.config.Trace.Directory, run)
	if result, failed := mcpCall[client.RunResult](t, session, "swarm_exec",
		mcpserver.ExecutionInput{Command: []string{"/bin/sh", "-c", "printf traced"}}); !failed || result.Error.Code != "execution_disabled" {
		t.Fatalf("disabled execution was not traced as a refusal: %+v", result)
	}
	unlock()
	waitTraceRecords(t, alice, protocol.TraceRequest{Action: "show", Run: run}, 9)
	if err := cli("export", ""); !isTraceCode(err, "not_training_ready") || cliOut.Len() != 0 {
		t.Fatalf("unsealed export: %s %v", cliOut.String(), err)
	}
	if err := cli("seal", ""); err != nil {
		t.Fatal(err)
	}
	if err := cli("show", ""); err != nil || !strings.Contains(cliOut.String(), "gateway") || strings.Contains(cliOut.String(), "private") {
		t.Fatalf("metadata timeline: %s %v", cliOut.String(), err)
	}
	if err := cli("export", ""); err != nil {
		t.Fatal(err)
	}
	var exported protocol.TraceResponse
	if err := json.Unmarshal(cliOut.Bytes(), &exported); err != nil {
		t.Fatal(err)
	}
	checkCorrelatedTrace(t, exported, "execution_disabled")
	if !strings.Contains(cliOut.String(), "private memory") || !strings.Contains(cliOut.String(), "private input") {
		t.Fatal("authorized export lost captured inputs or memory")
	}
	if err := cli("dataset", ""); err == nil || cliOut.Len() != 0 {
		t.Fatalf("unvalidated model records were published as training rows: %s %v", cliOut.String(), err)
	}

	peer, err := bob.Trace(t.Context(), protocol.TraceRequest{Action: "show", Run: run, Owner: "alice"})
	if err != nil || len(peer.Records) != len(exported.Records) {
		t.Fatalf("metadata reviewer lost access: %+v %v", peer, err)
	}
	for _, record := range peer.Records {
		if len(record.Event.Data) != 0 || len(record.Event.Sources) != 0 {
			t.Fatal("metadata reviewer received protected content")
		}
	}
	peer, err = bob.Trace(t.Context(), protocol.TraceRequest{Action: "show", Run: run, Owner: "alice", Content: true})
	if !isTraceCode(err, "denied") || len(peer.Records) != 0 {
		t.Fatalf("reviewer obtained trace payload: %v", err)
	}
	f.config.Projects["acme"].Roles["frontend"][0].Writable = false
	f.save(t)
	if err := cli("export", ""); !isTraceCode(err, "denied") || cliOut.Len() != 0 {
		t.Fatalf("a changed view exposed old payload: %s %v", cliOut.String(), err)
	}
	if err := cli("show", ""); err != nil || !strings.Contains(cliOut.String(), "complete") {
		t.Fatalf("permission change hid the metadata timeline: %s %v", cliOut.String(), err)
	}
}

func traceFixtureUpdate(t *testing.T, remote *client.Client, run, action string, event protocol.TraceEvent) protocol.TraceResponse {
	t.Helper()
	result, err := remote.Trace(t.Context(), protocol.TraceRequest{Action: action, Run: run, Event: &event})
	if err != nil {
		t.Fatalf("trace %s: %v", action, err)
	}
	return result
}

func waitTraceRecords(t *testing.T, remote *client.Client, req protocol.TraceRequest, count int) protocol.TraceResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		reply, err := remote.Trace(ctx, req)
		if err == nil && len(reply.Records) >= count {
			return reply
		}
		select {
		case <-ctx.Done():
			t.Fatalf("trace %s has %d/%d records: %v", req.Run, len(reply.Records), count, err)
		case <-ticker.C:
		}
	}
}

func holdTraceJournal(t *testing.T, directory, run string) func() {
	t.Helper()
	file, err := os.OpenFile(filepath.Join(directory, "acme", "alice", run, "lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	// CONTRACT: The owned descriptor stays open until the test releases the lock.
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return func() { _ = file.Close() }
}

func isTraceCode(err error, code string) bool {
	var failure *client.TraceError
	return errors.As(err, &failure) && failure.Code == code
}

func checkCorrelatedTrace(t *testing.T, response protocol.TraceResponse, gatewayCode string) {
	t.Helper()
	seen := make(map[string]bool)
	attempt := ""
	for _, record := range response.Records {
		e := record.Event
		if e.Kind != "tool_start" && e.Kind != "tool_result" {
			continue
		}
		if attempt == "" {
			attempt = e.Attempt
		}
		if e.Attempt == "" || e.Attempt != attempt {
			t.Fatal("tool and gateway records have different attempt IDs")
		}
		seen[record.Origin+"/"+e.Kind] = true
		if record.Origin == "gateway" && e.Kind == "tool_result" &&
			(e.Execution == nil || e.Execution.ErrorCode != gatewayCode || (gatewayCode == "" && e.Execution.RunID == "")) {
			t.Fatalf("incorrect attested execution result: %+v", e.Execution)
		}
	}
	if len(seen) != 4 {
		t.Fatalf("incomplete correlated records: %v", seen)
	}
}

func TestTraceTaskTimelineKeepsEpisodeVisibility(t *testing.T) {
	f := newGatewayFixture(t)
	configureFixtureTrace(t, f, filepath.Join(f.dir, "traces"))
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	for _, item := range []struct {
		remote *client.Client
		run    string
		task   string
	}{{alice, "draft", "report"}, {bob, "review", "report"}, {alice, "unrelated", "other"}} {
		_, err := item.remote.Trace(t.Context(), protocol.TraceRequest{
			Action: "start", Run: item.run, Task: item.task, CaptureContent: true,
			Event: &protocol.TraceEvent{ID: "start", Data: json.RawMessage(`{"goal":"private"}`)},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	traceFixtureUpdate(t, alice, "draft", "record", protocol.TraceEvent{
		Kind: "handoff", ID: "review-me", Handoff: &protocol.TraceHandoff{Owner: "bob", Run: "review"},
	})
	req := protocol.TraceRequest{Action: "task", Task: "report"}
	own, err := alice.Trace(t.Context(), req)
	if err != nil || own.Task == nil || len(own.Task.Episodes) != 1 || own.Task.Episodes[0].Owner != "alice" ||
		len(own.Task.Events) != 2 || own.Task.Events[1].Record.Event.Handoff != nil {
		t.Fatalf("ordinary member saw a foreign episode or edge: %+v %v", own, err)
	}
	shared, err := bob.Trace(t.Context(), req)
	if err != nil || shared.Task == nil || len(shared.Task.Episodes) != 2 || len(shared.Task.Events) != 3 {
		t.Fatalf("reviewer timeline: %+v %v", shared, err)
	}
	for _, item := range shared.Task.Events {
		if len(item.Record.Event.Data) != 0 || len(item.Record.Event.Sources) != 0 {
			t.Fatal("task timeline included protected payloads")
		}
	}
	if link := shared.Task.Events[2].Record.Event.Handoff; link == nil || link.Owner != "bob" || link.Run != "review" {
		t.Fatalf("authorized handoff was missing: %+v", link)
	}
	f.config.Trace.Readers = nil
	f.save(t)
	revoked, err := bob.Trace(t.Context(), req)
	if err != nil || revoked.Task == nil || len(revoked.Task.Episodes) != 1 || revoked.Task.Episodes[0].Owner != "bob" {
		t.Fatalf("revoked reviewer could still see another owner's task: %+v %v", revoked, err)
	}
}

func TestQueuedTraceCaptureRetainsAdmissionView(t *testing.T) {
	f := newGatewayFixture(t)
	configureFixtureTrace(t, f, filepath.Join(f.dir, "traces"))
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	const run = "view-fence"
	if _, err := alice.Trace(t.Context(), protocol.TraceRequest{
		Action: "start", Run: run, CaptureContent: true, Event: &protocol.TraceEvent{ID: "start"},
	}); err != nil {
		t.Fatal(err)
	}
	ack := traceFixtureUpdate(t, alice, run, "record", protocol.TraceEvent{ID: "tool-start", Kind: "tool_start", Attempt: "tool"})
	event := protocol.TraceRequest{Action: "record", Run: run, CaptureRevision: ack.ViewRevision,
		Event: &protocol.TraceEvent{ID: "tool-end", Kind: "tool_result", Attempt: "tool", Data: json.RawMessage(`"captured outcome"`)}}
	f.config.Projects["acme"].Roles["frontend"][0].Writable = false
	f.save(t)
	if err := event.Validate(); err != nil {
		t.Fatal(err)
	}
	if response, err := alice.Trace(t.Context(), event); !isTraceCode(err, "stale_view") || response.Receipt != nil {
		t.Fatalf("a queued result crossed a view change: %+v %v", response, err)
	}
	f.config.Projects["acme"].Roles["frontend"][0].Writable = true
	f.save(t)
	if _, err := alice.Trace(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if response, err := alice.Trace(t.Context(), event); err != nil || !response.Duplicate {
		t.Fatalf("restored-view replay was not idempotent: %+v %v", response, err)
	}
}

type traceLostAck struct {
	remote   *client.Client
	outcomes atomic.Int32
	started  chan struct{}
	release  context.Context
}

func (r *traceLostAck) Trace(ctx context.Context, req protocol.TraceRequest) (protocol.TraceResponse, error) {
	first := req.After != nil && req.After.Kind == "tool_result" && r.outcomes.Add(1) == 1
	if first {
		close(r.started)
		select {
		case <-ctx.Done():
			return protocol.TraceResponse{}, ctx.Err()
		case <-r.release.Done():
		}
	}
	response, err := r.remote.Trace(ctx, req)
	if err == nil && first {
		return protocol.TraceResponse{}, io.ErrUnexpectedEOF
	}
	return response, err
}

func TestMCPReplaysTraceAfterLostOutcomeAcknowledgement(t *testing.T) {
	f := newGatewayFixture(t)
	configureFixtureTrace(t, f, filepath.Join(f.dir, "traces"))
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "board"), Namespace: "telemetry-test"}
	f.save(t)
	f.start(t)
	remote := fixtureClient(t, f, "alice", f.alice)
	const run = "lost-outcome"
	opened, err := remote.Trace(t.Context(), protocol.TraceRequest{
		Action: "start", Run: run, CaptureContent: true, Event: &protocol.TraceEvent{ID: "start"},
	})
	if err != nil {
		t.Fatal(err)
	}
	queue, err := telemetry.OpenQueue(filepath.Join(f.dir, "spool"), remote.TraceScope())
	if err != nil {
		t.Fatal(err)
	}
	gate, release := context.WithCancel(t.Context())
	defer release()
	recorder := &traceLostAck{remote: remote, started: make(chan struct{}), release: gate}
	session := fixtureMCPWithOptions(t, remote, mcpserver.Options{
		Groups: mcpserver.Groups{Board: true}, Trace: recorder, TraceRun: run, TraceContent: true, TraceQueue: queue,
		TraceRevision: opened.ViewRevision,
	})
	callCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result, err := session.CallTool(callCtx, &mcp.CallToolParams{
		Name: "swarm_board_post", Arguments: mcpserver.PostInput{
			Body: "A tool whose trace acknowledgement was lost", RequestID: "post-once",
		},
	})
	if err != nil || result.IsError {
		t.Fatalf("tool waited for its blocked trace upload: %v", err)
	}
	select {
	case <-recorder.started:
	case <-callCtx.Done():
		t.Fatal("the persisted outcome did not wake the replay worker")
	}
	pending, err := remote.Trace(t.Context(), protocol.TraceRequest{Action: "show", Run: run})
	if err != nil || len(pending.Records) != 1 {
		t.Fatalf("expected a successful tool response before either observation reached the gateway: %+v %v", pending, err)
	}
	release()
	if report, err := queue.Drain(callCtx, recorder, run); err != nil || report.Pending != 0 {
		t.Fatalf("persistent result did not replay: %+v %v", report, err)
	}
	if recorder.outcomes.Load() < 2 {
		t.Fatal("missing replay of a lost acknowledgement")
	}
	outcome, err := remote.Trace(t.Context(), protocol.TraceRequest{Action: "show", Run: run, Content: true})
	if err != nil || len(outcome.Records) != 3 || outcome.Records[2].Event.Kind != "tool_result" {
		t.Fatalf("trace lost or duplicated the actual outcome: %+v %v", outcome, err)
	}
	board, err := remote.Board(t.Context(), client.BoardRequest{Action: "messages", Limit: 10})
	if err != nil || len(board.Messages) != 1 {
		t.Fatalf("trace replay changed tool effects: %+v %v", board, err)
	}
}
