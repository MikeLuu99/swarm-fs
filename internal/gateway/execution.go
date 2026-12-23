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
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sync"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"golang.org/x/crypto/ssh"
)

type executionSlots struct {
	sync.Mutex
	active int
}

func (s *executionSlots) acquire(maximum int) bool {
	s.Lock()
	defer s.Unlock()
	if s.active >= maximum {
		return false
	}
	s.active++
	return true
}

func (s *executionSlots) release() {
	s.Lock()
	defer s.Unlock()
	s.active--
}

type outputBuffer struct {
	bytes.Buffer
	truncated bool
}

func (b *outputBuffer) Write(p []byte) (int, error) {
	n := len(p)
	keep := min(n, protocol.MaxOutputBytes-b.Len())
	_, _ = b.Buffer.Write(p[:keep])
	b.truncated = b.truncated || keep < n
	return n, nil
}

func (s Server) execute(ctx context.Context, a access, key ssh.PublicKey, ch ssh.Channel) {
	result := protocol.RunResult{ExitCode: -1, Outcome: protocol.RunNotStarted}
	defer func() {
		err := json.NewEncoder(ch).Encode(result)
		sendExit(ch, err)
	}()
	// Bound body decoding independently of the requested execution duration.
	bodyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	stop := context.AfterFunc(bodyCtx, func() { _ = ch.Close() })
	var request protocol.RunRequest
	err := protocol.Decode(ch, &request, protocol.MaxBoardRequestBytes)
	stopped := stop()
	cancel()
	if err != nil || !stopped || ctx.Err() != nil {
		result.Code, result.Error = "invalid_argument", "invalid or expired execution request"
		return
	}
	cfg, err := s.sessionConfig(a, key)
	if err != nil || cfg.executionFor(a) != a.execution {
		result.Code, result.Error = "permission_denied", "execution authorization changed; reconnect"
		return
	}
	if request.Trace != nil {
		finish, code := s.traceExecution(ctx, *request.Trace, a, key, cfg)
		if code != "" {
			result.Code, result.Error = "trace_"+code, "could not record execution admission"
			if code == "duplicate_execution" || code == "unavailable" {
				result.Outcome = protocol.RunUnknown
			}
			return
		}
		if finish != nil {
			defer func() { finish(result) }()
		}
	}
	e := a.execution
	if e.maxSeconds == 0 {
		result.Code, result.Error = "execution_disabled", "execution is not enabled for this identity in this project"
		return
	}
	if len(request.Command) == 0 || !path.IsAbs(request.Command[0]) || request.TimeoutSeconds < 0 || request.TimeoutSeconds > e.maxSeconds {
		result.Code, result.Error = "invalid_argument", "command and duration must satisfy the execution policy"
		return
	}
	if s.executions == nil || !s.executions.acquire(e.maxConcurrent) {
		result.Code, result.Error = "busy", "execution capacity is busy; request was not queued"
		return
	}
	defer s.executions.release()
	seconds := request.TimeoutSeconds
	if seconds == 0 {
		seconds = e.maxSeconds
	}
	runCtx, cancelRun := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancelRun()
	spec, dir, err := a.policy.Prepare(a.user, request.Command)
	if dir != "" {
		result.RunID = filepath.Base(dir)
		s.runs.add(dir)
		defer s.runs.remove(dir)
	}
	if err != nil {
		s.Log.Printf("execution preparation failed user=%s project=%s run=%s: %v", a.user, a.project, dir, err)
		result.Code, result.Error = "setup_failed", "execution setup failed"
		return
	}
	// Prepare can touch storage. Recheck immediately before starting native code.
	cfg, err = s.sessionConfig(a, key)
	if err != nil || cfg.executionFor(a) != a.execution {
		result.Code, result.Error = "permission_denied", "execution authorization changed before startup"
		return
	}
	if runCtx.Err() != nil {
		result.Code, result.Error = "cancelled", "execution cancelled before startup"
		return
	}
	var cancelQuota context.CancelCauseFunc
	if cfg.Execution.MaxRunBytes > 0 {
		// The disk limit is measured by the gateway, outside the sandbox.
		runCtx, cancelQuota = context.WithCancelCause(runCtx)
		defer cancelQuota(nil)
		go s.watchRunDisk(runCtx, cancelQuota, dir, cfg.Execution.MaxRunBytes)
	}
	var stdout, stderr outputBuffer
	s.Log.Printf("execution started user=%s project=%s run=%s", a.user, a.project, dir)
	err = cfg.Runner.Run(runCtx, spec, &stdout, &stderr)
	result.Stdout, result.Stderr = stdout.String(), stderr.String()
	result.Truncated = stdout.truncated || stderr.truncated
	if err == nil {
		result.ExitCode = 0
		result.Outcome = protocol.RunFinished
	} else {
		result.Outcome = protocol.RunUnknown
		result.Code, result.Error = "execution_failed", "sandbox execution failed"
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			result.ExitCode = exit.ExitCode()
		}
		if errors.Is(context.Cause(runCtx), errRunQuota) {
			result.Code, result.Error = "disk_limit_exceeded", "execution passed its disk limit and was stopped"
		} else if runCtx.Err() != nil {
			result.Code, result.Error = "cancelled", "execution cancelled or deadline expired"
		}
		s.Log.Printf("execution ended user=%s project=%s run=%s: %v", a.user, a.project, dir, err)
	}
}

var errRunQuota = errors.New("run directory passed the execution disk limit")

// runDiskInterval is how often a running execution's /work and /output are
// measured. A fast writer can pass the limit between scans.
const runDiskInterval = time.Second

// watchRunDisk stops an execution once its run directory exceeds limit. An
// unreadable run directory cannot be measured and also stops the execution.
func (s Server) watchRunDisk(ctx context.Context, cancel context.CancelCauseFunc, dir string, limit int64) {
	for {
		used, err := runDiskUsage(ctx, dir, limit)
		if ctx.Err() != nil {
			return // The execution ended during the measurement.
		}
		if err != nil || used > limit {
			s.Log.Printf("execution stopped by disk limit run=%s used=%d limit=%d: %v", dir, used, limit, err)
			cancel(errRunQuota)
			return
		}
		timer := time.NewTimer(runDiskInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// runDiskUsage sums regular file sizes below a run directory without
// following symlinks. It returns once the usage is known to exceed limit.
func runDiskUsage(ctx context.Context, dir string, limit int64) (int64, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	return diskUsage(ctx, root, ".", 0, limit)
}

func diskUsage(ctx context.Context, root *os.Root, name string, used int64, limit int64) (int64, error) {
	folder, err := root.Open(name)
	if err != nil {
		return used, err
	}
	defer func() { _ = folder.Close() }()
	for {
		if err := ctx.Err(); err != nil {
			return used, err
		}
		// Read in chunks so a large directory cannot grow gateway memory.
		entries, readErr := folder.ReadDir(256)
		for _, entry := range entries {
			info, err := entry.Info()
			if err != nil {
				return used, err
			}
			if info.Mode().IsRegular() {
				used += info.Size()
			} else if info.IsDir() {
				if used, err = diskUsage(ctx, root, filepath.Join(name, entry.Name()), used, limit); err != nil {
					return used, err
				}
			}
			if used > limit {
				return used, nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return used, nil
			}
			return used, readErr
		}
	}
}

// Keep writers local to an execution; no guest output can block on a slow client.
var _ io.Writer = (*outputBuffer)(nil)
