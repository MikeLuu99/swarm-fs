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
	"encoding/json"
	"strings"
	"testing"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
)

func TestExecutionConfiguration(t *testing.T) {
	base := Config{Listen: "127.0.0.1:2222", HostKeyFile: "/host", WorkerExecutable: "/worker", MaxConnections: 4, MaxSessionSeconds: 60,
		Runner: sandbox.RunnerConfig{Type: "gvisor", Executable: "/runsc", CgroupParent: "/sys/fs/cgroup"}, Projects: map[string]sandbox.Policy{"acme": {}}}
	for _, mode := range []string{"valid", "disk limit", "bubblewrap", "lifetime", "concurrency", "missing project", "duplicate", "negative disk limit"} {
		t.Run(mode, func(t *testing.T) {
			cfg := base
			cfg.Execution = &ExecutionConfig{Projects: []string{"acme"}, MaxSeconds: 30, MaxConcurrent: 2}
			switch mode {
			case "disk limit":
				cfg.Execution.MaxRunBytes = 1 << 30
			case "negative disk limit":
				cfg.Execution.MaxRunBytes = -1
			case "bubblewrap":
				cfg.Runner.Type = "bubblewrap"
			case "lifetime":
				cfg.Execution.MaxSeconds = 61
			case "concurrency":
				cfg.Execution.MaxConcurrent = 5
			case "missing project":
				cfg.Execution.Projects = []string{"missing"}
			case "duplicate":
				cfg.Execution.Projects = []string{"acme", "acme"}
			}
			data, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			_, err = DecodeConfig(data)
			if (err == nil) != (mode == "valid" || mode == "disk limit") {
				t.Fatalf("validation: %v", err)
			}
		})
	}
}

func TestExecutionOutputAndSlots(t *testing.T) {
	var output outputBuffer
	data := strings.Repeat("x", protocol.MaxOutputBytes+17)
	n, err := output.Write([]byte(data))
	if err != nil || n != len(data) || output.Len() != protocol.MaxOutputBytes || !output.truncated {
		t.Fatal("unbounded output")
	}
	n, err = output.Write([]byte("again"))
	if err != nil || n != 5 || output.Len() != protocol.MaxOutputBytes {
		t.Fatal("truncation blocks output")
	}
	var slots executionSlots
	if !slots.acquire(1) || slots.acquire(1) {
		t.Fatal("capacity not enforced")
	}
	slots.release()
	if !slots.acquire(1) {
		t.Fatal("capacity not released")
	}
	slots.release()
}
