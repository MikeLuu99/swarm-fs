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

package mountclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestViewLinkFailClosedAndPreservesDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mount")
	if err := os.Mkdir(path, 0751); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	unavailable := filepath.Join(t.TempDir(), "unavailable")
	link, err := newViewLink(path, unavailable)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadDir(path); err == nil {
		t.Fatal("unavailable view exposed a local directory")
	}
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "data"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := link.swap(target); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(path, "data")); err != nil || string(data) != "keep" {
		t.Fatalf("view switch: %q %v", data, err)
	}
	if err := link.swap(unavailable); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadDir(path); err == nil {
		t.Fatal("revoked view remained reachable")
	}
	if err := link.restore(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("original directory replaced: %v %v", after, err)
	}
	if data, err := os.ReadFile(filepath.Join(target, "data")); err != nil || string(data) != "keep" {
		t.Fatal("restoring public path changed target data")
	}
}

func TestViewLinkDoesNotOverwriteUserChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mount")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "keep"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := newViewLink(path, "/missing"); err == nil {
		t.Fatal("nonempty mountpoint accepted")
	}
	if data, err := os.ReadFile(filepath.Join(path, "keep")); err != nil || string(data) != "original" {
		t.Fatal("setup moved or removed user data")
	}
	if err := os.Remove(filepath.Join(path, "keep")); err != nil {
		t.Fatal(err)
	}
	link, err := newViewLink(path, "/missing")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := link.swap("/other"); err == nil {
		t.Fatal("user replacement overwritten")
	}
	if err := link.restore(); err == nil {
		t.Fatal("user replacement removed during cleanup")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "replacement" {
		t.Fatal("user replacement changed")
	}
}

func TestManagedUnmountRecognizesUnavailableView(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root, err := os.MkdirTemp(home, ".swarm-fs-mount-")
	if err != nil {
		t.Fatal(err)
	}
	public := filepath.Join(home, "project")
	owner, err := json.Marshal(struct{ Mountpoint string }{public})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "owner.json"), owner, 0600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{filepath.Join(root, "fs", "v-view"), filepath.Join(root, "owner.json", "unavailable")} {
		if err := os.Symlink(target, public); err != nil {
			t.Fatal(err)
		}
		physical, managed, err := managedMountpoint(public)
		if err != nil || !managed || physical != filepath.Join(root, "fs") {
			t.Fatalf("managed unmount: %s %v %v", physical, managed, err)
		}
		if strings.Contains(target, "owner.json") {
			if file, err := os.OpenFile(public, os.O_WRONLY|os.O_CREATE, 0600); err == nil {
				_ = file.Close()
				t.Fatal("unavailable view accepted an offline write at the public root")
			}
		}
		if err := os.Remove(public); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "owner.json"), []byte(`{"Mountpoint":"/someone-else"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "owner.json", "unavailable"), public); err != nil {
		t.Fatal(err)
	}
	if _, managed, err := managedMountpoint(public); !managed || err == nil {
		t.Fatal("forged owner allowed fallback unmount")
	}
}

func TestManagedCleanupNeverRecursesThroughTransport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	bin := t.TempDir()
	scripts := map[string]string{
		"ssh":   "#!/bin/sh\nprintf '%s\\n' \"$SWARM_TEST_ACCESS_STATUS\"\nexec /bin/sleep 30\n",
		"sshfs": "#!/bin/sh\nfor last; do :; done\nprintf kept > \"$last/sentinel\"\n",
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SWARM_TEST_ACCESS_STATUS", `{"Version":1,"Revision":"`+strings.Repeat("a", 64)+`"}`)
	public := filepath.Join(home, "project")
	if err := os.Mkdir(public, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := mountViews(ctx, Profile{User: "agent"}, "project", public, "unused", io.Discard, io.Discard)
	var cleanup *transportCleanupError
	if !errors.As(err, &cleanup) {
		t.Fatalf("unexpected cleanup result: %v", err)
	}
	roots, err := filepath.Glob(filepath.Join(home, ".swarm-fs-mount-*"))
	if err != nil || len(roots) != 1 {
		t.Fatalf("transport metadata not preserved: %v %v", roots, err)
	}
	transport := filepath.Join(roots[0], "fs")
	var remove *os.PathError
	if cleanup.path != transport || !errors.As(cleanup, &remove) || remove.Path != transport {
		t.Fatalf("expected cleanup failure for %s, got %v", transport, cleanup)
	}
	if data, err := os.ReadFile(filepath.Join(transport, "sentinel")); err != nil || string(data) != "kept" {
		t.Fatal("cleanup recursively deleted transport contents")
	}
	if info, err := os.Lstat(public); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("public directory not restored")
	}
}
