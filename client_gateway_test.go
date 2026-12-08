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
	"context"
	"encoding/json"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func fixtureClient(t *testing.T, f *gatewayFixture, user string, signer ssh.Signer) *client.Client {
	t.Helper()
	c, err := client.New(client.Config{Server: f.address, User: user, Project: "acme", HostKey: f.host.PublicKey(), Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestExperimentValidatesPathsBeforeConnecting(t *testing.T) {
	for _, test := range []struct {
		flags []string
		dir   string
		want  string
	}{
		{nil, "/", "run directory must be a clean absolute path"},
		{nil, "/experiments/../outside", "run directory must be a clean absolute path"},
		{[]string{"--dataset", "/data/../elsewhere"}, "/experiments/demo", "dataset must be a clean absolute path"},
		{[]string{"--dataset-sha256", strings.Repeat("b", 64)}, "/experiments/demo", "--dataset-sha256 requires --dataset"},
		{[]string{"--dataset", "/datasets/train.csv", "--dataset-sha256", "bad"}, "/experiments/demo", "64 hexadecimal digits"},
		{[]string{"--checkpoint", "../other"}, "/experiments/demo", "checkpoint must be a clean relative path"},
		{[]string{"--checkpoint", "run.json"}, "/experiments/demo", "checkpoint must be a clean relative path"},
	} {
		args := append([]string{"init", "--profile", "/missing-profile"}, test.flags...)
		args = append(args, "acme", test.dir)
		var output bytes.Buffer
		if err := experimentCommand(t.Context(), args, &output); err == nil || !strings.Contains(err.Error(), test.want) || output.Len() != 0 {
			t.Fatalf("invalid experiment %v: %v %q", args, err, output.String())
		}
	}
}

func TestMountFreeClientBoardAndAuthentication(t *testing.T) {
	f := newGatewayFixture(t)
	f.config.Board = &board.Config{Directory: filepath.Join(f.dir, "boards"), Namespace: "client-test"}
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	request := client.BoardRequest{Action: "post", Body: "Shared context ready", RequestID: "sdk-post"}
	posted, err := alice.Board(t.Context(), request)
	if err != nil || posted.Message == nil || posted.Message.Author != "alice" {
		t.Fatalf("post: %+v %v", posted, err)
	}
	replay, err := alice.Board(t.Context(), request)
	if err != nil || !replay.Replayed {
		t.Fatalf("retry: %+v %v", replay, err)
	}
	messages, err := bob.Board(t.Context(), client.BoardRequest{Action: "messages", After: posted.Message.ID - 1, Limit: 50})
	if err != nil || len(messages.Messages) != 1 || messages.Messages[0].Body != request.Body {
		t.Fatalf("read: %+v %v", messages, err)
	}
	profile := filepath.Join(f.dir, "profile.json")
	data, _ := json.Marshal(map[string]string{"Server": f.address, "User": "alice", "HostKey": string(ssh.MarshalAuthorizedKey(f.host.PublicKey())), "IdentityFile": f.aliceKeyFile})
	if err := os.WriteFile(profile, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := client.FromProfile(t.Context(), profile, "acme")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loaded.Board(t.Context(), client.BoardRequest{Action: "channels"}); err != nil {
		t.Fatal(err)
	}
	t.Run("encrypted-profile", func(t *testing.T) {
		raw, err := os.ReadFile(f.aliceKeyFile)
		if err != nil {
			t.Fatal(err)
		}
		private, err := ssh.ParseRawPrivateKey(raw)
		if err != nil {
			t.Fatal(err)
		}
		encrypted, err := ssh.MarshalPrivateKeyWithPassphrase(private, "test", []byte("test-only"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.aliceKeyFile, pem.EncodeToMemory(encrypted), 0600); err != nil {
			t.Fatal(err)
		}
		// Keep the Unix socket path below platform limits.
		dir, err := os.MkdirTemp("", "swarm-agent-")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.RemoveAll(dir) }()
		socket := filepath.Join(dir, "agent.sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = listener.Close() }()
		ring := agent.NewKeyring()
		if err := ring.Add(agent.AddedKey{PrivateKey: private}); err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go func() { defer func() { _ = conn.Close() }(); _ = agent.ServeAgent(ring, conn) }()
			}
		}()
		t.Setenv("SSH_AUTH_SOCK", socket)
		encryptedClient, err := client.FromProfile(t.Context(), profile, "acme")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := encryptedClient.Board(t.Context(), client.BoardRequest{Action: "channels"}); err != nil {
			t.Fatal(err)
		}
	})
	wrong := fixtureClient(t, f, "alice", f.bob)
	if _, err := wrong.Board(t.Context(), request); err == nil {
		t.Fatal("wrong identity accepted")
	}
	pinned, err := client.New(client.Config{Server: f.address, User: "alice", Project: "acme", HostKey: f.bob.PublicKey(), Auth: []ssh.AuthMethod{ssh.PublicKeys(f.alice)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pinned.Board(t.Context(), request); err == nil {
		t.Fatal("wrong host accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := alice.Board(ctx, request); err == nil {
		t.Fatal("cancelled request accepted")
	}
}

func TestRemoteExecutionAdmission(t *testing.T) {
	for _, mode := range []string{"disabled", "other project", "unknown fields", "oversized", "revoked body", "duration", "not absolute", "wrong role", "changed execution"} {
		t.Run(mode, func(t *testing.T) {
			f := newGatewayFixture(t)
			f.pollInterval = time.Hour
			if mode != "disabled" {
				f.config.Runner.Type = "gvisor"
				f.config.Runner.Executable = "/missing-runsc"
				projects := []string{"acme"}
				if mode == "other project" {
					other := f.config.Projects["acme"]
					other.RunsRoot = filepath.Join(f.dir, "other-runs")
					f.config.Projects["other"] = other
					projects = []string{"other"}
				}
				f.config.Execution = &gateway.ExecutionConfig{Projects: projects, MaxSeconds: 5, MaxConcurrent: 1}
				if mode == "wrong role" {
					f.config.Execution.Roles = map[string][]string{"acme": {"backend"}}
				}
			}
			f.save(t)
			f.start(t)
			remote, err := f.dial("alice+acme", f.alice)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = remote.Close() }()
			session, err := remote.NewSession()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = session.Close() }()
			stdin, err := session.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			session.Stdout = &out
			if err := session.Start("run"); err != nil {
				t.Fatal(err)
			}
			body := `{"Command":["/bin/sh"],"TimeoutSeconds":1}`
			switch mode {
			case "unknown fields":
				body = `{"Command":["/bin/sh"],"Role":"admin"}`
			case "oversized":
				body += strings.Repeat(" ", board.MaxRequestBytes)
			case "duration":
				body = `{"Command":["/bin/sh"],"TimeoutSeconds":6}`
			case "not absolute":
				body = `{"Command":["sh"]}`
			case "revoked body":
				u := f.config.Users["alice"]
				u.Projects = nil
				f.config.Users["alice"] = u
				f.save(t)
			case "changed execution":
				f.config.Execution.MaxSeconds = 4
				f.save(t)
			}
			_, _ = stdin.Write([]byte(body))
			_ = stdin.Close()
			if err := session.Wait(); err != nil {
				t.Fatal(err)
			}
			var result client.RunResult
			wantCode := "invalid_argument"
			switch mode {
			case "disabled", "other project", "wrong role":
				wantCode = "execution_disabled"
			case "revoked body", "changed execution":
				wantCode = "permission_denied"
			}
			if err := json.Unmarshal([]byte(out.String()), &result); err != nil || result.Error == "" || result.Outcome != "not_started" || result.Code != wantCode {
				t.Fatalf("admitted: %s %v", out.String(), err)
			}
			runs, err := os.ReadDir(f.config.Projects["acme"].RunsRoot)
			if err != nil || len(runs) != 0 {
				t.Fatalf("rejected request allocated state: %v %v", runs, err)
			}
		})
	}
}

func TestRemoteExecutionJSONBeforeDispatch(t *testing.T) {
	f := newGatewayFixture(t)
	profile := filepath.Join(f.dir, "profile.json")
	data, err := json.Marshal(map[string]string{"Server": "127.0.0.1:1", "User": "alice", "HostKey": string(ssh.MarshalAuthorizedKey(f.host.PublicKey())), "IdentityFile": f.aliceKeyFile})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, code string
		args       []string
	}{
		{"missing profile", "profile_error", []string{"--profile", profile + ".missing", "acme", "--", "/bin/true"}},
		{"missing command", "invalid_argument", []string{"--profile", profile, "acme", "--"}},
		{"bad timeout", "invalid_argument", []string{"--timeout=-1s", "acme", "--", "/bin/true"}},
		{"bad flag", "invalid_argument", []string{"--unknown"}},
		{"oversized command", "dispatch_failed", []string{"--profile", profile, "acme", "--", "/bin/true", strings.Repeat("a", protocol.MaxBoardRequestBytes)}},
		{"connection refused", "dispatch_failed", []string{"--profile", profile, "acme", "--", "/bin/true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			err := clientCommand(t.Context(), append([]string{"exec", "--json", "--timeout=1s"}, tc.args...), &stdout)
			var result client.RunResult
			if parseErr := json.Unmarshal(stdout.Bytes(), &result); parseErr != nil || err == nil || result.Code != tc.code || result.Outcome != protocol.RunNotStarted || result.ExitCode != -1 || result.Error == "" {
				t.Fatalf("command error=%v output=%s parse error=%v", err, stdout.Bytes(), parseErr)
			}
		})
	}
}
