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

// Package fileworker serves SFTP over explicit streams inside a sandbox.
package fileworker

import (
	"errors"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
)

var configureExtensions = sync.OnceValue(func() error {
	// Advertise only the extensions implemented by the worker.
	return sftp.SetSFTPExtensions("posix-rename@openssh.com", "hardlink@openssh.com")
})

type stream struct {
	io.Reader
	io.Writer
}

func (stream) Close() error { return nil }

type filesystem struct {
	roots    map[string]*os.Root
	revision string
}

// Serve exports only the selected relative grants below root. Each os.Root
// confines symlinks to a single grant; namespace mounts enforce write access.
func Serve(root string, grants []string, in io.Reader, out io.Writer) error {
	return serve(root, grants, "", in, out)
}

// ServeView exports grants only below revision-bound, client-unique aliases.
// The revision comes from the trusted gateway, never from a filesystem request.
func ServeView(root string, grants []string, revision string, in io.Reader, out io.Writer) error {
	if !lowerHex(revision, 64) {
		return os.ErrInvalid
	}
	return serve(root, grants, revision, in, out)
}

func serve(root string, grants []string, revision string, in io.Reader, out io.Writer) error {
	fs := &filesystem{roots: make(map[string]*os.Root), revision: revision}
	defer func() {
		for _, r := range fs.roots {
			_ = r.Close()
		}
	}()
	if len(grants) == 0 {
		return errors.New("no project directories granted")
	}
	for _, grant := range grants {
		if !filepath.IsLocal(grant) || path.Clean(grant) != grant || strings.Contains(grant, `\`) {
			return os.ErrInvalid
		}
		for other := range fs.roots {
			if below(other, grant) || below(grant, other) {
				return os.ErrInvalid
			}
		}
		r, err := os.OpenRoot(filepath.Join(root, grant))
		if err != nil {
			return err
		}
		fs.roots[grant] = r
	}
	if err := configureExtensions(); err != nil {
		return err
	}
	server := sftp.NewRequestServer(stream{in, out}, sftp.Handlers{FileGet: fs, FilePut: fs, FileCmd: fs, FileList: fs}, sftp.WithStartDirectory("/"))
	defer func() { _ = server.Close() }()
	err := server.Serve()
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func below(parent, name string) bool {
	return parent == "." || name == parent || strings.HasPrefix(name, parent+"/")
}

func local(name string) (string, error) {
	name = strings.TrimPrefix(name, "/")
	if name == "" {
		name = "."
	}
	if strings.Contains(name, `\`) || !filepath.IsLocal(name) {
		return "", os.ErrPermission
	}
	return path.Clean(name), nil
}

func (fs *filesystem) resolve(name string) (*os.Root, string, error) {
	name, err := fs.local(name)
	if err != nil {
		return nil, "", err
	}
	for grant, root := range fs.roots {
		if below(grant, name) {
			rel := name
			if grant != "." {
				rel = strings.TrimPrefix(strings.TrimPrefix(name, grant), "/")
			}
			if rel == "" {
				rel = "."
			}
			return root, rel, nil
		}
	}
	return nil, "", os.ErrNotExist
}

func (fs *filesystem) virtual(name string) []os.FileInfo {
	name, err := fs.local(name)
	if err != nil {
		return nil
	}
	children := map[string]bool{}
	for grant := range fs.roots {
		if name != "." && !strings.HasPrefix(grant, name+"/") {
			continue
		}
		rel := grant
		if name != "." {
			rel = strings.TrimPrefix(grant, name+"/")
		}
		children[strings.SplitN(rel, "/", 2)[0]] = true
	}
	result := make([]os.FileInfo, 0, len(children))
	for name := range children {
		result = append(result, directory{name})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name() < result[j].Name() })
	return result
}

func (fs *filesystem) Fileread(r *sftp.Request) (io.ReaderAt, error)  { return fs.OpenFile(r) }
func (fs *filesystem) Filewrite(r *sftp.Request) (io.WriterAt, error) { return fs.OpenFile(r) }

func (fs *filesystem) OpenFile(r *sftp.Request) (sftp.WriterAtReaderAt, error) {
	attrs := r.Attributes()
	if attrs == nil {
		return nil, sftp.ErrSSHFxBadMessage
	}
	root, name, err := fs.resolve(r.Filepath)
	if err != nil {
		return nil, err
	}
	f := r.Pflags()
	flags := os.O_RDONLY
	if f.Read && f.Write {
		flags = os.O_RDWR
	} else if f.Write {
		flags = os.O_WRONLY
	} else if !f.Read {
		return nil, os.ErrInvalid
	}
	if (f.Trunc || f.Append || f.Creat) && !f.Write {
		return nil, os.ErrPermission
	}
	if f.Creat {
		flags |= os.O_CREATE
	}
	if f.Trunc {
		flags |= os.O_TRUNC
	}
	if f.Excl {
		flags |= os.O_EXCL
	}
	if f.Append {
		flags |= os.O_APPEND
	}
	mode := os.FileMode(0644)
	if r.AttrFlags().Permissions {
		mode = attrs.FileMode().Perm()
	}
	file, err := root.OpenFile(name, flags, mode)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, os.ErrPermission
	}
	return &openFile{File: file, append: f.Append}, nil
}

type openFile struct {
	*os.File
	append bool
}

func (f *openFile) WriteAt(data []byte, off int64) (int, error) {
	if f.append {
		return f.Write(data)
	}
	return f.File.WriteAt(data, off)
}

func (fs *filesystem) Filecmd(r *sftp.Request) error {
	// In SFTP symlink packets Filepath is the link target, Target is the link name.
	if r.Method == "Symlink" {
		root, name, err := fs.resolve(r.Target)
		if err != nil {
			return err
		}
		if path.IsAbs(r.Filepath) || strings.Contains(r.Filepath, `\`) || !filepath.IsLocal(path.Join(path.Dir(name), r.Filepath)) {
			return os.ErrPermission
		}
		return root.Symlink(r.Filepath, name)
	}
	root, name, err := fs.resolve(r.Filepath)
	if err != nil {
		return err
	}
	switch r.Method {
	case "Mkdir":
		return root.Mkdir(name, 0755)
	case "Remove", "Rmdir":
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if (r.Method == "Rmdir") != info.IsDir() {
			return os.ErrInvalid
		}
		return root.Remove(name)
	case "Rename", "PosixRename", "Link":
		targetRoot, target, err := fs.resolve(r.Target)
		if err != nil {
			return err
		}
		if root != targetRoot {
			return os.ErrPermission
		}
		if r.Method == "Link" {
			return root.Link(name, target)
		}
		if r.Method == "Rename" {
			return renameNoReplace(root, name, target)
		}
		return root.Rename(name, target)
	case "Setstat":
		flags, attrs := r.AttrFlags(), r.Attributes()
		if attrs == nil {
			return sftp.ErrSSHFxBadMessage
		}
		// RequestServer cannot preserve all handle-based attribute requests.
		// Reject empty/unsupported attributes rather than claim a successful update.
		if flags.UidGid {
			info, err := root.Stat(name)
			if err != nil {
				return err
			}
			// FSKit reasserts ownership after creating files/directories.
			// Acknowledge only an exact no-op, never an ownership change.
			if !sameOwner(info, attrs.UID, attrs.GID) {
				return os.ErrPermission
			}
		}
		if !flags.UidGid && !flags.Size && !flags.Permissions && !flags.Acmodtime {
			return sftp.ErrSSHFxOpUnsupported
		}
		if flags.Size {
			if attrs.Size > math.MaxInt64 {
				return os.ErrInvalid
			}
			f, err := root.OpenFile(name, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			err = f.Truncate(int64(attrs.Size))
			err = errors.Join(err, f.Close())
			if err != nil {
				return err
			}
		}
		if flags.Permissions {
			if err := root.Chmod(name, attrs.FileMode().Perm()); err != nil {
				return err
			}
		}
		if flags.Acmodtime {
			return root.Chtimes(name, time.Unix(int64(attrs.Atime), 0), time.Unix(int64(attrs.Mtime), 0))
		}
		return nil
	}
	return sftp.ErrSSHFxOpUnsupported
}

func (fs *filesystem) PosixRename(r *sftp.Request) error { return fs.Filecmd(r) }

func (fs *filesystem) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	// SSHFS mounts the transport root, but grants are reachable only through
	// a matching view alias. Do not expose an unversioned fallback namespace.
	if clean, err := local(r.Filepath); fs.revision != "" && err == nil && clean == "." {
		if r.Method == "List" {
			return entries{}, nil
		}
		return entries{directory{"."}}, nil
	}
	root, name, err := fs.resolve(r.Filepath)
	if err != nil {
		if children := fs.virtual(r.Filepath); len(children) != 0 {
			if r.Method == "List" {
				return entries(children), nil
			}
			clean, _ := local(r.Filepath)
			return entries{directory{path.Base(clean)}}, nil
		}
		return nil, err
	}
	if r.Method == "List" {
		dir, err := root.Open(name)
		if err != nil {
			return nil, err
		}
		defer func() { _ = dir.Close() }()
		list, err := dir.Readdir(-1)
		return entries(list), err
	}
	info, err := root.Stat(name)
	if err != nil {
		return nil, err
	}
	return entries{info}, nil
}
func (fs *filesystem) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	root, name, err := fs.resolve(r.Filepath)
	if err != nil {
		return fs.Filelist(r)
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	return entries{info}, nil
}
func (fs *filesystem) Readlink(p string) (string, error) {
	root, name, err := fs.resolve(p)
	if err != nil {
		return "", err
	}
	target, err := root.Readlink(name)
	if err != nil {
		return "", err
	}
	if path.IsAbs(target) || !filepath.IsLocal(path.Join(path.Dir(name), target)) {
		return "", os.ErrPermission
	}
	return target, nil
}
func (fs *filesystem) RealPath(p string) (string, error) {
	name, err := local(p)
	if err != nil {
		return "", err
	}
	if fs.revision != "" && name == "." {
		return "/", nil
	}
	if _, _, err := fs.resolve(p); err != nil && len(fs.virtual(p)) == 0 {
		return "", err
	}
	if name == "." {
		return "/", nil
	}
	return "/" + name, nil
}

type entries []os.FileInfo

func (e entries) ListAt(dst []os.FileInfo, offset int64) (int, error) {
	if offset < 0 {
		return 0, os.ErrInvalid
	}
	if offset >= int64(len(e)) {
		return 0, io.EOF
	}
	n := copy(dst, e[offset:])
	if n < len(dst) {
		return n, io.EOF
	}
	return n, nil
}

type directory struct{ name string }

func (d directory) Name() string     { return d.name }
func (directory) Size() int64        { return 0 }
func (directory) Mode() os.FileMode  { return os.ModeDir | 0555 }
func (directory) ModTime() time.Time { return time.Unix(0, 0) }
func (directory) IsDir() bool        { return true }
func (directory) Sys() any           { return nil }
func (directory) Uid() uint32        { return uint32(os.Getuid()) }
func (directory) Gid() uint32        { return uint32(os.Getgid()) }
