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
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

func FuzzSFTPGrantConfinement(f *testing.F) {
	const (
		read = iota
		write
		remove
		rename
		link
		list
	)
	for _, seed := range [][5]uint8{
		{1, 0, 0, read, 0}, {1, 1, 0, read, 0}, {1, 0, 0, read, 2},
		{4, 2, 0, read, 1}, {1, 1, 0, read, 1}, {1, 2, 0, write, 0}, {2, 1, 0, write, 0},
		{1, 0, 0, remove, 0}, {1, 1, 0, remove, 0},
		{3, 0, 0, rename, 0}, {3, 0, 1, rename, 0}, {1, 0, 0, rename, 8},
		{3, 1, 1, link, 0}, {3, 1, 0, link, 0}, {1, 1, 0, link, 0},
		{1, 0, 0, list, 0}, {5, 0, 0, list, 1}, {7, 0, 0, list, 3},
	} {
		f.Add(seed[0], seed[1], seed[2], seed[3], seed[4])
	}
	f.Fuzz(func(t *testing.T, mask, from, to, operation, form uint8) {
		root := t.TempDir()
		names := [3]string{"front", "frontend", "back"}
		selected := mask & 7
		if selected == 0 {
			selected = 1
		}
		var grants, visible []string
		expectedData := names
		var expectedNew [3]string
		for i, name := range names {
			dir := filepath.Join(root, "team", name)
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "data"), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
			if selected&(1<<i) != 0 {
				grants = append(grants, "team/"+name)
				visible = append(visible, name)
			}
		}
		revision := strings.Repeat("a", 64)
		alias := "/v-" + revision + "-" + strings.Repeat("b", 32)
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() {
			defer func() { _ = a.Close() }()
			done <- ServeView(root, grants, revision, a, a)
		}()
		t.Cleanup(func() {
			_ = b.Close()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		if err := b.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		c, err := sftp.NewClientPipe(b, b)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })

		requestPath := func(style uint8, name string) string {
			switch style {
			case 0:
				return alias + name
			case 1:
				return alias + "/team/front/.." + strings.TrimPrefix(name, "/team")
			case 2:
				return "/v-" + strings.Repeat("c", 64) + "-" + strings.Repeat("b", 32) + name
			default:
				return name
			}
		}
		i, j := from%3, to%3
		srcStyle, dstStyle := form%4, (form/4)%4
		src := requestPath(srcStyle, "/team/"+names[i]+"/data")
		dst := requestPath(dstStyle, "/team/"+names[j]+"/new")
		sourceAllowed := srcStyle < 2 && selected&(1<<i) != 0
		allowed := sourceAllowed
		switch operation % 6 {
		case read:
			var handle *sftp.File
			handle, err = c.Open(src)
			if err == nil {
				if !allowed {
					_ = handle.Close()
					t.Fatalf("opened %q outside grants %v", src, grants)
				}
				var data []byte
				data, err = io.ReadAll(handle)
				err = errors.Join(err, handle.Close())
				if err == nil && string(data) != names[i] {
					t.Fatalf("read different fixture data from %s: %q", src, data)
				}
			}
		case write:
			var handle *sftp.File
			handle, err = c.OpenFile(src, os.O_WRONLY|os.O_TRUNC)
			if err == nil {
				_, err = io.WriteString(handle, "updated")
				err = errors.Join(err, handle.Close())
			}
			if allowed {
				expectedData[i] = "updated"
			}
		case remove:
			err = c.Remove(src)
			if allowed {
				expectedData[i] = ""
			}
		case rename, link:
			allowed = sourceAllowed && dstStyle < 2 && i == j
			if operation%6 == rename {
				err = c.PosixRename(src, dst)
				if allowed {
					expectedData[i] = ""
				}
			} else {
				err = c.Link(src, dst)
			}
			if allowed {
				expectedNew[j] = names[i]
			}
		case list:
			allowed = srcStyle < 2
			var entries []os.FileInfo
			entries, err = c.ReadDir(requestPath(srcStyle, "/team"))
			if err == nil {
				var got []string
				for _, entry := range entries {
					got = append(got, entry.Name())
				}
				slices.Sort(got)
				slices.Sort(visible)
				if !slices.Equal(got, visible) {
					t.Fatalf("virtual parent exposed wrong grants: got %v want %v", got, visible)
				}
			}
		}
		if (err == nil) != allowed {
			t.Fatalf("op=%d grants=%v src=%q dst=%q allowed=%t got %v", operation%6, grants, src, dst, allowed, err)
		}
		for i, dir := range names {
			for name, want := range map[string]string{"data": expectedData[i], "new": expectedNew[i]} {
				p := filepath.Join(root, "team", dir, name)
				got, err := os.ReadFile(p)
				if want == "" && errors.Is(err, os.ErrNotExist) {
					continue
				}
				if want == "" || err != nil || string(got) != want {
					t.Fatalf("unexpected post-operation state at %s: got %q (%v), want %q", p, got, err, want)
				}
			}
		}
	})
}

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
