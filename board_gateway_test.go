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
)

func TestBoardUsesAuthenticatedProjectAndAuthor(t *testing.T) {
	f := newGatewayFixture(t)
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "filesystem"}
	otherPolicy := f.config.Projects["acme"]
	otherPolicy.RunsRoot = filepath.Join(f.dir, "other-runs")
	f.config.Projects["other"] = otherPolicy
	u := f.config.Users["alice"]
	u.Projects["other"] = []string{"frontend"}
	f.config.Users["alice"] = u
	f.save(t)
	f.start(t)
	call := func(login string, body string) board.Response {
		t.Helper()
		client, err := f.dial(login, f.alice)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = client.Close() }()
		session, err := client.NewSession()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = session.Close() }()
		session.Stdin = strings.NewReader(body)
		output, err := session.Output("board")
		if err != nil {
			t.Fatal(err)
		}
		var response board.Response
		if err := json.Unmarshal(output, &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	post := call("alice+acme", `{"Action":"post","Body":"Build passed.","RequestID":"build-42"}`)
	if post.Error != "" || post.Message == nil || post.Message.Author != "alice" || post.Message.AuthorKind != "identity" {
		t.Fatalf("post failed or author was not authenticated: %+v", post)
	}
	other := call("alice+other", `{"Action":"messages"}`)
	if other.Error != "" || len(other.Messages) != 0 {
		t.Fatal("another project's messages were exposed")
	}
	spoof := call("alice+acme", `{"Action":"post","Body":"Forged","RequestID":"spoof","Author":"bob"}`)
	if spoof.Error == "" {
		t.Fatal("caller-supplied author accepted")
	}
	if client, err := f.dial("bob+other", f.bob); err == nil {
		_ = client.Close()
		t.Fatal("nonmember could access the board")
	}
}

func TestGatewayChecksAuthorizationBeforeNewRequests(t *testing.T) {
	for _, command := range []string{"board", "sftp", "sftp-views", "watch-access", "run"} {
		for _, change := range []string{"key", "membership", "role", "invalid policy"} {
			if command == "board" && change == "role" {
				continue
			} // Filesystem grants do not authorize messages.
			t.Run(command+"/"+change, func(t *testing.T) {
				f := newGatewayFixture(t)
				// No poll can rescue a request-level authorization failure.
				f.pollInterval = time.Hour
				f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "filesystem"}
				for _, name := range []string{"proc", "dev", "tmp", "work", "output", "project/frontend", "project/backend"} {
					if err := os.MkdirAll(filepath.Join(f.config.Projects["acme"].RuntimeRoot, name), 0755); err != nil {
						t.Fatal(err)
					}
				}
				f.save(t)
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
				u := f.config.Users["alice"]
				switch change {
				case "key":
					u.PublicKeys = f.config.Users["bob"].PublicKeys
				case "membership":
					u.Projects = nil
				case "role":
					f.config.Projects["acme"].Roles["frontend"][0].Writable = false
				}
				f.config.Users["alice"] = u
				f.save(t)
				if change == "invalid policy" {
					if err := os.WriteFile(f.configFile, []byte("{"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				if strings.HasPrefix(command, "sftp") {
					err = session.RequestSubsystem(command)
				} else if command == "run" {
					session.Stdin = strings.NewReader(`{"Command":["/bin/sh"]}`)
					_, err = session.Output("run")
				} else if command == "watch-access" {
					err = session.Start(command)
				} else {
					session.Stdin = strings.NewReader(`{"Action":"post","Body":"Must not be stored","RequestID":"revoked"}`)
					_, err = session.Output("board")
				}
				if err == nil {
					t.Fatal("new request used revoked authorization before the polling interval")
				}
			})
		}
	}
}

func TestBoardRechecksAuthorizationAfterRequestBody(t *testing.T) {
	f := newGatewayFixture(t)
	f.pollInterval = time.Hour
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "filesystem"}
	f.save(t)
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
	stdin, err := session.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Start("board"); err != nil {
		t.Fatal(err)
	}
	// The command has been accepted, but no complete request body has arrived.
	u := f.config.Users["alice"]
	u.Projects = nil
	f.config.Users["alice"] = u
	f.save(t)
	_, _ = stdin.Write([]byte(`{"Action":"post","Body":"Must not be stored","RequestID":"slow-revoked"}`))
	_ = stdin.Close()
	if err := session.Wait(); err == nil {
		t.Fatal("a delayed board body used authorization revoked after command acceptance")
	}
	store, err := board.Open(t.Context(), *f.config.Board)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	response, err := store.Handle(t.Context(), "acme", board.Actor{Name: "admin", Kind: "identity"}, board.Request{Action: "messages"})
	if err != nil || len(response.Messages) != 0 {
		t.Fatalf("revoked post reached SQLite: %+v %v", response, err)
	}
}
