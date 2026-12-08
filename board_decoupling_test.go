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
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
)

func replaceBoardConfig(t *testing.T, f *gatewayFixture, boardValue, socket json.RawMessage) {
	t.Helper()
	raw, err := json.Marshal(f.config)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["Board"], fields["BoardServiceSocket"] = boardValue, socket
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	temporary := f.configFile + ".new"
	if err := os.WriteFile(temporary, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temporary, f.configFile); err != nil {
		t.Fatal(err)
	}
}

func accessRevision(t *testing.T, f *gatewayFixture) string {
	t.Helper()
	conn, err := f.dial("alice+acme", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	session, err := conn.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	output, err := session.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Start("watch-access"); err != nil {
		t.Fatal(err)
	}
	var view gateway.AccessView
	if err := json.NewDecoder(output).Decode(&view); err != nil {
		t.Fatal(err)
	}
	return view.Revision
}

func TestBoardFailuresDoNotRevokeFilesystem(t *testing.T) {
	f := newGatewayFixture(t)
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "decoupled"}
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	request := client.BoardRequest{Action: "post", Body: "Durable before restart", RequestID: "before-restart"}
	posted, err := alice.Board(t.Context(), request)
	if err != nil || posted.Message == nil {
		t.Fatalf("initial post: %+v %v", posted, err)
	}
	conn, err := f.dial("alice+acme", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	session, err := conn.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	output, err := session.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Start("watch-access"); err != nil {
		t.Fatal(err)
	}
	var initial gateway.AccessView
	if err := json.NewDecoder(output).Decode(&initial); err != nil {
		t.Fatal(err)
	}
	badStorage := filepath.Join(f.dir, "not-a-directory")
	if err := os.WriteFile(badStorage, []byte("preserve me"), 0600); err != nil {
		t.Fatal(err)
	}
	socket := fixtureJSON(t, f.config.BoardServiceSocket)
	variants := []struct {
		name          string
		board, socket json.RawMessage
	}{
		{"disabled", nil, socket},
		{"invalid directory", fixtureJSON(t, board.Config{Directory: "relative", Namespace: "decoupled"}), socket},
		{"invalid namespace", fixtureJSON(t, board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "bad/name"}), socket},
		{"malformed board section", json.RawMessage(`"wrong type"`), socket},
		{"invalid socket type", fixtureJSON(t, f.config.Board), json.RawMessage("42")},
		{"unsafe storage", fixtureJSON(t, board.Config{Directory: f.config.Projects["acme"].Root, Namespace: "decoupled"}), socket},
		{"unavailable storage", fixtureJSON(t, board.Config{Directory: badStorage, Namespace: "decoupled"}), socket},
	}
	for _, variant := range variants {
		t.Run(variant.name, func(t *testing.T) {
			replaceBoardConfig(t, f, variant.board, variant.socket)
			if got := accessRevision(t, f); got != initial.Revision {
				t.Fatal("board settings changed the filesystem view revision")
			}
			time.Sleep(60 * time.Millisecond)
			if _, _, err := conn.SendRequest("keepalive@test", true, nil); err != nil {
				t.Fatalf("board settings disconnected the existing file session: %v", err)
			}
			if _, err := alice.Board(t.Context(), client.BoardRequest{Action: "messages"}); err == nil {
				t.Fatal("invalid/unavailable board unexpectedly served requests")
			}
		})
	}
	disabled := false
	f.config.BoardEnabled = &disabled
	f.save(t)
	if _, err := alice.Board(t.Context(), client.BoardRequest{Action: "messages"}); err == nil {
		t.Fatal("explicitly disabled service accepted a request")
	}
	if accessRevision(t, f) != initial.Revision {
		t.Fatal("disabling the board changed the file view")
	}
	f.config.BoardEnabled = nil
	f.save(t)
	f.boardStop()
	if _, err := alice.Board(t.Context(), client.BoardRequest{Action: "messages"}); err == nil {
		t.Fatal("stopped service accepted a request")
	}
	if accessRevision(t, f) != initial.Revision {
		t.Fatal("board outage changed file access")
	}
	if _, _, err := conn.SendRequest("keepalive@test", true, nil); err != nil {
		t.Fatal("board outage disconnected the file session")
	}
	f.startBoard(t)
	replay, err := alice.Board(t.Context(), request)
	if err != nil || !replay.Replayed || replay.Message == nil || replay.Message.ID != posted.Message.ID {
		t.Fatalf("board restart lost history/idempotency: %+v %v", replay, err)
	}
}

func TestBoardRequestIgnoresFilesystemRoleRevision(t *testing.T) {
	f := newGatewayFixture(t)
	f.pollInterval = time.Hour
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "role-independent"}
	f.save(t)
	f.start(t)
	bob := fixtureClient(t, f, "bob", f.bob)
	seed, err := bob.Board(t.Context(), client.BoardRequest{Action: "post", Body: "seed", RequestID: "seed"})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := f.dial("alice+acme", f.alice)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	session, err := conn.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	stdin, err := session.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	session.Stdout = &output
	if err := session.Start("board"); err != nil {
		t.Fatal(err)
	}
	// The board command is accepted under the old file view, and its body arrives
	// after a file-only grant change. Its board membership remains approved.
	f.config.Projects["acme"].Roles["frontend"][0].Writable = false
	f.save(t)
	body, _ := json.Marshal(client.BoardRequest{Action: "wait", After: seed.Message.ID, WaitSeconds: 3})
	if _, err := stdin.Write(body); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	posted, err := bob.Board(t.Context(), client.BoardRequest{Action: "post", Body: "review ready", RequestID: "after-role"})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Wait(); err != nil {
		t.Fatalf("file grant change revoked board access: %v", err)
	}
	var response client.BoardResponse
	if err := json.Unmarshal([]byte(output.String()), &response); err != nil || response.Error != "" || len(response.Messages) != 1 || response.Messages[0].ID != posted.Message.ID {
		t.Fatalf("wait delivery: %+v %v", response, err)
	}
}
