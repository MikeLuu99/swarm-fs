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

package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/trace"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"golang.org/x/crypto/ssh"
)

// TraceConfig reserves controller-owned storage and enables capture and
// metadata access explicitly. Payload access is bound to the original owner.
type TraceConfig struct {
	Directory      string
	Projects       []string
	Readers        map[string][]string `json:",omitempty"`
	CaptureContent bool                `json:",omitempty"`
}

type traceEpisode struct{ directory, project, owner, run string }

type traceDelivery struct {
	count int
	done  chan struct{}
}

// Track work accepted by this process so an explicit seal can wait for the
// episode's own native observations without putting the journal on exec's path.
type traceDeliveries struct {
	mu     sync.Mutex
	active map[traceEpisode]*traceDelivery
}

func (d *traceDeliveries) add(episode traceEpisode) func() {
	d.mu.Lock()
	if d.active == nil {
		d.active = make(map[traceEpisode]*traceDelivery)
	}
	entry := d.active[episode]
	if entry == nil {
		entry = &traceDelivery{done: make(chan struct{})}
		d.active[episode] = entry
	}
	entry.count++
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		entry.count--
		if entry.count == 0 {
			delete(d.active, episode)
			close(entry.done)
		}
	}
}

func (d *traceDeliveries) wait(ctx context.Context, episode traceEpisode) error {
	for {
		d.mu.Lock()
		entry := d.active[episode]
		d.mu.Unlock()
		if entry == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-entry.done:
		}
	}
}

func (cfg *Config) validateTrace() error {
	t := cfg.Trace
	if t == nil {
		return nil
	}
	if !filepath.IsAbs(t.Directory) || filepath.Clean(t.Directory) != t.Directory || t.Directory == "/" || len(t.Projects) == 0 {
		return fmt.Errorf("trace requires a private absolute directory and explicit projects")
	}
	seen := make(map[string]bool)
	for _, project := range t.Projects {
		if _, ok := cfg.Projects[project]; !ok || seen[project] {
			return fmt.Errorf("trace requires unique existing projects")
		}
		seen[project] = true
	}
	for project, readers := range t.Readers {
		for _, reader := range readers {
			if !seen[project] || len(cfg.Users[reader].Projects[project]) == 0 {
				return fmt.Errorf("trace readers must be members of an enabled project")
			}
		}
	}
	for _, project := range cfg.Projects {
		for _, root := range []string{project.Root, project.RunsRoot, project.StateRoot, project.RuntimeRoot} {
			if projectPathsOverlap(root, t.Directory) {
				return fmt.Errorf("trace storage must be separate from project data, runs, state, and runtimes")
			}
		}
	}
	if cfg.Publish != nil && projectPathsOverlap(cfg.Publish.Directory, t.Directory) {
		return fmt.Errorf("trace storage must be separate from publish storage")
	}
	if cfg.Board != nil && projectPathsOverlap(cfg.Board.Directory, t.Directory) {
		return fmt.Errorf("trace storage must be separate from board storage")
	}
	if projectPathsOverlap(cfg.BoardServiceSocket, t.Directory) {
		return fmt.Errorf("trace storage must be separate from the board socket")
	}
	return nil
}

func (s Server) traceRPC(ctx context.Context, a access, key ssh.PublicKey, ch ssh.Channel) {
	var result protocol.TraceResponse
	defer func() { sendExit(ch, json.NewEncoder(ch).Encode(result)) }()
	bodyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	stop := context.AfterFunc(bodyCtx, func() { _ = ch.Close() })
	var req protocol.TraceRequest
	err := protocol.Decode(ch, &req, protocol.MaxTraceRequestBytes)
	stopped := stop()
	cancel()
	if err != nil || !stopped || req.Validate() != nil {
		result.Error = "invalid_request"
		return
	}
	cfg, err := s.sessionConfig(a, key)
	if err != nil || ctx.Err() != nil {
		result.Error = "denied"
		return
	}
	t := cfg.Trace
	if t == nil || !slices.Contains(t.Projects, a.project) {
		result.Error = "disabled"
		return
	}
	revision := fmt.Sprintf("%x", a.revision)
	if req.Action == "view" {
		if !t.CaptureContent {
			result.Error = "denied"
			return
		}
		result.ViewRevision = revision
		return
	}
	owner := a.user
	if req.Owner != "" {
		owner = req.Owner
	}
	readProject := req.Action == "task" && slices.Contains(t.Readers[a.project], a.user)
	allowed := func(settings *TraceConfig, content bool) bool {
		if settings == nil || settings.Directory != t.Directory || !slices.Contains(settings.Projects, a.project) {
			return false
		}
		if owner != a.user {
			return req.Action == "show" && !content && slices.Contains(settings.Readers[a.project], a.user)
		}
		return (!content || settings.CaptureContent) &&
			(!readProject || slices.Contains(settings.Readers[a.project], a.user))
	}
	if !allowed(t, req.Content || req.Action == "export") {
		result.Error = "denied"
		return
	}
	if req.Action == "seal" {
		if err := s.tracePending.wait(ctx, traceEpisode{t.Directory, a.project, owner, req.Run}); err != nil {
			result.Error = "unavailable"
			return
		}
	}
	admit := func(content bool, sources []string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := s.sessionConfig(a, key)
		if err != nil || !allowed(current.Trace, content) {
			return os.ErrPermission
		}
		if !traceSourcesAllowed(a, sources) {
			return os.ErrPermission
		}
		return nil
	}
	result = s.applyTrace(ctx, t.Directory, trace.Access{
		Project: a.project, Owner: owner, Revision: revision,
		Capture: t.CaptureContent, ReadProject: readProject, Authorize: admit,
	}, req, trace.Harness)
	if result.Receipt != nil && result.Error == "" {
		result.ViewRevision = revision
	}
}

