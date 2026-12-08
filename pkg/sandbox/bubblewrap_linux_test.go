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
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestBubblewrapFailsClosed(t *testing.T) {
	p := testPolicy(t)
	s, _, err := p.Prepare("alice", []string{"/bin/sh"})
	if err != nil {
		t.Fatal(err)
	}
	r := BubblewrapRunner{Executable: "/bin/echo", CgroupParent: p.RunsRoot}
	var out bytes.Buffer
	if err := r.Run(context.Background(), s, &out, &out); err == nil || out.Len() != 0 {
		t.Fatalf("ran without cgroup v2: %v %q", err, out.String())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Run(ctx, s, &out, &out); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled context: %v", err)
	}
	missing := filepath.Join(p.RunsRoot, "memory.max")
	if err := writeControl(missing, "1"); err == nil {
		t.Fatal("missing controller accepted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("writeControl created a regular file")
	}
	for _, name := range []string{".control", ".jfs.control"} {
		t.Run(name, func(t *testing.T) {
			p := testPolicy(t)
			s, _, err := p.Prepare("alice", []string{"/bin/sh"})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(s.Mounts[0].Source, name), nil, 0600); err != nil {
				t.Fatal(err)
			}
			fd, err := openMountSource(s.Mounts[0].Source)
			if err == nil {
				_ = unix.Close(fd)
			}
			if err == nil || !strings.Contains(err.Error(), "--no-internal") {
				t.Fatalf("exposed control file accepted or wrong error: %v", err)
			}
		})
	}
}

func TestSandboxStagedMountIdentity(t *testing.T) {
	if os.Getenv("SANDBOX_INTEGRATION") != "1" {
		t.Skip("requires a privileged Linux worker")
	}
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	mounts, cleanup, err := stageMounts([]Mount{{Source: source, Target: "/work"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cleanup(); err != nil {
			t.Error(err)
		}
	})
	if err := os.Rename(source, filepath.Join(root, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	pinned, err := os.Stat(mounts[0].Source)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, pinned) {
		t.Fatal("staging changed directory identity after rename")
	}
}

func TestSandboxCgroupKillFallback(t *testing.T) {
	if os.Getenv("SANDBOX_INTEGRATION") != "1" {
		t.Skip("requires a delegated Linux cgroup")
	}
	parent, err := os.MkdirTemp(os.Getenv("SANDBOX_CGROUP_PARENT"), "swarm-kill-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(parent); err != nil {
			t.Error(err)
		}
	})
	if err := writeControl(filepath.Join(parent, "cgroup.subtree_control"), "+cpu +memory +pids"); err != nil {
		t.Fatal(err)
	}
	cg, err := newCgroup(parent, testPolicy(t).Limits)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cg.close(); err != nil {
			t.Error(err)
		}
	})
	readOnly, err := os.Open(filepath.Join(cg.path, "cgroup.events"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cg.stop.Close(); err != nil {
		_ = readOnly.Close()
		t.Fatal(err)
	}
	cg.stop = readOnly
	done := make(chan error, 2)
	for range 2 {
		cmd := exec.Command("/bin/sleep", "60")
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(cg.dir.Fd())}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		go func() { done <- cmd.Wait() }()
	}
	if err := cg.kill(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case err := <-done:
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("expected fallback to terminate process: %v", err)
			}
			status, ok := exit.Sys().(syscall.WaitStatus)
			if !ok || status.Signal() != syscall.SIGKILL {
				t.Fatalf("expected SIGKILL after fallback, got %v", exit)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("task process survived fallback cleanup")
		}
	}
}

// Integration tests are opt-in but fail, rather than skip, when enabled on an
// unsuitable Linux worker. A static BusyBox provides a credential-free runtime.
func TestSandboxIntegration(t *testing.T) {
	for _, backend := range []string{"bubblewrap", "gvisor"} {
		t.Run(backend, func(t *testing.T) { testSandboxIntegration(t, backend) })
	}
}

