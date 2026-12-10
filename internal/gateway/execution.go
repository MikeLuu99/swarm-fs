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
		if runCtx.Err() != nil {
			result.Code, result.Error = "cancelled", "execution cancelled or deadline expired"
		}
		s.Log.Printf("execution ended user=%s project=%s run=%s: %v", a.user, a.project, dir, err)
	}
}

// Keep writers local to an execution; no guest output can block on a slow client.
var _ io.Writer = (*outputBuffer)(nil)
