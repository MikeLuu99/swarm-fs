/*
 * JuiceFS, Copyright 2026 Juicedata, Inc.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package publishstore

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

func testDirectory(t *testing.T) string {
	t.Helper()
	parent := os.Getenv("SWARM_PUBLISH_TEST_DIR")
	if parent == "" {
		return t.TempDir()
	}
	if !filepath.IsAbs(parent) {
		t.Fatal("SWARM_PUBLISH_TEST_DIR must be an absolute path")
	}
	dir, err := os.MkdirTemp(parent, "publish-store-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func apply(t *testing.T, root *os.Root, project, actor string, req protocol.PublishRequest, grant bool) protocol.PublishResponse {
	t.Helper()
	result, err := Apply(t.Context(), root, project, actor, req, func() error {
		if !grant {
			return os.ErrPermission
		}
		return nil
	})
	if !grant {
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("revoked publish: %v", err)
		}
		return result
	}
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func FuzzPublishHistory(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 0, 1, 12, 13})
	f.Add([]byte{0, 16, 16, 64, 66, 2, 32, 4, 8, 5, 10, 15})
	f.Add([]byte{63, 255, 1, 2, 16, 4, 18, 33})
	f.Fuzz(checkPublishHistory)
}

func TestPublishGeneratedHistories(t *testing.T) {
	if os.Getenv("SWARM_PUBLISH_TEST_DIR") == "" {
		t.Skip("manual property test on mounted storage")
	}
	// The fuzz worker limits each case to ten seconds. Reuse the same
	// property checker here with a suite deadline for remote metadata I/O.
	random := rand.New(rand.NewPCG(1, 2))
	for i := range 9 {
		// Include commits, replay, revocation, stale and future requests,
		// and an independent path before the generated operations.
		steps := []byte{0, 16, 32, 64, 4, 8, 1, byte(random.Uint32()), byte(random.Uint32())}
		t.Run(fmt.Sprintf("case-%02d", i+1), func(t *testing.T) {
			t.Parallel()
			checkPublishHistory(t, steps)
		})
	}
}

func checkPublishHistory(t *testing.T, steps []byte) {
	t.Helper()
	root, err := os.OpenRoot(testDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	type entry struct {
		event protocol.PublishEvent
		data  []byte
		req   protocol.PublishRequest
	}
	type name struct{ project, path string }
	keys := []name{{"a", "/shared/report"}, {"a", "/shared/index"}, {"b", "/shared/report"}, {"b", "/shared/index"}}
	model := map[name][]entry{}
	for i, step := range steps[:min(len(steps), 48)] {
		key := keys[step&3]
		log := model[key]
		head := uint64(len(log))
		before := head
		switch step >> 2 & 3 {
		case 1:
			if before > 0 {
				before--
			}
		case 2:
			before++
		}
		actor := []string{"alice", "bob"}[step>>4&1]
		req := protocol.PublishRequest{
			Action: "put", Path: key.path, Expected: &before,
			ID: fmt.Sprintf("step-%d", i), Run: "run-1", Data: []byte{step, byte(i)},
		}
		replay := step&32 != 0 && len(log) > 0
		var prior entry
		if replay {
			prior = log[int(step)%len(log)]
			req, actor = prior.req, prior.event.Actor
			if step&128 != 0 {
				req.Data = []byte("changed retry")
				replay = false
			}
		}
		granted := step&64 == 0
		result := apply(t, root, key.project, actor, req, granted)
		switch {
		case !granted:
			if result.Event != nil {
				t.Fatal("revoked caller got a committed event")
			}
		case replay:
			if result.Event == nil || *result.Event != prior.event {
				t.Fatalf("replay changed event: %+v", result)
			}
		case *req.Expected != head:
			if result.Error != "conflict" || result.Current == nil || *result.Current != head || result.Event != nil {
				t.Fatalf("stale/future write accepted or incorrect head: %+v", result)
			}
		default:
			event := result.Event
			if result.Error != "" || event == nil || event.Before != head || event.Version != head+1 ||
				event.Actor != actor || event.Project != key.project || event.Path != key.path || event.ID != req.ID {
				t.Fatalf("incorrect commit: %+v", result)
			}
			model[key] = append(log, entry{*event, req.Data, req})
		}

		for _, k := range keys {
			history := apply(t, root, k.project, "reader", protocol.PublishRequest{Action: "history", Path: k.path}, true)
			entries := model[k]
			if len(history.History) != min(len(entries), 32) || history.Error != "" {
				t.Fatalf("wrong history length or error: %+v", history)
			}
			for index, event := range history.History {
				if event != entries[index].event {
					t.Fatal("changed or misattributed event")
				}
			}
			got := apply(t, root, k.project, "reader", protocol.PublishRequest{Action: "get", Path: k.path}, true)
			if len(entries) == 0 {
				if got.Error != "not_found" {
					t.Fatalf("expected missing artifact: %+v", got)
				}
				continue
			}
			wanted := entries[len(entries)-1]
			if !reflect.DeepEqual(got.Event, &wanted.event) || !reflect.DeepEqual(got.Data, wanted.data) {
				t.Fatalf("head content disagrees with history: %+v (%s)", got, base64.StdEncoding.EncodeToString(wanted.data))
			}
		}
	}
}

func TestConcurrentPublishKeepsSingleWinner(t *testing.T) {
	rootDir := testDirectory(t)
	start := make(chan struct{})
	var staged sync.WaitGroup
	staged.Add(2)
	type outcome struct {
		result protocol.PublishResponse
		err    error
	}
	output := make(chan outcome, 2)
	for _, actor := range []string{"alice", "bob"} {
		root, err := os.OpenRoot(rootDir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = root.Close() })
		go func() {
			first := true
			req := protocol.PublishRequest{
				Action: "put", Path: "/shared/result", Expected: new(uint64), ID: "publish", Data: []byte(actor),
			}
			result, err := Apply(t.Context(), root, "project", actor, req, func() error {
				if first {
					first = false
					staged.Done()
					<-start
				}
				return nil
			})
			if first {
				staged.Done()
			}
			output <- outcome{result, err}
		}()
	}
	staged.Wait()
	close(start)
	results := map[string]int{}
	for range 2 {
		got := <-output
		if got.err != nil {
			t.Fatal(got.err)
		}
		results[got.result.Error]++
	}
	if results[""] != 1 || results["conflict"] != 1 {
		t.Fatalf("expected one commit and one conflict: %v", results)
	}
	// A new process can open the same store and see exactly the committed record.
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	log := apply(t, root, "project", "reader", protocol.PublishRequest{Action: "history", Path: "/shared/result"}, true)
	got := apply(t, root, "project", "reader", protocol.PublishRequest{Action: "get", Path: "/shared/result"}, true)
	if len(log.History) != 1 || got.Event == nil || *got.Event != log.History[0] ||
		got.Event.Version != 1 || string(got.Data) != got.Event.Actor {
		t.Fatalf("broken committed history: %+v %+v", log, got)
	}
}

func TestPublishCancelsBeforeCommit(t *testing.T) {
	root, err := os.OpenRoot(testDirectory(t))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := protocol.PublishRequest{Action: "put", Path: "/shared/a", ID: "cancelled", Expected: new(uint64)}
	_, err = Apply(ctx, root, "project", "alice", req, func() error { return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation: %v", err)
	}
	if got := apply(t, root, "project", "alice", protocol.PublishRequest{Action: "get", Path: req.Path}, true); got.Error != "not_found" {
		t.Fatalf("cancelled publication created artifact: %+v", got)
	}
}
