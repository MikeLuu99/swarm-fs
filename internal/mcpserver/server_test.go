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

package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Recording backend tests adapter forwarding. Real gateway/role enforcement is
// covered by the root integration tests, not implemented by this double.
type recordingBackend struct {
	calls atomic.Int32
	read  func(context.Context, string, int64) ([]byte, error)
	write func(context.Context, string, []byte) error
	board func(context.Context, client.BoardRequest) (client.BoardResponse, error)
	run   func(context.Context, client.RunRequest) (client.RunResult, error)
}

func (b *recordingBackend) ReadFile(ctx context.Context, p string, n int64) ([]byte, error) {
	b.calls.Add(1)
	if b.read != nil {
		return b.read(ctx, p, n)
	}
	return []byte("remote"), nil
}

func (b *recordingBackend) WriteFile(ctx context.Context, p string, data []byte) error {
	b.calls.Add(1)
	if b.write != nil {
		return b.write(ctx, p, data)
	}
	return nil
}
func (b *recordingBackend) ReadDir(context.Context, string) ([]os.FileInfo, error) {
	b.calls.Add(1)
	return nil, nil
}
func (b *recordingBackend) MkdirAll(context.Context, string) error       { b.calls.Add(1); return nil }
func (b *recordingBackend) Rename(context.Context, string, string) error { b.calls.Add(1); return nil }
func (b *recordingBackend) PosixRename(context.Context, string, string) error {
	b.calls.Add(1)
	return nil
}
func (b *recordingBackend) Remove(context.Context, string) error { b.calls.Add(1); return nil }
func (b *recordingBackend) Board(ctx context.Context, r client.BoardRequest) (client.BoardResponse, error) {
	b.calls.Add(1)
	if b.board != nil {
		return b.board(ctx, r)
	}
	return client.BoardResponse{}, nil
}
func (b *recordingBackend) Run(ctx context.Context, r client.RunRequest) (client.RunResult, error) {
	b.calls.Add(1)
	if b.run != nil {
		return b.run(ctx, r)
	}
	return client.RunResult{}, nil
}

func connect(t *testing.T, b Backend, options Options) *mcp.ClientSession {
	t.Helper()
	server, err := New(t.Context(), b, options)
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	serving, err := server.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serving.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func call[T any](t *testing.T, s *mcp.ClientSession, name string, args any) (Output[T], bool) {
	t.Helper()
	r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var output Output[T]
	if err := json.Unmarshal(data, &output); err != nil {
		t.Fatal(err)
	}
	if len(r.Content) != 1 {
		t.Fatalf("missing JSON text fallback: %+v", r)
	}
	var text Output[T]
	content, ok := r.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("unexpected content: %T", r.Content[0])
	}
	if err := json.Unmarshal([]byte(content.Text), &text); err != nil || text.Status != output.Status {
		t.Fatalf("text/structured mismatch: %s %v", content.Text, err)
	}
	return output, r.IsError
}

func TestCatalogGroupsAndSchemas(t *testing.T) {
	for _, test := range []struct {
		groups string
		count  int
		prefix string
	}{
		{"files", 6, "swarm_fs_"}, {"board", 5, "swarm_board_"}, {"exec", 1, "swarm_exec"},
		{"files,board,exec", 12, "swarm_"},
		{"bash", 1, "bash"}, {"view_media", 1, "view_media"}, {"bash,view_media", 2, ""},
	} {
		t.Run(test.groups, func(t *testing.T) {
			groups, err := ParseGroups(test.groups)
			if err != nil {
				t.Fatal(err)
			}
			b := new(recordingBackend)
			s := connect(t, b, Options{Groups: groups})
			listed, err := s.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(listed.Tools) != test.count {
				t.Fatalf("tools: %d", len(listed.Tools))
			}
			if test.groups == "bash,view_media" && (listed.Tools[0].Name != "bash" || listed.Tools[1].Name != "view_media") {
				t.Fatalf("unexpected two-tool catalog: %s, %s", listed.Tools[0].Name, listed.Tools[1].Name)
			}
			for _, tool := range listed.Tools {
				if !strings.HasPrefix(tool.Name, test.prefix) || tool.InputSchema == nil || tool.OutputSchema == nil || tool.Annotations == nil {
					t.Fatalf("incomplete tool: %+v", tool)
				}
				raw, _ := json.Marshal(tool.InputSchema)
				var schema map[string]any
				_ = json.Unmarshal(raw, &schema)
				if schema["additionalProperties"] != false {
					t.Fatalf("unknown properties allowed: %s", raw)
				}
			}
			if b.calls.Load() != 0 {
				t.Fatal("catalog access contacted a backend")
			}
			if test.groups == "files" {
				r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "swarm_exec", Arguments: map[string]any{"command": []string{"/bin/sh"}}})
				if err == nil && !r.IsError {
					t.Fatal("disabled execution tool ran")
				}
			}
		})
	}
	for _, bad := range []string{"", "all", "files,", "files,admin", "file"} {
		if _, err := ParseGroups(bad); err == nil {
			t.Fatalf("accepted group %q", bad)
		}
	}
	if _, err := New(t.Context(), new(recordingBackend), Options{}); err == nil {
		t.Fatal("empty groups accepted")
	}
	if _, err := New(t.Context(), new(recordingBackend), Options{Groups: Groups{Files: true}, Timeout: -1}); err == nil {
		t.Fatal("invalid timeout accepted")
	}
}

