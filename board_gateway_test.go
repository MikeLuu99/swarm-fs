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
	"path/filepath"
	"strings"
	"testing"

	"github.com/MikeLuu99/swarm-fs/internal/board"
)

func TestBoardUsesAuthenticatedProjectAndAuthor(t *testing.T) {
	f := newGatewayFixture(t)
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "filesystem"}
	f.config.Projects["other"] = f.config.Projects["acme"]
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
