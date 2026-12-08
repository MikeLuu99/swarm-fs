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
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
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
	publishOnly := os.Getenv("SWARM_REMOTE_TEST") == "1" && os.Getenv("SWARM_REMOTE_SUITE") == "publish"
	parent := os.Getenv("SANDBOX_DATA_PARENT")
	var base string
	if publishOnly {
		// The remote harness owns this namespace and removes it after readback.
		base = filepath.Join(parent, "publish-"+backend)
		if err := os.Mkdir(base, 0700); err != nil {
			t.Fatal(err)
		}
	} else {
		var err error
		base, err = os.MkdirTemp(parent, "anton-fs-mount-test-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(base); err != nil {
				t.Error(err)
			}
		})
	}
	p.Root, p.RunsRoot, p.StateRoot = filepath.Join(base, "data"), filepath.Join(base, "runs"), filepath.Join(base, "agent-state")
	published := filepath.Join(base, "published")
	if err := os.Mkdir(published, 0700); err != nil {
		t.Fatal(err)
	}
	f.config.Publish = &gateway.PublishConfig{Directory: published, Projects: []string{"acme"}}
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
	t.Run("batch-reads", func(t *testing.T) { testMountFreeBatchReads(t, f, backend) })
	if os.Getenv("SWARM_REMOTE_SUITE") == "batch" {
		return
	}
	if backend == "gvisor" {
		t.Run("mount-free-execution", func(t *testing.T) { testMountFreeExecution(t, f) })
		t.Run("execution-disk-limit", func(t *testing.T) { testMountFreeDiskLimit(t, f) })
		t.Run("execution-project-limit", func(t *testing.T) { testMountFreeProjectExecutionLimit(t, f) })
	}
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
	t.Run("project-isolation", func(t *testing.T) {
		connection, files := connect("alice", f.alice)
		defer func() { _ = connection.Close() }()
		defer func() { _ = files.Close() }()
		if _, err := files.Stat("/frontend"); err != nil {
			t.Fatal(err)
		}
		other := p
		other.Root = filepath.Join(base, "other-data")
		other.RunsRoot = filepath.Join(base, "other-runs")
		other.StateRoot = filepath.Join(p.Root, "frontend", "other-private-state")
		other.Roles = nil
		f.config.Projects["other"] = other
		f.save(t)
		defer func() {
			delete(f.config.Projects, "other")
			f.save(t)
		}()
		if _, err := files.Stat("/frontend"); err == nil {
			t.Fatal("live file session accepted an overlapping project policy")
		}
		if _, err := gateway.ReadConfig(f.configFile); err == nil {
			t.Fatal("overlapping project policy passed configuration validation")
		}
	})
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
	t.Run("publish", func(t *testing.T) {
		if err := write(front, "/frontend/draft", "artifact from Alice"); err != nil {
			t.Fatal(err)
		}
		testManagedPublish(t, f)
	})
	if publishOnly || os.Getenv("SWARM_REMOTE_SUITE") == "regressions" {
		return
	}
	if err := write(front, "/state/MEMORY.md", "alice-checkpoint"); err != nil {
		t.Fatal(err)
	}
	t.Run("unrelated-policy", func(t *testing.T) {
		prior := f.config.Execution
		other := p
		other.RunsRoot = p.RunsRoot + "-other"
		other.StateRoot = p.StateRoot + "-other"
		f.config.Projects["other"] = other
		f.config.Users["alice"].Projects["other"] = []string{"frontend"}
		if backend == "gvisor" {
			f.config.Execution = &gateway.ExecutionConfig{Projects: []string{"other"}, MaxSeconds: 5, MaxConcurrent: 1}
		}
		f.save(t)
		t.Cleanup(func() {
			f.config.Execution = prior
			delete(f.config.Projects, "other")
			delete(f.config.Users["alice"].Projects, "other")
			f.save(t)
		})
		if _, err := front.Stat("/state/MEMORY.md"); err != nil {
			t.Fatalf("unrelated policy changes fenced a live file session: %v", err)
		}
	})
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

	t.Run("board-process-isolation", func(t *testing.T) {
		original := f.config.Board
		f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "isolated-board"), Namespace: "independent"}
		f.save(t)
		sdk := fixtureClient(t, f, "alice", f.alice)
		post, err := sdk.Board(t.Context(), client.BoardRequest{Action: "post", Body: "Before process crash", RequestID: "crash-test"})
		if err != nil || post.Message == nil {
			t.Fatalf("board post: %+v %v", post, err)
		}
		f.boardStop() // Integration fixture uses a separate process and SIGKILL.
		if _, err := sdk.Board(t.Context(), client.BoardRequest{Action: "messages"}); err == nil {
			t.Fatal("crashed board responded")
		}
		if err := write(front, "/frontend/board-outage", "files continue"); err != nil {
			t.Fatalf("board crash broke the existing SFTP worker: %v", err)
		}
		f.config.Board = &board.Config{Directory: "invalid", Namespace: "bad/name"}
		f.save(t)
		time.Sleep(80 * time.Millisecond)
		if err := write(front, "/frontend/board-invalid", "files continue"); err != nil {
			t.Fatalf("invalid board config broke SFTP: %v", err)
		}
		f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "isolated-board"), Namespace: "independent"}
		f.save(t)
		f.startBoard(t)
		recovered, err := sdk.Board(t.Context(), client.BoardRequest{Action: "messages"})
		if err != nil || len(recovered.Messages) != 1 || recovered.Messages[0].ID != post.Message.ID {
			t.Fatalf("crash recovery lost acknowledged history: %+v %v", recovered, err)
		}
		if err := write(front, "/frontend/board-restarted", "files continue"); err != nil {
			t.Fatalf("board restart broke SFTP: %v", err)
		}
		f.config.Board = original
		f.save(t)
	})

	profile := mountclient.Profile{Server: f.address, User: "alice", IdentityFile: f.aliceKeyFile, HostKey: string(ssh.MarshalAuthorizedKey(f.host.PublicKey()))}
	t.Run("versioned-sftp", func(t *testing.T) {
		testVersionedSFTPRestoration(t, f, write)
	})
	for _, stop := range []string{"unmount", "cancel", "authorization"} {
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
			if err != nil {
				t.Fatal(err)
			}
			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				t.Fatalf("expected Linux file metadata, got %T", info.Sys())
			}
			if stat.Uid != uint32(os.Getuid()) {
				t.Fatalf("mount owner UID: got %d, want %d", stat.Uid, os.Getuid())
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
			if stop == "authorization" {
				testMountedAuthorizationChanges(t, f, mountpoint)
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
	// Some role changes leave the other user's session alive. Close these
	// clients before opening fresh ones for the final revocation checks.
	_ = front.Close()
	_ = alice.Close()
	_ = back.Close()
	_ = bob.Close()
	alice, front = connect("alice", f.alice)
	defer func() { _ = alice.Close() }()
	defer func() { _ = front.Close() }()
	bob, back = connect("bob", f.bob)
	defer func() { _ = bob.Close() }()
	defer func() { _ = back.Close() }()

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

// Verify the transport fence separately from the mount client's cache behavior.
func testVersionedSFTPRestoration(t *testing.T, f *gatewayFixture, write func(*sftp.Client, string, string) error) {
	t.Helper()
	// A slow watcher ensures the first stale request has to check policy itself.
	slow := *f
	slow.pollInterval = time.Hour
	slow.start(t)
	f = &slow
	open := func(nonce string) (*ssh.Client, *sftp.Client, string) {
		t.Helper()
		watch, err := f.dial("alice+acme", f.alice)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = watch.Close() }()
		status, err := watch.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		output, err := status.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := status.Start("watch-access"); err != nil {
			t.Fatal(err)
		}
		var view gateway.AccessView
		if err := json.NewDecoder(output).Decode(&view); err != nil {
			t.Fatal(err)
		}

		conn, err := f.dial("alice+acme", f.alice)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		session, err := conn.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		input, err := session.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		data, err := session.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := session.RequestSubsystem("sftp-views"); err != nil {
			t.Fatal(err)
		}
		fs, err := sftp.NewClientPipe(data, input)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = fs.Close() })
		return conn, fs, "/v-" + view.Revision + "-" + strings.Repeat(nonce, 32)
	}
	waitForFence := func(conn *ssh.Client) {
		t.Helper()
		closed := make(chan struct{})
		go func() {
			_ = conn.Wait()
			close(closed)
		}()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Fatal("policy watcher did not fence the SFTP connection")
		}
	}
	assertRead := func(fs *sftp.Client, name, want string) {
		t.Helper()
		handle, err := fs.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = handle.Close() }()
		data, err := io.ReadAll(handle)
		if err != nil || string(data) != want {
			t.Fatalf("read %s: got %q (%v), want %q", name, data, err, want)
		}
	}

	original := f.config.Projects["acme"].Roles["frontend"][0]
	t.Cleanup(func() {
		f.config.Projects["acme"].Roles["frontend"][0] = original
		f.save(t)
	})
	conn, fs, alias := open("a")
	const file = "/frontend/versioned"
	for _, name := range []string{"/frontend/source", alias + "/backend/secret", "/v-" + strings.Repeat("0", 64) + "-" + strings.Repeat("a", 32) + "/frontend/source"} {
		if _, err := fs.Stat(name); err == nil {
			t.Fatalf("versioned worker exposed unauthorized path: %s", name)
		}
	}
	if err := write(fs, alias+file, "scoped"); err != nil {
		t.Fatal(err)
	}
	handle, err := fs.OpenFile(alias+file, os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	if _, err := handle.WriteAt([]byte("scoped"), 0); err != nil {
		t.Fatalf("precondition: old handle could not write: %v", err)
	}

	assertFenced := func() {
		t.Helper()
		if n, err := handle.WriteAt([]byte("bad"), 0); n != 0 || err == nil {
			t.Fatalf("old handle wrote after fence: n=%d err=%v", n, err)
		}
		if n, err := handle.ReadAt(make([]byte, 1), 0); n != 0 || err == nil {
			t.Fatalf("old handle read after fence: n=%d err=%v", n, err)
		}
		if _, err := fs.Stat(alias + file); err == nil {
			t.Fatal("fenced connection accepted its old alias")
		}
	}

	f.config.Projects["acme"].Roles["frontend"][0].Writable = false
	f.save(t)
	assertFenced()
	waitForFence(conn)
	readOnlyConn, readOnly, reducedAlias := open("b")
	assertRead(readOnly, reducedAlias+file, "scoped")
	if _, err := readOnly.Stat(alias + file); err == nil {
		t.Fatal("read-only worker accepted the old writable revision")
	}
	if err := write(readOnly, reducedAlias+file, "bad"); err == nil {
		t.Fatal("read-only worker accepted a truncating write")
	}
	assertRead(readOnly, reducedAlias+file, "scoped")

	f.config.Projects["acme"].Roles["frontend"][0] = original
	f.save(t)
	if _, err := readOnly.Stat(reducedAlias + file); err == nil {
		t.Fatal("old read-only worker accepted a request after policy restoration")
	}
	waitForFence(readOnlyConn)
	_, restored, restoredAlias := open("c")
	if err := write(restored, restoredAlias+file, "restored"); err != nil {
		t.Fatalf("fresh worker did not recover write access: %v", err)
	}
	assertFenced()
	assertRead(restored, restoredAlias+file, "restored")
}