func TestArgumentsCannotSelectAuthorityOrBypassBounds(t *testing.T) {
	b := new(recordingBackend)
	s := connect(t, b, Options{Groups: Groups{Files: true, Board: true, Exec: true, Bash: true, ViewMedia: true}})
	tests := []struct {
		name string
		args map[string]any
	}{
		{"swarm_fs_read", map[string]any{"path": "/frontend/a", "role": "admin"}},
		{"swarm_fs_read", map[string]any{"path": "/frontend/a", "project": "other"}},
		{"swarm_fs_read", map[string]any{"path": "/frontend/a", "profile": "/host/secret"}},
		{"swarm_fs_read", map[string]any{"path": "/../etc/passwd"}},
		{"swarm_fs_read", map[string]any{"path": "relative"}},
		{"swarm_fs_read", map[string]any{"path": "/a", "max_bytes": MaxFileBytes + 1}},
		{"swarm_fs_write", map[string]any{"path": "/a", "content": "", "encoding": "unknown"}},
		{"swarm_fs_write", map[string]any{"path": "/a", "content": "%%%%", "encoding": "base64"}},
		{"swarm_fs_write", map[string]any{"path": "/a", "content": strings.Repeat("a", MaxFileBytes+1)}},
		{"swarm_fs_ls", map[string]any{"path": "/", "limit": 501}},
		{"swarm_fs_ls", map[string]any{"path": "/", "offset": -1}},
		{"swarm_fs_rename", map[string]any{"path": "/a", "destination": "../b"}},
		{"swarm_board_post", map[string]any{"body": "hi", "request_id": "id", "author": "admin"}},
		{"swarm_board_post", map[string]any{"body": "hi"}},
		{"swarm_board_wait", map[string]any{"wait_seconds": 26}},
		{"swarm_board_read", map[string]any{"after": -1}},
		{"swarm_exec", map[string]any{"command": []string{"/bin/sh"}, "network": true}},
		{"swarm_exec", map[string]any{"command": []string{"/bin/sh"}, "mounts": []string{"/"}}},
		{"swarm_exec", map[string]any{"command": []string{"sh"}}},
		{"swarm_exec", map[string]any{"command": []string{}}},
		{"swarm_exec", map[string]any{"command": []string{"/bin/sh"}, "timeout_seconds": 301}},
		{"bash", map[string]any{"command": "pwd", "role": "admin"}},
		{"bash", map[string]any{"command": "pwd", "cwd": "/project/../etc"}},
		{"bash", map[string]any{"command": "pwd", "cwd": "/project-other"}},
		{"bash", map[string]any{"command": "pwd", "timeout_seconds": 301}},
		{"bash", map[string]any{"command": " "}},
		{"view_media", map[string]any{"path": "/frontend/plot.png", "profile": "/host/key"}},
		{"view_media", map[string]any{"path": "frontend/plot.png"}},
	}
	for _, test := range tests {
		r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: test.name, Arguments: test.args})
		if err == nil && !r.IsError {
			t.Fatalf("accepted %s %+v", test.name, test.args)
		}
	}
	if b.calls.Load() != 0 {
		t.Fatalf("invalid requests reached backend %d times", b.calls.Load())
	}
}

