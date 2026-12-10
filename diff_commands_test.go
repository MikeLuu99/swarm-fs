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
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestRunDiffManifestFields(t *testing.T) {
	digest := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	seed := int64(0)
	a := experimentManifest{
		RunDirectory: "/runs/a", Checkpoint: "/runs/a/latest.json",
		Dataset:        &experimentFile{Path: "/datasets/input", SHA256: digest},
		DependencyLock: &experimentFile{Path: "/code/input", SHA256: digest, Verified: true},
	}
	b := a
	b.RunDirectory, b.Checkpoint = "/runs/b", "/runs/b/latest.json"
	b.Seed, b.CodeRevision = &seed, "release-b"
	b.Dataset = &experimentFile{Path: a.Dataset.Path, SHA256: digest, Verified: true}
	before, err := runEntries(a)
	if err != nil {
		t.Fatal(err)
	}
	after, err := runEntries(b)
	if err != nil {
		t.Fatal(err)
	}
	changes := compareRunEntries(before, after, nil)
	if len(changes) != 3 ||
		changes[0].Kind != "code_revision" || changes[0].Status != "A" ||
		changes[1].Kind != "dataset" || changes[1].Status != "M" ||
		changes[2].Kind != "seed" || changes[2].After.Value != "0" {
		t.Fatalf("unexpected manifest changes: %+v", changes)
	}
	picked := compareRunEntries(before, after, []string{"input"})
	if len(picked) != 1 || picked[0].Kind != "dataset" {
		t.Fatalf("legacy input filter returned %+v", picked)
	}
}

func FuzzRunManifestDiff(f *testing.F) {
	f.Add([]byte{1, 2, 0, 4}, []byte{2, 0, 3, 4, 0, 6})
	f.Add([]byte{}, []byte{})
	f.Fuzz(func(t *testing.T, a, b []byte) {
		before, after := diffFuzzEntries(a), diffFuzzEntries(b)
		if identical := compareRunEntries(before, before, nil); len(identical) != 0 {
			t.Fatalf("a run changed against itself: %+v", identical)
		}
		forward := compareRunEntries(before, after, nil)
		reverse := compareRunEntries(after, before, nil)
		filtered := compareRunEntries(before, after, []string{"code"})
		if len(forward) != len(reverse) || !reflect.DeepEqual(forward, compareRunEntries(before, after, nil)) {
			t.Fatal("comparison was asymmetric or unstable")
		}
		filterIndex := 0
		for i, change := range forward {
			back := reverse[i]
			inverse := map[string]string{"A": "D", "D": "A", "M": "M"}
			if change.runDiffKey != back.runDiffKey || inverse[change.Status] != back.Status ||
				!reflect.DeepEqual(change.Before, back.After) || !reflect.DeepEqual(change.After, back.Before) {
				t.Fatalf("change did not invert at %q", change.Name)
			}
			if i > 0 && forward[i-1].Name >= change.Name {
				t.Fatalf("changes were not in unique sorted order: %+v", forward)
			}
			if strings.HasPrefix(change.Name, "code/") {
				if filterIndex >= len(filtered) || !reflect.DeepEqual(change, filtered[filterIndex]) {
					t.Fatalf("filtered comparison lost %q", change.Name)
				}
				filterIndex++
			}
		}
		if filterIndex != len(filtered) {
			t.Fatal("filtered comparison included a different subtree")
		}
		for key, value := range before {
			if other, exists := after[key]; !exists || value != other {
				if !diffContainsKey(forward, key) {
					t.Fatalf("missing deletion or modification for %q", key.Name)
				}
			}
		}
		for key := range after {
			if _, existed := before[key]; !existed && !diffContainsKey(forward, key) {
				t.Fatalf("missing addition for %q", key.Name)
			}
		}
	})
}

func diffFuzzEntries(data []byte) map[runDiffKey]runDiffValue {
	entries := make(map[runDiffKey]runDiffValue)
	for i, value := range data[:min(len(data), 16)] {
		if value == 0 {
			continue
		}
		prefix := "code/"
		if i%2 == 1 {
			prefix = "codegen/"
		}
		name := prefix + strconv.Itoa(i)
		entries[runDiffKey{Kind: "input", Name: name}] = runDiffValue{
			Path: "/" + name, SHA256: strconv.Itoa(int(value)),
		}
	}
	return entries
}

func diffContainsKey(changes []runDiffChange, key runDiffKey) bool {
	for _, change := range changes {
		if change.runDiffKey == key {
			return true
		}
	}
	return false
}
