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
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Runs only inside the disposable Linux fixture with real SFTP/gVisor workers.
func testMCPFilesAndExecution(t *testing.T, f *gatewayFixture) {
	if err := os.WriteFile(filepath.Join(f.config.Projects["acme"].Root, "backend/mcp-hidden"), []byte("private sentinel"), 0644); err != nil {
		t.Fatal(err)
	}
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	t.Run("bash-and-view-media", func(t *testing.T) {
		if err := os.CopyFS(f.config.Projects["acme"].RuntimeRoot, os.DirFS("/fixture-bash")); err != nil {
			t.Fatal(err)
		}
		var imageBytes bytes.Buffer
		if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
			t.Fatal(err)
		}
		const path = "/frontend/mcp-image.png"
		if err := alice.WriteFile(t.Context(), "/frontend/mcp-source.png", imageBytes.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := alice.WriteFile(t.Context(), "/state/mcp-image.png", imageBytes.Bytes()); err != nil {
			t.Fatal(err)
		}
		groups := mcpserver.Groups{Bash: true, ViewMedia: true}
		writer := fixtureMCP(t, alice, groups)
		session := fixtureMCP(t, bob, groups)
		run := mcpserver.BashInput{
			Command: `[[ "$PWD" == /project/frontend ]] && /bin/busybox cp mcp-source.png mcp-image.png && printf '%s' "$PWD"`,
			Cwd:     "/project/frontend",
		}
		if r, failed := mcpCall[client.RunResult](t, writer, "bash", run); failed || r.Result.RunID == "" || r.Result.Stdout != run.Cwd {
			t.Fatalf("Bash failed to create image artifact: %+v", r)
		}
		if r, failed := mcpCall[client.RunResult](t, session, "bash", mcpserver.BashInput{Command: "printf forbidden > frontend/mcp-image.png"}); !failed {
			t.Fatalf("Bash bypassed read-only access: %+v", r)
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "view_media", Arguments: mcpserver.PathInput{Path: path}})
		if err != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("readable image: %+v %v", result, err)
		}
		content, ok := result.Content[0].(*mcp.ImageContent)
		if !ok || content.MIMEType != "image/png" || !bytes.Equal(content.Data, imageBytes.Bytes()) {
			t.Fatalf("incorrect image attachment: %+v", result.Content)
		}
		if r, failed := mcpCall[mcpserver.MediaInfo](t, session, "view_media", mcpserver.PathInput{Path: "/state/mcp-image.png"}); !failed {
			t.Fatalf("private image shared: %+v", r)
		}
	})
	a := fixtureMCP(t, alice, mcpserver.Groups{Files: true, Exec: true, Publish: true})
	b := fixtureMCP(t, bob, mcpserver.Groups{Files: true, Exec: true, Publish: true})
	if r, failed := mcpCall[mcpserver.Changed](t, a, "swarm_fs_write", map[string]any{"path": "/frontend/mcp-artifact", "content": "shared over MCP"}); failed {
		t.Fatal(r)
	}
	if data, err := bob.ReadFile(t.Context(), "/frontend/mcp-artifact", 64); err != nil || string(data) != "shared over MCP" {
		t.Fatalf("SDK/MCP read differs: %q %v", data, err)
	}
	put := map[string]any{"draft": "/frontend/mcp-artifact", "path": "/frontend/mcp-published", "expected": 0, "request_id": "mcp-first"}
	if r, failed := mcpCall[protocol.PublishResponse](t, a, "swarm_publish_put", put); failed || r.Result.Event == nil || r.Result.Event.Actor != "alice" {
		t.Fatalf("MCP publish: %+v", r)
	}
	if r, failed := mcpCall[protocol.PublishResponse](t, b, "swarm_publish_get", map[string]any{"path": put["path"]}); failed || string(r.Result.Data) != "shared over MCP" {
		t.Fatalf("MCP publish read: %+v", r)
	}
	put["request_id"] = "mcp-stale"
	if r, failed := mcpCall[protocol.PublishResponse](t, a, "swarm_publish_put", put); !failed || r.Error == nil || r.Error.Code != "conflict" || r.Error.OutcomeUnknown {
		t.Fatalf("MCP publish conflict: %+v", r)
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
