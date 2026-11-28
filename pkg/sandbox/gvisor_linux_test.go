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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGVisorFailsClosed(t *testing.T) {
	p := testPolicy(t)
	s, _, err := p.Prepare("alice", []string{"/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	r := GVisorRunner{Executable: "/bin/echo", CgroupParent: p.RunsRoot}
	var out bytes.Buffer
	if err := r.Run(context.Background(), s, &out, &out); err == nil || out.Len() != 0 {
		t.Fatalf("ran without cgroup v2: %v %q", err, out.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Run(ctx, s, &out, &out); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	for _, name := range []string{".control", ".jfs.control"} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(s.Mounts[0].Source, name)
			if err := os.WriteFile(file, nil, 0600); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Remove(file) }()
			if err := r.Run(context.Background(), s, &out, &out); err == nil || !strings.Contains(err.Error(), "--no-internal") {
				t.Fatalf("exposed JuiceFS control accepted: %v", err)
			}
		})
	}
}

func TestGVisorOCI(t *testing.T) {
	p := testPolicy(t)
	s, _, err := p.Prepare("alice", []string{"/bin/sh", "-c", "echo test"})
	if err != nil {
		t.Fatal(err)
	}
	oci := gvisorSpec(s)
	if !oci.Root.Readonly || oci.Root.Path != s.RuntimeRoot || oci.Process.User.UID != 1000 || !oci.Process.NoNewPrivileges {
		t.Fatalf("unsafe process/root: %+v", oci)
	}
	caps := oci.Process.Capabilities
	if len(caps.Bounding)+len(caps.Effective)+len(caps.Permitted)+len(caps.Inheritable)+len(caps.Ambient) != 0 {
		t.Fatal("task received capabilities")
	}
	if len(oci.Linux.UIDMappings) != 1 || oci.Linux.UIDMappings[0].HostID != 1000 || oci.Linux.UIDMappings[0].ContainerID != 1000 {
		t.Fatal("private-directory ownership mapping changed")
	}
	for i, m := range s.Mounts {
		got := oci.Mounts[i+3]
		if got.Source != m.Source || got.Destination != m.Target {
			t.Fatal("grant changed")
		}
		want := "ro"
		if m.Writable {
			want = "rw"
		}
		if got.Options[1] != want {
			t.Fatalf("access changed: %+v", got)
		}
	}
	if oci.Process.Rlimits[1].Type != "RLIMIT_NPROC" || oci.Process.Rlimits[1].Hard != uint64(s.Limits.PIDs) {
		t.Fatal("guest process limit missing")
	}
	if oci.Linux.Seccomp == nil || oci.Linux.Seccomp.Syscalls[0].Names[0] != "unshare" {
		t.Fatal("namespace syscall restriction missing")
	}
	args := strings.Join(gvisorArgs("/trusted/bundle"), " ")
	for _, flag := range []string{"--network=none", "--platform=systrap", "--directfs=false", "--ignore-cgroups=true", "--overlay2=none", "--file-access-mounts=shared", "--gofer-network-namespace=new"} {
		if !strings.Contains(args, flag) {
			t.Fatalf("missing %s", flag)
		}
	}
}

// A separate controller process is necessary to test SIGKILL, where Go defers
// cannot perform cleanup. The worker manager must still reclaim empty cgroups.
func TestGVisorControllerHelper(t *testing.T) {
	file := os.Getenv("SWARM_GVISOR_HELPER")
	if file == "" {
		t.Skip("internal controller-death helper")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Runner RunnerConfig
		Spec   Spec
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Runner.Run(context.Background(), cfg.Spec, io.Discard, os.Stderr); err != nil {
		t.Fatal(err)
	}
}

func testGVisorControllerDeath(t *testing.T, p Policy, r RunnerConfig, group string) {
	spec, run, err := p.Prepare("alice", []string{"/bin/sh", "-c", `set -eu
while :; do echo alive >> /output/heartbeat; sleep .02; done`})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(struct {
		Runner RunnerConfig
		Spec   Spec
	}{r, spec})
	if err != nil {
		t.Fatal(err)
	}
	temp := t.TempDir()
	file := filepath.Join(temp, "controller.json")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestGVisorControllerHelper$")
	cmd.Env = []string{"SWARM_GVISOR_HELPER=" + file, "TMPDIR=" + temp, "PATH=/usr/local/bin:/usr/bin:/bin"}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stopped := false
	defer func() {
		if !stopped {
			_ = cmd.Process.Kill()
			if err := <-done; err == nil {
				t.Error("controller exited normally during forced cleanup")
			}
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	heartbeat := filepath.Join(run, "output/heartbeat")
	for {
		if info, err := os.Stat(heartbeat); err == nil && info.Size() > 0 {
			break
		}
		select {
		case err := <-done:
			stopped = true
			t.Fatalf("controller exited before ready: %v %s", err, out.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("controller did not become ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	groups, err := filepath.Glob(filepath.Join(group, "juicefs-task-*"))
	if err != nil || len(groups) != 1 {
		t.Fatalf("expected one task: %v %v", groups, err)
	}
	// Always reclaim this test's cgroup, including on failure; production's worker
	// manager has the same responsibility after an abrupt controller death.
	t.Cleanup(func() {
		stop, err := os.OpenFile(filepath.Join(groups[0], "cgroup.kill"), os.O_WRONLY, 0)
		if err != nil {
			t.Error(err)
			return
		}
		cg := cgroup{path: groups[0], stop: stop}
		if err := cg.close(); err != nil {
			t.Error(err)
		}
	})
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitErr := <-done
	stopped = true
	if waitErr == nil {
		t.Fatal("controller exited normally after SIGKILL")
	}
	deadline = time.Now().Add(3 * time.Second)
	for {
		events, err := os.ReadFile(filepath.Join(groups[0], "cgroup.events"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(events), "populated 0\n") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("runtime/task survived controller SIGKILL: %s", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	before, err := os.ReadFile(heartbeat)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	after, err := os.ReadFile(heartbeat)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("task survived controller death")
	}
}
