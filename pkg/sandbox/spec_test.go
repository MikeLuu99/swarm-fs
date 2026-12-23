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

package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func testPolicy(t *testing.T) Policy {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"data/memory", "data/frontend", "data/backend", "runs",
		"runtime/bin", "runtime/proc", "runtime/dev", "runtime/tmp", "runtime/work", "runtime/output",
		"runtime/memory", "runtime/project/frontend", "runtime/project/backend"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return Policy{
		Root: filepath.Join(base, "data"), RunsRoot: filepath.Join(base, "runs"), RuntimeRoot: filepath.Join(base, "runtime"),
		Identity: Identity{UID: 1000, GID: 1000},
		Limits:   Limits{MemoryBytes: 64 << 20, PIDs: 32, CPUQuota: 50000},
		Roles: map[string][]Grant{
			"frontend": {{Path: "frontend", Target: "/project/frontend", Writable: true}, {Path: "memory", Target: "/memory"}},
			"reviewer": {{Path: "frontend", Target: "/project/frontend"}, {Path: "backend", Target: "/project/backend", Writable: true}},
		},
		Agents: map[string][]string{"alice": {"frontend"}, "bob": {"reviewer"}},
	}
}

func TestPolicy(t *testing.T) {
	p := testPolicy(t)
	a, runA, err := p.Prepare("alice", []string{"/bin/sh", "-c", "true"})
	if err != nil {
		t.Fatal(err)
	}
	b, runB, err := p.Prepare("bob", []string{"/bin/sh", "-c", "true"})
	if err != nil {
		t.Fatal(err)
	}
	if runA == runB || len(a.Mounts) != 4 || len(b.Mounts) != 4 || !a.Mounts[0].Writable || b.Mounts[0].Writable {
		t.Fatalf("wrong grants or reused run: %+v %+v", a, b)
	}
	for _, spec := range []Spec{a, b} {
		if err := spec.validate(true); err != nil {
			t.Fatal(err)
		}
		for _, m := range spec.Mounts[2:] {
			info, err := os.Stat(m.Source)
			if err != nil || info.Mode().Perm() != 0700 {
				t.Fatalf("run directory is not private: %v %v", info, err)
			}
		}
	}
	// Reusing the same grant via two roles is harmless and must be deduplicated.
	p.Agents["alice"] = []string{"frontend", "frontend"}
	if _, _, err := p.Prepare("alice", []string{"/bin/sh"}); err != nil {
		t.Fatal(err)
	}
}

