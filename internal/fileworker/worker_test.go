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
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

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
		owner, ok := info.Sys().(*sftp.FileStat)
		if !ok {
			t.Fatalf("expected SFTP file metadata, got %T", info.Sys())
		}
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

// Send raw packets because the SFTP client always serializes complete attributes.
func TestTruncatedSFTPAttributes(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "frontend"), 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "frontend/file")
	if err := os.WriteFile(file, []byte("unchanged"), 0600); err != nil {
		t.Fatal(err)
	}
	server, client := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(root, []string{"frontend"}, server, server); _ = server.Close() }()
	t.Cleanup(func() {
		_ = client.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	exchange := func(packet []byte) []byte {
		t.Helper()
		framed := binary.BigEndian.AppendUint32(nil, uint32(len(packet)))
		framed = append(framed, packet...)
		if _, err := client.Write(framed); err != nil {
			t.Fatal(err)
		}
		var header [4]byte
		if _, err := io.ReadFull(client, header[:]); err != nil {
			t.Fatal(err)
		}
		length := binary.BigEndian.Uint32(header[:])
		if length > 1<<20 {
			t.Fatal("oversized reply")
		}
		reply := make([]byte, length)
		if _, err := io.ReadFull(client, reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	if reply := exchange([]byte{1, 0, 0, 0, 3}); len(reply) < 5 || reply[0] != 2 {
		t.Fatal("missing version reply")
	}
	name := "/frontend/file"
	id := uint32(0)
	for _, kind := range []byte{3, 9} { // OPEN, SETSTAT
		for _, attr := range []struct {
			flags uint32
			size  int
		}{{1, 8}, {2, 8}, {4, 4}, {8, 8}, {15, 28}, {0x80000000, 4}} {
			for size := 0; size < attr.size; size++ {
				id++
				packet := binary.BigEndian.AppendUint32([]byte{kind}, id)
				packet = binary.BigEndian.AppendUint32(packet, uint32(len(name)))
				packet = append(packet, name...)
				if kind == 3 {
					packet = binary.BigEndian.AppendUint32(packet, 2|8|16)
				} // write/create/truncate
				packet = binary.BigEndian.AppendUint32(packet, attr.flags)
				packet = append(packet, make([]byte, size)...)
				reply := exchange(packet)
				if len(reply) < 9 || reply[0] != 101 || binary.BigEndian.Uint32(reply[1:5]) != id || binary.BigEndian.Uint32(reply[5:9]) != 5 {
					t.Fatalf("kind %d flags %x size %d: expected BAD_MESSAGE, got %x", kind, attr.flags, size, reply)
				}
				if data, err := os.ReadFile(file); err != nil || !bytes.Equal(data, []byte("unchanged")) {
					t.Fatal("malformed request mutated file")
				}
			}
		}
	}
	// A bad request must leave the same session usable.
	packet := binary.BigEndian.AppendUint32([]byte{17}, id+1) // STAT
	packet = binary.BigEndian.AppendUint32(packet, uint32(len(name)))
	packet = append(packet, name...)
	if reply := exchange(packet); len(reply) < 5 || reply[0] != 105 {
		t.Fatalf("valid stat failed: %x", reply)
	}
}
