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
	"runtime"
	"testing"

	"github.com/pkg/sftp"
)

func TestSFTPFilesAndConfinement(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"frontend", "backend", "hidden"} {
		if err := os.Mkdir(filepath.Join(root, name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "hidden", "secret"), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(root, []string{"frontend", "backend"}, a, a); _ = a.Close() }()
	c, err := sftp.NewClientPipe(b, b)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Close()
		_ = b.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	write := func(name, text string) {
		t.Helper()
		f, err := c.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, text); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) string {
		t.Helper()
		f, err := c.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	files, err := c.ReadDir("/")
	if err != nil || len(files) != 2 {
		t.Fatalf("listing: %v %v", files, err)
	}
	if _, err := c.Stat("/hidden"); err == nil {
		t.Fatal("ungranted directory visible")
	}
	if _, err := c.Open("/hidden/secret"); err == nil {
		t.Fatal("ungranted file readable")
	}
	if _, err := c.Open("/etc/passwd"); err == nil {
		t.Fatal("runtime files exported")
	}
	if err := c.Mkdir("/frontend/sub"); err != nil {
		t.Fatal(err)
	}
	write("/frontend/sub/data", "before")
	f, err := c.OpenFile("/frontend/sub/data", os.O_WRONLY|os.O_APPEND)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("+append")); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if got := read("/frontend/sub/data"); got != "before+append" {
		t.Fatal(got)
	}
	if file, err := c.OpenFile("/frontend/sub/data", os.O_RDONLY|os.O_TRUNC); err == nil {
		_ = file.Close()
		t.Fatal("read-only protocol request truncated a file")
	}
	if got := read("/frontend/sub/data"); got != "before+append" {
		t.Fatal("rejected request modified file")
	}
	if err := c.Link("/frontend/sub/data", "/frontend/hard"); err != nil {
		t.Fatal(err)
	}
	if err := c.Symlink("sub/data", "/frontend/link"); err != nil {
		t.Fatal(err)
	}
	if got := read("/frontend/link"); got != "before+append" {
		t.Fatal(got)
	}
	if target, err := c.ReadLink("/frontend/link"); err != nil || target != "sub/data" {
		t.Fatalf("readlink: %q %v", target, err)
	}
	if info, err := c.Lstat("/frontend/link"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("lstat: %v %v", info, err)
	}
	write("/frontend/replacement", "new")
	if err := c.Rename("/frontend/replacement", "/frontend/hard"); err == nil {
		t.Fatal("SFTP v3 rename replaced an existing destination")
	}
	if err := c.Rename("/frontend/replacement", "/frontend/staged"); err != nil {
		t.Fatal(err)
	}
	if err := c.PosixRename("/frontend/staged", "/frontend/sub/data"); err != nil {
		t.Fatal(err)
	}
	if got := read("/frontend/sub/data"); got != "new" {
		t.Fatal(got)
	}
	if got := read("/frontend/hard"); got != "before+append" {
		t.Fatal(got)
	}
	if err := c.Truncate("/frontend/sub/data", 2); err != nil {
		t.Fatal(err)
	}
	if got := read("/frontend/sub/data"); got != "ne" {
		t.Fatal(got)
	}
	if err := c.Chmod("/frontend/sub/data", 0600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		uid, gid := os.Getuid(), os.Getgid()
		if err := c.Chown("/frontend/sub/data", uid, gid); err != nil {
			t.Fatalf("reasserting the existing owner failed: %v", err)
		}
		for _, owner := range [][2]int{{uid + 1, gid}, {uid, gid + 1}} {
			if err := c.Chown("/frontend/sub/data", owner[0], owner[1]); err == nil {
				t.Fatal("ownership change accepted")
			}
		}
		info, err := c.Stat("/frontend/sub/data")
		if err != nil {
			t.Fatal(err)
		}
		owner := info.Sys().(*sftp.FileStat)
		if owner.UID != uint32(uid) || owner.GID != uint32(gid) || info.Mode().Perm() != 0600 {
			t.Fatal("ownership request unexpectedly changed metadata")
		}
	}
	for _, target := range []string{"../../hidden/secret", "../hidden/secret", "/etc/passwd"} {
		if err := c.Symlink(target, "/frontend/escape"); err == nil {
			t.Fatalf("escaping symlink accepted: %s", target)
		}
	}
	// A link created through another client must be contained on access too.
	if err := os.Symlink("../hidden/secret", filepath.Join(root, "frontend", "external")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Open("/frontend/external"); err == nil {
		t.Fatal("existing symlink escaped grant")
	}
	if err := c.PosixRename("/frontend/hard", "/backend/moved"); err == nil {
		t.Fatal("cross-grant rename accepted")
	}
	if err := c.Link("/frontend/hard", "/backend/alias"); err == nil {
		t.Fatal("cross-grant hard link accepted")
	}
	if err := c.Remove("/frontend/sub/data"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveDirectory("/frontend/sub"); err != nil {
		t.Fatal(err)
	}
}
