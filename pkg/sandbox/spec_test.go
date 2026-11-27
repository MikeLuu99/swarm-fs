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
