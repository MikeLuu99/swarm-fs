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

package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxTracePayload      = 96 << 10
	MaxTraceEvents       = 512
	MaxTraceBytes        = 4 << 20
	MaxTraceRequestBytes = 2 * MaxBoardRequestBytes
)

var traceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$`)

// TraceLink correlates one native execution with a harness episode.
type TraceLink struct {
	Run        string `json:"run"`
	Attempt    string `json:"attempt"`
	Idempotent bool   `json:"idempotent,omitempty"`
}

func ValidTraceID(id string) bool { return traceID.MatchString(id) }

type TraceEvent struct {
	ID         string          `json:"id"`
	Kind       string          `json:"kind"`
	Attempt    string          `json:"attempt,omitempty"`
	Name       string          `json:"name,omitempty"`
	Status     string          `json:"status,omitempty"`
	DurationMS int64           `json:"duration_ms,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	Sources    []string        `json:"sources,omitempty"`
	ContentGap bool            `json:"content_gap,omitempty"`
	Execution  *TraceExecution `json:"execution,omitempty"`
	Handoff    *TraceHandoff   `json:"handoff,omitempty"`
}

// TraceHandoff identifies a related episode in the current project.
type TraceHandoff struct {
	Owner string `json:"owner"`
	Run   string `json:"run"`
}

