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
	"errors"
	"slices"
)

type referenceJournal struct {
	order   []eventID
	events  map[eventID]traceEvent
	pending map[uint8]bool
	stopped bool
	sealed  bool
	grants  traceGrant
}

func newReferenceJournal() *referenceJournal {
	return &referenceJournal{
		events:  make(map[eventID]traceEvent),
		pending: make(map[uint8]bool),
	}
}

func (j *referenceJournal) append(event traceEvent) error {
	if stored, exists := j.events[event.id]; exists {
		if stored != event {
			return errors.New("event ID already records a different event")
		}
		return nil
	}
	if j.sealed || (j.stopped && event.id.kind == toolStart) {
		return errors.New("run cannot admit this event")
	}
	if event.id.kind == toolStart {
		j.pending[event.id.attempt] = true
	} else {
		if !j.pending[event.id.attempt] {
			return errors.New("result has no recorded start")
		}
		delete(j.pending, event.id.attempt)
	}
	j.events[event.id] = event
	j.order = append(j.order, event.id)
	return nil
}

func (j *referenceJournal) history() []traceEvent {
	events := make([]traceEvent, 0, len(j.order))
	for _, id := range j.order {
		events = append(events, j.events[id])
	}
	return events
}

func (j *referenceJournal) interrupt()     { j.stopped = true }
func (j *referenceJournal) resume()        { j.stopped = false }
func (j *referenceJournal) complete() bool { return j.sealed }

func (j *referenceJournal) seal() error {
	if !j.sealed && (j.stopped || len(j.pending) != 0) {
		return errors.New("run has unfinished work")
	}
	j.sealed = true
	return nil
}

func (j *referenceJournal) setGrants(grants traceGrant) { j.grants = grants }

func (j *referenceJournal) prepareExport() (func() ([]traceEvent, error), error) {
	if !j.sealed {
		return nil, errors.New("run is incomplete")
	}
	events := j.history()
	required := traceAccess
	for _, event := range events {
		required |= event.source
	}
	if j.grants&required != required {
		return nil, errors.New("export access denied")
	}
	return func() ([]traceEvent, error) {
		if j.grants&required != required {
			return nil, errors.New("export access denied")
		}
		return slices.Clone(events), nil
	}, nil
}