func TestBashForwardsScriptAndWorkingDirectory(t *testing.T) {
	const script = "printf '%s\\n' \"$PWD\"\nexit 3"
	for _, cwd := range []string{"", "/project/dir with $()"} {
		expectedDir := cwd
		if expectedDir == "" {
			expectedDir = "/project"
		}
		b := &recordingBackend{run: func(_ context.Context, request client.RunRequest) (client.RunResult, error) {
			expected := []string{"/bin/bash", "-c", "cd -- \"$1\" || exit \"$?\"\nshift\n" + script, "bash", expectedDir}
			if !slices.Equal(request.Command, expected) || request.TimeoutSeconds != 42 {
				t.Errorf("incorrect execution request: %+v", request)
			}
			return client.RunResult{RunID: "run-id", Stdout: expectedDir, Stderr: "failure", ExitCode: 3, Truncated: true},
				errors.New("sandbox execution failed")
		}}
		s := connect(t, b, Options{Groups: Groups{Bash: true}})
		out, failed := call[client.RunResult](t, s, "bash", BashInput{Command: script, Cwd: cwd, TimeoutSeconds: 42})
		if !failed || out.Error == nil || out.Error.Code != "remote_error" || !out.Error.OutcomeUnknown ||
			out.Result.Stdout != expectedDir || out.Result.Stderr != "failure" || out.Result.RunID != "run-id" ||
			out.Result.ExitCode != 3 || !out.Result.Truncated || b.calls.Load() != 1 {
			t.Fatalf("Bash result: %+v, calls %d", out, b.calls.Load())
		}
	}
}

func TestViewMediaReturnsImageAndMetadata(t *testing.T) {
	for _, format := range []string{"png", "jpeg"} {
		t.Run(format, func(t *testing.T) {
			img := image.NewRGBA(image.Rect(0, 0, 2, 3))
			var data bytes.Buffer
			var err error
			if format == "png" {
				err = png.Encode(&data, img)
			} else {
				err = jpeg.Encode(&data, img, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			const file = "/frontend/plot"
			b := &recordingBackend{read: func(_ context.Context, path string, maxBytes int64) ([]byte, error) {
				if path != file || maxBytes != MaxFileBytes {
					t.Errorf("incorrect media read: %q %d", path, maxBytes)
				}
				return data.Bytes(), nil
			}}
			s := connect(t, b, Options{Groups: Groups{ViewMedia: true}})
			r, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: "view_media", Arguments: PathInput{Path: file}})
			if err != nil || r.IsError || len(r.Content) != 1 || b.calls.Load() != 1 {
				t.Fatalf("media response: %+v %v", r, err)
			}
			content, ok := r.Content[0].(*mcp.ImageContent)
			if !ok || content.MIMEType != "image/"+format || !bytes.Equal(content.Data, data.Bytes()) {
				t.Fatalf("incorrect image attachment: %+v", r.Content)
			}
			raw, err := json.Marshal(r.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var output Output[MediaInfo]
			expected := MediaInfo{Path: file, MIMEType: content.MIMEType, Bytes: data.Len(), Width: 2, Height: 3}
			if err := json.Unmarshal(raw, &output); err != nil || output.Status != "ok" ||
				output.Result.Path != expected.Path || output.Result.MIMEType != expected.MIMEType ||
				output.Result.Bytes != expected.Bytes || output.Result.Width != expected.Width || output.Result.Height != expected.Height {
				t.Fatalf("incorrect image metadata: %s %v", raw, err)
			}
		})
	}
}

func TestViewMediaRejectsInvalidOrDeniedImages(t *testing.T) {
	var wide bytes.Buffer
	if err := png.Encode(&wide, image.NewRGBA(image.Rect(0, 0, maxMediaDimension+1, 1))); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		data []byte
		err  error
		code string
	}{
		{name: "permission", err: os.ErrPermission, code: "permission_denied"},
		{name: "non-image", data: []byte("<svg/>"), code: "invalid_argument"},
		{name: "bytes", data: make([]byte, MaxFileBytes+1), code: "invalid_argument"},
		{name: "dimensions", data: wide.Bytes(), code: "invalid_argument"},
	} {
		t.Run(test.name, func(t *testing.T) {
			b := &recordingBackend{read: func(context.Context, string, int64) ([]byte, error) {
				return test.data, test.err
			}}
			s := connect(t, b, Options{Groups: Groups{ViewMedia: true}})
			out, failed := call[MediaInfo](t, s, "view_media", PathInput{Path: "/frontend/plot.png"})
			if !failed || out.Error == nil || out.Error.Code != test.code || out.Error.OutcomeUnknown || b.calls.Load() != 1 {
				t.Fatalf("media error: %+v, calls %d", out, b.calls.Load())
			}
		})
	}
}

