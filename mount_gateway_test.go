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
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/boardservice"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"

	"golang.org/x/crypto/ssh"
)

type gatewayFixture struct {
	dir, configFile, address, aliceKeyFile string
	config                                 gateway.Config
	host, alice, bob                       ssh.Signer
	pollInterval                           time.Duration
	boardStop                              func()
}

func newGatewayFixture(t *testing.T) *gatewayFixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &gatewayFixture{dir: dir, configFile: filepath.Join(dir, "gateway.json")}
	key := func(name string) (ssh.Signer, string) {
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(private)
		if err != nil {
			t.Fatal(err)
		}
		block, err := ssh.MarshalPrivateKey(private, "anton-fs test")
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, pem.EncodeToMemory(block), 0600); err != nil {
			t.Fatal(err)
		}
		return signer, file
	}
	var hostFile string
	f.host, hostFile = key("host_key")
	f.alice, f.aliceKeyFile = key("alice_key")
	f.bob, _ = key("bob_key")
	p := sandbox.Policy{
		Root: filepath.Join(dir, "data"), RunsRoot: filepath.Join(dir, "runs"), RuntimeRoot: filepath.Join(dir, "runtime"),
		Identity: sandbox.Identity{UID: 1000, GID: 1000}, Limits: sandbox.Limits{MemoryBytes: 128 << 20, PIDs: 32, CPUQuota: 100000},
		Roles: map[string][]sandbox.Grant{
			"frontend": {{Path: "frontend", Target: "/project/frontend", Writable: true}},
			"backend":  {{Path: "frontend", Target: "/project/frontend"}, {Path: "backend", Target: "/project/backend", Writable: true}},
		},
	}
	for _, dir := range []string{p.Root + "/frontend", p.Root + "/backend", p.RunsRoot, p.RuntimeRoot} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	f.config = gateway.Config{Listen: "127.0.0.1:0", HostKeyFile: hostFile, WorkerExecutable: "/usr/local/bin/anton-fs", MaxSessionSeconds: 300, MaxConnections: 16,
		Runner: sandbox.RunnerConfig{Executable: "/usr/bin/bwrap", CgroupParent: "/sys/fs/cgroup"},
		Users: map[string]gateway.User{
			"alice": {PublicKeys: []string{string(ssh.MarshalAuthorizedKey(f.alice.PublicKey()))}, Projects: map[string][]string{"acme": {"frontend"}}},
			"bob":   {PublicKeys: []string{string(ssh.MarshalAuthorizedKey(f.bob.PublicKey()))}, Projects: map[string][]string{"acme": {"backend"}}},
		}, Projects: map[string]sandbox.Policy{"acme": p},
	}
	socketDir, err := os.MkdirTemp("", "swarm-board-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socketDir, err = filepath.EvalSymlinks(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	f.config.BoardServiceSocket = filepath.Join(socketDir, "board.sock")
	f.save(t)
	return f
}

func (f *gatewayFixture) save(t *testing.T) {
	t.Helper()
	data, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	temp := f.configFile + ".new"
	if err := os.WriteFile(temp, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temp, f.configFile); err != nil {
		t.Fatal(err)
	}
}

func (f *gatewayFixture) startBoard(t *testing.T) {
	t.Helper()
	if f.boardStop != nil {
		return
	}
	if binary := os.Getenv("ANTONFS_TEST_BINARY"); binary != "" {
		ctx, cancel := context.WithCancel(context.Background())
		command := exec.CommandContext(ctx, binary, "board", "serve", "--config", f.configFile)
		command.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
		if err := command.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- command.Wait() }()
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			cancel()
			if err := <-done; err != nil && ctx.Err() == nil {
				t.Error(err)
			}
			f.boardStop = nil
		}
		f.boardStop = stop
		t.Cleanup(stop)
		deadline := time.Now().Add(5 * time.Second)
		for {
			conn, err := net.DialTimeout("unix", f.config.BoardServiceSocket, 100*time.Millisecond)
			if err == nil {
				_ = conn.Close()
				break
			}
			if time.Now().After(deadline) {
				stop()
				t.Fatal("independent board process failed to listen")
			}
			time.Sleep(10 * time.Millisecond)
		}
		return
	}
	listener, cleanup, err := boardservice.Listen(f.config.BoardServiceSocket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- boardservice.New(f.configFile).Serve(ctx, listener) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("board service failed to stop")
		}
		cleanup()
		f.boardStop = nil
	}
	f.boardStop = stop
	t.Cleanup(stop)
}

