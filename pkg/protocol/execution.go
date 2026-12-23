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

package protocol

// Request contains guest arguments only. Identity, mounts, runtime, networking,
// and resource limits always come from the trusted controller.
type RunRequest struct {
	Command        []string
	TimeoutSeconds int
	Trace          *TraceLink `json:",omitempty"`
}

const MaxOutputBytes = 1 << 20

const (
	RunNotStarted = "not_started"
	RunFinished   = "finished"
	RunUnknown    = "unknown"
)

// Result is returned after the sandbox and its descendants have stopped.
// Output is bounded text; use project files for binary or large artifacts.
type RunResult struct {
	RunID     string
	Stdout    string
	Stderr    string
	Truncated bool
	ExitCode  int
	Error     string `json:",omitempty"`
	Code      string `json:"code,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
}