func TestFilesEncodingErrorsAndNoRetries(t *testing.T) {
	b := &recordingBackend{read: func(_ context.Context, p string, n int64) ([]byte, error) {
		if p != "/state/binary" || n != 64<<10 {
			t.Errorf("wrong read: %s %d", p, n)
		}
		return []byte{0xff, 0}, nil
	}}
	s := connect(t, b, Options{Groups: Groups{Files: true}})
	read, failed := call[FileContent](t, s, "swarm_fs_read", map[string]any{"path": "/state/binary"})
	if failed || read.Result.Content != "/wA=" || read.Result.Encoding != "base64" || read.Result.Bytes != 2 {
		t.Fatalf("binary: %+v", read)
	}
	b.write = func(_ context.Context, p string, data []byte) error {
		if p != "/frontend/binary" || string(data) != string([]byte{0xff, 0}) {
			t.Errorf("wrong write: %s %q", p, data)
		}
		return os.ErrPermission
	}
	out, failed := call[Changed](t, s, "swarm_fs_write", map[string]any{"path": "/frontend/binary", "content": "/wA=", "encoding": "base64"})
	if !failed || out.Error == nil || out.Error.Code != "permission_denied" || !out.Error.OutcomeUnknown {
		t.Fatalf("denial: %+v", out)
	}
	if b.calls.Load() != 2 {
		t.Fatal("operation was retried")
	}
	b.write = func(_ context.Context, _ string, data []byte) error {
		if len(data) != 0 {
			t.Error("not empty")
		}
		return nil
	}
	if out, failed := call[Changed](t, s, "swarm_fs_write", map[string]any{"path": "/frontend/empty", "content": ""}); failed || out.Status != "ok" {
		t.Fatalf("empty: %+v", out)
	}
}

func TestBoardMappingAndExecutionFailureRetainsOutput(t *testing.T) {
	b := &recordingBackend{board: func(_ context.Context, r client.BoardRequest) (client.BoardResponse, error) {
		switch r.Action {
		case "post":
			if r.RequestID != "stable" || r.Channel != "general" || r.ParentID != 7 {
				t.Errorf("post: %+v", r)
			}
		case "wait":
			if r.After != 12 || r.WaitSeconds != 25 || r.Limit != 50 {
				t.Errorf("wait: %+v", r)
			}
		default:
			t.Errorf("unexpected board action: %s", r.Action)
		}
		return client.BoardResponse{NextCursor: 13}, nil
	}, run: func(_ context.Context, r client.RunRequest) (client.RunResult, error) {
		if len(r.Command) != 3 || r.Command[2] != "literal $HOME; text" {
			t.Errorf("argv changed: %+v", r)
		}
		return client.RunResult{RunID: "remote-id", Stdout: "partial", Stderr: "failure", ExitCode: 3}, errors.New("remote failure")
	}}
	s := connect(t, b, Options{Groups: Groups{Board: true, Exec: true}})
	if out, failed := call[client.BoardResponse](t, s, "swarm_board_post", map[string]any{"body": "hi", "request_id": "stable", "reply_to": 7}); failed || out.Result.NextCursor != 13 {
		t.Fatal(out)
	}
	if out, failed := call[client.BoardResponse](t, s, "swarm_board_wait", map[string]any{"after": 12}); failed || out.Result.NextCursor != 13 {
		t.Fatal(out)
	}
	out, failed := call[client.RunResult](t, s, "swarm_exec", map[string]any{"command": []string{"/bin/sh", "-c", "literal $HOME; text"}})
	if !failed || out.Result.RunID != "remote-id" || out.Result.Stdout != "partial" || out.Result.ExitCode != 3 || out.Error.Code != "remote_error" {
		t.Fatalf("lost remote result: %+v", out)
	}
	if b.calls.Load() != 3 {
		t.Fatal("unexpected retries")
	}
}

func TestCancellationAndDisconnectReachBackend(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "stdin-eof"}[disconnect], func(t *testing.T) {
			started, stopped := make(chan struct{}), make(chan struct{})
			b := &recordingBackend{run: func(ctx context.Context, _ client.RunRequest) (client.RunResult, error) {
				close(started)
				<-ctx.Done()
				close(stopped)
				return client.RunResult{}, ctx.Err()
			}}
			serverIn, clientOut := io.Pipe()
			clientIn, serverOut := io.Pipe()
			defer func() { _ = clientOut.Close(); _ = clientIn.Close() }()
			serving := make(chan error, 1)
			go func() { serving <- Serve(t.Context(), b, Options{Groups: Groups{Exec: true}}, serverIn, serverOut) }()
			s, err := mcp.NewClient(&mcp.Implementation{Name: "stdio-test", Version: "1"}, nil).Connect(t.Context(), &mcp.IOTransport{Reader: clientIn, Writer: clientOut}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = s.CallTool(ctx, &mcp.CallToolParams{Name: "swarm_exec", Arguments: map[string]any{"command": []string{"/bin/sh"}}})
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("not started")
			}
			if disconnect {
				_ = clientOut.Close()
			} else {
				cancel()
			}
			select {
			case <-stopped:
			case <-time.After(3 * time.Second):
				t.Fatal("backend not cancelled")
			}
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("client did not stop")
			}
			_ = clientOut.Close()
			select {
			case err := <-serving:
				if err != nil {
					t.Errorf("stdio EOF: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("stdio server did not stop")
			}
		})
	}
}
