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

package boardservice

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/boardconfig"
	"github.com/MikeLuu99/swarm-fs/internal/boardrpc"
	"github.com/MikeLuu99/swarm-fs/internal/identity"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"golang.org/x/crypto/ssh"
)

type fixture struct {
	service   *Service
	principal boardrpc.Principal
	config    struct {
		Board              boardconfig.Config
		BoardServiceSocket string
		Projects           map[string]struct{}
		Users              map[string]*identity.User
	}
	file, socket string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	socketDir, err := os.MkdirTemp("", "board-svc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socketDir, err = filepath.EvalSymlinks(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	text := string(ssh.MarshalAuthorizedKey(key))
	f := &fixture{file: filepath.Join(root, "board.json"), socket: filepath.Join(socketDir, "board.sock"), principal: boardrpc.Principal{User: "alice", Project: "demo", PublicKey: text}}
	// This service needs no filesystem roles, paths, runner, FUSE, or Linux.
	f.config.Board = boardconfig.Config{Directory: filepath.Join(root, "db"), Namespace: "independent"}
	f.config.BoardServiceSocket = f.socket
	f.config.Projects = map[string]struct{}{"demo": {}}
	f.config.Users = map[string]*identity.User{"alice": {PublicKeys: []string{text}, Projects: map[string][]string{"demo": {"member"}}}}
	f.save(t)
	f.service = New(f.file)
	return f
}

func (f *fixture) save(t *testing.T) {
	t.Helper()
	data, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.file+".new", data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.file+".new", f.file); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneBoardAndWait(t *testing.T) {
	f := newFixture(t)
	listener, cleanup, err := Listen(f.socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.service.Serve(ctx, listener) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		cleanup()
	}()
	info, err := os.Stat(f.socket)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("socket is not private")
	}
	first, err := boardrpc.Call(t.Context(), f.socket, boardrpc.Envelope{Principal: f.principal, Request: protocol.BoardRequest{Action: "post", Body: "first", RequestID: "first"}})
	if err != nil || first.Message == nil || first.Message.Author != "alice" {
		t.Fatalf("post: %+v %v", first, err)
	}
	result := make(chan protocol.BoardResponse, 1)
	errors := make(chan error, 1)
	go func() {
		response, err := boardrpc.Call(t.Context(), f.socket, boardrpc.Envelope{Principal: f.principal, Request: protocol.BoardRequest{Action: "wait", After: first.Message.ID, WaitSeconds: 3}})
		result <- response
		errors <- err
	}()
	waitForWaiter(t, f.service)
	select {
	case <-result:
		t.Fatal("wait returned before activity")
	default:
	}
	second, err := boardrpc.Call(t.Context(), f.socket, boardrpc.Envelope{Principal: f.principal, Request: protocol.BoardRequest{Action: "post", Body: "second", RequestID: "second"}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case response := <-result:
		if err := <-errors; err != nil || len(response.Messages) != 1 || response.Messages[0].ID != second.Message.ID {
			t.Fatalf("wait: %+v %v", response, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("message did not wake waiting client")
	}
	empty, err := f.service.Handle(t.Context(), boardrpc.Envelope{Principal: f.principal, Request: protocol.BoardRequest{Action: "wait", After: second.Message.ID, WaitSeconds: 1}})
	if err != nil || len(empty.Messages) != 0 || empty.NextCursor != second.Message.ID {
		t.Fatalf("timeout cursor: %+v %v", empty, err)
	}
}

func waitForWaiter(t *testing.T, s *Service) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(s.waits) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("wait did not start")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestWaitRechecksAuthorityAndCancellation(t *testing.T) {
	for _, change := range []string{"key", "membership", "storage", "cancel"} {
		t.Run(change, func(t *testing.T) {
			f := newFixture(t)
			seed, err := f.service.Handle(t.Context(), boardrpc.Envelope{Principal: f.principal, Request: protocol.BoardRequest{Action: "post", Body: "seed", RequestID: "seed"}})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := f.service.Handle(ctx, boardrpc.Envelope{Principal: f.principal, Request: protocol.BoardRequest{Action: "wait", After: seed.Message.ID, WaitSeconds: 5}})
				done <- err
			}()
			waitForWaiter(t, f.service)
			user := f.config.Users["alice"]
			switch change {
			case "key":
				user.PublicKeys = []string{}
			case "membership":
				user.Projects = map[string][]string{}
			case "storage":
				f.config.Board.Namespace = "changed"
			case "cancel":
				cancel()
			}
			f.save(t)
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("wait survived revocation/change")
				}
				if change == "cancel" && !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("wait did not recheck access")
			}
		})
	}
}

func TestSocketOwnershipAndRestart(t *testing.T) {
	f := newFixture(t)
	_, cleanup, err := Listen(f.socket)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Listen(f.socket); err == nil {
		t.Fatal("second service stole active socket")
	}
	cleanup()
	// A crashed process releases its lock but can leave a stale socket inode.
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: f.socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	_ = stale.Close()
	listener, restartCleanup, err := Listen(f.socket)
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
	restartCleanup()
	if err := os.WriteFile(f.socket, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Listen(f.socket); err == nil {
		t.Fatal("replaced an ordinary file")
	}
	data, err := os.ReadFile(f.socket)
	if err != nil || string(data) != "preserve" {
		t.Fatal("socket startup changed existing data")
	}
}
