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

package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

type recorderFunc func(context.Context, protocol.TraceRequest) (protocol.TraceResponse, error)

func (f recorderFunc) Trace(ctx context.Context, req protocol.TraceRequest) (protocol.TraceResponse, error) {
	return f(ctx, req)
}

func trainingFixture(t *testing.T) protocol.TraceResponse {
	t.Helper()
	h := &protocol.TraceHeader{
		State: "complete", Training: true, CaptureContent: true, Harness: "demo",
		BehaviorPolicy: "checkpoint-sha256-7123", Project: "lab", Owner: "alice", Run: "demo", Task: "task",
	}
	input := ModelInput{Schema: ModelSchema, PolicyRevision: h.BehaviorPolicy,
		Body: json.RawMessage(`{"model":"demo","messages":[{"role":"user","content":"Summarize a trace"}]}`)}
	output := ModelOutput{Schema: ModelSchema, PolicyRevision: h.BehaviorPolicy, Model: "demo", FinishReason: "stop",
		Message: ChatMessage{Role: "assistant", Content: json.RawMessage(`"A trace records outcomes."`)}}
	before, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	events := []protocol.TraceEvent{
		{Kind: "start", Data: json.RawMessage(`{"goal":"summarize a trace"}`)},
		{Kind: "model_request", Attempt: "turn", Data: before},
		{Kind: "model_response", Attempt: "turn", Status: "ok", Data: after},
		{Kind: "reward", Data: json.RawMessage(`{"score":0.5,"verifier":"test-v1"}`)},
		{Kind: "seal"},
	}
	var records []protocol.TraceRecord
	for i, event := range events {
		records = append(records, protocol.TraceRecord{Sequence: i + 1, Origin: "harness", Event: event})
	}
	return protocol.TraceResponse{Header: h, Records: records}
}

func FuzzTraceDatasetEligibility(f *testing.F) {
	f.Add(uint8(0))
	f.Add(uint8(1))
	f.Add(uint8(2))
	f.Add(uint8(4))
	f.Add(uint8(8))
	f.Add(uint8(16))
	f.Add(uint8(32))
	f.Add(uint8(64))
	f.Add(uint8(128))
	f.Fuzz(func(t *testing.T, flags uint8) {
		episode := trainingFixture(t)
		if flags&1 != 0 {
			episode.Header.BehaviorPolicy = "synthetic:demo"
		}
		if flags&2 != 0 {
			episode.Records[0].Event.Data = json.RawMessage(`{"fixture":true}`)
		}
		if flags&4 != 0 {
			episode.Records[2].Event.Status = "error"
		}
		if flags&8 != 0 {
			episode.Records[2].Event.Attempt += "-other"
		}
		if flags&16 != 0 {
			episode.Records[3].Event.Data = json.RawMessage(`{"verifier":"test"}`)
		}
		if flags&32 != 0 {
			episode.Records[1].Event.Data = json.RawMessage(`{"schema":"observed-chat-v1","policy_revision":"different"}`)
		}
		if flags&64 != 0 {
			episode.Records[2].Event.ContentGap = true
		}
		if flags&128 != 0 {
			episode.Records[2].Event.Data = json.RawMessage(`{"schema":"observed-chat-v1","policy_revision":"checkpoint-sha256-7123","model":"demo","message":{"role":"assistant","content":"answer","thinking":"private"},"finish_reason":"stop"}`)
		}
		rows, err := Dataset(episode)
		if flags != 0 {
			if err == nil || len(rows) != 0 {
				t.Fatal("ineligible trace produced training rows")
			}
			return
		}
		if err != nil || len(rows) != 1 || rows[0].Provenance.Attempt != "turn" ||
			rows[0].Completion[0].Role != "assistant" || rows[0].Prompt[0].Role != "user" {
			t.Fatalf("valid model observation was not preserved: %v", err)
		}
	})
}

func TestObserveModelTurnPreservesVisibleRequest(t *testing.T) {
	recorded := make(chan protocol.TraceRequest, 1)
	release := make(chan struct{})
	defer close(release)
	capture := strings.Repeat("a", 64)
	recorder := recorderFunc(func(ctx context.Context, req protocol.TraceRequest) (protocol.TraceResponse, error) {
		if req.Action == "view" {
			return protocol.TraceResponse{ViewRevision: capture}, nil
		}
		recorded <- req
		select {
		case <-release:
		case <-ctx.Done():
		}
		return protocol.TraceResponse{}, errors.New("recorder unavailable")
	})
	body := json.RawMessage(`{"model":"demo", "messages":[{"role":"user","content":"hello"}],"temperature":0.2}`)
	observer := NewObserver(t.Context(), recorder, nil, "demo", true, capture, nil)
	output, err := ObserveModelTurn(t.Context(), observer, "turn", ModelInput{Body: body, PolicyRevision: "weights"},
		nil, func(_ context.Context, data json.RawMessage) (ModelOutput, error) {
			if !bytes.Equal(body, data) {
				t.Fatal("model ran with a different request")
			}
			return ModelOutput{Model: "demo", FinishReason: "stop",
				Message: ChatMessage{Role: "assistant", Content: json.RawMessage(`"world"`)}}, nil
		})
	if err != nil || output.Message.Role != "assistant" {
		t.Fatalf("model outcome changed by a blocked recorder: %v", err)
	}
	var observation protocol.TraceRequest
	select {
	case observation = <-recorded:
	case <-time.After(time.Second):
		t.Fatal("model observation did not reach the recorder")
	}
	if observation.After == nil || observation.After.Kind != "model_response" || observation.CaptureRevision != capture {
		t.Fatal("model observation or view binding lost")
	}
	var before ModelInput
	if err := json.Unmarshal(observation.Event.Data, &before); err != nil ||
		!bytes.Contains(before.Body, []byte(`"temperature":0.2`)) {
		t.Fatal("record did not include actual generation settings")
	}
}

