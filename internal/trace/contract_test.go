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
	"slices"
	"testing"
)

type eventKind uint8

const (
	toolStart eventKind = iota
	toolResult
)

type eventID struct {
	attempt uint8
	kind    eventKind
}

type traceEvent struct {
	id     eventID
	source traceGrant
	value  byte
}

type traceGrant uint8

const (
	traceAccess traceGrant = 1 << iota
	sourceA
	sourceB
	allAccess = traceAccess | sourceA | sourceB
)

// The same sequences run against the reference and the durable recorder.
// prepareExport models an authorized request that may wait before admission.
type journalContract interface {
	append(traceEvent) error
	history() []traceEvent
	interrupt()
	resume()
	seal() error
	complete() bool
	setGrants(traceGrant)
	prepareExport() (func() ([]traceEvent, error), error)
}

func FuzzTraceEventDelivery(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{1, 3, 2, 4, 5, 6})
	f.Add([]byte{2, 6, 5, 6, 3, 1})
	f.Add([]byte{1, 6, 4, 6, 5, 6, 2, 6, 3, 8})
	f.Add([]byte{1, 4, 8, 2, 6, 5, 6})
	f.Fuzz(func(t *testing.T, input []byte) {
		checkTraceDelivery(t, newReferenceJournal(), input)
		checkTraceDelivery(t, newDiskJournal(t), input)
	})
}

func checkTraceDelivery(t *testing.T, journal journalContract, input []byte) {
	t.Helper()
	// The two attempts can overlap. Each needs its own recorded result.
	var expected []traceEvent
	active, sealed := true, false
	for step, sample := range input[:min(len(input), 64)] {
		attempt := (sample >> 3) % 2
		event := traceEvent{id: eventID{attempt: attempt, kind: toolStart}, source: sourceA, value: sample >> 4}
		if attempt == 1 {
			event.source = sourceB
		}
		switch sample % 8 {
		case 0, 1:
			expected = checkAppend(t, journal, expected, event, active && !sealed)
		case 2:
			event.id.kind = toolResult
			start := eventID{attempt: attempt, kind: toolStart}
			canAppend := !sealed && eventIndex(expected, start) >= 0
			expected = checkAppend(t, journal, expected, event, canAppend)
		case 3, 7:
			if len(expected) > 0 {
				retry := expected[int(sample>>3)%len(expected)]
				expected = checkAppend(t, journal, expected, retry, false)
				retry.value++
				expected = checkAppend(t, journal, expected, retry, false)
			}
		case 4:
			journal.interrupt()
			active = false
		case 5:
			journal.resume()
			active = true
		case 6:
			open := 0
			for _, entry := range expected {
				switch entry.id.kind {
				case toolStart:
					open++
				case toolResult:
					open--
				}
			}
			wantSeal := sealed || (active && open == 0)
			if err := journal.seal(); (err == nil) != wantSeal {
				t.Fatalf("step %d: seal returned %v, expected success %t", step, err, wantSeal)
			}
			sealed = wantSeal
		}
		if journal.complete() != sealed || !slices.Equal(journal.history(), expected) {
			t.Fatalf("step %d: got history %v, complete %t; want %v, complete %t",
				step, journal.history(), journal.complete(), expected, sealed)
		}
	}
}

func checkAppend(t *testing.T, journal journalContract, expected []traceEvent, event traceEvent, canAppend bool) []traceEvent {
	t.Helper()
	index := eventIndex(expected, event.id)
	want := canAppend
	if index >= 0 {
		want = expected[index] == event
	}
	if err := journal.append(event); (err == nil) != want {
		t.Fatalf("append %+v returned %v, expected success %t", event, err, want)
	}
	if index < 0 && want {
		expected = append(expected, event)
	}
	if got := journal.history(); !slices.Equal(got, expected) {
		t.Fatalf("append %+v changed history to %v, want %v", event, got, expected)
	}
	return expected
}

func eventIndex(events []traceEvent, id eventID) int {
	return slices.IndexFunc(events, func(event traceEvent) bool { return event.id == id })
}

func FuzzTraceExportAuthorization(f *testing.F) {
	f.Add(uint8(sourceA|sourceB), []byte{7, 5, 7})
	f.Add(uint8(sourceA|sourceB), []byte{7, 6})
	f.Add(uint8(sourceA|sourceB), []byte{7, 3})
	f.Add(uint8(sourceA), []byte{3, 3, 2, 7, 7})
	f.Fuzz(func(t *testing.T, sources uint8, revisions []byte) {
		selected := traceGrant(sources) & (sourceA | sourceB)
		checkTraceExport(t, newReferenceJournal(), selected, revisions)
		checkTraceExport(t, newDiskJournal(t), selected, revisions)
	})
}

func checkTraceExport(t *testing.T, journal journalContract, sources traceGrant, revisions []byte) {
	t.Helper()
	journal.setGrants(allAccess)
	var expected []traceEvent
	for i, source := range []traceGrant{sourceA, sourceB} {
		if sources&source == 0 {
			continue
		}
		for _, kind := range []eventKind{toolStart, toolResult} {
			entry := traceEvent{id: eventID{attempt: uint8(i), kind: kind}, source: source, value: byte(i + 1)}
			expected = checkAppend(t, journal, expected, entry, true)
		}
	}
	if read, err := journal.prepareExport(); err == nil || read != nil {
		t.Fatal("an unsealed run was available for training export")
	}
	if err := journal.seal(); err != nil {
		t.Fatal(err)
	}

	required := traceAccess | sources
	current := allAccess
	for _, revision := range revisions[:min(len(revisions), 64)] {
		read, err := journal.prepareExport()
		if (err == nil) != (current&required == required) {
			t.Fatalf("preflight with grants %03b and required %03b returned %v", current, required, err)
		}
		current = traceGrant(revision) & allAccess
		journal.setGrants(current)
		if err != nil {
			if read != nil {
				t.Fatal("a denied preflight returned a readable export")
			}
			continue
		}
		if read == nil {
			t.Fatal("an approved preflight returned no export")
		}
		got, err := read()
		if current&required != required {
			if err == nil || len(got) != 0 {
				t.Fatalf("export returned data with grants %03b and required %03b", current, required)
			}
		} else if err != nil || !slices.Equal(got, expected) {
			t.Fatalf("authorized export = %v, %v; want %v", got, err, expected)
		}
		if !journal.complete() || !slices.Equal(journal.history(), expected) {
			t.Fatal("export or policy change modified the sealed history")
		}
	}
}
