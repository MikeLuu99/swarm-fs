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

package board

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func testStore(t *testing.T) (*Store, Config) {
	t.Helper()
	cfg := Config{Directory: filepath.Join(t.TempDir(), "board"), Namespace: "filesystem-test"}
	s, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, cfg
}

func TestDurableMessagesThreadsAndIdempotency(t *testing.T) {
	s, cfg := testStore(t)
	alice := Actor{Name: "alice", Kind: "identity"}
	body := "Build passed.\n<script>not executable</script>\nSELECT * FROM messages;"
	r := Request{Action: "post", Body: body, RequestID: "build-42"}
	first, err := s.Handle(t.Context(), "project", alice, r)
	if err != nil || first.Message == nil || first.Message.ID != 1 || first.Message.Author != "alice" {
		t.Fatalf("post failed: %+v %v", first, err)
	}
	again, err := s.Handle(t.Context(), "project", alice, r)
	if err != nil || !again.Replayed || again.Message.ID != first.Message.ID {
		t.Fatalf("idempotent retry failed: %+v %v", again, err)
	}
	r.Body = "Changed body"
	if _, err := s.Handle(t.Context(), "project", alice, r); !errors.Is(err, ErrConflict) {
		t.Fatal("request ID could be reused for different contents")
	}
	reply, err := s.Handle(t.Context(), "project", Actor{Name: "bob", Kind: "identity"}, Request{Action: "post", Body: "Ready for review.", RequestID: "reply-1", ParentID: first.Message.ID})
	if err != nil || reply.Message.ParentID != 1 {
		t.Fatalf("reply failed: %v", err)
	}
	thread, err := s.Handle(t.Context(), "project", alice, Request{Action: "messages", Thread: 1})
	if err != nil || len(thread.Messages) != 2 || thread.Messages[0].Body != body || thread.Messages[0].Replies != 1 {
		t.Fatalf("thread read failed: %+v %v", thread, err)
	}
	_ = s.Close()
	reopened, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	read, err := reopened.Handle(t.Context(), "project", alice, Request{Action: "messages", After: 1})
	if err != nil || len(read.Messages) != 1 || read.NextCursor != reply.Message.ID {
		t.Fatal("acknowledged message or restart cursor was lost")
	}
	info, err := os.Stat(filepath.Join(cfg.Directory, cfg.Namespace+".sqlite"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("SQLite file is not private")
	}
}

func TestBoardScopesAndBoundedRequests(t *testing.T) {
	s, _ := testStore(t)
	a := Actor{Name: "agent", Kind: "identity"}
	if _, err := s.Handle(t.Context(), "private", a, Request{Action: "post", Body: "private data", RequestID: "first"}); err != nil {
		t.Fatal(err)
	}
	read, err := s.Handle(t.Context(), "public", a, Request{Action: "state"})
	if err != nil || len(read.Messages) != 0 || len(read.Channels) != 1 {
		t.Fatal("messages escaped their project")
	}
	if _, err := s.Handle(t.Context(), "private", a, Request{Action: "create-channel", Channel: "backend"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Handle(t.Context(), "private", a, Request{Action: "post", Channel: "backend", Body: "cross-channel reply", RequestID: "second", ParentID: 1}); err == nil {
		t.Fatal("cross-channel reply was accepted")
	}
	for _, r := range []Request{
		{Action: "delete"}, {Action: "messages", Limit: 101}, {Action: "messages", After: -1},
		{Action: "create-channel", Channel: "../private"},
		{Action: "post", Body: strings.Repeat("a", MaxBodyBytes+1), RequestID: "large"},
		{Action: "post", Body: "body", RequestID: ""},
	} {
		if _, err := s.Handle(t.Context(), "public", a, r); err == nil {
			t.Fatalf("invalid request accepted: %s", r.Action)
		}
	}
	if err := Decode(strings.NewReader(`{"Action":"post","Author":"admin"}`), new(Request)); err == nil {
		t.Fatal("caller could choose an author")
	}
	if _, err := Open(t.Context(), Config{Directory: "relative", Namespace: "test"}); err == nil {
		t.Fatal("relative database path accepted")
	}
}

func TestConcurrentWritersCommitOnce(t *testing.T) {
	s, cfg := testStore(t)
	other, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	var wg sync.WaitGroup
	errors := make(chan error, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			store := s
			if i%2 == 1 {
				store = other
			}
			_, err := store.Handle(t.Context(), "project", Actor{Name: "agent", Kind: "identity"}, Request{Action: "post", Body: fmt.Sprint("message ", i), RequestID: fmt.Sprint("request-", i)})
			errors <- err
		}()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	read, err := s.Handle(t.Context(), "project", Actor{Name: "agent", Kind: "identity"}, Request{Action: "messages", Limit: 100})
	if err != nil || len(read.Messages) != 20 || read.NextCursor != 20 {
		t.Fatalf("concurrent messages lost: %d, %v", len(read.Messages), err)
	}
	var journal string
	var synchronous, foreignKeys int
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("PRAGMA synchronous").Scan(&synchronous); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if journal != "wal" || synchronous != 2 || foreignKeys != 1 {
		t.Fatal("durability or foreign-key enforcement is disabled")
	}
}

func TestBoardRefusesUnknownSchema(t *testing.T) {
	s, cfg := testStore(t)
	if _, err := s.db.Exec("PRAGMA user_version=99"); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if next, err := Open(t.Context(), cfg); err == nil {
		_ = next.Close()
		t.Fatal("unknown schema was migrated implicitly")
	}
}

func TestDecodeRequestByteLimit(t *testing.T) {
	request := `{"Action":"messages"}`
	for _, size := range []int{MaxRequestBytes - 1, MaxRequestBytes, MaxRequestBytes + 1, MaxRequestBytes + 4096} {
		data := request + strings.Repeat(" ", size-len(request))
		err := Decode(strings.NewReader(data), new(Request))
		if (err == nil) != (size <= MaxRequestBytes) {
			t.Fatalf("%d bytes: %v", size, err)
		}
	}
	hidden := request + strings.Repeat(" ", MaxRequestBytes-len(request)) + `{}`
	if err := Decode(strings.NewReader(hidden), new(Request)); err == nil {
		t.Fatal("trailing JSON beyond limit accepted")
	}
	for _, data := range []string{request + `{}`, `{"Unknown":true}`, ""} {
		if err := Decode(strings.NewReader(data), new(Request)); err == nil {
			t.Fatal("invalid JSON accepted")
		}
	}
}

func TestRepeatedReadsDoNotWrite(t *testing.T) {
	s, _ := testStore(t)
	alice := Actor{Name: "alice", Kind: "identity"}
	changes := func() int {
		t.Helper()
		var total int
		if err := s.db.QueryRow("SELECT total_changes()").Scan(&total); err != nil {
			t.Fatal(err)
		}
		return total
	}
	// A fresh project still gets its default channel, without a post.
	before := changes()
	state, err := s.Handle(t.Context(), "fresh", alice, Request{Action: "state"})
	if err != nil || len(state.Channels) != 1 || state.Channels[0].Name != "general" {
		t.Fatalf("fresh project: %+v %v", state, err)
	}
	if first := changes(); first != before+1 {
		t.Fatalf("fresh project made %d changes, want one inserted channel", first-before)
	}
	for range 5 {
		for _, action := range []string{"messages", "channels", "state"} {
			if _, err := s.Handle(t.Context(), "fresh", alice, Request{Action: action}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if repeated := changes(); repeated != before+1 {
		t.Fatalf("repeated reads made %d changes, want none", repeated-before-1)
	}
}
