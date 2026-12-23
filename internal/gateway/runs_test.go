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

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
)

func TestRunRetentionRemovesOnlyExpiredFinishedRuns(t *testing.T) {
	runs := filepath.Join(t.TempDir(), "runs")
	for _, name := range []string{"run-expired", "run-fresh", "run-active"} {
		if err := os.MkdirAll(filepath.Join(runs, name, "work"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(runs, "run-file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runs, "notes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-48 * time.Hour)
	for _, name := range []string{"run-expired", "run-active", "run-file", "notes"} {
		if err := os.Chtimes(filepath.Join(runs, name), expired, expired); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "gateway.json")
	cfg := Config{Listen: "127.0.0.1:2222", HostKeyFile: "/host", WorkerExecutable: "/worker", MaxSessionSeconds: 60, MaxConnections: 1,
		RunRetentionSeconds: 3600, Runner: sandbox.RunnerConfig{Executable: "/bwrap", CgroupParent: "/sys/fs/cgroup"},
		Projects: map[string]sandbox.Policy{"acme": {RunsRoot: runs}, "unused": {RunsRoot: runs + "-missing"}}}
	save := func() {
		t.Helper()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save()
	var logged bytes.Buffer
	s := Server{ConfigFile: file, runs: &runDirs{}, Log: log.New(&logged, "", 0)}
	s.runs.add(filepath.Join(runs, "run-active"))
	remaining := func() []string {
		t.Helper()
		entries, err := os.ReadDir(runs)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		slices.Sort(names)
		return names
	}
	// An expired age is not enough while an execution still uses the run.
	s.expireRuns(time.Now())
	if got := remaining(); !slices.Equal(got, []string{"notes", "run-active", "run-file", "run-fresh"}) {
		t.Fatalf("active or unrelated entries removed: %v\n%s", got, logged.String())
	}
	s.runs.remove(filepath.Join(runs, "run-active"))
	s.expireRuns(time.Now())
	if got := remaining(); !slices.Equal(got, []string{"notes", "run-file", "run-fresh"}) {
		t.Fatalf("expired run retained: %v", got)
	}
	// Without retention, or with an unreadable policy, nothing is removed.
	if err := os.Chtimes(filepath.Join(runs, "run-fresh"), expired, expired); err != nil {
		t.Fatal(err)
	}
	cfg.RunRetentionSeconds = 0
	save()
	s.expireRuns(time.Now())
	if got := remaining(); !slices.Equal(got, []string{"notes", "run-file", "run-fresh"}) {
		t.Fatalf("runs removed without retention: %v", got)
	}
	cfg.RunRetentionSeconds = int(math.MaxInt64/int64(time.Second)) + 1
	save()
	s.expireRuns(time.Now())
	if got := remaining(); !slices.Contains(got, "run-fresh") {
		t.Fatalf("retention overflow removed a run: %v", got)
	}
	cfg.RunRetentionSeconds = 3600
	if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	s.expireRuns(time.Now())
	if got := remaining(); !slices.Equal(got, []string{"notes", "run-file", "run-fresh"}) {
		t.Fatalf("runs removed under an invalid policy: %v", got)
	}
	if !bytes.Contains(logged.Bytes(), []byte("run retention skipped project=unused")) {
		t.Fatalf("missing run root was not reported: %s", logged.String())
	}
}

func TestRunDiskUsageMeasuresFilesWithoutFollowingLinks(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	for _, folder := range []string{"work", "output/nested"} {
		if err := os.MkdirAll(filepath.Join(dir, folder), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, size := range map[string]int{"work/a": 100, "output/nested/b": 300} {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(outside, "large"), make([]byte, 5000), 0600); err != nil {
		t.Fatal(err)
	}
	// Links to a large file and to a directory already counted must add nothing.
	for _, link := range []struct{ name, target string }{{"work/link", filepath.Join(outside, "large")}, {"work/dirlink", filepath.Join(dir, "output")}} {
		if err := os.Symlink(link.target, filepath.Join(dir, link.name)); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	if used, err := runDiskUsage(ctx, dir, 1<<20); err != nil || used != 400 {
		t.Fatalf("usage=%d err=%v, want 400", used, err)
	}
	if used, err := runDiskUsage(ctx, dir, 150); err != nil || used <= 150 || used > 400 {
		t.Fatalf("oversized usage=%d err=%v, want a total above 150 and at most 400", used, err)
	}
	if _, err := runDiskUsage(ctx, filepath.Join(dir, "missing"), 1<<20); err == nil {
		t.Fatal("missing run directory was measured")
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads directories without permission bits")
	}
	if err := os.Chmod(filepath.Join(dir, "output/nested"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "output/nested"), 0700) })
	if _, err := runDiskUsage(ctx, dir, 1<<20); err == nil {
		t.Fatal("unreadable run directory was reported as measured")
	}
}

func TestWatchRunDiskStopsExecutionOverLimit(t *testing.T) {
	s := Server{Log: log.New(io.Discard, "", 0)}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "output"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "output/large"), make([]byte, 2048), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	go s.watchRunDisk(ctx, cancel, dir, 1024)
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("execution over its disk limit kept running")
	}
	if !errors.Is(context.Cause(ctx), errRunQuota) {
		t.Fatalf("cause=%v, want the disk limit", context.Cause(ctx))
	}

	small := t.TempDir()
	if err := os.WriteFile(filepath.Join(small, "output"), make([]byte, 10), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancelCause(t.Context())
	defer cancel(nil)
	go s.watchRunDisk(ctx, cancel, small, 1024)
	// Outlive one measurement interval.
	select {
	case <-ctx.Done():
		t.Fatalf("execution within its disk limit stopped: %v", context.Cause(ctx))
	case <-time.After(runDiskInterval + 500*time.Millisecond):
	}
}

func FuzzRunRetention(f *testing.F) {
	f.Add(uint8(0))
	f.Add(uint8(15))
	f.Fuzz(func(t *testing.T, flags uint8) {
		root := t.TempDir()
		owned := flags&1 != 0
		isDir := flags&2 != 0
		old := flags&4 != 0
		active := flags&8 != 0
		name := "notes"
		if owned {
			name = "run-fixture"
		}
		path := filepath.Join(root, name)
		if isDir {
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		stamp := now
		if old {
			stamp = now.Add(-2 * time.Hour)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		server := Server{runs: &runDirs{}, Log: log.New(io.Discard, "", 0)}
		if active {
			server.runs.add(path)
		}
		if err := server.expireProjectRuns(now, time.Hour, "fixture", root); err != nil {
			t.Fatal(err)
		}
		_, err := os.Lstat(path)
		if owned && isDir && old && !active {
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expired run remained: %v", err)
			}
		} else if err != nil {
			t.Fatalf("retained entry unavailable: %v", err)
		}
	})
}
