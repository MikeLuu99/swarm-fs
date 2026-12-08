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
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
)

func TestWorkerCgroupOverrideAcrossReload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "gateway.json")
	cfg := Config{Listen: "127.0.0.1:2222", HostKeyFile: "/host_key", WorkerExecutable: "/worker", MaxSessionSeconds: 60, MaxConnections: 1,
		Runner: sandbox.RunnerConfig{Type: "gvisor", Executable: "/runsc", CgroupParent: "/sys/fs/cgroup/original"}}
	write := func() {
		t.Helper()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write()
	s := Server{ConfigFile: file, CgroupParent: "/sys/fs/cgroup/delegated/anton-fs-tasks"}
	for i := 0; i < 2; i++ {
		actual, err := s.readConfig()
		if err != nil || actual.Runner.CgroupParent != s.CgroupParent {
			t.Fatalf("effective parent: %v %v", actual, err)
		}
		stored, err := ReadConfig(file)
		if err != nil || stored.Runner.CgroupParent != cfg.Runner.CgroupParent {
			t.Fatal("stored policy was changed")
		}
		cfg.Runner.CgroupParent = "/sys/fs/cgroup/changed-in-policy"
		write()
	}
	s.CgroupParent = "relative"
	if _, err := s.readConfig(); err == nil {
		t.Fatal("relative override accepted")
	}
	s.CgroupParent = ""
	actual, err := s.readConfig()
	if err != nil || actual.Runner.CgroupParent != cfg.Runner.CgroupParent {
		t.Fatal("default ignored configured parent")
	}
}

func FuzzProjectGrantIsolation(f *testing.F) {
	for relation := uint8(0); relation < 4; relation++ {
		f.Add(uint32(7), relation, false, true)
		f.Add(uint32(13), relation, true, false)
	}
	f.Fuzz(func(t *testing.T, id uint32, relation uint8, runs, writable bool) {
		name := fmt.Sprintf("shared-%x", id)
		source := filepath.Join("/volume/data", name)
		var private string
		switch relation % 4 {
		case 0:
			private = source
		case 1:
			private = filepath.Join(source, "nested")
		case 2:
			private = filepath.Dir(source)
		case 3:
			private = source + "-sibling"
		}
		first := sandbox.Policy{Root: "/volume/data", RunsRoot: "/volume/runs/first", RuntimeRoot: "/runtime",
			Roles: map[string][]sandbox.Grant{"member": {{Path: name, Target: "/project/data", Writable: writable}}}}
		second := sandbox.Policy{Root: "/volume/second-data", RunsRoot: "/volume/runs/second", RuntimeRoot: first.RuntimeRoot}
		if runs {
			second.RunsRoot = private
		} else {
			second.StateRoot = private
		}
		cfg := Config{Listen: "127.0.0.1:2222", HostKeyFile: "/host_key", WorkerExecutable: "/worker", MaxSessionSeconds: 60, MaxConnections: 1,
			Runner:   sandbox.RunnerConfig{Type: "gvisor", Executable: "/runsc", CgroupParent: "/sys/fs/cgroup"},
			Projects: map[string]sandbox.Policy{"first": first, "second": second}}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		_, err = (Server{}).decodeConfig(raw)
		if (err != nil) != (relation%4 != 3) {
			t.Fatalf("grant=%q private=%q write=%v error=%v", source, private, writable, err)
		}
	})
}