// Each two-bit field describes the grant for one directory: absent, read-only,
// writable, or contradictory. Other agents' roles still exist in the policy.
func FuzzPolicyGrantAuthority(f *testing.F) {
	for _, seed := range [][2]uint8{{0, 6}, {6, 9}, {9, 6}, {5, 10}, {7, 5}, {13, 5}, {10, 10}} {
		f.Add(seed[0], seed[1])
	}
	f.Fuzz(func(t *testing.T, alice, bob uint8) {
		p := testPolicy(t)
		p.Roles = map[string][]Grant{}
		p.Agents = map[string][]string{}
		dirs := [2]string{"frontend", "backend"}
		for _, agent := range []struct {
			name string
			bits uint8
		}{{"alice", alice}, {"bob", bob}} {
			for i, dir := range dirs {
				for bit, mode := range []string{"read", "write"} {
					if agent.bits&(1<<(2*i+bit)) == 0 {
						continue
					}
					role := dir + "-" + mode
					p.Roles[role] = []Grant{{Path: dir, Target: "/project/" + dir, Writable: bit == 1}}
					p.Agents[agent.name] = append(p.Agents[agent.name], role)
				}
			}
		}

		spec, run, err := p.Prepare("alice", []string{"/bin/sh"})
		front, back := alice&3, (alice>>2)&3
		if front|back == 0 || front == 3 || back == 3 {
			if err == nil || run != "" || len(spec.Mounts) != 0 {
				t.Fatalf("invalid authority produced mounts or a run: %v %q %v", spec.Mounts, run, err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]Mount{
			"/work":   {Source: filepath.Join(run, "work"), Target: "/work", Writable: true},
			"/output": {Source: filepath.Join(run, "output"), Target: "/output", Writable: true},
		}
		for i, mode := range []uint8{front, back} {
			if mode != 0 {
				dir := dirs[i]
				target := "/project/" + dir
				want[target] = Mount{Source: filepath.Join(p.Root, dir), Target: target, Writable: mode == 2}
			}
		}
		for _, got := range spec.Mounts {
			expected, ok := want[got.Target]
			if !ok || got != expected {
				t.Fatalf("unexpected mount for alice (%04b; bob %04b): %+v", alice&15, bob&15, got)
			}
			delete(want, got.Target)
		}
		if len(want) != 0 {
			t.Fatalf("missing mounts: %+v", want)
		}
	})
}

func TestPolicyRejects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *Policy)
	}{
		{"unknown agent", func(t *testing.T, p *Policy) { delete(p.Agents, "alice") }},
		{"unknown role", func(t *testing.T, p *Policy) { p.Agents["alice"] = []string{"missing"} }},
		{"traversal", func(t *testing.T, p *Policy) { p.Roles["frontend"][0].Path = "../data/frontend" }},
		{"absolute path", func(t *testing.T, p *Policy) { p.Roles["frontend"][0].Path = "/etc" }},
		{"empty path", func(t *testing.T, p *Policy) { p.Roles["frontend"][0].Path = "" }},
		{"all data", func(t *testing.T, p *Policy) { p.Roles["frontend"][0].Path = "." }},
		{"reserved target", func(t *testing.T, p *Policy) { p.Roles["frontend"][0].Target = "/proc" }},
		{"target traversal", func(t *testing.T, p *Policy) { p.Roles["frontend"][0].Target = "/project/../work" }},
		{"writable memory", func(t *testing.T, p *Policy) { p.Roles["frontend"][1].Writable = true }},
		{"source alias", func(t *testing.T, p *Policy) { p.Roles["frontend"][1].Path = "frontend" }},
		{"target overlap", func(t *testing.T, p *Policy) { p.Roles["frontend"][1].Target = "/project" }},
		{"private runs", func(t *testing.T, p *Policy) { p.RunsRoot = filepath.Join(p.Root, "frontend") }},
		{"runtime data", func(t *testing.T, p *Policy) { p.RuntimeRoot = p.Root }},
		{"host root", func(t *testing.T, p *Policy) { p.Root = "/" }},
		{"no limits", func(t *testing.T, p *Policy) { p.Limits = Limits{} }},
		{"source symlink", func(t *testing.T, p *Policy) {
			if err := os.Symlink(filepath.Join(p.Root, "backend"), filepath.Join(p.Root, "link")); err != nil {
				t.Fatal(err)
			}
			p.Roles["frontend"][0].Path = "link"
		}},
		{"target symlink", func(t *testing.T, p *Policy) {
			if err := os.Symlink("/work", filepath.Join(p.RuntimeRoot, "project/link")); err != nil {
				t.Fatal(err)
			}
			p.Roles["frontend"][0].Target = "/project/link"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPolicy(t)
			tc.change(t, &p)
			if _, run, err := p.Prepare("alice", []string{"/bin/sh"}); err == nil || run != "" {
				t.Fatalf("invalid policy accepted: run=%q err=%v", run, err)
			}
		})
	}
}