func FuzzTraceQueueReplay(f *testing.F) {
	f.Add(uint8(0), false)
	f.Add(uint8(1), true)
	f.Add(uint8(3), false)
	f.Fuzz(func(t *testing.T, outages uint8, changeView bool) {
		parent, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Join(parent, "spool")
		path := strings.Repeat("a", 64)
		q, err := OpenQueue(base, path)
		if err != nil {
			t.Fatal(err)
		}
		req := protocol.TraceRequest{Action: "record", Run: "run", CaptureRevision: path, Event: &protocol.TraceEvent{
			ID: "result", Kind: "tool_result", Attempt: "cmd", Data: json.RawMessage(`{"exit_code":0}`),
		}}
		if outages%2 == 0 {
			req.After = req.Event
			req.Event = &protocol.TraceEvent{ID: "start", Kind: "tool_start", Attempt: "cmd", Data: json.RawMessage(`{"command":"true"}`)}
		}
		expected, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		offline := recorderFunc(func(_ context.Context, _ protocol.TraceRequest) (protocol.TraceResponse, error) {
			return protocol.TraceResponse{}, errors.New("connection lost after dispatch")
		})
		if outages%2 == 0 {
			if err := q.Enqueue(req); err != nil {
				t.Fatal(err)
			}
		} else {
			var pending *PendingError
			if err := q.Send(t.Context(), offline, req); !errors.As(err, &pending) {
				t.Fatalf("lost acknowledgement was not queued: %v", err)
			}
		}
		q, err = OpenQueue(base, path)
		if err != nil {
			t.Fatal(err)
		}
		other, err := OpenQueue(base, strings.Repeat("b", 64))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := other.Flush(t.Context(), offline, ""); err != nil || got.Pending != 0 {
			t.Fatal("a different gateway scope found queued content")
		}
		for range outages % 4 {
			if got, err := q.Flush(t.Context(), offline, "run"); err == nil || got.Pending != 1 {
				t.Fatal("connection failure discarded the queued outcome")
			}
		}
		if changeView {
			changed := recorderFunc(func(_ context.Context, req protocol.TraceRequest) (protocol.TraceResponse, error) {
				if req.CaptureRevision != path {
					t.Fatal("outcome was relabeled with a different capture view")
				}
				return protocol.TraceResponse{Error: "stale_view"}, errors.New("stale view")
			})
			if got, err := q.Flush(t.Context(), changed, "run"); err == nil || got.Pending != 1 {
				t.Fatal("stale payload was silently acknowledged")
			}
		}
		var received int
		online := recorderFunc(func(_ context.Context, actual protocol.TraceRequest) (protocol.TraceResponse, error) {
			data, err := json.Marshal(actual)
			if err != nil || !bytes.Equal(data, expected) {
				t.Fatal("replayed a different event")
			}
			received++
			ack := actual.Event
			if actual.After != nil {
				ack = actual.After
			}
			return protocol.TraceResponse{Receipt: &protocol.TraceRecord{Event: *ack}, Duplicate: true}, nil
		})
		if got, err := q.Flush(t.Context(), online, "run"); err != nil || got.Delivered != 1 || got.Pending != 0 {
			t.Fatalf("queued outcome was not acknowledged: %+v %v", got, err)
		}
		if got, err := q.Flush(t.Context(), online, ""); err != nil || got.Pending != 0 || received != 1 {
			t.Fatal("acknowledged result remained queued")
		}
	})
}

func TestWorkerDropsWhenDeliveryStalls(t *testing.T) {
	worker := NewWorker(t.Context(), nil)
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	if !worker.Offer(func(ctx context.Context) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}) {
		t.Fatal("worker rejected its first observation")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first delivery did not start")
	}
	report := make(chan int, 1)
	go func() {
		count := 0
		for range bufferedObservations + 1 {
			if worker.Offer(func(context.Context) {}) {
				count++
			}
		}
		report <- count
	}()
	select {
	case count := <-report:
		if count != bufferedObservations {
			t.Fatalf("stalled worker accepted %d observations, want %d", count, bufferedObservations)
		}
	case <-time.After(time.Second):
		t.Fatal("offering an observation waited for the stalled writer")
	}
}
