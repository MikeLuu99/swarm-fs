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
	"context"
	"log"
	"sync/atomic"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

const bufferedObservations = 64

// Worker delivers observations independently of the operation that produced them.
type Worker struct {
	ctx     context.Context
	jobs    chan func(context.Context)
	pending atomic.Int64
	dropped atomic.Int64
}

func NewWorker(ctx context.Context, logger *log.Logger) *Worker {
	w := &Worker{ctx: ctx, jobs: make(chan func(context.Context), bufferedObservations)}
	go func() {
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case job := <-w.jobs:
				delivery, cancel := context.WithTimeout(ctx, 15*time.Second)
				job(delivery)
				cancel()
				if count := w.dropped.Swap(0); count != 0 && logger != nil {
					logger.Printf("telemetry queue full: dropped %d observations", count)
				}
				w.pending.Add(-1)
			}
		}
	}()
	return w
}

// Offer only hands over memory. A full worker drops the observation rather
// than delaying the caller.
func (w *Worker) Offer(job func(context.Context)) bool {
	if w.ctx.Err() != nil {
		return false
	}
	w.pending.Add(1)
	select {
	case w.jobs <- job:
		return true
	default:
		w.pending.Add(-1)
		w.dropped.Add(1)
		return false
	}
}

// Wait waits for submissions already made by the caller. Other producers
// should finish before this is used as a complete drain.
func (w *Worker) Wait(ctx context.Context) error {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for w.pending.Load() != 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-w.ctx.Done():
			return w.ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}

// Observer records completed harness calls. The capture view is obtained
// outside those calls and rechecked by the gateway for every payload.
type Observer struct {
	worker   *Worker
	recorder Recorder
	queue    *Queue
	run      string
	logger   *log.Logger
	revision atomic.Pointer[string]
}

func NewObserver(ctx context.Context, recorder Recorder, queue *Queue, run string, capture bool, initialView string, logger *log.Logger) *Observer {
	o := &Observer{worker: NewWorker(ctx, logger), recorder: recorder, queue: queue, run: run, logger: logger}
	if capture {
		o.revision.Store(&initialView)
		go o.refreshView(ctx, recorder, run)
	}
	if queue != nil {
		go queue.Replay(ctx, recorder, run)
	}
	return o
}

func (o *Observer) refreshView(ctx context.Context, recorder Recorder, run string) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		request, cancel := context.WithTimeout(ctx, 5*time.Second)
		response, err := recorder.Trace(request, protocol.TraceRequest{Action: "view", Run: run})
		cancel()
		if err == nil && response.Error == "" {
			o.revision.Store(&response.ViewRevision)
		} else {
			o.revision.Store(nil)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Revision is a snapshot to take before dispatching the observed operation.
func (o *Observer) Revision() string {
	if revision := o.revision.Load(); revision != nil {
		return *revision
	}
	return ""
}

func (o *Observer) Wait(ctx context.Context) error { return o.worker.Wait(ctx) }

func (o *Observer) Offer(revision string, start, end protocol.TraceEvent) bool {
	if revision == "" {
		for _, event := range []*protocol.TraceEvent{&start, &end} {
			if len(event.Data) != 0 || len(event.Sources) != 0 {
				event.Data, event.Sources, event.ContentGap = nil, nil, true
			}
		}
	}
	req := protocol.TraceRequest{Action: "record", Run: o.run, Event: &start, After: &end, CaptureRevision: revision}
	return o.worker.Offer(func(ctx context.Context) {
		var err error
		if o.queue != nil {
			err = o.queue.Enqueue(req)
		} else {
			_, err = o.recorder.Trace(ctx, req)
		}
		if err != nil && o.logger != nil {
			o.logger.Printf("telemetry observation could not be recorded: %v", err)
		}
	})
}
