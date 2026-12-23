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
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"golang.org/x/sys/unix"
)

const (
	Harness = "harness"
	Gateway = "gateway"
)

const indexLimit = 4 << 20
const inlineBodyLimit = 2 << 10
const inlineEpisodeLimit = 32 << 10

type Access struct {
	Project, Owner, Revision string
	Capture                  bool
	ReadProject              bool
	Authorize                func(content bool, sources []string) error
}

type entry struct {
	Record   protocol.TraceRecord
	Digest   string
	Body     string
	Revision string
	Inline   json.RawMessage `json:",omitempty"`
}

type episode struct {
	Header  protocol.TraceHeader
	Entries []entry
	Bytes   int
}

// Apply serializes changes to one episode. A synced atomic index replacement
// commits an event after its optional content blob has been made durable.
func Apply(ctx context.Context, root *os.Root, access Access, req protocol.TraceRequest, origin string) (protocol.TraceResponse, error) {
	if req.Validate() != nil || req.Action == "view" || !protocol.ValidTraceID(access.Project) || !protocol.ValidTraceID(access.Owner) ||
		access.Authorize == nil || (origin != Harness && origin != Gateway) ||
		(origin == Harness && ((req.Event != nil && req.Event.Execution != nil) || (req.After != nil && req.After.Execution != nil))) {
		return rejected("invalid_request"), nil
	}
	if err := access.Authorize(false, nil); err != nil {
		return protocol.TraceResponse{}, err
	}
	if req.CaptureRevision != "" && req.CaptureRevision != access.Revision {
		return rejected("stale_view"), nil
	}
	if req.Action == "task" {
		return readTask(ctx, root, access, req.Task)
	}
	name := filepath.Join(access.Project, access.Owner, req.Run)
	if req.Action == "start" {
		if err := root.MkdirAll(name, 0700); err != nil {
			return protocol.TraceResponse{}, err
		}
		for _, parent := range []string{filepath.Dir(name), access.Project, "."} {
			if err := syncDirectory(root, parent); err != nil {
				return protocol.TraceResponse{}, err
			}
		}
	}
	dir, err := root.OpenRoot(name)
	if errors.Is(err, os.ErrNotExist) {
		return rejected("not_found"), nil
	}
	if err != nil {
		return protocol.TraceResponse{}, err
	}
	defer func() { _ = dir.Close() }()
	lock, err := lockEpisode(ctx, dir)
	if err != nil {
		return protocol.TraceResponse{}, err
	}
	defer func() { _ = lock.Close() }()
	var run episode
	data, err := readLimited(dir, "episode.json", indexLimit)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if req.Action != "start" {
			return rejected("not_found"), nil
		}
	case err != nil:
		return protocol.TraceResponse{}, err
	default:
		if err := json.Unmarshal(data, &run); err != nil {
			return protocol.TraceResponse{}, fmt.Errorf("invalid trace index: %w", err)
		}
		if run.Header.Project != access.Project || run.Header.Owner != access.Owner || run.Header.Run != req.Run {
			return rejected("not_found"), nil
		}
	}
	if req.Action == "show" || req.Action == "export" {
		return readTrace(ctx, dir, access, req, run)
	}
	return updateTrace(ctx, root, dir, access, req, origin, run)
}

type traceWrite struct {
	admit func() error
	blob  string
	body  json.RawMessage
}

