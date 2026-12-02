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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func testMountFreeExecution(t *testing.T, f *gatewayFixture) {
	p := f.config.Projects["acme"]
	busybox, err := os.ReadFile("/bin/busybox")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p.RuntimeRoot, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p.RuntimeRoot, "bin/busybox"), busybox, 0755); err != nil {
		t.Fatal(err)
	}
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "native-integration"}
	f.config.Execution = &gateway.ExecutionConfig{Projects: []string{"acme"}, MaxConcurrent: 1, MaxSeconds: 5}
	f.save(t)
	defer func() {
		f.config.Execution = nil
		f.config.Projects["acme"].Roles["frontend"][0].Writable = true
		f.save(t)
	}()
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	run := func(c *client.Client, script string) (client.RunResult, error) {
		return c.Run(t.Context(), client.RunRequest{Command: []string{"/bin/busybox", "sh", "-c", script}})
	}
	first, err := run(alice, `printf 'shared' > /project/frontend/native-shared; printf 'remembered' > /project/state/native-state; printf 'ephemeral' > /work/marker; printf 'ok'`)
	if err != nil || first.Stdout != "ok" || first.RunID == "" {
		t.Fatalf("first execution: %+v %v", first, err)
	}
	second, err := run(alice, `test ! -e /work/marker && /bin/busybox cat /project/state/native-state`)
	if err != nil || second.Stdout != "remembered" || second.RunID == first.RunID {
		t.Fatalf("state/fresh compute: %+v %v", second, err)
	}
	data, err := bob.ReadFile(t.Context(), "/frontend/native-shared", 64)
	if err != nil || string(data) != "shared" {
		t.Fatalf("shared data: %q %v", data, err)
	}
	if err := bob.WriteFile(t.Context(), "/frontend/native-shared", []byte("wrong")); err == nil {
		t.Fatal("SFTP read-only grant bypassed")
	}
	if _, err := run(bob, `printf wrong > /project/frontend/native-shared`); err == nil {
		t.Fatal("native read-only grant bypassed")
	}
	if _, err := alice.ReadFile(t.Context(), "/backend/secret", 64); err == nil {
		t.Fatal("hidden directory exposed")
	}
	if _, err := run(bob, `/bin/busybox cat /project/state/native-state`); err == nil {
		t.Fatal("private state shared across identities")
	}
	if err := alice.WithFiles(t.Context(), func(fs *sftp.Client) error {
		if err := fs.MkdirAll("/frontend/free-layout/nested"); err != nil {
			return err
		}
		file, err := fs.Create("/frontend/free-layout/nested/context.any")
		if err != nil {
			return err
		}
		_, err = file.Write([]byte("custom context"))
		return errors.Join(err, file.Close())
	}); err != nil {
		t.Fatal(err)
	}
	post, err := alice.Board(t.Context(), client.BoardRequest{Action: "post", Body: "native-shared ready", RequestID: "native-result"})
	if err != nil || post.Message == nil {
		t.Fatalf("post: %+v %v", post, err)
	}
	messages, err := bob.Board(t.Context(), client.BoardRequest{Action: "messages", Limit: 50})
	if err != nil || len(messages.Messages) != 1 || messages.Messages[0].Author != "alice" {
		t.Fatalf("messages: %+v %v", messages, err)
	}
	// Exercise CLI argument forwarding over the actual structured remote path.
	profile := filepath.Join(f.dir, "native-profile.json")
	encoded, _ := json.Marshal(map[string]string{"Server": f.address, "User": "alice", "IdentityFile": f.aliceKeyFile, "HostKey": string(ssh.MarshalAuthorizedKey(f.host.PublicKey()))})
	if err := os.WriteFile(profile, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), "exec", "--profile", profile, "acme", "--", "/bin/busybox", "sh", "-c", `printf 'literal $HOME; text'`)
	output, err := command.Output()
	if err != nil || string(output) != "literal $HOME; text" {
		t.Fatalf("CLI exec: %q %v", output, err)
	}
	fileCommand := exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), "fs", "--help")
	if _, err := fileCommand.Output(); err != nil {
		t.Fatal(err)
	}
	fileCommand = exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), "fs", "read", "--profile", profile, "acme", "/frontend/native-shared")
	output, err = fileCommand.Output()
	if err != nil || string(output) != "shared" {
		t.Fatalf("CLI read: %q %v", output, err)
	}
	t.Run("mcp-files-and-execution", func(t *testing.T) { testMCPFilesAndExecution(t, f) })
	mcpSession := fixtureMCP(t, alice, mcpserver.Groups{Exec: true})
	for _, mode := range []string{"cancel", "mcp-cancel", "policy", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			marker := filepath.Join(p.Root, "frontend", "running-"+mode)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			request := client.RunRequest{Command: []string{"/bin/busybox", "sh", "-c", `printf ready > /project/frontend/running-` + mode + `; (/bin/busybox sleep 3; printf leaked > /project/frontend/leaked-` + mode + `) & /bin/busybox sleep 30; wait`}}
			if mode == "timeout" {
				request.TimeoutSeconds = 1
			}
			go func() {
				if mode == "mcp-cancel" {
					result, err := mcpSession.CallTool(ctx, &mcp.CallToolParams{Name: "swarm_exec", Arguments: map[string]any{"command": request.Command}})
					if err == nil && result.IsError {
						err = errors.New("MCP remote execution failed")
					}
					done <- err
					return
				}
				_, err := alice.Run(ctx, request)
				done <- err
			}()
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Stat(marker); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("execution did not start")
				}
				select {
				case err := <-done:
					t.Fatalf("execution stopped early: %v", err)
				default:
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, err := run(alice, `printf unexpected`); err == nil || !strings.Contains(err.Error(), "busy") {
				t.Fatalf("concurrency: %v", err)
			}
			switch mode {
			case "cancel", "mcp-cancel":
				cancel()
			case "policy":
				f.config.Projects["acme"].Roles["frontend"][0].Writable = false
				f.save(t)
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("execution continued")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("execution did not stop")
			}
			// The client can observe cancellation before the remote cgroup exits.
			deadline = time.Now().Add(5 * time.Second)
			for {
				entries, err := os.ReadDir(f.config.Runner.CgroupParent)
				if err != nil {
					t.Fatal(err)
				}
				groups := false
				for _, entry := range entries {
					groups = groups || entry.IsDir()
				}
				if !groups {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("execution descendants retained a cgroup")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if _, err := os.Stat(filepath.Join(p.Root, "frontend", "leaked-"+mode)); !os.IsNotExist(err) {
				t.Fatalf("descendant wrote after termination: %v", err)
			}
			if mode == "policy" {
				f.config.Projects["acme"].Roles["frontend"][0].Writable = true
				f.save(t)
			}
		})
	}
	original := f.config.Runner.Executable
	f.config.Runner.Executable = "/missing-runsc"
	f.save(t)
	if _, err := run(alice, `printf host > /project/frontend/fail-open`); err == nil {
		t.Fatal("missing runtime accepted")
	}
	if _, err := os.Stat(filepath.Join(p.Root, "frontend/fail-open")); !os.IsNotExist(err) {
		t.Fatal("host fallback executed")
	}
	f.config.Runner.Executable = original
	f.save(t)
}
