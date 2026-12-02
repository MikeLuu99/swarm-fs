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
	"os"
	"path/filepath"
	"testing"

	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
)

// Runs only inside the disposable Linux fixture with real SFTP/gVisor workers.
func testMCPFilesAndExecution(t *testing.T, f *gatewayFixture) {
	if err := os.WriteFile(filepath.Join(f.config.Projects["acme"].Root, "backend/mcp-hidden"), []byte("private sentinel"), 0644); err != nil {
		t.Fatal(err)
	}
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	a := fixtureMCP(t, alice, mcpserver.Groups{Files: true, Exec: true})
	b := fixtureMCP(t, bob, mcpserver.Groups{Files: true, Exec: true})
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_write", map[string]any{"path": "/frontend/mcp-artifact", "content": "shared over MCP"}); failed {
		t.Fatal(r)
	}
	if data, err := bob.ReadFile(t.Context(), "/frontend/mcp-artifact", 64); err != nil || string(data) != "shared over MCP" {
		t.Fatalf("SDK/MCP read differs: %q %v", data, err)
	}
	if r, failed := mcpCall[mcpserver.FileContent](t, b, "swarm_fs_read", map[string]any{"path": "/frontend/mcp-artifact"}); failed || r.Result.Content != "shared over MCP" {
		t.Fatal(r)
	}
	if r, failed := mcpCall[mcpserver.Changed](t, b, "swarm_fs_write", map[string]any{"path": "/frontend/mcp-artifact", "content": "forbidden"}); !failed {
		t.Fatalf("read-only bypass: %+v", r)
	}
	if r, failed := mcpCall[mcpserver.FileContent](t, a, "swarm_fs_read", map[string]any{"path": "/backend/mcp-hidden"}); !failed {
		t.Fatalf("hidden directory bypass: %+v", r)
	}
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_mkdir", map[string]any{"path": "/frontend/mcp-free-layout/nested"}); failed {
		t.Fatal(r)
	}
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_write", map[string]any{"path": "/frontend/mcp-free-layout/nested/binary", "content": "/wA=", "encoding": "base64"}); failed {
		t.Fatal(r)
	}
	if r, failed := mcpCall[mcpserver.FileContent](t, a, "swarm_fs_read", map[string]any{"path": "/frontend/mcp-free-layout/nested/binary"}); failed || r.Result.Content != "/wA=" || r.Result.Encoding != "base64" {
		t.Fatal(r)
	}
	if err := alice.WriteFile(t.Context(), "/frontend/mcp-free-layout/nested/renamed", []byte("keep destination")); err != nil {
		t.Fatal(err)
	}
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_rename", map[string]any{"path": "/frontend/mcp-free-layout/nested/binary", "destination": "/frontend/mcp-free-layout/nested/renamed"}); !failed {
		t.Fatalf("default rename replaced destination: %+v", r)
	}
	if data, err := alice.ReadFile(t.Context(), "/frontend/mcp-free-layout/nested/renamed", 64); err != nil || string(data) != "keep destination" {
		t.Fatalf("default rename changed destination: %q %v", data, err)
	}
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_rename", map[string]any{"path": "/frontend/mcp-free-layout/nested/binary", "destination": "/frontend/mcp-free-layout/nested/renamed", "replace": true}); failed {
		t.Fatal(r)
	}
	if data, err := alice.ReadFile(t.Context(), "/frontend/mcp-free-layout/nested/renamed", 64); err != nil || string(data) != "\xff\x00" {
		t.Fatalf("explicit replacement did not preserve source bytes: %q %v", data, err)
	}
	if r, failed := mcpCall[mcpserver.Listing](t, a, "swarm_fs_ls", map[string]any{"path": "/frontend/mcp-free-layout/nested", "limit": 1}); failed || len(r.Result.Entries) != 1 || r.Result.Entries[0].Name != "renamed" {
		t.Fatal(r)
	}
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_rm", map[string]any{"path": "/frontend/mcp-free-layout/nested/renamed"}); failed {
		t.Fatal(r)
	}
	if _, err := alice.ReadFile(t.Context(), "/frontend/mcp-free-layout/nested/renamed", 64); err == nil {
		t.Fatal("remove did not persist")
	}
	if r, failed := mcpCall[client.RunResult](t, a, "swarm_exec", map[string]any{"command": []string{"/bin/busybox", "cat", "/project/frontend/mcp-artifact"}}); failed || r.Result.Stdout != "shared over MCP" || r.Result.RunID == "" {
		t.Fatalf("remote exec: %+v", r)
	}
	if r, failed := mcpCall[client.RunResult](t, b, "swarm_exec", map[string]any{"command": []string{"/bin/busybox", "sh", "-c", "printf forbidden > /project/frontend/mcp-artifact"}}); !failed {
		t.Fatalf("native read-only bypass: %+v", r)
	}
	f.config.Projects["acme"].Roles["frontend"][0].Writable = false
	f.save(t)
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_write", map[string]any{"path": "/frontend/mcp-artifact", "content": "stale grant"}); !failed {
		t.Fatalf("stale policy accepted: %+v", r)
	}
	f.config.Projects["acme"].Roles["frontend"][0].Writable = true
	f.save(t)
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_write", map[string]any{"path": "/state/mcp-memory", "content": "persistent"}); failed {
		t.Fatal(r)
	}
	if r, failed := mcpCall[mcpserver.FileContent](t, b, "swarm_fs_read", map[string]any{"path": "/state/mcp-memory"}); !failed {
		t.Fatalf("private state shared: %+v", r)
	}
}