func updateTrace(ctx context.Context, root, dir *os.Root, access Access, req protocol.TraceRequest, origin string, run episode) (protocol.TraceResponse, error) {
	var writes []traceWrite
	stage := func(updated episode, write traceWrite) {
		run = updated
		writes = append(writes, write)
	}
	after := req.After
	req.After = nil
	result, err := stageTrace(ctx, root, dir, access, req, origin, run, after != nil, stage)
	if err != nil || result.Error != "" {
		return result, err
	}
	if after != nil {
		req.Event = after
		result, err = stageTrace(ctx, root, dir, access, req, origin, run, true, stage)
		if err != nil || result.Error != "" {
			return result, err
		}
	}
	if len(writes) == 0 {
		return result, nil
	}
	index, err := json.Marshal(run)
	if err != nil {
		return protocol.TraceResponse{}, err
	}
	if len(index) > indexLimit {
		return rejected("trace_limit"), nil
	}
	admit := func() error {
		for _, write := range writes {
			if err := write.admit(); err != nil {
				return err
			}
		}
		return nil
	}
	if err := admit(); err != nil {
		return protocol.TraceResponse{}, err
	}
	for _, write := range writes {
		if len(write.body) == 0 {
			continue
		}
		if _, err := dir.Stat(write.blob); errors.Is(err, os.ErrNotExist) {
			if err := replaceFile(dir, write.blob, write.body, nil); err != nil {
				return protocol.TraceResponse{}, err
			}
		} else if err != nil {
			return protocol.TraceResponse{}, err
		}
	}
	if err := replaceFile(dir, "episode.json", index, admit); err != nil {
		return protocol.TraceResponse{}, err
	}
	return result, nil
}

func stageTrace(ctx context.Context, root, dir *os.Root, access Access, req protocol.TraceRequest, origin string, run episode, paired bool, stage func(episode, traceWrite)) (protocol.TraceResponse, error) {
	event := *req.Event
	if req.Action != "record" {
		event.Kind = req.Action
	}
	serialized, err := json.Marshal(req)
	if err != nil {
		return protocol.TraceResponse{}, err
	}
	digest := hash(serialized)
	inlineUsed := 0
	for _, existing := range run.Entries {
		inlineUsed += len(existing.Inline)
		if existing.Record.Origin == origin && existing.Record.Event.ID == event.ID {
			if existing.Digest != digest {
				return rejected("event_conflict"), nil
			}
			if err := access.Authorize(false, nil); err != nil {
				return protocol.TraceResponse{}, err
			}
			return receipt(run.Header, existing.Record, true), syncEpisode(dir)
		}
	}
	record := protocol.TraceRecord{
		Event: event, Sequence: len(run.Entries) + 1, Origin: origin, At: time.Now().UTC(),
	}
	if !run.hasRoom(req, record) {
		return rejected("trace_limit"), nil
	}
	if code := run.transition(access, req, record); code != "" {
		return rejected(code), nil
	}
	var body, inline json.RawMessage
	var blob string
	if len(event.Data) != 0 {
		// Use the compact bytes also produced by the wire encoder.
		body, err = json.Marshal(event.Data)
		if err != nil {
			return protocol.TraceResponse{}, err
		}
		if err := access.Authorize(true, event.Sources); err != nil {
			return protocol.TraceResponse{}, err
		}
		if len(body) > protocol.MaxTracePayload || run.Bytes+len(body) > protocol.MaxTraceBytes {
			if origin != Harness || (!paired && event.Kind != "tool_result") || req.CaptureRevision == "" {
				return rejected("trace_limit"), nil
			}
			// Preserve the queued request's digest so a lost receipt can be
			// replayed even when only its outcome metadata fits.
			record.Event.ContentGap = true
			body = nil
		}
	}
	if len(body) != 0 {
		blob = hash(body)
		if len(body) <= inlineBodyLimit && inlineUsed+len(body) <= inlineEpisodeLimit {
			// Small payloads share the journal's atomic commit. The per-episode
			// budget bounds how much additional data later appends rewrite.
			inline = body
		}
		run.Bytes += len(body)
	}
	record.Event.Data = nil
	run.Entries = append(run.Entries, entry{Record: record, Digest: digest, Body: blob, Revision: access.Revision, Inline: inline})
	if req.Action == "start" && run.Header.Task != "" {
		if err := indexTask(root, run.Header); err != nil {
			return protocol.TraceResponse{}, err
		}
	}
	admit := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return access.Authorize(req.CaptureContent || len(event.Data) != 0 || len(event.Sources) != 0, event.Sources)
	}
	if len(inline) != 0 {
		body = nil
	}
	stage(run, traceWrite{admit: admit, blob: blob, body: body})
	return receipt(run.Header, record, false), nil
}

