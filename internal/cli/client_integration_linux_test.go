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

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func testMountFreeBatchReads(t *testing.T, f *gatewayFixture, backend string) {
	t.Helper()
	paths := []string{"/frontend/batch-a", "/frontend/batch-b", "/frontend/batch-c"}
	payloads := [][]byte{bytes.Repeat([]byte("a"), 4096), bytes.Repeat([]byte{0xff}, 4096), bytes.Repeat([]byte("c"), 4096)}
	root := f.config.Projects["acme"].Root
	for i, name := range paths {
		if err := os.WriteFile(filepath.Join(root, name), payloads[i], 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "backend", "batch-private"), []byte("denied"), 0644); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(f.dir, "batch-profile.json")
	data, err := json.Marshal(map[string]string{"Server": f.address, "User": "alice", "HostKey": string(ssh.MarshalAuthorizedKey(f.host.PublicKey())), "IdentityFile": f.aliceKeyFile})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, data, 0600); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	args := []string{"fs", "read-many", "--profile", profile, "acme"}
	if err := clientCommand(t.Context(), append(args, paths...), &stdout); err != nil {
		t.Fatal(err)
	}
	var result []protocol.FileContent
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || len(result) != len(paths) {
		t.Fatalf("batch JSON result length=%d error=%v", len(result), err)
	}
	for i, name := range paths {
		if result[i] != protocol.EncodeFile(name, payloads[i]) {
			t.Fatalf("batch file %d did not match its requested bytes and order", i)
		}
	}
	stdout.Reset()
	if err := clientCommand(t.Context(), append(args, paths[0], "/backend/batch-private"), &stdout); err == nil || stdout.Len() != 0 {
		t.Fatalf("denied batch returned output or succeeded: bytes=%d error=%v", stdout.Len(), err)
	}
	remote := fixtureClient(t, f, "alice", f.alice)
	if got, err := remote.ReadFiles(t.Context(), paths, 4096); err == nil || got != nil {
		t.Fatalf("over-budget batch returned output or succeeded: files=%d error=%v", len(got), err)
	}
	if os.Getenv("SWARM_REMOTE_SUITE") != "batch" || backend != "gvisor" {
		return
	}
	metrics := struct {
		Files           int       `json:"file_count"`
		BytesPerFile    int       `json:"bytes_per_file"`
		SeparateReadsMS []float64 `json:"separate_reads_ms"`
		SharedSessionMS []float64 `json:"shared_session_ms"`
	}{Files: len(paths), BytesPerFile: len(payloads[0])}
	separateReads := func() float64 {
		t.Helper()
		start := time.Now()
		for i, name := range paths {
			got, err := remote.ReadFile(t.Context(), name, 4096)
			if err != nil || !bytes.Equal(got, payloads[i]) {
				t.Fatalf("separate read %d: %v", i, err)
			}
		}
		return float64(time.Since(start)) / float64(time.Millisecond)
	}
	sharedSession := func() float64 {
		t.Helper()
		start := time.Now()
		got, err := remote.ReadFiles(t.Context(), paths, 3*4096)
		if err != nil || len(got) != len(paths) {
			t.Fatalf("shared session: %v", err)
		}
		for i := range got {
			if !bytes.Equal(got[i], payloads[i]) {
				t.Fatalf("shared session read %d returned unexpected data", i)
			}
		}
		return float64(time.Since(start)) / float64(time.Millisecond)
	}
	_ = separateReads()
	_ = sharedSession()
	for i := range 5 {
		var separate, shared float64
		if i%2 == 0 {
			separate, shared = separateReads(), sharedSession()
		} else {
			shared, separate = sharedSession(), separateReads()
		}
		metrics.SeparateReadsMS = append(metrics.SeparateReadsMS, separate)
		metrics.SharedSessionMS = append(metrics.SharedSessionMS, shared)
	}
	// Every sample opened file sessions. None may leave a run directory.
	if runs, err := os.ReadDir(f.config.Projects["acme"].RunsRoot); err != nil || len(runs) != 0 {
		t.Fatalf("file sessions allocated run directories: %v %v", runs, err)
	}
	data, err = json.MarshalIndent(metrics, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("SWARM_BENCHMARK_DIR"), "batch-reads.json"), append(data, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}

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
	command = exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), "exec", "--json", "--profile", profile, "acme", "--", "/bin/busybox", "echo", "structured")
	output, err = command.Output()
	var result client.RunResult
	if err != nil || json.Unmarshal(output, &result) != nil || result.Outcome != "finished" || result.Stdout != "structured\n" || result.ExitCode != 0 {
		t.Fatalf("CLI exec JSON: %q %v", output, err)
	}
	// A guest command's exit status becomes the CLI's own exit status.
	for _, jsonOutput := range []bool{false, true} {
		args := []string{"exec"}
		if jsonOutput {
			args = append(args, "--json")
		}
		command = exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), append(args, "--profile", profile, "acme", "--", "/bin/busybox", "sh", "-c", "exit 7")...)
		output, err = command.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 7 {
			t.Fatalf("CLI exec exit 7 (json=%t): %q %v", jsonOutput, output, err)
		}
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
	for _, mode := range []string{"cancel", "mcp-cancel", "policy", "execution-policy", "timeout"} {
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
			if result, err := run(alice, `printf unexpected`); err == nil || result.Code != "busy" || result.Outcome != "not_started" {
				t.Fatalf("concurrency: %v", err)
			}
			switch mode {
			case "cancel", "mcp-cancel":
				cancel()
			case "policy":
				f.config.Projects["acme"].Roles["frontend"][0].Writable = false
				f.save(t)
			case "execution-policy":
				f.config.Execution.MaxSeconds = 4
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
			if mode == "execution-policy" {
				f.config.Execution.MaxSeconds = 5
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

func testMountFreeDiskLimit(t *testing.T, f *gatewayFixture) {
	f.config.Execution = &gateway.ExecutionConfig{Projects: []string{"acme"}, MaxConcurrent: 1, MaxSeconds: 10, MaxRunBytes: 8192}
	f.save(t)
	defer func() {
		f.config.Execution = nil
		f.save(t)
	}()
	alice := fixtureClient(t, f, "alice", f.alice)
	run := func(script string) (client.RunResult, error) {
		return alice.Run(t.Context(), client.RunRequest{Command: []string{"/bin/busybox", "sh", "-c", script}, TimeoutSeconds: 10})
	}
	result, err := run(`dd if=/dev/zero of=/output/big bs=1024 count=64 2>/dev/null; /bin/busybox sleep 5`)
	if err == nil || result.Code != "disk_limit_exceeded" || result.Outcome != protocol.RunUnknown || result.RunID == "" {
		t.Fatalf("oversized execution: %+v %v", result, err)
	}
	// The stopped run keeps its directory and what it wrote for inspection.
	data, err := os.ReadFile(filepath.Join(f.config.Projects["acme"].RunsRoot, result.RunID, "output", "big"))
	if err != nil || len(data) != 65536 {
		t.Fatalf("stopped run was not retained: %d bytes %v", len(data), err)
	}
	result, err = run(`dd if=/dev/zero of=/work/small bs=1024 count=4 2>/dev/null; printf 'within limit'`)
	if err != nil || result.Code != "" || result.Stdout != "within limit" {
		t.Fatalf("execution within the limit: %+v %v", result, err)
	}
}

func testMountFreeProjectExecutionLimit(t *testing.T, f *gatewayFixture) {
	f.config.Execution = &gateway.ExecutionConfig{Projects: []string{"acme"}, MaxConcurrent: 2, MaxConcurrentPerProject: 1, MaxSeconds: 10}
	f.save(t)
	defer func() {
		f.config.Execution = nil
		f.save(t)
	}()
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := alice.Run(ctx, client.RunRequest{Command: []string{"/bin/busybox", "sh", "-c", "printf started > /project/frontend/limit-running; /bin/busybox sleep 30"}})
		done <- err
	}()
	marker := filepath.Join(f.config.Projects["acme"].Root, "frontend", "limit-running")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first execution did not start")
		}
		select {
		case err := <-done:
			t.Fatalf("first execution stopped early: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	// Global capacity remains, but this project already runs one execution.
	result, err := bob.Run(t.Context(), client.RunRequest{Command: []string{"/bin/busybox", "true"}})
	if err == nil || result.Code != "busy" || result.Outcome != protocol.RunNotStarted {
		t.Fatalf("second execution in the project: %+v %v", result, err)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled execution reported success")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("first execution did not stop after cancellation")
	}
	// The project's capacity returns once the first execution has ended.
	deadline = time.Now().Add(10 * time.Second)
	for {
		result, err = bob.Run(t.Context(), client.RunRequest{Command: []string{"/bin/busybox", "true"}})
		if err == nil {
			return
		}
		if result.Code != "busy" || time.Now().After(deadline) {
			t.Fatalf("execution after the first ended: %+v %v", result, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