func testSandboxIntegration(t *testing.T, backend string) {
	if os.Getenv("SANDBOX_INTEGRATION") != "1" {
		t.Skip("set SANDBOX_INTEGRATION=1 on a delegated cgroup v2 Linux worker")
	}
	parent := os.Getenv("SANDBOX_CGROUP_PARENT")
	if !filepath.IsAbs(parent) {
		t.Fatal("SANDBOX_CGROUP_PARENT must be an absolute delegated cgroup v2 path")
	}
	group, err := os.MkdirTemp(parent, "juicefs-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(group); err != nil {
			t.Error(err)
		}
	})
	if err := writeControl(filepath.Join(group, "cgroup.subtree_control"), "+cpu +memory +pids"); err != nil {
		t.Fatal(err)
	}
	taskTimeout := func(local time.Duration) time.Duration {
		if os.Getenv("SWARM_REMOTE_TEST") == "1" {
			return max(local, 30*time.Second)
		}
		return local
	}
	r := RunnerConfig{Type: backend, Executable: "/usr/bin/bwrap", CgroupParent: group}
	if backend == "gvisor" {
		r.Executable = "/usr/local/bin/runsc"
	}
	p := testPolicy(t)
	p.Limits.MemoryBytes = 512 << 20
	p.Limits.PIDs = 256
	if parent := os.Getenv("SANDBOX_DATA_PARENT"); parent != "" {
		mountRoot := os.Getenv("SANDBOX_MOUNT_ROOT")
		if mountRoot == "" {
			mountRoot = parent
		}
		if fd, err := openMountSource(mountRoot); err == nil {
			_ = unix.Close(fd)
			t.Fatal("SANDBOX_DATA_PARENT must point to a JuiceFS mount root; granting it must be rejected")
		}
		base, err := os.MkdirTemp(parent, "juicefs-sandbox-test-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(base); err != nil {
				t.Error(err)
			}
		})
		p.Root, p.RunsRoot = filepath.Join(base, "data"), filepath.Join(base, "runs")
		for _, dir := range []string{p.RunsRoot, filepath.Join(p.Root, "memory"), filepath.Join(p.Root, "frontend"), filepath.Join(p.Root, "backend")} {
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
		}
	}
	busybox, err := os.ReadFile("/bin/busybox")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.RuntimeRoot, "bin/busybox"), busybox, 0755); err != nil {
		t.Fatal(err)
	}
	for _, applet := range []string{"sh", "cat", "grep", "mount", "unshare", "sleep", "nc", "id",
		"mkdir", "rmdir", "cp", "mv", "ln", "chmod", "stat", "truncate", "find", "rm"} {
		if err := os.Symlink("busybox", filepath.Join(p.RuntimeRoot, "bin", applet)); err != nil {
			t.Fatal(err)
		}
	}
	write := func(file, data string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(p.Root, "frontend/source"), "frontend")
	write(filepath.Join(p.Root, "backend/secret"), "backend")
	write(filepath.Join(p.Root, "memory/note"), "memory")
	hostSecret := filepath.Join(filepath.Dir(p.Root), "controller-secret")
	write(hostSecret, "credential")
	for name, target := range map[string]string{"absolute-escape": hostSecret, "relative-escape": "../backend/secret"} {
		if err := os.Symlink(target, filepath.Join(p.Root, "frontend", name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JUICEFS_SECRET", "must-not-leak")

	t.Run("two agents", func(t *testing.T) {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = listener.Close() }()
		address, ok := listener.Addr().(*net.TCPAddr)
		if !ok {
			t.Fatalf("expected TCP listener address, got %T", listener.Addr())
		}
		port := address.Port
		common := fmt.Sprintf(`
set -eu
test -z "${JUICEFS_SECRET+x}"
test -z "${META_PASSWORD+x}"
test -z "${META_URL+x}"
test -z "${ACCESS_KEY+x}"
test -z "${SECRET_KEY+x}"
test "$(id -u)" = 1000
grep -q 'CapEff:[[:space:]]*0000000000000000' /proc/self/status
grep -q 'NoNewPrivs:[[:space:]]*1' /proc/self/status
test ! -e %s
test ! -e /project/frontend/absolute-escape
test ! -e /sys/fs/cgroup/cgroup.procs
for dir in /memory /project/frontend /project/backend /work /output; do
  test ! -e "$dir/.control"
  test ! -e "$dir/.jfs.control"
done
test ! -e /proc/1/root%s
if nc -w 1 127.0.0.1 %d </dev/null; then exit 20; fi
if mount -t tmpfs tmpfs /work; then exit 21; fi
if unshare -Ur /bin/sh -c true; then exit 22; fi
echo private > /work/file
echo result > /output/result
test "$(cat /project/frontend/source)" = frontend
`, hostSecret, hostSecret, port)
		alice := common + `
test ! -e /project/frontend/relative-escape
test "$(cat /memory/note)" = memory
if echo bad > /memory/note; then exit 23; fi
test ! -e /project/backend/secret
/bin/sh -c 'test ! -e /project/backend/secret; echo alice > /project/frontend/alice'
test ! -e /work/bob
echo alice > /work/alice
`
		bob := common + `
test "$(cat /project/frontend/relative-escape)" = backend
test "$(cat /project/backend/secret)" = backend
if echo bad > /project/frontend/source; then exit 24; fi
/bin/sh -c 'echo bob > /project/backend/bob'
test ! -e /work/alice
echo bob > /work/bob
`
		type result struct {
			agent, run, output string
			err                error
		}
		results := make(chan result, 2)
		ctx, cancel := context.WithTimeout(context.Background(), taskTimeout(15*time.Second))
		defer cancel()
		for agent, script := range map[string]string{"alice": alice, "bob": bob} {
			s, run, err := p.Prepare(agent, []string{"/bin/sh", "-c", script})
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				var out bytes.Buffer
				err := r.Run(ctx, s, &out, &out)
				results <- result{agent, run, out.String(), err}
			}()
		}
		for range 2 {
			res := <-results
			if res.err != nil {
				t.Errorf("%s: %v\n%s", res.agent, res.err, res.output)
			}
			data, err := os.ReadFile(filepath.Join(res.run, "output/result"))
			if err != nil || string(data) != "result\n" {
				t.Errorf("missing output: %q %v", data, err)
			}
		}
		for _, file := range []string{"frontend/alice", "backend/bob"} {
			if _, err := os.Stat(filepath.Join(p.Root, file)); err != nil {
				t.Error(err)
			}
		}
	})

	t.Run("filesystem commands", func(t *testing.T) {
		s, run, err := p.Prepare("alice", []string{"/bin/sh", "-c", `
set -eu
dir=/project/frontend/commands
mkdir -p "$dir/sub"
printf 'one\ntwo\n' > "$dir/sub/original"
cp "$dir/sub/original" "$dir/sub/copy"
mv "$dir/sub/copy" "$dir/sub/renamed"
printf 'three\n' >> "$dir/sub/renamed"
test "$(cat "$dir/sub/renamed")" = "$(printf 'one\ntwo\nthree')"
ln "$dir/sub/renamed" "$dir/sub/hard"
ln -s renamed "$dir/sub/soft"
test "$(stat -c %h "$dir/sub/renamed")" = 2
test "$(cat "$dir/sub/soft")" = "$(cat "$dir/sub/hard")"
chmod 0400 "$dir/sub/renamed"
if printf forbidden >> "$dir/sub/renamed"; then exit 30; fi
chmod 0600 "$dir/sub/renamed"
truncate -s 3 "$dir/sub/renamed"
test "$(cat "$dir/sub/hard")" = one
find "$dir" -name original | grep -q /sub/original
if cp "$dir/sub/original" /memory/forbidden; then exit 31; fi
if chmod 0600 /memory/note; then exit 32; fi
if rm /memory/note; then exit 33; fi
rm "$dir/sub/original" "$dir/sub/renamed" "$dir/sub/hard" "$dir/sub/soft"
rmdir "$dir/sub" "$dir"
echo passed > /output/commands-result
`})
		if err != nil {
			t.Fatal(err)
		}
		timeout := 10 * time.Second
		if os.Getenv("SWARM_REMOTE_TEST") == "1" {
			timeout = 60 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		var out bytes.Buffer
		if err := r.Run(ctx, s, &out, &out); err != nil {
			t.Fatalf("filesystem commands: %v\n%s", err, out.String())
		}
		data, err := os.ReadFile(filepath.Join(run, "output/commands-result"))
		if err != nil || string(data) != "passed\n" {
			t.Fatalf("missing command result: %q %v", data, err)
		}
	})

	t.Run("limits and cancellation", func(t *testing.T) {
		s, run, err := p.Prepare("alice", []string{"/bin/sh", "-c", `
set -eu
/bin/sh -c 'while :; do echo alive >> /output/heartbeat; sleep .02; done' &
while test ! -s /output/heartbeat; do sleep .01; done
echo ready > /output/ready
wait
`})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		var out bytes.Buffer
		go func() { done <- r.Run(ctx, s, &out, &out) }()
		ready := filepath.Join(run, "output/ready")
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(ready); err == nil {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("task exited before ready: %v %s", err, out.String())
			default:
			}
			if time.Now().After(deadline) {
				cancel()
				err := <-done
				t.Fatalf("task did not become ready: %v", err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		groups, err := filepath.Glob(filepath.Join(group, "juicefs-task-*"))
		if err != nil || len(groups) != 1 {
			t.Fatalf("expected one cgroup: %v %v", groups, err)
		}
		for name, want := range map[string]string{"memory.max": "536870912", "memory.swap.max": "0", "pids.max": "256", "cpu.max": "50000 100000"} {
			data, err := os.ReadFile(filepath.Join(groups[0], name))
			if err != nil || strings.TrimSpace(string(data)) != want {
				t.Errorf("%s: %q %v", name, data, err)
			}
		}
		cancelStarted := time.Now()
		cancel()
		select {
		case err := <-done:
			t.Logf("cancellation through cgroup cleanup: %.3f ms", float64(time.Since(cancelStarted))/float64(time.Millisecond))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation: %v %s", err, out.String())
			}
		case <-time.After(10 * time.Second):
			t.Fatal("cancellation did not stop task")
		}
		heartbeat := filepath.Join(run, "output/heartbeat")
		before, err := os.ReadFile(heartbeat)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		after, err := os.ReadFile(heartbeat)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("subprocess survived cancellation")
		}
	})

	t.Run("memory enforcement", func(t *testing.T) {
		s, run, err := p.Prepare("alice", []string{"/bin/sh", "-c", `
echo started > /output/started
cat /dev/zero > /tmp/large
echo escaped > /output/escaped
`})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), taskTimeout(5*time.Second))
		defer cancel()
		err = r.Run(ctx, s, io.Discard, io.Discard)
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("memory exhaustion was not terminated by the cgroup: %v", err)
		}
		if _, err := os.Stat(filepath.Join(run, "output/started")); err != nil {
			t.Fatal("memory test did not start:", err)
		}
		if _, err := os.Stat(filepath.Join(run, "output/escaped")); !os.IsNotExist(err) {
			t.Fatal("task survived memory exhaustion")
		}
	})

	t.Run("process limit", func(t *testing.T) {
		s, run, err := p.Prepare("alice", []string{"/bin/sh", "-c", `set -eu
ulimit -u 8
echo started >/output/started
n=0
while test "$n" -lt 64; do sleep 10 & n=$((n+1)); done
echo escaped >/output/escaped
wait`})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), taskTimeout(3*time.Second))
		defer cancel()
		if backend == "bubblewrap" {
			s.Limits.PIDs = 16
		}
		err = r.Run(ctx, s, io.Discard, io.Discard)
		if err == nil || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("process limit not enforced: %v", err)
		}
		if _, err := os.Stat(filepath.Join(run, "output/started")); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(run, "output/escaped")); !os.IsNotExist(err) {
			t.Fatal("task exceeded process limit")
		}
	})

	t.Run("descendants on normal exit", func(t *testing.T) {
		s, run, err := p.Prepare("alice", []string{"/bin/sh", "-c", `(sleep .1; echo escaped > /output/escaped) & exit 0`})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), taskTimeout(5*time.Second))
		defer cancel()
		if err := r.Run(ctx, s, io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		if _, err := os.Stat(filepath.Join(run, "output/escaped")); !os.IsNotExist(err) {
			t.Fatal("background process survived normal exit")
		}
	})

	if backend == "gvisor" {
		t.Run("controller death", func(t *testing.T) { testGVisorControllerDeath(t, p, r, group) })
	}

	t.Run("setup and exec failures", func(t *testing.T) {
		for _, command := range [][]string{{"/missing-executable"}, {"/bin/sh", "-c", "exit 7"}} {
			s, _, err := p.Prepare("alice", command)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.Run(context.Background(), s, io.Discard, io.Discard); err == nil {
				t.Fatal("task failure reported success")
			}
		}
		s, _, err := p.Prepare("alice", []string{"/bin/sh"})
		if err != nil {
			t.Fatal(err)
		}
		bad := r
		bad.Executable = "/missing-bwrap"
		if err := bad.Run(context.Background(), s, io.Discard, io.Discard); err == nil {
			t.Fatal("missing Bubblewrap accepted")
		}
	})
	groups, err := filepath.Glob(filepath.Join(group, "juicefs-task-*"))
	if err != nil || len(groups) != 0 {
		t.Fatalf("leaked cgroups: %v %v", groups, err)
	}
}