// Every transition uses the same SSHFS process and mountpoint. Reopening a file
// is allowed; recreating the mount to pick up a new policy is the regression.
func testMountedAuthorizationChanges(t *testing.T, f *gatewayFixture, mountpoint string) {
	t.Helper()
	frontend := filepath.Join(mountpoint, "frontend/source")
	backend := filepath.Join(mountpoint, "backend/secret")
	original := f.config.Users["alice"]
	grant := f.config.Projects["acme"].Roles["frontend"][0]
	t.Cleanup(func() {
		f.config.Users["alice"] = original
		f.config.Projects["acme"].Roles["frontend"][0] = grant
		f.save(t)
	})
	wait := func(label string, check func() bool) {
		t.Helper()
		start := time.Now()
		for !check() {
			if time.Since(start) > 15*time.Second {
				t.Fatalf("authorization did not refresh on the existing mount: %s", label)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Logf("same-mount authorization %s: %s", label, time.Since(start).Round(time.Millisecond))
	}
	readable := func(name, want string) bool {
		data, err := os.ReadFile(name)
		return err == nil && string(data) == want
	}
	listing := func(wantBackend bool) bool {
		entries, err := os.ReadDir(mountpoint)
		if err != nil {
			return false
		}
		found := false
		for _, entry := range entries {
			found = found || entry.Name() == "backend"
		}
		return found == wantBackend
	}
	if !listing(false) {
		t.Fatal("initial frontend-only listing is incorrect")
	}
	checkWriter := mountedHandleProbe(t, frontend, `exec 3<> "$1"; printf frontend >&3`, `printf forbidden >&3`)
	checkWriterAfterRestore := mountedHandleProbe(t, frontend, `exec 3<> "$1"; printf frontend >&3`, `printf forbidden >&3`)
	// Change an existing role grant without changing the identity's membership.
	f.config.Projects["acme"].Roles["frontend"][0].Writable = false
	f.save(t)
	wait("writable to read-only", func() bool {
		file, err := os.OpenFile(frontend, os.O_WRONLY, 0)
		if err == nil {
			_ = file.Close()
			return false
		}
		// A transient disconnect alone must not satisfy the read-only check.
		return readable(frontend, "frontend")
	})
	checkWriter()
	// A membership change grants backend and retains frontend read-only.
	u := original
	u.Projects = map[string][]string{"acme": {"backend"}}
	f.config.Users["alice"] = u
	f.save(t)
	wait("directory grant added", func() bool { return listing(true) && readable(backend, "backend") })
	checkReader := mountedHandleProbe(t, backend, `exec 3< "$1"; IFS= read -r -n 1 byte <&3`, `IFS= read -r -n 1 byte <&3`)
	// Restore frontend membership, dropping backend on this same mount.
	f.config.Users["alice"] = original
	f.save(t)
	wait("directory grant removed", func() bool {
		_, err := os.ReadFile(backend)
		return err != nil && listing(false) && readable(frontend, "frontend")
	})
	checkReader()
	// Removing project membership or the approved key must also deny reconnects.
	for _, change := range []string{"membership", "key"} {
		u := original
		if change == "membership" {
			u.Projects = nil
		} else {
			u.PublicKeys = []string{string(ssh.MarshalAuthorizedKey(f.bob.PublicKey()))}
		}
		f.config.Users["alice"] = u
		f.save(t)
		wait(change+" revoked", func() bool {
			_, err := os.ReadFile(frontend)
			return err != nil
		})
		// Repeat a new open: a reconnect must not reuse the previous authorization.
		if data, err := os.ReadFile(frontend); err == nil {
			t.Fatalf("revoked %s still read data: %q", change, data)
		}
		f.config.Users["alice"] = original
		f.save(t)
		wait(change+" restored", func() bool { return readable(frontend, "frontend") })
	}
	f.config.Projects["acme"].Roles["frontend"][0] = grant
	f.save(t)
	wait("read-only to writable", func() bool {
		file, err := os.OpenFile(frontend, os.O_WRONLY, 0)
		if err != nil {
			return false
		}
		_, writeErr := io.WriteString(file, "frontend")
		closeErr := file.Close()
		return writeErr == nil && closeErr == nil
	})
	checkWriterAfterRestore()
	if !readable(frontend, "frontend") {
		t.Fatal("old mount handle changed file contents after restoration")
	}
}

// Keep mount handles in a separate client process. The gateway shares this test
// process; inheriting a FUSE descriptor into a new sandbox would flush it during
// exec while SSHFS is waiting for that sandbox to reconnect, deadlocking the test.
func mountedHandleProbe(t *testing.T, name, open, operation string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	script := open + ` || exit 1
printf 'ready\n'
IFS= read -r command || exit 1
if ` + operation + `; then printf 'allowed\n'; else printf 'denied\n'; fi`
	cmd := exec.CommandContext(ctx, "bash", "-c", script, "--", name)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	waited := false
	t.Cleanup(func() {
		cancel()
		_ = stdin.Close()
		if !waited {
			_ = cmd.Wait()
		}
	})
	reader := bufio.NewReader(stdout)
	if ready, err := reader.ReadString('\n'); err != nil || ready != "ready\n" {
		t.Fatalf("open handle probe: %q %v", ready, err)
	}
	return func() {
		t.Helper()
		if _, err := io.WriteString(stdin, "check\n"); err != nil {
			t.Fatal(err)
		}
		result, readErr := reader.ReadString('\n')
		err := cmd.Wait()
		waited = true
		if readErr != nil || err != nil || result != "denied\n" {
			t.Fatalf("old mount handle usable after revocation: result=%q read=%v process=%v", result, readErr, err)
		}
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
