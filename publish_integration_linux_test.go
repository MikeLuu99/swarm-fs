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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/internal/publishstore"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
)

func TestNeonR2PublishPersistenceIntegration(t *testing.T) {
	if os.Getenv("SWARM_REMOTE_TEST") != "1" || os.Getenv("SWARM_REMOTE_SUITE") != "publish" {
		t.Skip("manual Neon/R2 publish test")
	}
	verifyNeonR2Storage(t)
	if os.Getenv("SWARM_REMOTE_PHASE") == "write" {
		return
	}
	if os.Getenv("SWARM_REMOTE_PHASE") != "read" {
		t.Fatal("SWARM_REMOTE_PHASE must be write or read")
	}
	before := remoteObjectGetBytes(t)
	for _, backend := range []string{"bubblewrap", "gvisor"} {
		t.Run(backend, func(t *testing.T) {
			root, err := os.OpenRoot(filepath.Join(os.Getenv("SANDBOX_DATA_PARENT"), "publish-"+backend, "published"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			req := protocol.PublishRequest{Action: "get", Path: "/frontend/report", Version: 1}
			got, err := publishstore.Apply(t.Context(), root, "acme", "reader", req, nil)
			if err != nil || got.Event == nil || string(got.Data) != "artifact from Alice" ||
				got.Event.Version != 1 || got.Event.Actor != "alice" || got.Event.SHA256 != fmt.Sprintf("%x", sha256.Sum256(got.Data)) {
				t.Fatalf("fresh client did not recover committed artifact: %+v (%v)", got, err)
			}
			req.Action, req.Version = "history", 0
			history, err := publishstore.Apply(t.Context(), root, "acme", "reader", req, nil)
			if err != nil || len(history.History) != 1 || history.History[0] != *got.Event {
				t.Fatalf("fresh client recovered inconsistent history: %+v (%v)", history, err)
			}
		})
	}
	if fetched := remoteObjectGetBytes(t) - before; fetched > 0 {
		t.Logf("fresh-client publish readback fetched %.0f R2 object bytes", fetched)
	} else {
		t.Fatal("fresh-client publish readback recorded no R2 object GET bytes")
	}
}

func testManagedPublish(t *testing.T, fixture *gatewayFixture) {
	t.Helper()
	profile := mountclient.Profile{
		Server: fixture.address, User: "alice", IdentityFile: fixture.aliceKeyFile,
		HostKey: string(ssh.MarshalAuthorizedKey(fixture.host.PublicKey())),
	}
	path := filepath.Join(t.TempDir(), "profile.json")
	data, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("upload-sources", func(t *testing.T) {
		size := 128 << 10
		if os.Getenv("SWARM_REMOTE_TEST") == "1" {
			size = 1024
		}
		payload := bytes.Repeat([]byte{0xff, 0, 0x41, 0x42}, size)
		input := filepath.Join(t.TempDir(), "upload.bin")
		if err := os.WriteFile(input, payload, 0600); err != nil {
			t.Fatal(err)
		}
		alice := fixtureClient(t, fixture, "alice", fixture.alice)
		for _, source := range []string{input, "-"} {
			cmd := exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), "fs", "write", "--profile", path,
				"--body-file", source, "acme", "/frontend/upload.bin")
			if source == "-" {
				cmd.Stdin = bytes.NewReader(payload)
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("streamed write: %v: %s", err, out)
			}
			got, err := alice.ReadFile(t.Context(), "/frontend/upload.bin", int64(len(payload)))
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("binary upload did not persist: %d bytes, %v", len(got), err)
			}
		}
		fifo := filepath.Join(t.TempDir(), "upload.pipe")
		if err := unix.Mkfifo(fifo, 0600); err != nil {
			t.Fatal(err)
		}
		for _, source := range []string{filepath.Dir(input), fifo} {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			cmd := exec.CommandContext(ctx, os.Getenv("ANTONFS_TEST_BINARY"), "fs", "write", "--profile", path,
				"--timeout", "100ms", "--body-file", source, "acme", "/frontend/upload.bin")
			out, err := cmd.CombinedOutput()
			cancel()
			if err == nil || !bytes.Contains(out, []byte("requires a regular file")) {
				t.Fatalf("invalid upload source: %v: %s", err, out)
			}
			got, err := alice.ReadFile(t.Context(), "/frontend/upload.bin", int64(len(payload)))
			if err != nil || !bytes.Equal(got, payload) {
				t.Fatalf("invalid upload changed destination: %d bytes, %v", len(got), err)
			}
		}
	})
	args := []string{"publish", "put", "--profile", path, "--expect", "0", "--request-id", "report-v1", "--run-id", "run-1",
		"acme", "/frontend/draft", "/frontend/report"}
	for range 2 {
		data, err := exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), args...).CombinedOutput()
		if err != nil {
			t.Fatalf("publish and retry: %v: %s", err, data)
		}
		var response protocol.PublishResponse
		if err := json.Unmarshal(data, &response); err != nil || response.Event == nil || response.Event.Version != 1 ||
			response.Event.Actor != "alice" || response.Event.Run != "run-1" {
			t.Fatalf("incorrect publish event: %s (%v)", data, err)
		}
	}
	data, err = exec.CommandContext(t.Context(), os.Getenv("ANTONFS_TEST_BINARY"), "publish", "get", "--json",
		"--profile", path, "--version", "1", "acme", "/frontend/report").CombinedOutput()
	var snapshot protocol.PublishResponse
	if err != nil || json.Unmarshal(data, &snapshot) != nil || snapshot.Event == nil ||
		snapshot.Event.Version != 1 || string(snapshot.Data) != "artifact from Alice" {
		t.Fatalf("CLI could not read bytes with their version: %s (%v)", data, err)
	}
	bob := fixtureClient(t, fixture, "bob", fixture.bob)
	req := protocol.PublishRequest{Action: "get", Path: "/frontend/report"}
	got, err := bob.Publish(t.Context(), req)
	if err != nil || string(got.Data) != "artifact from Alice" || got.Event == nil || got.Event.Version != 1 {
		t.Fatalf("read-only peer cannot get artifact: %+v (%v)", got, err)
	}
	req.Action = "history"
	got, err = bob.Publish(t.Context(), req)
	if err != nil || len(got.History) != 1 || got.History[0].Actor != "alice" {
		t.Fatalf("unexpected publish history: %+v (%v)", got, err)
	}
	req.Action, req.ID, req.Expected = "put", "disallowed", new(uint64(1))
	got, err = bob.Publish(t.Context(), req)
	if err == nil || got.Error != "denied" || got.Event != nil {
		t.Fatalf("read-only peer could publish: %+v (%v)", got, err)
	}
	req.Action, req.Path, req.Expected, req.ID = "history", "/frontend-neighbor/report", nil, ""
	got, err = bob.Publish(t.Context(), req)
	if err == nil || got.Error != "denied" {
		t.Fatalf("history escaped directory scope: %+v (%v)", got, err)
	}
}