func (f *gatewayFixture) start(t *testing.T) func() {
	t.Helper()
	f.startBoard(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.address = listener.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	interval := f.pollInterval
	if interval == 0 {
		interval = 20 * time.Millisecond
	}
	done := make(chan error, 1)
	go func() {
		done <- (gateway.Server{ConfigFile: f.configFile, PollInterval: interval}).Serve(ctx, listener)
	}()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		_ = listener.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("gateway failed to stop")
		}
	}
	t.Cleanup(stop)
	return stop
}

func (f *gatewayFixture) dial(login string, signer ssh.Signer) (*ssh.Client, error) {
	return ssh.Dial("tcp", f.address, &ssh.ClientConfig{User: login, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.FixedHostKey(f.host.PublicKey()), Timeout: 3 * time.Second})
}

func TestGatewayAuthenticationAndDiscovery(t *testing.T) {
	f := newGatewayFixture(t)
	f.start(t)
	client, err := f.dial("alice", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	output, err := session.Output("projects")
	if err != nil || strings.TrimSpace(string(output)) != `["acme"]` {
		t.Fatalf("projects: %q %v", output, err)
	}
	_ = client.Close()
	for _, login := range []string{"unknown", "alice+unknown", "alice+../acme", "alice+acme+admin"} {
		if c, err := f.dial(login, f.alice); err == nil {
			_ = c.Close()
			t.Fatalf("unauthorized login accepted: %s", login)
		}
	}
	if c, err := f.dial("alice", f.bob); err == nil {
		_ = c.Close()
		t.Fatal("another user's key accepted")
	}
	if c, err := ssh.Dial("tcp", f.address, &ssh.ClientConfig{User: "alice", Auth: []ssh.AuthMethod{ssh.PublicKeys(f.alice)}, HostKeyCallback: ssh.FixedHostKey(f.bob.PublicKey()), Timeout: 3 * time.Second}); err == nil {
		_ = c.Close()
		t.Fatal("wrong host key accepted")
	}
	for _, command := range []string{"/bin/sh", "projects; id"} {
		c, err := f.dial("alice+acme", f.alice)
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Run(command); err == nil {
			t.Fatalf("remote command accepted: %s", command)
		}
		_ = s.Close()
		_ = c.Close()
	}
	c, err := f.dial("alice", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if conn, err := c.Dial("tcp", "127.0.0.1:22"); err == nil {
		_ = conn.Close()
		t.Fatal("port forwarding accepted")
	}
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.RequestSubsystem("sftp"); err == nil {
		t.Fatal("SFTP without project accepted")
	}
}

func TestGatewayRevocationAndExpiry(t *testing.T) {
	for _, change := range []string{"key", "role", "membership", "invalid configuration", "runner", "expiry"} {
		t.Run(change, func(t *testing.T) {
			f := newGatewayFixture(t)
			if change == "expiry" {
				f.config.MaxSessionSeconds = 1
				f.save(t)
			}
			f.start(t)
			c, err := f.dial("alice+acme", f.alice)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			done := make(chan error, 1)
			go func() { done <- c.Wait() }()
			session, err := c.NewSession()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = session.Close() }()
			if err := session.Start("watch-access"); err != nil {
				t.Fatal(err)
			}
			// Ensure the post-auth policy snapshot has been established.
			if _, _, err := c.SendRequest("keepalive@test", true, nil); err != nil {
				t.Fatal(err)
			}
			u := f.config.Users["alice"]
			switch change {
			case "key":
				u.PublicKeys = []string{string(ssh.MarshalAuthorizedKey(f.bob.PublicKey()))}
			case "role":
				p := f.config.Projects["acme"]
				p.Roles["frontend"][0].Writable = false
				f.config.Projects["acme"] = p
			case "runner":
				f.config.Runner.Type = "gvisor"
				f.config.Runner.Executable = "/usr/local/bin/runsc"
			case "membership":
				delete(u.Projects, "acme")
			}
			f.config.Users["alice"] = u
			if change == "invalid configuration" {
				if err := os.WriteFile(f.configFile, []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				f.save(t)
			}
			select {
			case err := <-done:
				t.Logf("connection ended after revocation: %v", err)
			case <-time.After(4 * time.Second):
				t.Fatal("session survived revocation or expiry")
			}
		})
	}
}

func TestGatewayChannelAdmissionUsesCurrentIdentity(t *testing.T) {
	for _, change := range []string{"key", "membership"} {
		t.Run(change, func(t *testing.T) {
			f := newGatewayFixture(t)
			f.pollInterval = time.Hour
			f.start(t)
			c, err := f.dial("alice+acme", f.alice)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			// Wait for the gateway's post-authentication snapshot.
			if _, _, err := c.SendRequest("keepalive@test", true, nil); err != nil {
				t.Fatal(err)
			}
			u := f.config.Users["alice"]
			if change == "key" {
				u.PublicKeys = []string{string(ssh.MarshalAuthorizedKey(f.bob.PublicKey()))}
			} else {
				delete(u.Projects, "acme")
			}
			f.config.Users["alice"] = u
			f.save(t)
			if session, err := c.NewSession(); err == nil {
				_ = session.Close()
				t.Fatal("gateway admitted a new channel after revocation")
			}
		})
	}
}

func TestGatewayHostKeyAndConnectionCapApplyOnRestart(t *testing.T) {
	f := newGatewayFixture(t)
	stop := f.start(t)
	first, err := f.dial("alice", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()

	// Fixtures are disposable. Reuse the second key file as the new host key.
	f.config.HostKeyFile = filepath.Join(f.dir, "bob_key")
	f.config.MaxConnections = 1
	f.save(t)
	second, err := f.dial("alice", f.alice)
	if err != nil {
		t.Fatalf("running gateway should retain its configured pin and capacity: %v", err)
	}
	_ = second.Close()
	stop()

	f.start(t)
	f.host = f.bob
	firstAfterRestart, err := f.dial("alice", f.alice)
	if err != nil {
		t.Fatalf("restarted gateway did not accept the new host pin: %v", err)
	}
	defer func() { _ = firstAfterRestart.Close() }()
	if c, err := f.dial("alice", f.alice); err == nil {
		_ = c.Close()
		t.Fatal("restarted gateway exceeded the new connection cap")
	}
}

func TestMountClientLoginPinsHostAndSavesProfile(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH client required")
	}
	f := newGatewayFixture(t)
	f.start(t)
	profile := mountclient.Profile{Server: f.address, User: "alice", IdentityFile: f.aliceKeyFile, HostKey: string(ssh.MarshalAuthorizedKey(f.host.PublicKey()))}
	file := filepath.Join(f.dir, "client", "profile.json")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	projects, err := mountclient.Login(ctx, file, profile, io.Discard)
	if err != nil || len(projects) != 1 || projects[0] != "acme" {
		t.Fatalf("login: %v %v", projects, err)
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("profile permissions: %v %v", info, err)
	}
	if _, err := mountclient.Load(file); err != nil {
		t.Fatal(err)
	}
	profile.HostKey = string(ssh.MarshalAuthorizedKey(f.bob.PublicKey()))
	if _, err := mountclient.Login(ctx, file, profile, io.Discard); err == nil {
		t.Fatal("login accepted wrong pinned key")
	}
	saved, err := mountclient.Load(file)
	if err != nil || saved.HostKey == profile.HostKey {
		t.Fatal("failed login overwrote working profile")
	}
}

func TestMountClientBackendSelection(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("SSHFS client supports macOS and Linux")
	}
	for _, backend := range []string{"other", "fskit,allow_other"} {
		err := mountclient.Mount(context.Background(), mountclient.Profile{}, "acme", t.TempDir(), backend, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "backend") {
			t.Fatalf("unsupported backend %q was not rejected before connecting: %v", backend, err)
		}
	}
	if runtime.GOOS != "darwin" {
		err := mountclient.Mount(context.Background(), mountclient.Profile{}, "acme", t.TempDir(), "fskit", io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "backend") {
			t.Fatalf("FSKit accepted outside macOS: %v", err)
		}
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("OpenSSH client required")
	}
	f := newGatewayFixture(t)
	f.start(t)
	profile := mountclient.Profile{Server: f.address, User: "alice", IdentityFile: f.aliceKeyFile, HostKey: string(ssh.MarshalAuthorizedKey(f.host.PublicKey()))}
	dir := t.TempDir()
	record := filepath.Join(dir, "arguments")
	if err := os.WriteFile(filepath.Join(dir, "sshfs"), []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then printf '%s\\n' \"$ANTONFS_TEST_SSHFS_VERSION\"; exit 0; fi\nprintf '%s\\n' \"$@\" > \"$ANTONFS_TEST_MOUNT_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ANTONFS_TEST_MOUNT_ARGS", record)
	t.Setenv("ANTONFS_TEST_SSHFS_VERSION", "SSHFS version 3.7.7")
	backends := []string{""}
	if runtime.GOOS == "darwin" {
		backends = append(backends, "fskit")
	}
	for _, backend := range backends {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var diagnostics strings.Builder
		err := mountclient.Mount(ctx, profile, "acme", t.TempDir(), backend, io.Discard, &diagnostics)
		cancel()
		if backend == "fskit" {
			// The fake records arguments and exits without mounting. Managed
			// views must reject that instead of publishing a local directory.
			if err == nil || !strings.Contains(err.Error(), "SSHFS stopped") {
				t.Fatalf("fake FSKit mount was not rejected: %v", err)
			}
			if !strings.Contains(diagnostics.String(), "warning: FSKit") || !strings.Contains(err.Error(), "File System Extensions") {
				t.Fatalf("missing FSKit guidance: %q, %v", diagnostics.String(), err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "darwin" && backend == "" && !strings.Contains(diagnostics.String(), "warning:") {
			t.Fatalf("missing default macFUSE warning: %q", diagnostics.String())
		}
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		args := string(data)
		for _, option := range []string{"reconnect", "direct_io", "no_readahead", "cache=no", "attr_timeout=0", "entry_timeout=0", "negative_timeout=0", "sshfs_sync"} {
			if !strings.Contains(args, "\n"+option+"\n") {
				t.Fatalf("mount lacks authorization refresh/freshness option %s: %s", option, args)
			}
		}
		if strings.Contains(args, "backend=fskit\n") != (backend == "fskit") || !strings.Contains(args, "alice+acme@anton-fs:/\n") {
			t.Fatalf("wrong SSHFS arguments for backend %q: %s", backend, args)
		}
		if strings.Contains(args, "volname=anton\n") != (runtime.GOOS == "darwin") {
			t.Fatalf("incorrect volume label for %s: %s", runtime.GOOS, args)
		}
		if strings.Contains(args, "sftp_server=sftp-views\n") != (backend == "fskit") {
			t.Fatalf("incorrect versioned-view subsystem: %s", args)
		}
	}
	if runtime.GOOS == "darwin" {
		for _, version := range []string{"SSHFS version 3.7.5", "SSHFS version 3.7.6", "unrecognized version"} {
			t.Setenv("ANTONFS_TEST_SSHFS_VERSION", version)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			err := mountclient.Mount(ctx, profile, "acme", t.TempDir(), "fskit", io.Discard, io.Discard)
			cancel()
			if err == nil || !strings.Contains(err.Error(), "3.7.7") {
				t.Fatalf("FSKit accepted incompatible SSHFS %q: %v", version, err)
			}
		}
	}
}

// File sessions never receive /work and /output, so preparing one must not
// leave a run directory behind when the worker starts or fails.
func TestFileSessionsDoNotAllocateRunDirectories(t *testing.T) {
	f := newGatewayFixture(t)
	// Let the gateway finish preparing the worker view before the runner fails.
	for _, dir := range []string{"proc", "dev", "tmp", "work", "output", "project/frontend"} {
		if err := os.MkdirAll(filepath.Join(f.config.Projects["acme"].RuntimeRoot, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	f.start(t)
	client, err := f.dial("alice+acme", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	if err := session.RequestSubsystem("sftp"); err != nil {
		t.Fatalf("SFTP subsystem was not admitted: %v", err)
	}
	if err := session.Wait(); err == nil {
		t.Fatal("file session succeeded without a worker executable")
	}
	if runs, err := os.ReadDir(f.config.Projects["acme"].RunsRoot); err != nil || len(runs) != 0 {
		t.Fatalf("file session allocated a run directory: %v %v", runs, err)
	}
}

// One identity cannot hold every connection, and the limit leaves room for
// other identities.
func TestPerIdentityConnectionLimit(t *testing.T) {
	f := newGatewayFixture(t)
	f.config.MaxConnections = 3
	f.config.MaxConnectionsPerIdentity = 1
	f.save(t)
	f.start(t)
	first, err := f.dial("alice+acme", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	// The gateway can count a connection only after authentication, so an
	// over-limit connection completes its handshake and is then closed.
	second, err := f.dial("alice", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- second.Wait() }()
	select {
	case err := <-closed:
		t.Logf("over-limit connection ended: %v", err)
	case <-time.After(5 * time.Second):
		_ = second.Close()
		t.Fatal("identity kept a second connection over its limit")
	}
	if session, err := first.NewSession(); err != nil {
		t.Fatalf("refusing a second connection disturbed the first: %v", err)
	} else {
		_ = session.Close()
	}
	other, err := f.dial("bob+acme", f.bob)
	if err != nil {
		t.Fatalf("another identity was crowded out: %v", err)
	}
	_ = other.Close()
	_ = first.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		next, err := f.dial("alice+acme", f.alice)
		if err == nil {
			session, err := next.NewSession()
			_ = next.Close()
			if err == nil {
				_ = session.Close()
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("closed connection kept the identity over its limit: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestGatewayConfigurationRejectsInvalidAccess(t *testing.T) {
	for _, change := range []string{"unknown role", "unknown project", "empty keys", "key options", "client-selected agents", "unbounded session", "unbounded connections", "unknown runner", "relative runner", "retention within session", "negative retention", "identity limit above connections"} {
		t.Run(change, func(t *testing.T) {
			f := newGatewayFixture(t)
			u := f.config.Users["alice"]
			switch change {
			case "unknown role":
				u.Projects["acme"] = []string{"admin"}
			case "unknown project":
				u.Projects["private"] = []string{"frontend"}
			case "empty keys":
				u.PublicKeys = nil
			case "key options":
				u.PublicKeys[0] = `command="/bin/sh" ` + u.PublicKeys[0]
			case "client-selected agents":
				p := f.config.Projects["acme"]
				p.Agents = map[string][]string{"alice": {"backend"}}
				f.config.Projects["acme"] = p
			case "unknown runner":
				f.config.Runner.Type = "gvisro"
			case "relative runner":
				f.config.Runner.Executable = "runsc"
			case "unbounded session":
				f.config.MaxSessionSeconds = 0
			case "unbounded connections":
				f.config.MaxConnections = 0
			case "retention within session":
				f.config.RunRetentionSeconds = f.config.MaxSessionSeconds
			case "negative retention":
				f.config.RunRetentionSeconds = -1
			case "identity limit above connections":
				f.config.MaxConnectionsPerIdentity = f.config.MaxConnections + 1
			}
			f.config.Users["alice"] = u
			f.save(t)
			if _, err := gateway.ReadConfig(f.configFile); err == nil {
				t.Fatal("invalid access configuration accepted")
			}
		})
	}
}

// The watch is independent of SFTP activity, so client-side caches cannot keep
// a managed view published after the server observes a policy change.
func TestAccessWatchRevisionAndRevocation(t *testing.T) {
	f := newGatewayFixture(t)
	f.start(t)
	open := func() (*ssh.Client, *ssh.Session, gateway.AccessView) {
		t.Helper()
		client, err := f.dial("alice+acme", f.alice)
		if err != nil {
			t.Fatal(err)
		}
		session, err := client.NewSession()
		if err != nil {
			_ = client.Close()
			t.Fatal(err)
		}
		output, err := session.StdoutPipe()
		if err != nil {
			_ = client.Close()
			t.Fatal(err)
		}
		if err := session.Start("watch-access"); err != nil {
			_ = client.Close()
			t.Fatal(err)
		}
		var view gateway.AccessView
		if err := json.NewDecoder(output).Decode(&view); err != nil {
			_ = client.Close()
			t.Fatal(err)
		}
		if view.Version != 1 || len(view.Revision) != 64 {
			t.Fatalf("invalid watch frame: %+v", view)
		}
		return client, session, view
	}
	client, session, before := open()
	defer func() { _ = client.Close() }()
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	f.config.Projects["acme"].Roles["frontend"][0].Writable = false
	f.save(t)
	select {
	case err := <-done:
		t.Logf("watch ended after policy change: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("idle access watch survived a policy change")
	}
	next, nextSession, after := open()
	defer func() { _ = next.Close() }()
	if before.Revision == after.Revision {
		t.Fatal("role change did not change the watch revision")
	}
	done = make(chan error, 1)
	go func() { done <- nextSession.Wait() }()
	user := f.config.Users["alice"]
	user.Projects = nil
	f.config.Users["alice"] = user
	f.save(t)
	select {
	case err := <-done:
		t.Logf("watch ended after membership revocation: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("access watch survived membership revocation")
	}
	if revoked, err := f.dial("alice+acme", f.alice); err == nil {
		_ = revoked.Close()
		t.Fatal("revoked membership opened a new watch connection")
	}
}
