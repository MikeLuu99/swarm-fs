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
	for _, mode := range []string{"valid", "disk limit", "project concurrency", "bubblewrap", "lifetime", "concurrency", "project concurrency above global", "missing project", "duplicate", "negative disk limit"} {
		t.Run(mode, func(t *testing.T) {
			cfg := base
			cfg.Execution = &ExecutionConfig{Projects: []string{"acme"}, MaxSeconds: 30, MaxConcurrent: 2}
			switch mode {
			case "disk limit":
				cfg.Execution.MaxRunBytes = 1 << 30
			case "project concurrency":
				cfg.Execution.MaxConcurrentPerProject = 1
			case "project concurrency above global":
				cfg.Execution.MaxConcurrentPerProject = 3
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
			if (err == nil) != (mode == "valid" || mode == "disk limit" || mode == "project concurrency") {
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
	// Two projects share a global cap of two, with at most one execution each.
	if !slots.acquire("acme", 2, 1) || slots.acquire("acme", 2, 1) {
		t.Fatal("per-project capacity not enforced")
	}
	if !slots.acquire("other", 2, 1) || slots.acquire("third", 2, 1) {
		t.Fatal("global capacity not enforced")
	}
	slots.release("acme")
	if !slots.acquire("acme", 2, 1) || slots.acquire("third", 2, 1) {
		t.Fatal("released capacity did not return to its own project")
	}
	// Without a per-project cap, one project may use the whole global cap.
	slots.release("acme")
	slots.release("other")
	for range 2 {
		if !slots.acquire("acme", 2, 0) {
			t.Fatal("global capacity not released")
		}
	}
	if slots.acquire("acme", 2, 0) {
		t.Fatal("execution exceeded the global cap")
	}
}

func TestIdentityConnectionSlots(t *testing.T) {
	var slots identitySlots
	for range 2 {
		if !slots.acquire("alice", 0) {
			t.Fatal("an unlimited identity was refused")
		}
	}
	slots.release("alice")
	slots.release("alice")
	// Counting is symmetric, so unlimited connections never go negative.
	if !slots.acquire("alice", 1) || slots.acquire("alice", 1) || !slots.acquire("bob", 1) || !slots.acquire("bob", 0) {
		t.Fatal("identity connection limit not enforced")
	}
	slots.release("alice")
	slots.release("alice")
	slots.release("bob")
	slots.release("bob")
	slots.Lock()
	defer slots.Unlock()
	if len(slots.active) != 0 {
		t.Fatalf("released identities remain counted: %v", slots.active)
	}
}

func FuzzSharedCapacity(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 1, 2, 3, 0}, true)
	f.Add([]byte{1, 1, 1, 1, 3, 0}, false)
	f.Fuzz(func(t *testing.T, operations []byte, capEnabled bool) {
		const totalLimit = 3
		groupLimit := 0
		if capEnabled {
			groupLimit = 2
		}
		var runs executionSlots
		var connections identitySlots
		var running, connected [2]int
		names := [2]string{"first", "second"}
		for _, operation := range operations[:min(len(operations), 128)] {
			group := int(operation & 1)
			name := names[group]
			if operation&2 != 0 {
				if running[group] > 0 {
					runs.release(name)
					running[group]--
				}
				if connected[group] > 0 {
					connections.release(name)
					connected[group]--
				}
			} else {
				wantRun := running[0]+running[1] < totalLimit && (groupLimit == 0 || running[group] < groupLimit)
				if runs.acquire(name, totalLimit, groupLimit) != wantRun {
					t.Fatalf("execution admission for %s with counts %v", name, running)
				}
				if wantRun {
					running[group]++
				}
				wantConnection := groupLimit == 0 || connected[group] < groupLimit
				if connections.acquire(name, groupLimit) != wantConnection {
					t.Fatalf("connection admission for %s with counts %v", name, connected)
				}
				if wantConnection {
					connected[group]++
				}
			}
			if runs.active != running[0]+running[1] || runs.projects[name] != running[group] ||
				connections.active[name] != connected[group] {
				t.Fatal("capacity accounting differs from admitted operations")
			}
		}
	})
}