func (run *episode) transition(access Access, req protocol.TraceRequest, record protocol.TraceRecord) string {
	event := record.Event
	capture := run.Header.CaptureContent
	if req.Action == "start" {
		capture = req.CaptureContent
	}
	hasContent := len(event.Data) != 0 || len(event.Sources) != 0
	if (capture && !access.Capture && (req.Action == "start" || hasContent)) || (!capture && hasContent) {
		return "content_disabled"
	}
	// Metadata and outcomes may still be recorded for an opted-in episode
	// after capture has been turned off.
	return run.advance(access, req, record)
}

func (run *episode) advance(access Access, req protocol.TraceRequest, record protocol.TraceRecord) string {
	switch req.Action {
	case "start":
		if run.Header.State != "" {
			return "run_exists"
		}
		run.Header = protocol.TraceHeader{
			SchemaVersion: 1, Run: req.Run, Project: access.Project, Owner: access.Owner, State: "active",
			CaptureContent: req.CaptureContent, Training: req.Training, Harness: req.Harness,
			BehaviorPolicy: req.BehaviorPolicy, Task: req.Task, StartedAt: record.At,
		}
		return ""
	case "resume":
		if run.Header.State != "interrupted" {
			return "invalid_state"
		}
		run.Header.State = "active"
	case "interrupt":
		if run.Header.State != "active" {
			return "invalid_state"
		}
		run.Header.State = "interrupted"
	case "seal":
		if run.Header.State != "active" || len(run.pending()) != 0 {
			return "incomplete"
		}
		run.Header.State = "complete"
	case "record":
		return run.checkRecord(record)
	}
	return ""
}

type attempt struct{ origin, kind, id string }

func attemptRole(record protocol.TraceRecord) (attempt, bool) {
	key := attempt{origin: record.Origin, id: record.Event.Attempt}
	switch record.Event.Kind {
	case "tool_start":
		key.kind = "tool"
		return key, true
	case "tool_result":
		key.kind = "tool"
	case "model_request":
		key.kind = "model"
		return key, true
	case "model_response":
		key.kind = "model"
	}
	return key, false
}

func (run episode) pending() map[attempt]bool {
	pending := make(map[attempt]bool)
	for _, entry := range run.Entries {
		key, start := attemptRole(entry.Record)
		if start {
			pending[key] = true
		} else if key.kind != "" {
			delete(pending, key)
		}
	}
	return pending
}

func (run episode) checkRecord(record protocol.TraceRecord) string {
	key, opening := attemptRole(record)
	if run.Header.State != "active" && (run.Header.State != "interrupted" || key.kind == "" || opening) {
		return "invalid_state"
	}
	if opening {
		for _, entry := range run.Entries {
			existing, _ := attemptRole(entry.Record)
			if existing == key {
				return "attempt_conflict"
			}
		}
	} else if key.kind != "" && !run.pending()[key] {
		return "no_pending_attempt"
	}
	return ""
}

// Reserve slots for pending outcomes and a completion marker.
func (run episode) hasRoom(req protocol.TraceRequest, record protocol.TraceRecord) bool {
	slots := len(run.Entries) + 1
	if req.Action == "seal" {
		return slots <= protocol.MaxTraceEvents
	}
	pending := run.pending()
	key, opening := attemptRole(record)
	if opening {
		pending[key] = true
	} else if key.kind != "" {
		delete(pending, key)
	}
	return slots+len(pending)+1 <= protocol.MaxTraceEvents
}