func traceSourcesAllowed(a access, sources []string) bool {
	seen := make(map[string]bool)
	for _, source := range sources {
		if seen[source] {
			continue
		}
		seen[source] = true
		if strings.HasPrefix(source, "/state/") && a.policy.StateRoot != "" {
			continue
		}
		if _, ok := a.policy.ResolveProjectFile(a.user, "/project"+source, false); !ok {
			return false
		}
	}
	return true
}

func (s Server) applyTrace(ctx context.Context, directory string, access trace.Access, req protocol.TraceRequest, origin string) protocol.TraceResponse {
	result, err := applyTrace(ctx, directory, access, req, origin)
	if errors.Is(err, os.ErrPermission) {
		return protocol.TraceResponse{Error: "denied"}
	}
	if err != nil {
		s.Log.Printf("trace storage failed project=%s: %v", access.Project, err)
		return protocol.TraceResponse{Error: "unavailable"}
	}
	return result
}

func applyTrace(ctx context.Context, directory string, access trace.Access, req protocol.TraceRequest, origin string) (protocol.TraceResponse, error) {
	real, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return protocol.TraceResponse{}, err
	}
	if real != directory {
		return protocol.TraceResponse{}, fmt.Errorf("trace storage has a symlink ancestor")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return protocol.TraceResponse{}, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Stat(".")
	if err != nil {
		return protocol.TraceResponse{}, err
	}
	if info.Mode().Perm() != 0700 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return protocol.TraceResponse{}, fmt.Errorf("trace storage must have mode 0700")
	}
	return trace.Apply(ctx, root, access, req, origin)
}

// traceExecution uses the journal as an admission guard only when the caller
// requests idempotent execution. Passive observations are committed as a pair.
func (s Server) traceExecution(ctx context.Context, link protocol.TraceLink, a access, key ssh.PublicKey, cfg *Config) (func(protocol.RunResult), string) {
	if !protocol.ValidTraceID(link.Run) || !protocol.ValidTraceID(link.Attempt) {
		if !link.Idempotent {
			return nil, ""
		}
		return nil, "invalid_request"
	}
	t := cfg.Trace
	if t == nil || !slices.Contains(t.Projects, a.project) {
		if !link.Idempotent {
			return nil, ""
		}
		return nil, "disabled"
	}
	startAt := time.Now()
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(link.Attempt)))
	check := func(bool, []string) error {
		current, err := s.sessionConfig(a, key)
		if err != nil || current.Trace == nil || current.Trace.Directory != t.Directory ||
			!slices.Contains(current.Trace.Projects, a.project) {
			return os.ErrPermission
		}
		return nil
	}
	access := trace.Access{
		Project: a.project, Owner: a.user, Revision: fmt.Sprintf("%x", a.revision),
		Capture: t.CaptureContent, Authorize: check,
	}
	start := protocol.TraceRequest{
		Action: "record", Run: link.Run,
		Event: &protocol.TraceEvent{ID: "start-" + id, Kind: "tool_start", Attempt: link.Attempt, Name: "exec"},
	}
	if link.Idempotent {
		result := s.applyTrace(ctx, t.Directory, access, start, trace.Gateway)
		if result.Error != "" {
			return nil, result.Error
		}
		if result.Duplicate {
			return nil, "duplicate_execution"
		}
	}
	return func(result protocol.RunResult) {
		end := &protocol.TraceEvent{
			ID: "finish-" + id, Kind: "tool_result", Attempt: link.Attempt,
			Name: "exec", Status: result.Outcome, DurationMS: time.Since(startAt).Milliseconds(),
			Execution: &protocol.TraceExecution{
				RunID: result.RunID, ExitCode: result.ExitCode, ErrorCode: result.Code, Truncated: result.Truncated,
			},
		}
		if link.Idempotent {
			// Only the gateway-generated result of an admitted execution may
			// close the pending attempt after its permissions are revoked.
			access.Authorize = func(bool, []string) error { return nil }
			start.Event = end
		} else {
			start.After = end
		}
		done := s.tracePending.add(traceEpisode{t.Directory, a.project, a.user, link.Run})
		if !s.traceWorker().Offer(func(finishCtx context.Context) {
			defer done()
			outcome := s.applyTrace(finishCtx, t.Directory, access, start, trace.Gateway)
			if outcome.Error != "" {
				s.Log.Printf("execution telemetry failed project=%s code=%s", a.project, outcome.Error)
			}
		}) {
			done()
		}
	}, ""
}
