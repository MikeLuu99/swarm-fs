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

package fileworker

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/sftp"
)

func TestViewNamespaceConfinesRequests(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"frontend", "backend"} {
		if err := os.Mkdir(filepath.Join(root, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "frontend/data"), []byte("allowed"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "backend/secret"), []byte("private"), 0644); err != nil {
		t.Fatal(err)
	}
	revision := strings.Repeat("a", 64)
	alias := "/v-" + revision + "-" + strings.Repeat("b", 32)
	other := "/v-" + strings.Repeat("c", 64) + "-" + strings.Repeat("b", 32)
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- ServeView(root, []string{"frontend"}, revision, a, a); _ = a.Close() }()
	client, err := sftp.NewClientPipe(b, b)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = client.Close()
		_ = b.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	listing, err := client.ReadDir("/")
	if err != nil || len(listing) != 0 {
		t.Fatalf("transport root exposed grants: %v %v", listing, err)
	}
	if info, err := client.Stat("/"); err != nil || !info.IsDir() {
		t.Fatalf("invalid transport root: %v %v", info, err)
	}
	listing, err = client.ReadDir(alias)
	if err != nil || len(listing) != 1 || listing[0].Name() != "frontend" {
		t.Fatalf("view listing: %v %v", listing, err)
	}
	file, err := client.Open(alias + "/frontend/data")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil || string(data) != "allowed" {
		t.Fatalf("view read: %q %v", data, err)
	}
	if real, err := client.RealPath(alias + "/frontend"); err != nil || real != alias+"/frontend" {
		t.Fatalf("view prefix lost: %q %v", real, err)
	}
	for _, name := range []string{"/frontend/data", other + "/frontend/data", alias + "/backend/secret", alias + "x/frontend/data", alias + "/../../backend/secret"} {
		if file, err := client.Open(name); err == nil {
			_ = file.Close()
			t.Fatalf("invalid view read allowed: %s", name)
		}
		if _, err := client.Stat(name); err == nil {
			t.Fatalf("invalid view stat allowed: %s", name)
		}
	}
	if err := client.Rename(alias+"/frontend/data", other+"/frontend/stolen"); err == nil {
		t.Fatal("rename to obsolete view accepted")
	}
	if err := client.Link(alias+"/frontend/data", alias+"/backend/link"); err == nil {
		t.Fatal("cross-grant hard link accepted")
	}
	if err := client.Symlink("data", alias+"/frontend/link"); err != nil {
		t.Fatal(err)
	}
	if target, err := client.ReadLink(alias + "/frontend/link"); err != nil || target != "data" {
		t.Fatalf("relative symlink changed: %q %v", target, err)
	}
	if err := client.Symlink("../../backend/secret", alias+"/frontend/escape"); err == nil {
		t.Fatal("symlink escaped grant")
	}
	if err := client.PosixRename(alias+"/frontend/data", alias+"/frontend/renamed"); err != nil {
		t.Fatal(err)
	}
	// A fresh nonce aliases the same authorized files, without widening access.
	fresh := "/v-" + revision + "-" + strings.Repeat("d", 32)
	if _, err := client.Stat(fresh + "/frontend/renamed"); err != nil {
		t.Fatal(err)
	}
}

func TestViewRejectsInvalidRevision(t *testing.T) {
	for _, revision := range []string{"", strings.Repeat("a", 63), strings.Repeat("A", 64), strings.Repeat("/", 64)} {
		if err := ServeView(t.TempDir(), []string{"frontend"}, revision, strings.NewReader(""), io.Discard); err == nil {
			t.Fatal("invalid revision accepted")
		}
	}
}