func readTrace(ctx context.Context, dir *os.Root, access Access, req protocol.TraceRequest, run episode) (protocol.TraceResponse, error) {
	content := req.Content || req.Action == "export"
	if content && (!access.Capture || !run.Header.CaptureContent || access.Revision == "") {
		return rejected("denied"), nil
	}
	if req.Action == "export" && !run.trainingReady() {
		return rejected("not_training_ready"), nil
	}
	var sources []string
	if content {
		for _, item := range run.Entries {
			if item.Body == "" && len(item.Record.Event.Sources) == 0 {
				continue
			}
			if item.Revision != access.Revision {
				return rejected("denied"), nil
			}
			sources = append(sources, item.Record.Event.Sources...)
		}
	}
	if err := access.Authorize(content, sources); err != nil {
		return protocol.TraceResponse{}, err
	}
	records := make([]protocol.TraceRecord, 0, len(run.Entries))
	for _, item := range run.Entries {
		record := item.Record
		record.Event.Data = nil
		if !content {
			record.Event.Sources = nil
		}
		if content && item.Body != "" {
			if err := ctx.Err(); err != nil {
				return protocol.TraceResponse{}, err
			}
			body := item.Inline
			if len(body) == 0 {
				var err error
				body, err = readLimited(dir, item.Body, protocol.MaxTracePayload)
				if err != nil {
					return protocol.TraceResponse{}, err
				}
			}
			if len(body) > protocol.MaxTracePayload || hash(body) != item.Body || !json.Valid(body) {
				return protocol.TraceResponse{}, errors.New("trace content digest mismatch")
			}
			record.Event.Data, record.Event.Sources = body, item.Record.Event.Sources
		}
		records = append(records, record)
	}
	if err := access.Authorize(content, sources); err != nil {
		return protocol.TraceResponse{}, err
	}
	return protocol.TraceResponse{Header: &run.Header, Records: records}, nil
}

func (run episode) trainingReady() bool {
	if !run.Header.Training || run.Header.State != "complete" {
		return false
	}
	var goal, model, reward bool
	for _, item := range run.Entries {
		e := item.Record.Event
		if e.ContentGap {
			return false
		}
		switch e.Kind {
		case "start", "goal":
			goal = goal || item.Body != ""
		case "model_request", "model_response":
			if item.Body == "" {
				return false
			}
			model = model || e.Kind == "model_response"
		case "reward":
			reward = reward || item.Body != ""
		case "tool_start", "tool_result":
			if item.Record.Origin == Harness && item.Body == "" {
				return false
			}
			if e.Execution != nil && e.Status == protocol.RunUnknown &&
				(e.Execution.ExitCode < 0 || e.Execution.ErrorCode != "execution_failed") {
				return false
			}
		}
	}
	return goal && model && reward
}

func rejected(code string) protocol.TraceResponse { return protocol.TraceResponse{Error: code} }

func receipt(header protocol.TraceHeader, record protocol.TraceRecord, duplicate bool) protocol.TraceResponse {
	record.Event.Data, record.Event.Sources = nil, nil
	return protocol.TraceResponse{Header: &header, Receipt: &record, Duplicate: duplicate}
}

func hash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func lockEpisode(ctx context.Context, dir *os.Root) (*os.File, error) {
	lock, err := dir.OpenFile("lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	// CONTRACT: The owned *os.File stays live while its descriptor is passed to Flock.
	for {
		err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			return nil, errors.Join(err, lock.Close())
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), lock.Close())
		case <-ticker.C:
		}
	}
}

func readLimited(dir *os.Root, name string, limit int) ([]byte, error) {
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if len(data) > limit {
		return nil, errors.New("trace storage record exceeds limit")
	}
	return data, err
}

func replaceFile(dir *os.Root, name string, data []byte, admit func() error) error {
	stage := "pending-" + rand.Text()
	f, err := dir.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Remove(stage) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if admit != nil {
		if err := admit(); err != nil {
			return err
		}
	}
	if err := dir.Rename(stage, name); err != nil {
		return err
	}
	return syncEpisode(dir)
}

func syncEpisode(dir *os.Root) error {
	return syncDirectory(dir, ".")
}

func syncDirectory(dir *os.Root, name string) error {
	f, err := dir.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