func TestSpecRejects(t *testing.T) {
	p := testPolicy(t)
	s, _, err := p.Prepare("alice", []string{"/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Spec)
	}{
		{"implicit network", func(s *Spec) { s.Network = "" }},
		{"host network", func(s *Spec) { s.Network = "host" }},
		{"relative command", func(s *Spec) { s.Command = []string{"sh"} }},
		{"no command", func(s *Spec) { s.Command = nil }},
		{"NUL", func(s *Spec) { s.Command = []string{"/bin/sh", "\x00"} }},
		{"missing private mounts", func(s *Spec) { s.Mounts = s.Mounts[:2] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			copy := s
			tc.change(&copy)
			if err := copy.validate(true); err == nil {
				t.Fatal("invalid spec accepted")
			}
		})
	}
}

func TestPersistentAgentState(t *testing.T) {
	p := testPolicy(t)
	p.StateRoot = filepath.Join(filepath.Dir(p.Root), "state")
	for _, dir := range []string{p.StateRoot, filepath.Join(p.RuntimeRoot, "project/state")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	p.Agents["carol"] = p.Agents["alice"]
	stateSource := func(agent string) (string, string) {
		spec, run, err := p.Prepare(agent, []string{"/bin/sh"})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range spec.Mounts {
			if m.Target == "/project/state" {
				if !m.Writable {
					t.Fatal("state not writable")
				}
				return m.Source, run
			}
		}
		t.Fatal("missing state")
		return "", ""
	}
	// Even trusted policy mistakes must not turn the private state target into a shared grant.
	bad := p
	bad.Roles = map[string][]Grant{"bad": {{Path: "frontend", Target: "/project/state", Writable: true}}}
	bad.Agents = map[string][]string{"alice": {"bad"}}
	if _, _, err := bad.Prepare("alice", []string{"/bin/sh"}); err == nil {
		t.Fatal("state target override accepted")
	}
	p.Agents["../escape"] = p.Agents["alice"]
	if _, _, err := p.Prepare("../escape", []string{"/bin/sh"}); err == nil {
		t.Fatal("state identity traversal accepted")
	}
	first, run1 := stateSource("alice")
	if err := os.WriteFile(filepath.Join(first, "MEMORY.md"), []byte("resume-checkpoint"), 0600); err != nil {
		t.Fatal(err)
	}
	again, run2 := stateSource("alice")
	other, _ := stateSource("carol")
	if first != again || first == other || run1 == run2 {
		t.Fatal("state identity or run isolation failed")
	}
	if err := os.RemoveAll(run1); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(again, "MEMORY.md")); err != nil || string(data) != "resume-checkpoint" {
		t.Fatalf("checkpoint lost: %v", err)
	}
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(first, other); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Prepare("carol", []string{"/bin/sh"}); err == nil {
		t.Fatal("symlink state accepted")
	}
	p.StateRoot = p.Root
	if _, _, err := p.Prepare("alice", []string{"/bin/sh"}); err == nil {
		t.Fatal("shared state root accepted")
	}
}

func TestPrepareWorkerAllocatesNoRun(t *testing.T) {
	p := testPolicy(t)
	p.StateRoot = filepath.Join(filepath.Dir(p.Root), "state")
	for _, dir := range []string{p.StateRoot, filepath.Join(p.RuntimeRoot, "project/state")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	command := []string{"/usr/local/bin/anton-fs", "sftp-worker", ".", "frontend"}
	worker, err := p.PrepareWorker("alice", command)
	if err != nil {
		t.Fatal(err)
	}
	var targets []string
	for _, mount := range worker.Mounts {
		targets = append(targets, mount.Target)
	}
	// Grants and private state stay; only the per-run workspace is absent.
	if !slices.Equal(targets, []string{"/project/frontend", "/memory", "/project/state"}) || !worker.Mounts[0].Writable ||
		!slices.Equal(worker.Command, command) || worker.Identity != p.Identity || worker.Limits != p.Limits {
		t.Fatalf("wrong worker view: %+v", worker)
	}
	if err := worker.validate(false); err != nil {
		t.Fatalf("worker view rejected: %v", err)
	}
	if err := worker.validate(true); err == nil {
		t.Fatal("a view without run directories was accepted as a task")
	}
	if runs, err := os.ReadDir(p.RunsRoot); err != nil || len(runs) != 0 {
		t.Fatalf("worker preparation allocated a run: %v %v", runs, err)
	}
	task, run, err := p.Prepare("alice", []string{"/bin/sh"})
	if err != nil || run == "" || task.validate(true) != nil {
		t.Fatalf("task preparation lost its run directories: %v", err)
	}
}

func TestExistingAgentStatePermissions(t *testing.T) {
	for _, mode := range []os.FileMode{0700, 0755, 0770, 0711} {
		t.Run(mode.String(), func(t *testing.T) {
			p := testPolicy(t)
			p.StateRoot = filepath.Join(filepath.Dir(p.Root), "state")
			state := filepath.Join(p.StateRoot, "alice")
			if err := os.MkdirAll(state, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(state, mode); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(p.RuntimeRoot, "project/state"), 0755); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(state, "checkpoint")
			if err := os.WriteFile(marker, []byte("preserve"), 0600); err != nil {
				t.Fatal(err)
			}
			_, _, err := p.Prepare("alice", []string{"/bin/sh"})
			if (err == nil) != (mode == 0700) {
				t.Fatalf("mode %o: %v", mode, err)
			}
			info, err := os.Stat(state)
			if err != nil || info.Mode().Perm() != mode {
				t.Fatal("existing permissions changed")
			}
			if data, err := os.ReadFile(marker); err != nil || string(data) != "preserve" {
				t.Fatal("checkpoint changed")
			}
			runs, err := os.ReadDir(p.RunsRoot)
			if err != nil || (mode != 0700 && len(runs) != 0) {
				t.Fatal("unsafe state created a run")
			}
		})
	}
}

func TestAgentStateRejectsForeignOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("changing ownership requires root")
	}
	state := t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(state, 12345, -1); err != nil {
		t.Fatal(err)
	}
	if err := privateStateDirectory(state); err == nil {
		t.Fatal("foreign-owned state accepted")
	}
}
