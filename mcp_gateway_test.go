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
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/ssh"
)

func fixtureMCP(t *testing.T, remote *client.Client, groups mcpserver.Groups) *mcp.ClientSession {
	t.Helper()
	return fixtureMCPWithOptions(t, remote, mcpserver.Options{Groups: groups})
}

func fixtureMCPWithOptions(t *testing.T, remote *client.Client, options mcpserver.Options) *mcp.ClientSession {
	t.Helper()
	server, err := mcpserver.New(t.Context(), remote, options)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	serving, err := server.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serving.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "gateway-test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// CONTRACT: mcp.CallToolParams.Arguments accepts tool-specific JSON values.
func mcpCall[T any](t *testing.T, s *mcp.ClientSession, name string, args any) (mcpserver.Output[T], bool) {
	t.Helper()
	result, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var output mcpserver.Output[T]
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &output); err != nil {
		t.Fatal(err)
	}
	if output.Status == "" {
		t.Fatalf("missing structured result: %+v", result)
	}
	if result.IsError {
		t.Logf("MCP %s: %s", name, data[:min(len(data), 4096)])
	}
	return output, result.IsError
}

func TestMCPGatewayBoardAuthorization(t *testing.T) {
	f := newGatewayFixture(t)
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "mcp-test"}
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	session := fixtureMCP(t, alice, mcpserver.Groups{Board: true, Exec: true})
	post, failed := mcpCall[client.BoardResponse](t, session, "swarm_board_post", map[string]any{"body": "artifact ready", "request_id": "shared-id"})
	if failed || post.Result.Message == nil || post.Result.Message.Author != "alice" {
		t.Fatalf("post: %+v", post)
	}
	replay, err := alice.Board(t.Context(), client.BoardRequest{Action: "post", Channel: "general", Body: "artifact ready", RequestID: "shared-id"})
	if err != nil || !replay.Replayed || replay.Message.ID != post.Result.Message.ID {
		t.Fatalf("SDK/MCP retry differs: %+v %v", replay, err)
	}
	messages, err := bob.Board(t.Context(), client.BoardRequest{Action: "messages", Channel: "general", Limit: 50})
	if err != nil || len(messages.Messages) != 1 || messages.Messages[0].Author != "alice" {
		t.Fatalf("peer read: %+v %v", messages, err)
	}
	f.config.Projects["acme"].Roles["frontend"][0].Writable = false
	f.save(t)
	if r, failed := mcpCall[client.BoardResponse](t, session, "swarm_board_read", map[string]any{}); failed || len(r.Result.Messages) != 1 {
		t.Fatalf("file-only change broke board: %+v", r)
	}
	user := f.config.Users["alice"]
	user.Projects = nil
	f.config.Users["alice"] = user
	f.save(t)
	if r, failed := mcpCall[client.BoardResponse](t, session, "swarm_board_read", map[string]any{}); !failed || r.Error == nil {
		t.Fatalf("revoked membership accepted: %+v", r)
	}
	user.Projects = map[string][]string{"acme": {"frontend"}}
	f.config.Users["alice"] = user
	f.save(t)
	if r, failed := mcpCall[client.BoardResponse](t, session, "swarm_board_read", map[string]any{}); failed || len(r.Result.Messages) != 1 {
		t.Fatalf("restored membership required MCP restart: %+v", r)
	}
	marker := filepath.Join(f.dir, "must-not-execute-locally")
	if r, failed := mcpCall[client.RunResult](t, session, "swarm_exec", map[string]any{"command": []string{"/bin/sh", "-c", "touch " + marker}}); !failed || r.Error == nil {
		t.Fatalf("disabled execution succeeded: %+v", r)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("host fallback: %v", err)
	}
	for _, mode := range []string{"wrong-user-key", "wrong-host-key"} {
		t.Run(mode, func(t *testing.T) {
			key, host := f.bob, f.host.PublicKey()
			if mode == "wrong-host-key" {
				key, host = f.alice, f.bob.PublicKey()
			}
			remote, err := client.New(client.Config{Server: f.address, User: "alice", Project: "acme", HostKey: host, Auth: []ssh.AuthMethod{ssh.PublicKeys(key)}})
			if err != nil {
				t.Fatal(err)
			}
			s := fixtureMCP(t, remote, mcpserver.Groups{Board: true})
			if r, failed := mcpCall[client.BoardResponse](t, s, "swarm_board_read", map[string]any{}); !failed || r.Error == nil {
				t.Fatalf("invalid authentication accepted: %+v", r)
			}
		})
	}
}

func TestMCPStdioHelper(t *testing.T) {
	profile := os.Getenv("SWARMFS_TEST_MCP_PROFILE")
	if profile == "" {
		t.Skip("stdio subprocess helper")
	}
	if err := mcpCommand(context.Background(), []string{"--profile", profile, "--tools", os.Getenv("SWARMFS_TEST_MCP_TOOLS"), "acme"}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestMCPCLIStdio(t *testing.T) {
	f := newGatewayFixture(t)
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "stdio-test"}
	f.save(t)
	f.start(t)
	profile := filepath.Join(f.dir, "profile.json")
	data, err := json.Marshal(map[string]string{"Server": f.address, "User": "alice", "HostKey": string(ssh.MarshalAuthorizedKey(f.host.PublicKey())), "IdentityFile": f.aliceKeyFile})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, groups := range []string{"board", "bash,view_media"} {
		t.Run(groups, func(t *testing.T) {
			command := exec.Command(os.Args[0], "-test.run=^TestMCPStdioHelper$")
			command.Env = append(os.Environ(), "SWARMFS_TEST_MCP_PROFILE="+profile, "SWARMFS_TEST_MCP_TOOLS="+groups)
			var stderr strings.Builder
			command.Stderr = &stderr
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			session, err := mcp.NewClient(&mcp.Implementation{Name: "stdio-client", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
			if err != nil {
				t.Fatalf("stdio connect: %v %s", err, stderr.String())
			}
			t.Cleanup(func() {
				if err := session.Close(); err != nil {
					t.Errorf("stdio close: %v %s", err, stderr.String())
				}
			})
			listed, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if groups == "board" {
				if len(listed.Tools) != 5 {
					t.Fatalf("stdio board tools: %+v", listed.Tools)
				}
				if r, failed := mcpCall[client.BoardResponse](t, session, "swarm_board_channels", map[string]any{}); failed || len(r.Result.Channels) == 0 {
					t.Fatalf("stdio result: %+v", r)
				}
				return
			}

			var names []string
			for _, tool := range listed.Tools {
				names = append(names, tool.Name)
			}
			if !slices.Equal(names, []string{"bash", "view_media"}) {
				t.Fatalf("stdio two-tool catalog: %v", names)
			}
			if r, failed := mcpCall[client.RunResult](t, session, "bash", mcpserver.BashInput{Command: "printf unexpected"}); !failed ||
				r.Error == nil || r.Result.Stdout != "" || r.Result.RunID != "" {
				t.Fatalf("disabled Bash execution succeeded: %+v", r)
			}
		})
	}
}
