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
	"context"
	"fmt"
	"path/filepath"
	"testing"
)

func benchmarkStore(b *testing.B) *Store {
	b.Helper()
	cfg := Config{Directory: filepath.Join(b.TempDir(), "board"), Namespace: "benchmark"}
	s, err := Open(context.Background(), cfg)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := s.Close(); err != nil {
			b.Error(err)
		}
	})
	alice := Actor{Name: "alice", Kind: "identity"}
	for i := range 50 {
		if _, err := s.Handle(context.Background(), "bench", alice, Request{Action: "post", Body: "A short status update for the project.", RequestID: fmt.Sprint(i)}); err != nil {
			b.Fatal(err)
		}
	}
	return s
}

// BenchmarkBoardRead lists the newest messages after a cursor.
func BenchmarkBoardRead(b *testing.B) {
	s := benchmarkStore(b)
	ctx, alice := context.Background(), Actor{Name: "alice", Kind: "identity"}
	b.ResetTimer()
	for b.Loop() {
		if _, err := s.Handle(ctx, "bench", alice, Request{Action: "messages", After: 25, Limit: 50}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkBoardWaitPoll is one poll of a wait on an idle board. The service
// repeats it every 200 ms until a message arrives or the wait expires.
func BenchmarkBoardWaitPoll(b *testing.B) {
	s := benchmarkStore(b)
	ctx, alice := context.Background(), Actor{Name: "alice", Kind: "identity"}
	b.ResetTimer()
	for b.Loop() {
		if _, err := s.Handle(ctx, "bench", alice, Request{Action: "messages", After: 50, Limit: 50}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkBoardState reads messages and channels together.
func BenchmarkBoardState(b *testing.B) {
	s := benchmarkStore(b)
	ctx, alice := context.Background(), Actor{Name: "alice", Kind: "identity"}
	b.ResetTimer()
	for b.Loop() {
		if _, err := s.Handle(ctx, "bench", alice, Request{Action: "state"}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkBoardPost writes one message, for contrast with the reads.
func BenchmarkBoardPost(b *testing.B) {
	s := benchmarkStore(b)
	ctx, alice := context.Background(), Actor{Name: "alice", Kind: "identity"}
	b.ResetTimer()
	for i := range b.N {
		if _, err := s.Handle(ctx, "bench", alice, Request{Action: "post", Body: "A short status update for the project.", RequestID: fmt.Sprint(b.N, "-", i)}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkBoardOpen opens and closes the store. The board service does this
// for every request, so this is the fixed cost of one request before its work.
func BenchmarkBoardOpen(b *testing.B) {
	cfg := Config{Directory: filepath.Join(b.TempDir(), "board"), Namespace: "benchmark"}
	b.ResetTimer()
	for b.Loop() {
		s, err := Open(context.Background(), cfg)
		if err != nil {
			b.Fatal(err)
		}
		if err := s.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
