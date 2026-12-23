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
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

type Recorder interface {
	Trace(context.Context, protocol.TraceRequest) (protocol.TraceResponse, error)
}

const maxQueuedResults = 512

// Queue stores outcomes under a pinned gateway/principal/project namespace.
// The payload is removed only after the gateway acknowledges it.
type Queue struct {
	dir      string
	mu       sync.Mutex
	inflight map[string]bool
	wake     chan struct{}
}

type PendingError struct{ Err error }

func (e *PendingError) Error() string { return fmt.Sprintf("trace result queued: %v", e.Err) }
func (e *PendingError) Unwrap() error { return e.Err }

type FlushResult struct {
	Delivered int `json:"delivered"`
	Pending   int `json:"pending"`
}

func OpenQueue(base, scope string) (*Queue, error) {
	decoded, err := hex.DecodeString(scope)
	if !filepath.IsAbs(base) || filepath.Clean(base) != base || err != nil || len(decoded) != sha256.Size ||
		strings.ToLower(scope) != scope {
		return nil, fmt.Errorf("a clean absolute spool path and pinned trace scope are required")
	}
	dir := filepath.Join(base, scope)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if real != dir {
		return nil, fmt.Errorf("the trace spool must have a symlink-free path")
	}
	for _, parent := range []string{base, dir} {
		info, err := os.Stat(parent)
		if err != nil {
			return nil, err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || int(stat.Uid) != os.Getuid() || !info.IsDir() || info.Mode().Perm() != 0700 {
			return nil, fmt.Errorf("the trace spool must be owned by the current user and have mode 0700")
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	if err := errors.Join(syncQueue(root), root.Close()); err != nil {
		return nil, err
	}
	return &Queue{dir: dir, inflight: make(map[string]bool), wake: make(chan struct{}, 1)}, nil
}

// Enqueue commits an outcome to the durable local spool and wakes the replay
// worker. It does not wait for the gateway.
func (q *Queue) Enqueue(req protocol.TraceRequest) error {
	data, err := queuedBytes(req)
	if err != nil {
		return err
	}
	if err := q.put(queuedName(data), data); err != nil {
		return err
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return nil
}

// Send persists a terminal event before attempting delivery. A PendingError
// means the caller can keep the actual operation result and replay the event.
func (q *Queue) Send(ctx context.Context, recorder Recorder, req protocol.TraceRequest) error {
	data, err := queuedBytes(req)
	if err != nil {
		return err
	}
	name := queuedName(data)
	owned := q.beginDelivery(name)
	if owned {
		defer q.endDelivery(name)
	}
	if err := q.put(name, data); err != nil {
		return err
	}
	if !owned {
		return &PendingError{Err: errors.New("already delivering this event")}
	}
	if _, err := q.deliver(ctx, recorder, name, req); err != nil {
		return &PendingError{Err: err}
	}
	return nil
}

func (q *Queue) beginDelivery(name string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.inflight[name] {
		return false
	}
	q.inflight[name] = true
	return true
}

func (q *Queue) endDelivery(name string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.inflight, name)
}

func queuedBytes(req protocol.TraceRequest) ([]byte, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if req.Action != "record" || (req.After == nil && req.Event.Kind != "tool_result" && req.Event.Kind != "model_response") {
		return nil, fmt.Errorf("only outcome events can be queued")
	}
	if req.CaptureRevision == "" && (len(req.Event.Data) > 0 || len(req.Event.Sources) > 0 ||
		(req.After != nil && (len(req.After.Data) > 0 || len(req.After.Sources) > 0))) {
		return nil, fmt.Errorf("queued payloads require their original view revision")
	}
	data, err := json.Marshal(req)
	if len(data) > protocol.MaxTraceRequestBytes {
		return nil, fmt.Errorf("queued trace result exceeds the RPC limit")
	}
	return data, err
}

func queuedName(data []byte) string { return fmt.Sprintf("%x.json", sha256.Sum256(data)) }

func (q *Queue) put(name string, data []byte) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	root, err := os.OpenRoot(q.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.Stat(name); err == nil {
		return syncQueue(root)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	names, err := queueNames(root)
	if err != nil {
		return err
	}
	if len(names) >= maxQueuedResults {
		return fmt.Errorf("trace outcome queue is full")
	}
	temp := "pending-" + rand.Text()
	f, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(temp) }()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := root.Link(temp, name); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncQueue(root)
}

func (q *Queue) deliver(ctx context.Context, recorder Recorder, name string, req protocol.TraceRequest) (bool, error) {
	result, err := recorder.Trace(ctx, req)
	if err != nil {
		return result.Error != "", err
	}
	id := req.Event.ID
	if req.After != nil {
		id = req.After.ID
	}
	if result.Error != "" || result.Receipt == nil || result.Receipt.Event.ID != id {
		return false, fmt.Errorf("gateway did not acknowledge the trace outcome")
	}
	root, err := os.OpenRoot(q.dir)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, syncQueue(root)
}

// Flush retries exact requests for the selected run. A denied event is
// retained. One failed server-side check does not prevent other deliveries.
func (q *Queue) Flush(ctx context.Context, recorder Recorder, run string) (FlushResult, error) {
	var result FlushResult
	root, err := os.OpenRoot(q.dir)
	if err != nil {
		return result, err
	}
	defer func() { _ = root.Close() }()
	names, err := queueNames(root)
	if err != nil {
		return result, err
	}
	result.Pending = len(names)
	var first error
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return result, errors.Join(first, err)
		}
		req, err := loadQueued(root, name)
		if errors.Is(err, os.ErrNotExist) {
			result.Pending--
			continue
		}
		if err != nil {
			return result, err
		}
		if run != "" && req.Run != run {
			result.Pending--
			continue
		}
		if !q.beginDelivery(name) {
			continue
		}
		replied, err := q.deliver(ctx, recorder, name, req)
		q.endDelivery(name)
		if err == nil {
			result.Delivered++
			result.Pending--
			continue
		}
		if first == nil {
			first = err
		}
		if !replied {
			break
		}
	}
	return result, first
}

// Drain waits for the selected run to have no pending outcomes. A replay
// already in flight can finish rather than being dispatched a second time.
func (q *Queue) Drain(ctx context.Context, recorder Recorder, run string) (FlushResult, error) {
	var total FlushResult
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		result, err := q.Flush(ctx, recorder, run)
		total.Delivered += result.Delivered
		total.Pending = result.Pending
		if err != nil || result.Pending == 0 {
			return total, err
		}
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (q *Queue) Replay(ctx context.Context, recorder Recorder, run string) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 8*time.Second)
		_, _ = q.Flush(attempt, recorder, run)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		case <-ticker.C:
		}
	}
}

func queueNames(root *os.Root) ([]string, error) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var records []string
	for _, name := range names {
		base, ok := strings.CutSuffix(name, ".json")
		if ok && len(base) == 2*sha256.Size {
			records = append(records, name)
		}
	}
	return records, nil
}

func loadQueued(root *os.Root, name string) (protocol.TraceRequest, error) {
	var req protocol.TraceRequest
	f, err := root.Open(name)
	if err != nil {
		return req, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, protocol.MaxTraceRequestBytes+1))
	if err != nil {
		return req, err
	}
	if len(data) > protocol.MaxTraceRequestBytes || queuedName(data) != name || json.Unmarshal(data, &req) != nil {
		return req, fmt.Errorf("invalid trace queue record")
	}
	reencoded, err := queuedBytes(req)
	if err != nil || !bytes.Equal(data, reencoded) {
		return req, fmt.Errorf("invalid queued trace request")
	}
	return req, nil
}

func syncQueue(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
