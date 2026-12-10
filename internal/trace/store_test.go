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

package trace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

type diskJournal struct {
	t      *testing.T
	root   *os.Root
	grants traceGrant
	serial int
}

func newDiskJournal(t *testing.T) *diskJournal {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	j := &diskJournal{t: t, root: root, grants: allAccess}
	_, err = j.call(protocol.TraceRequest{
		Action: "start", CaptureContent: true, Training: true, Harness: "fixture", BehaviorPolicy: "local-checkpoint",
		Event: &protocol.TraceEvent{ID: "start", Data: json.RawMessage(`{"goal":"verify trace lifecycle"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []protocol.TraceEvent{
		{ID: "fixture-request", Kind: "model_request", Attempt: "fixture", Data: json.RawMessage(`{"messages":[]}`)},
		{ID: "fixture-response", Kind: "model_response", Attempt: "fixture", Data: json.RawMessage(`{"tokens":[1]}`)},
		{ID: "fixture-reward", Kind: "reward", Data: json.RawMessage(`{"score":1}`)},
	} {
		if _, err := j.call(protocol.TraceRequest{Action: "record", Event: &e}); err != nil {
			t.Fatal(err)
		}
	}
	return j
}

func (j *diskJournal) access() Access {
	return Access{
		Project: "lab", Owner: "agent", Capture: true, Revision: strings.Repeat("a", 64),
		Authorize: func(_ bool, paths []string) error {
			need := traceAccess
			for _, source := range paths {
				switch source {
				case "/source-a":
					need |= sourceA
				case "/source-b":
					need |= sourceB
				default:
					return os.ErrPermission
				}
			}
			if j.grants&need != need {
				return os.ErrPermission
			}
			return nil
		},
	}
}

func (j *diskJournal) call(req protocol.TraceRequest) (protocol.TraceResponse, error) {
	req.Run = "episode"
	result, err := Apply(j.t.Context(), j.root, j.access(), req, Harness)
	if err == nil && result.Error != "" {
		err = errors.New(result.Error)
	}
	return result, err
}

func (j *diskJournal) append(event traceEvent) error {
	kind, source := "tool_start", "/source-a"
	if event.id.kind == toolResult {
		kind = "tool_result"
	}
	if event.source == sourceB {
		source = "/source-b"
	}
	attempt := strconv.Itoa(int(event.id.attempt))
	_, err := j.call(protocol.TraceRequest{Action: "record", Event: &protocol.TraceEvent{
		ID: kind + "-" + attempt, Kind: kind, Attempt: attempt, Sources: []string{source},
		Data: json.RawMessage(strconv.Itoa(int(event.value))),
	}})
	return err
}

func (j *diskJournal) history() []traceEvent {
	j.t.Helper()
	before := j.grants
	j.grants = allAccess
	result, err := j.call(protocol.TraceRequest{Action: "show", Content: true})
	j.grants = before
	if err != nil {
		j.t.Fatal(err)
	}
	return contractEvents(j.t, result.Records)
}

func contractEvents(t *testing.T, records []protocol.TraceRecord) []traceEvent {
	t.Helper()
	var events []traceEvent
	for _, record := range records {
		e := record.Event
		if e.Kind != "tool_start" && e.Kind != "tool_result" {
			continue
		}
		kind, source := toolStart, sourceA
		if e.Kind == "tool_result" {
			kind = toolResult
		}
		if len(e.Sources) != 1 {
			t.Fatalf("source lost for event %s", e.ID)
		}
		if e.Sources[0] == "/source-b" {
			source = sourceB
		}
		ordinal, err := strconv.ParseUint(e.Attempt, 10, 8)
		if err != nil {
			t.Fatal(err)
		}
		var value byte
		if err := json.Unmarshal(e.Data, &value); err != nil {
			t.Fatal(err)
		}
		events = append(events, traceEvent{id: eventID{attempt: uint8(ordinal), kind: kind}, source: source, value: value})
	}
	return events
}

func (j *diskJournal) interrupt() { j.control("interrupt") }
func (j *diskJournal) resume()    { j.control("resume") }

func (j *diskJournal) control(action string) {
	j.t.Helper()
	j.serial++
	_, err := j.call(protocol.TraceRequest{Action: action, Event: &protocol.TraceEvent{ID: fmt.Sprintf("%s-%d", action, j.serial)}})
	if err != nil && err.Error() != "invalid_state" {
		j.t.Fatal(err)
	}
}

func (j *diskJournal) seal() error {
	_, err := j.call(protocol.TraceRequest{Action: "seal", Event: &protocol.TraceEvent{ID: "seal"}})
	return err
}

func (j *diskJournal) complete() bool {
	j.t.Helper()
	before := j.grants
	j.grants = allAccess
	result, err := j.call(protocol.TraceRequest{Action: "show"})
	j.grants = before
	if err != nil {
		j.t.Fatal(err)
	}
	return result.Header.State == "complete"
}

func (j *diskJournal) setGrants(grants traceGrant) { j.grants = grants }

func (j *diskJournal) prepareExport() (func() ([]traceEvent, error), error) {
	req := protocol.TraceRequest{Action: "export"}
	if _, err := j.call(req); err != nil {
		return nil, err
	}
	return func() ([]traceEvent, error) {
		result, err := j.call(req)
		if err != nil {
			return nil, err
		}
		return contractEvents(j.t, result.Records), nil
	}, nil
}

func TestTraceExportRevokedDuringRead(t *testing.T) {
	j := newDiskJournal(t)
	if err := j.seal(); err != nil {
		t.Fatal(err)
	}
	access := j.access()
	checks := 0
	access.Authorize = func(content bool, _ []string) error {
		if content {
			checks++
			if checks == 2 {
				return os.ErrPermission
			}
		}
		return nil
	}
	result, err := Apply(t.Context(), j.root, access, protocol.TraceRequest{Action: "export", Run: "episode"}, Harness)
	if !errors.Is(err, os.ErrPermission) || result.Header != nil || len(result.Records) != 0 || checks != 2 {
		t.Fatalf("revocation leaked an export: %+v %v", result, err)
	}
}

func TestConcurrentTraceAppends(t *testing.T) {
	j := newDiskJournal(t)
	const writers = 12
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	shared := protocol.TraceRequest{Action: "record", Event: &protocol.TraceEvent{ID: "shared", Kind: "note", Name: "one receipt"}}
	for n := range writers {
		wg.Go(func() {
			if n%2 == 0 {
				_, err := j.call(shared)
				errs <- err
				return
			}
			_, err := j.call(protocol.TraceRequest{Action: "record", Event: &protocol.TraceEvent{
				ID: fmt.Sprintf("note-%d", n), Kind: "note",
			}})
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	result, err := j.call(protocol.TraceRequest{Action: "show"})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i, event := range result.Records {
		if event.Sequence != i+1 {
			t.Fatalf("sequence gap at event %d", i)
		}
		if event.Event.ID == "shared" || strings.HasPrefix(event.Event.ID, "note-") {
			count++
		}
	}
	if count != 1+writers/2 {
		t.Fatalf("incorrect count after concurrent appends: %d", count)
	}
}

func TestTracePayloadLimitUsesStoredBytes(t *testing.T) {
	j := newDiskJournal(t)
	oversized := json.RawMessage(`"` + strings.Repeat("<", protocol.MaxTracePayload/2) + `"`)
	req := protocol.TraceRequest{Action: "record", Event: &protocol.TraceEvent{
		ID: "oversized", Kind: "note", Data: oversized,
	}}
	if result, err := j.call(req); err == nil || result.Error != "trace_limit" || result.Receipt != nil {
		t.Fatalf("an oversized encoded payload was accepted: %+v %v", result, err)
	}
	req.Event.Data, req.Event.ContentGap = nil, true
	if _, err := j.call(req); err != nil {
		t.Fatalf("an oversized event could not be recorded as a gap: %v", err)
	}
	payload := json.RawMessage(`"` + strings.Repeat("x", protocol.MaxTracePayload-2) + `"`)
	for i := range protocol.MaxTraceBytes / len(payload) {
		if _, err := j.call(protocol.TraceRequest{Action: "record", Event: &protocol.TraceEvent{
			ID: fmt.Sprintf("fill-%d", i), Kind: "note", Data: payload,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := j.call(protocol.TraceRequest{Action: "record", Event: &protocol.TraceEvent{
		ID: "tool-start", Kind: "tool_start", Attempt: "tool",
	}}); err != nil {
		t.Fatal(err)
	}
	outcome := protocol.TraceRequest{Action: "record", CaptureRevision: j.access().Revision, Event: &protocol.TraceEvent{
		ID: "tool-outcome", Kind: "tool_result", Attempt: "tool", Data: payload,
	}}
	result, err := j.call(outcome)
	if err != nil || result.Receipt == nil || !result.Receipt.Event.ContentGap || len(result.Receipt.Event.Data) != 0 {
		t.Fatalf("queued outcome did not leave a content gap: %+v %v", result, err)
	}
	if replay, err := j.call(outcome); err != nil || !replay.Duplicate || replay.Receipt == nil || !replay.Receipt.Event.ContentGap {
		t.Fatalf("queued outcome did not replay as the same content gap: %+v %v", replay, err)
	}
	if err := j.seal(); err != nil {
		t.Fatal(err)
	}
	if result, err := j.call(protocol.TraceRequest{Action: "export"}); err == nil || result.Error != "not_training_ready" || len(result.Records) != 0 {
		t.Fatalf("export included an episode with missing content: %+v %v", result, err)
	}
}

func TestTraceIndexIsBoundToOwner(t *testing.T) {
	j := newDiskJournal(t)
	// Reproduce a lookup that resolves to another owner's episode without
	// depending on how the underlying filesystem handles case aliases.
	if err := j.root.Rename("lab/agent", "lab/other"); err != nil {
		t.Fatal(err)
	}
	access := j.access()
	access.Owner = "other"
	for _, req := range []protocol.TraceRequest{
		{Action: "show", Run: "episode"},
		{Action: "record", Run: "episode", Event: &protocol.TraceEvent{Kind: "note", ID: "foreign"}},
	} {
		result, err := Apply(t.Context(), j.root, access, req, Harness)
		if err != nil || result.Error != "not_found" || result.Header != nil {
			t.Fatalf("misbound episode exposed by %s: %+v %v", req.Action, result, err)
		}
	}
}

func TestTraceInlinePayloadBudget(t *testing.T) {
	j := newDiskJournal(t)
	for i := range 20 {
		if _, err := j.call(protocol.TraceRequest{Action: "record", Event: &protocol.TraceEvent{
			ID: fmt.Sprintf("note-%d", i), Kind: "note",
			Data: json.RawMessage(fmt.Sprintf("%q", fmt.Sprintf("%02d", i)+strings.Repeat("z", inlineBodyLimit-20))),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := j.root.OpenRoot("lab/agent/episode")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	data, err := dir.ReadFile("episode.json")
	if err != nil {
		t.Fatal(err)
	}
	var index episode
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	inline, separate := 0, 0
	for _, item := range index.Entries {
		if len(item.Inline) != 0 {
			inline += len(item.Inline)
			if _, err := dir.Stat(item.Body); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("inline payload also needed a file commit: %v", err)
			}
		} else if item.Body != "" {
			separate++
			if _, err := dir.Stat(item.Body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if inline == 0 || inline > inlineEpisodeLimit || separate == 0 {
		t.Fatalf("inline=%d bytes, separate=%d files", inline, separate)
	}
	for _, content := range []bool{false, true} {
		show, err := j.call(protocol.TraceRequest{Action: "show", Content: content})
		if err != nil || len(show.Records) != len(index.Entries) {
			t.Fatalf("read trace in content mode %t: %v", content, err)
		}
		for i, record := range show.Records {
			if content {
				if hash(record.Event.Data) != index.Entries[i].Body {
					t.Fatal("inline or separate payload changed")
				}
			} else if len(record.Event.Data) != 0 {
				t.Fatal("metadata view exposed payload")
			}
		}
	}
}

var _ journalContract = (*diskJournal)(nil)

func FuzzTraceObservationCommit(f *testing.F) {
	for variant := range uint8(4) {
		f.Add(variant, uint8(2))
	}
	f.Fuzz(func(t *testing.T, variant, retries uint8) {
		j := newDiskJournal(t)
		body := json.RawMessage(`"` + strings.Repeat("a", inlineBodyLimit) + `"`)
		req := protocol.TraceRequest{
			Action: "record", CaptureRevision: j.access().Revision,
			Event: &protocol.TraceEvent{ID: "observation-start", Kind: "tool_start", Attempt: "one", Sources: []string{"/source-a"}, Data: body},
			After: &protocol.TraceEvent{ID: "observation-end", Kind: "tool_result", Attempt: "one", Sources: []string{"/source-b"}, Data: json.RawMessage("{}")},
		}
		switch variant % 4 {
		case 1:
			j.grants &^= sourceB
		case 2:
			req.CaptureRevision = strings.Repeat("b", 64)
		case 3:
			req.After.Attempt = "different"
		}
		accepted := variant%4 == 0
		for i := range 1 + retries%4 {
			response, err := j.call(req)
			if accepted {
				if err != nil || response.Receipt == nil || response.Receipt.Event.ID != req.After.ID || response.Duplicate != (i != 0) {
					t.Fatalf("wrong paired observation receipt: %+v %v", response, err)
				}
			} else if err == nil || response.Receipt != nil {
				t.Fatalf("invalid pair was accepted: %+v", response)
			}
		}
		archive, err := j.call(protocol.TraceRequest{Action: "show"})
		if err != nil {
			t.Fatal(err)
		}
		var matching []string
		for _, record := range archive.Records {
			if record.Event.Attempt == "one" {
				matching = append(matching, record.Event.ID)
			}
		}
		if (accepted && strings.Join(matching, ",") != "observation-start,observation-end") || (!accepted && len(matching) != 0) {
			t.Fatalf("pair committed partly or more than once: %v", matching)
		}
		if !accepted {
			if _, err := j.root.Stat("lab/agent/episode/" + hash(body)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("rejected pair left a payload blob: %v", err)
			}
		}
	})
}
