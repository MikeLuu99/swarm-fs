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
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"

	"golang.org/x/crypto/ssh"
)

// exitStatusServer accepts any key and answers each `run` request with one
// canned result and a successful channel status, as the gateway does after a
// guest command has finished.
func exitStatusServer(t *testing.T, result client.RunResult) string {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "test")
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(t.TempDir(), "identity")
	if err := os.WriteFile(identity, pem.EncodeToMemory(block), 0600); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	config := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	config.AddHostKey(host)
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			conn, channels, requests, err := ssh.NewServerConn(raw, config)
			if err != nil {
				return
			}
			go ssh.DiscardRequests(requests)
			go func() {
				defer func() { _ = conn.Close() }()
				for incoming := range channels {
					channel, requests, err := incoming.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer func() { _ = channel.Close() }()
						for req := range requests {
							if req.Type != "exec" {
								_ = req.Reply(false, nil)
								continue
							}
							_ = req.Reply(true, nil)
							_, _ = io.Copy(io.Discard, channel)
							data, _ := json.Marshal(result)
							_, _ = channel.Write(data)
							// The gateway closes the channel after the status;
							// the client's Wait returns only when that happens.
							_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
							return
						}
					}()
				}
			}()
		}
	}()
	data, err := json.Marshal(map[string]string{"Server": listener.Addr().String(), "User": "alice", "HostKey": string(ssh.MarshalAuthorizedKey(host.PublicKey())), "IdentityFile": identity})
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(profile, data, 0600); err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestExecExitsWithGuestStatus(t *testing.T) {
	// The gateway reports a guest process that exited nonzero as a failed
	// execution that still carries the guest's exit code.
	exited := func(code int) client.RunResult {
		if code == 0 {
			return client.RunResult{ExitCode: 0, Outcome: protocol.RunFinished, Stdout: "output"}
		}
		return client.RunResult{ExitCode: code, Outcome: protocol.RunUnknown, Code: "execution_failed", Error: "sandbox execution failed", Stderr: "diagnostic"}
	}
	for _, code := range []int{0, 1, 7, 255} {
		profile := exitStatusServer(t, exited(code))
		var stdout bytes.Buffer
		err := clientCommand(t.Context(), []string{"exec", "--profile", profile, "acme", "--", "/bin/sh"}, &stdout)
		var status guestStatus
		if code == 0 && stdout.String() != "output" {
			t.Fatalf("status %d: guest output was %q", code, stdout.String())
		}
		if code == 0 {
			if err != nil {
				t.Fatalf("status 0 reported %v", err)
			}
			continue
		}
		if !errors.As(err, &status) || status.code != code {
			t.Fatalf("status %d reported %v", code, err)
		}
	}
	// JSON output keeps the structured result and reports the same status.
	profile := exitStatusServer(t, exited(7))
	var stdout bytes.Buffer
	err := clientCommand(t.Context(), []string{"exec", "--json", "--profile", profile, "acme", "--", "/bin/sh"}, &stdout)
	var result client.RunResult
	var status guestStatus
	if json.Unmarshal(stdout.Bytes(), &result) != nil || result.ExitCode != 7 || result.Code != "execution_failed" || !errors.As(err, &status) || status.code != 7 {
		t.Fatalf("JSON status: %s %v", stdout.String(), err)
	}
	// Failures without a guest exit code keep status 1.
	for name, result := range map[string]client.RunResult{
		"sandbox": {ExitCode: -1, Outcome: protocol.RunUnknown, Code: "execution_failed", Error: "sandbox execution failed"},
		"removed": {ExitCode: -1, Outcome: protocol.RunUnknown, Code: "cancelled", Error: "execution cancelled or deadline expired"},
		"denied":  {ExitCode: -1, Outcome: protocol.RunNotStarted, Code: "permission_denied", Error: "denied"},
	} {
		profile := exitStatusServer(t, result)
		err := clientCommand(t.Context(), []string{"exec", "--profile", profile, "acme", "--", "/bin/sh"}, &bytes.Buffer{})
		if err == nil || errors.As(err, &status) {
			t.Fatalf("%s failure reported %v", name, err)
		}
	}
}

func TestExecExitHelper(t *testing.T) {
	profile := os.Getenv("SWARMFS_TEST_EXEC_PROFILE")
	if profile == "" {
		t.Skip("subprocess helper")
	}
	os.Args = []string{"swarm-fs", "exec", "--profile", profile, "acme", "--", "/bin/sh"}
	// This subprocess must return the CLI's status to the invoking test.
	os.Exit(Run(releaseVersion))
}

func TestExecProcessExitStatus(t *testing.T) {
	profile := exitStatusServer(t, client.RunResult{ExitCode: 7, Outcome: protocol.RunUnknown, Code: "execution_failed", Error: "sandbox execution failed"})
	command := exec.Command(os.Args[0], "-test.run=^TestExecExitHelper$")
	command.Env = append(os.Environ(), "SWARMFS_TEST_EXEC_PROFILE="+profile)
	output, err := command.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 || !strings.Contains(string(output), "remote command exited with status 7") {
		t.Fatalf("exit 7 became %v: %s", err, output)
	}
}
