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

	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
)

func TestPublishWithIndependentBoardAndPathAliases(t *testing.T) {
	f := newGatewayFixture(t)
	p := f.config.Projects["acme"]
	for _, dir := range []string{"proc", "dev", "tmp", "work", "output", "project/frontend", "project/mapped"} {
		if err := os.MkdirAll(filepath.Join(p.RuntimeRoot, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	p.Roles["backend"] = []sandbox.Grant{
		{Path: "backend", Target: "/project/frontend", Writable: true},
		{Path: "frontend", Target: "/project/mapped"},
	}
	f.config.Projects["acme"] = p
	f.config.Publish = &gateway.PublishConfig{Directory: filepath.Join(f.dir, "published"), Projects: []string{"acme"}}
	if err := os.Mkdir(f.config.Publish.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	f.config.BoardEnabled = new(false)
	f.save(t)
	f.start(t)
	alice := fixtureClient(t, f, "alice", f.alice)
	bob := fixtureClient(t, f, "bob", f.bob)
	req := protocol.PublishRequest{
		Action: "put", Path: "/frontend/report", Expected: new(uint64), ID: "alice", Data: []byte("Alice's artifact"),
	}
	if got, err := alice.Publish(t.Context(), req); err != nil || got.Event == nil || got.Event.Path != req.Path {
		t.Fatalf("publish without board failed: %+v %v", got, err)
	}
	req = protocol.PublishRequest{Action: "get", Path: "/frontend/report"}
	if got, err := bob.Publish(t.Context(), req); err == nil || got.Error != "not_found" || got.Event != nil {
		t.Fatalf("different source became visible via same alias: %+v %v", got, err)
	}
	req.Path = "/mapped/report"
	got, err := bob.Publish(t.Context(), req)
	if err != nil || string(got.Data) != "Alice's artifact" || got.Event == nil || got.Event.Path != req.Path {
		t.Fatalf("same source was unavailable under authorized alias: %+v %v", got, err)
	}
}