// TraceExecution is written by the gateway for a native command outcome.
type TraceExecution struct {
	RunID     string `json:"run_id,omitempty"`
	ExitCode  int    `json:"exit_code"`
	ErrorCode string `json:"error_code,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

type TraceRequest struct {
	Action          string      `json:"action"`
	Run             string      `json:"run"`
	Owner           string      `json:"owner,omitempty"`
	Event           *TraceEvent `json:"event,omitempty"`
	After           *TraceEvent `json:"after,omitempty"`
	CaptureContent  bool        `json:"capture_content,omitempty"`
	Training        bool        `json:"training,omitempty"`
	Content         bool        `json:"content,omitempty"`
	Harness         string      `json:"harness,omitempty"`
	BehaviorPolicy  string      `json:"behavior_policy,omitempty"`
	Task            string      `json:"task,omitempty"`
	CaptureRevision string      `json:"capture_revision,omitempty"`
}

type TraceHeader struct {
	SchemaVersion  int       `json:"schema_version"`
	Run            string    `json:"run"`
	Project        string    `json:"project"`
	Owner          string    `json:"owner"`
	State          string    `json:"state"`
	CaptureContent bool      `json:"capture_content"`
	Training       bool      `json:"training"`
	Harness        string    `json:"harness,omitempty"`
	BehaviorPolicy string    `json:"behavior_policy,omitempty"`
	Task           string    `json:"task,omitempty"`
	StartedAt      time.Time `json:"started_at"`
}

type TraceRecord struct {
	Sequence int        `json:"sequence"`
	At       time.Time  `json:"at"`
	Origin   string     `json:"origin"`
	Event    TraceEvent `json:"event"`
}

type TraceResponse struct {
	Header       *TraceHeader   `json:"header,omitempty"`
	Receipt      *TraceRecord   `json:"receipt,omitempty"`
	Records      []TraceRecord  `json:"records,omitempty"`
	Duplicate    bool           `json:"duplicate,omitempty"`
	Error        string         `json:"error,omitempty"`
	ViewRevision string         `json:"view_revision,omitempty"`
	Task         *TraceTaskView `json:"task,omitempty"`
}

type TraceTaskView struct {
	ID        string           `json:"id"`
	Episodes  []TraceHeader    `json:"episodes"`
	Events    []TraceTaskEvent `json:"events"`
	Truncated bool             `json:"truncated,omitempty"`
}

type TraceTaskEvent struct {
	Owner  string      `json:"owner"`
	Run    string      `json:"run"`
	Record TraceRecord `json:"record"`
}

func (r TraceRequest) Validate() error {
	if r.After != nil {
		if r.Action != "record" || r.Event == nil || r.Event.ID == r.After.ID || r.Event.Attempt != r.After.Attempt {
			return fmt.Errorf("trace observations require a matching start and outcome")
		}
		tool := r.Event.Kind == "tool_start" && r.After.Kind == "tool_result"
		model := r.Event.Kind == "model_request" && r.After.Kind == "model_response"
		if !tool && !model {
			return fmt.Errorf("trace observations require a matching start and outcome")
		}
		after := r.After
		r.After = nil
		if err := r.Validate(); err != nil {
			return err
		}
		r.Event = after
		return r.Validate()
	}
	if r.Action == "view" {
		if ValidTraceID(r.Run) && r == (TraceRequest{Action: "view", Run: r.Run}) {
			return nil
		}
		return fmt.Errorf("provide a run for the current capture view")
	}
	if r.Action == "task" {
		if ValidTraceID(r.Task) && r == (TraceRequest{Action: "task", Task: r.Task}) {
			return nil
		}
		return fmt.Errorf("provide a task ID for the task timeline")
	}
	if !ValidTraceID(r.Run) || (r.Owner != "" && !ValidTraceID(r.Owner)) {
		return fmt.Errorf("invalid trace run or owner")
	}
	if r.Action != "start" && (r.CaptureContent || r.Training || r.Harness != "" || r.BehaviorPolicy != "" || r.Task != "") {
		return fmt.Errorf("capture and behavior policy are set when starting a trace")
	}
	if r.Action != "show" && r.Content {
		return fmt.Errorf("content is a show option")
	}
	if r.CaptureRevision != "" && (r.Action != "record" || !ValidTraceRevision(r.CaptureRevision)) {
		return fmt.Errorf("invalid capture view revision")
	}
	switch r.Action {
	case "show", "export":
		if r.Event != nil {
			return fmt.Errorf("trace reads do not accept an event")
		}
		return nil
	case "start":
		if !traceText(r.Harness, 128) || !traceText(r.BehaviorPolicy, 256) || (r.Task != "" && !ValidTraceID(r.Task)) ||
			(r.Training && (!r.CaptureContent || r.BehaviorPolicy == "" || r.Harness == "")) {
			return fmt.Errorf("training capture requires content, harness, and a behavior policy revision")
		}
	case "record", "interrupt", "resume", "seal":
	default:
		return fmt.Errorf("invalid trace action")
	}
	if r.Owner != "" || r.Event == nil {
		return fmt.Errorf("trace updates require an event for the authenticated owner")
	}
	e := r.Event
	if !ValidTraceID(e.ID) || !traceText(e.Name, 128) || !traceText(e.Status, 64) ||
		(e.Attempt != "" && !ValidTraceID(e.Attempt)) || e.DurationMS < 0 ||
		len(e.Sources) > 8 || len(e.Data) > MaxTracePayload ||
		(len(e.Data) != 0 && (e.ContentGap || !json.Valid(e.Data) || bytes.Equal(bytes.TrimSpace(e.Data), []byte("null")))) {
		return fmt.Errorf("invalid or oversized trace event")
	}
	if e.Execution != nil && (e.Kind != "tool_result" ||
		!traceText(e.Execution.RunID, 128) || !traceText(e.Execution.ErrorCode, 64)) {
		return fmt.Errorf("invalid native execution outcome")
	}
	if e.Handoff != nil && (e.Kind != "handoff" || !ValidTraceID(e.Handoff.Owner) || !ValidTraceID(e.Handoff.Run)) {
		return fmt.Errorf("invalid handoff target")
	}
	for _, source := range e.Sources {
		if len(source) > 512 || source == "/" || !utf8.ValidString(source) ||
			strings.ContainsAny(source, "\\\x00") || !path.IsAbs(source) || path.Clean(source) != source {
			return fmt.Errorf("trace sources must be clean absolute paths in the project view")
		}
	}
	if r.Action != "record" {
		if e.Kind != "" || e.Attempt != "" || e.Name != "" || e.Status != "" || e.DurationMS != 0 || e.ContentGap ||
			(r.Action != "start" && (len(e.Data) != 0 || len(e.Sources) != 0)) {
			return fmt.Errorf("invalid fields for trace lifecycle event")
		}
		return nil
	}
	switch e.Kind {
	case "tool_start", "tool_result", "model_request", "model_response":
		if e.Attempt == "" {
			return fmt.Errorf("tool and model events require an attempt ID")
		}
	case "goal", "memory_read", "memory_write", "handoff", "artifact", "reward", "note":
		if e.Attempt != "" {
			return fmt.Errorf("event kind does not use an attempt ID")
		}
	default:
		return fmt.Errorf("invalid harness event kind")
	}
	return nil
}

func ValidTraceRevision(revision string) bool {
	bytes, err := hex.DecodeString(revision)
	return err == nil && len(bytes) == 32 && strings.ToLower(revision) == revision
}

func traceText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) &&
		strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) < 0
}
