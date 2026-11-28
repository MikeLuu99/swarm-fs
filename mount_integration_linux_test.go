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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestMountGatewayIntegration(t *testing.T) {
	for _, backend := range []string{"bubblewrap", "gvisor"} {
		t.Run(backend, func(t *testing.T) { testMountGatewayIntegration(t, backend) })
	}
}

func testMountGatewayIntegration(t *testing.T, backend string) {
	if os.Getenv("SANDBOX_INTEGRATION") != "1" {
		t.Skip("requires disposable Linux FUSE/cgroup test worker")
	}
	f := newGatewayFixture(t)
	if os.Getenv("SWARM_REMOTE_TEST") == "1" {
		f.config.MaxSessionSeconds = 3600
	}
	p := f.config.Projects["acme"]
	p.Limits.MemoryBytes = 512 << 20
	p.Limits.PIDs = 256
	f.config.Runner.Type = backend
	if backend == "gvisor" {
		f.config.Runner.Executable = "/usr/local/bin/runsc"
	}
	base, err := os.MkdirTemp(os.Getenv("SANDBOX_DATA_PARENT"), "anton-fs-mount-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Error(err)
		}
	})
	p.Root, p.RunsRoot, p.StateRoot = filepath.Join(base, "data"), filepath.Join(base, "runs"), filepath.Join(base, "agent-state")
	for _, dir := range []string{p.Root + "/frontend", p.Root + "/backend", p.RunsRoot, p.StateRoot} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{"proc", "dev", "tmp", "work", "output", "project/frontend", "project/backend", "project/state", "usr/local/bin"} {
		if err := os.MkdirAll(filepath.Join(p.RuntimeRoot, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	worker, err := os.ReadFile(os.Getenv("ANTONFS_TEST_BINARY"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.RuntimeRoot, "usr/local/bin/anton-fs"), worker, 0755); err != nil {
		t.Fatal(err)
	}
	group, err := os.MkdirTemp(os.Getenv("SANDBOX_CGROUP_PARENT"), "anton-fs-mount-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(group); err != nil {
			t.Error(err)
		}
	})
	if err := os.WriteFile(filepath.Join(group, "cgroup.subtree_control"), []byte("+cpu +memory +pids"), 0); err != nil {
		t.Fatal(err)
	}
	f.config.Runner.CgroupParent = group
	f.config.Projects["acme"] = p
	f.save(t)
	f.start(t)
	connect := func(user string, key ssh.Signer) (*ssh.Client, *sftp.Client) {
		t.Helper()
		c, err := f.dial(user+"+acme", key)
		if err != nil {
			t.Fatal(err)
		}
		s, err := sftp.NewClient(c)
		if err != nil {
			_ = c.Close()
			t.Fatal(err)
		}
		return c, s
	}
	alice, front := connect("alice", f.alice)
	defer func() { _ = alice.Close() }()
	defer func() { _ = front.Close() }()
	bob, back := connect("bob", f.bob)
	defer func() { _ = bob.Close() }()
	defer func() { _ = back.Close() }()
	write := func(c *sftp.Client, name, text string) error {
		file, err := c.Create(name)
		if err != nil {
			return err
		}
		_, err = io.WriteString(file, text)
		closeErr := file.Close()
		if err != nil {
			return err
		}
		return closeErr
	}
	if err := write(front, "/state/MEMORY.md", "alice-checkpoint"); err != nil {
		t.Fatal(err)
	}
	if err := write(back, "/state/MEMORY.md", "bob-checkpoint"); err != nil {
		t.Fatal(err)
	}
	resumed, resumeFS := connect("alice", f.alice)
	checkpoint, err := resumeFS.Open("/state/MEMORY.md")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := io.ReadAll(checkpoint)
	_ = checkpoint.Close()
	_ = resumeFS.Close()
	_ = resumed.Close()
	if err != nil || string(saved) != "alice-checkpoint" {
		t.Fatalf("state did not survive reconnect: %q %v", saved, err)
	}
	if _, err := front.Open("/state/../bob/MEMORY.md"); err == nil {
		t.Fatal("other agent state visible")
	}
	if err := os.Symlink("../bob/MEMORY.md", filepath.Join(p.StateRoot, "alice/escape")); err != nil {
		t.Fatal(err)
	}
	if file, err := front.Open("/state/escape"); err == nil {
		_ = file.Close()
		t.Fatal("state symlink escaped")
	}
	if err := write(front, "/frontend/source", "frontend"); err != nil {
		t.Fatal(err)
	}
	if backend == "gvisor" {
		// runsc deliberately rejects RENAME_NOREPLACE on shared gofer mounts.
		// Never emulate it using an existence check followed by an overwriting rename.
		if err := front.Rename("/frontend/source", "/frontend/no-replace"); err == nil {
			t.Fatal("shared mount unexpectedly accepted RENAME_NOREPLACE")
		}
		if _, err := front.Stat("/frontend/source"); err != nil {
			t.Fatal("failed rename lost its source")
		}
		if _, err := front.Stat("/frontend/no-replace"); err == nil {
			t.Fatal("failed rename created its destination")
		}
	}
	if err := front.PosixRename("/frontend/source", "/frontend/staged"); err != nil {
		t.Fatal(err)
	}
	if err := front.PosixRename("/frontend/staged", "/frontend/source"); err != nil {
		t.Fatal(err)
	}
	if err := write(back, "/backend/secret", "backend"); err != nil {
		t.Fatal(err)
	}
	if err := write(back, "/frontend/forbidden", "wrong"); err == nil {
		t.Fatal("read-only write succeeded")
	}
	if err := back.Chmod("/frontend/source", 0777); err == nil {
		t.Fatal("read-only chmod succeeded")
	}
	if err := back.Remove("/frontend/source"); err == nil {
		t.Fatal("read-only remove succeeded")
	}
	// Warming a private file on the shared worker must not authorize another role.
	if data, err := os.ReadFile(filepath.Join(p.Root, "backend/secret")); err != nil || string(data) != "backend" {
		t.Fatal("private-file cache warmup failed")
	}
	if file, err := front.Open("/backend/secret"); err == nil {
		_ = file.Close()
		t.Fatal("warm cache exposed another role's private data")
	}
	if _, err := front.Stat("/backend"); err == nil {
		t.Fatal("ungranted directory exposed")
	}
	if _, err := front.Open("/etc/passwd"); err == nil {
		t.Fatal("runtime exported")
	}
	if err := os.Symlink("../backend/secret", filepath.Join(p.Root, "frontend", "escape")); err != nil {
		t.Fatal(err)
	}
	if file, err := front.Open("/frontend/escape"); err == nil {
		_ = file.Close()
		t.Fatal("symlink escaped granted directory")
	}
	readable, err := back.Open("/frontend/source")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(readable)
	_ = readable.Close()
	if err != nil || string(data) != "frontend" {
		t.Fatalf("shared read: %q %v", data, err)
	}

	profile := mountclient.Profile{Server: f.address, User: "alice", IdentityFile: f.aliceKeyFile, HostKey: string(ssh.MarshalAuthorizedKey(f.host.PublicKey()))}
	for _, stop := range []string{"unmount", "cancel"} {
		t.Run("sshfs-"+stop, func(t *testing.T) {
			mountpoint := filepath.Join(f.dir, "mount-"+stop)
			stderr, err := os.CreateTemp(f.dir, "sshfs-log-")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = stderr.Close() }()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- mountclient.Mount(ctx, profile, "acme", mountpoint, "", io.Discard, stderr) }()
			finished := false
			defer func() {
				cancel()
				if !finished {
					select {
					case err := <-done:
						t.Logf("mount closed during cleanup: %v", err)
					case <-time.After(15 * time.Second):
						t.Error("SSHFS did not stop")
					}
				}
			}()
			deadline := time.Now().Add(15 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(mountpoint, "frontend/source")); err == nil {
					break
				}
				select {
				case err := <-done:
					finished = true
					log, _ := os.ReadFile(stderr.Name())
					t.Fatalf("SSHFS mount failed: %v\n%s", err, log)
				default:
				}
				if time.Now().After(deadline) {
					log, _ := os.ReadFile(stderr.Name())
					t.Fatalf("mount not ready: %s", log)
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err := os.WriteFile(filepath.Join(mountpoint, "frontend/local"), []byte("from local mount"), 0644); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(filepath.Join(mountpoint, "frontend/local"))
			if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
				t.Fatalf("mount ownership was not mapped to the local user: %v %v", info, err)
			}
			if data, err := os.ReadFile(filepath.Join(p.Root, "frontend/local")); err != nil || string(data) != "from local mount" {
				t.Fatalf("mount write not visible: %q %v", data, err)
			}
			if _, err := os.Stat(filepath.Join(mountpoint, "backend")); err == nil {
				t.Fatal("local mount exposed backend")
			}
			if stop == "unmount" {
				repo := filepath.Join(mountpoint, "frontend", "repo")
				if err := os.Mkdir(repo, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("mount smoke test\n"), 0644); err != nil {
					t.Fatal(err)
				}
				for _, args := range [][]string{
					{"init", "--quiet", repo},
					{"-C", repo, "add", "README.md"},
					{"-C", repo, "-c", "user.name=Mount Test", "-c", "user.email=mount@example.invalid", "commit", "--quiet", "-m", "mount smoke test"},
					{"-C", repo, "status", "--porcelain"},
				} {
					if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
						t.Fatalf("Git on mount: %v\n%s", err, output)
					}
				}
			}
			if stop == "unmount" {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := mountclient.Unmount(ctx, mountpoint, stderr); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			select {
			case err := <-done:
				finished = true
				if stop == "unmount" && err != nil {
					log, _ := os.ReadFile(stderr.Name())
					t.Fatalf("unmount: %v %s", err, log)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("mount process survived unmount/cancellation")
			}
		})
	}

	if os.Getenv("SWARM_BENCHMARK_DIR") != "" {
		t.Run("latency", func(t *testing.T) { measureSandboxLatency(t, f, backend, front) })
	}

	// Revocation must close a live protocol handle and reclaim its task cgroup.
	handle, err := front.Open("/frontend/source")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = handle.Close() }()
	delete(f.config.Users, "alice")
	f.save(t)
	revoked := make(chan error, 1)
	go func() { revoked <- alice.Wait() }()
	select {
	case err := <-revoked:
		t.Logf("connection revoked: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("active mount session survived revocation")
	}
	if _, err := handle.Read(make([]byte, 1)); err == nil {
		t.Fatal("open remote handle usable after revocation")
	}
	_ = back.Close()
	_ = bob.Close()
	_ = front.Close()
	_ = alice.Close()
	deadline := time.Now().Add(8 * time.Second)
	for {
		children, err := os.ReadDir(group)
		if err != nil {
			t.Fatal(err)
		}
		active := false
		for _, child := range children {
			active = active || child.IsDir()
		}
		if !active {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session cgroups were not reclaimed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The optional measurement uses the same gateway and real JuiceFS mount as the
// boundary tests. Three warmups precede 30 measured observations per operation.
func measureSandboxLatency(t *testing.T, f *gatewayFixture, backend string, client *sftp.Client) {
	const warmups, samples = 3, 30
	observations := map[string][]float64{}
	measure := func(name string, op func() error) {
		t.Helper()
		for i := 0; i < warmups+samples; i++ {
			start := time.Now()
			if err := op(); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if i >= warmups {
				observations[name] = append(observations[name], float64(time.Since(start))/float64(time.Millisecond))
			}
		}
	}
	data := bytes.Repeat([]byte("x"), 4096)
	file, err := client.Create("/frontend/latency-data")
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.Write(data)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		t.Fatalf("seed: %v %v", err, closeErr)
	}
	measure("session_open_close_ms", func() error {
		sshClient, err := f.dial("alice+acme", f.alice)
		if err != nil {
			return err
		}
		defer func() { _ = sshClient.Close() }()
		fs, err := sftp.NewClient(sshClient)
		if err != nil {
			return err
		}
		return fs.Close()
	})
	measure("stat_ms", func() error { _, err := client.Stat("/frontend/latency-data"); return err })
	measure("read_4k_ms", func() error {
		file, err := client.Open("/frontend/latency-data")
		if err != nil {
			return err
		}
		got, readErr := io.ReadAll(file)
		closeErr := file.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if !bytes.Equal(got, data) {
			return fmt.Errorf("read mismatch")
		}
		return nil
	})
	measure("write_rename_4k_ms", func() error {
		file, err := client.Create("/frontend/latency-new")
		if err != nil {
			return err
		}
		_, writeErr := file.Write(data)
		closeErr := file.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
		if err := client.PosixRename("/frontend/latency-new", "/frontend/latency-written"); err != nil {
			return err
		}
		return client.Remove("/frontend/latency-written")
	})
	p := f.config.Projects["acme"]
	p.Agents = map[string][]string{"alice": {"frontend"}}
	measure("task_lifecycle_ms", func() error {
		spec, run, err := p.Prepare("alice", []string{"/usr/local/bin/anton-fs", "sftp-worker", "."})
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(run) }()
		timeout := 10 * time.Second
		if os.Getenv("SWARM_REMOTE_TEST") == "1" {
			timeout = 30 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return f.config.Runner.Run(ctx, spec, io.Discard, io.Discard)
	})
	type latencySummary struct {
		MedianMS float64 `json:"median_ms"`
		P95MS    float64 `json:"p95_ms"`
	}
	summaries := map[string]latencySummary{}
	for name, values := range observations {
		values = slices.Clone(values)
		slices.Sort(values)
		summary := latencySummary{(values[len(values)/2-1] + values[len(values)/2]) / 2, values[(len(values)*95+99)/100-1]}
		summaries[name] = summary
		t.Logf("%s: median %.3f ms, p95 %.3f ms (n=%d)", name, summary.MedianMS, summary.P95MS, len(values))
	}
	report := struct {
		Backend      string                    `json:"backend"`
		Warmups      int                       `json:"warmups"`
		Samples      int                       `json:"samples"`
		Limits       sandbox.Limits            `json:"limits"`
		Summary      map[string]latencySummary `json:"summary"`
		Observations map[string][]float64      `json:"observations"`
	}{backend, warmups, samples, p.Limits, summaries, observations}
	raw, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(os.Getenv("SWARM_BENCHMARK_DIR"), backend+".json")
	if err := os.WriteFile(name, append(raw, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	t.Logf("latency samples saved to %s", name)
}
