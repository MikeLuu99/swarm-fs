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
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// runRetentionInterval is how often the gateway looks for expired runs.
const runRetentionInterval = time.Minute

// runDirs lists the run directories that executions still use.
type runDirs struct {
	sync.Mutex
	active map[string]bool
}

func (r *runDirs) add(dir string) {
	r.Lock()
	defer r.Unlock()
	if r.active == nil {
		r.active = make(map[string]bool)
	}
	r.active[dir] = true
}

func (r *runDirs) remove(dir string) {
	r.Lock()
	defer r.Unlock()
	delete(r.active, dir)
}

func (r *runDirs) contains(dir string) bool {
	r.Lock()
	defer r.Unlock()
	return r.active[dir]
}

func (s Server) expireRunsLoop(ctx context.Context) {
	s.expireRuns(time.Now())
	ticker := time.NewTicker(runRetentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.expireRuns(now)
		}
	}
}

// expireRuns removes finished run directories older than the configured
// retention. A run cannot outlive its session and validation requires a longer
// retention, so an expired directory belongs to a finished run; the active set
// also keeps a run that is still being torn down. Only run-* directories are
// removed, without following symlinks. An unreadable configuration or run root
// keeps every run.
func (s Server) expireRuns(now time.Time) {
	cfg, err := s.readConfig()
	if err != nil || cfg.RunRetentionSeconds == 0 {
		return
	}
	retention := time.Duration(cfg.RunRetentionSeconds) * time.Second
	for project, policy := range cfg.Projects {
		if err := s.expireProjectRuns(now, retention, project, policy.RunsRoot); err != nil {
			s.Log.Printf("run retention skipped project=%s: %v", project, err)
		}
	}
}

func (s Server) expireProjectRuns(now time.Time, retention time.Duration, project, runsRoot string) error {
	root, err := os.OpenRoot(runsRoot)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	folder, err := root.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	for {
		// Page so a run root with many stale runs cannot grow gateway memory.
		entries, readErr := folder.ReadDir(256)
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), "run-") {
				continue
			}
			info, err := root.Lstat(entry.Name())
			if err != nil || !info.IsDir() {
				continue
			}
			dir := filepath.Join(runsRoot, entry.Name())
			if now.Sub(info.ModTime()) < retention || s.runs.contains(dir) {
				continue
			}
			if err := root.RemoveAll(entry.Name()); err != nil {
				s.Log.Printf("run retention failed project=%s run=%s: %v", project, dir, err)
				continue
			}
			s.Log.Printf("run retention removed project=%s run=%s", project, dir)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}
