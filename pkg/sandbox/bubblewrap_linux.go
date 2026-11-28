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

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func (r BubblewrapRunner) Run(ctx context.Context, s Spec, stdout, stderr io.Writer) (err error) {
	return r.RunWithInput(ctx, s, nil, stdout, stderr)
}

// RunWithInput connects an explicit protocol stream to task stdin. It does not
// inherit the controller's stdin, terminal, environment, or extra descriptors.
func (r BubblewrapRunner) RunWithInput(ctx context.Context, s Spec, stdin io.Reader, stdout, stderr io.Writer) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.validate(true); err != nil {
		return err
	}
	for _, mount := range s.Mounts {
		if err := checkJuiceFSControls(mount.Source); err != nil {
			return err
		}
	}
	if !filepath.IsAbs(r.Executable) {
		return fmt.Errorf("bubblewrap executable must be an absolute trusted path")
	}
	cg, err := newCgroup(r.CgroupParent, s.Limits)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cg.close()) }()
	cmd := exec.CommandContext(ctx, r.Executable, bubblewrapArgs(s)...)
	// No inherited environment, ExtraFiles, host working directory or
	// terminal. User namespaces map this process's host UID/GID to Spec.Identity.
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	cmd.Dir = "/"
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	// clone3 places Bubblewrap in the configured cgroup before any task code
	// can run or fork. Unsupported kernels/permissions cause Start to fail.
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(cg.dir.Fd())}
	cmd.Cancel = func() error {
		if err := cg.kill(); err != nil {
			return errors.Join(err, cmd.Process.Kill())
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		return errors.Join(err, ctx.Err())
	}
	return ctx.Err()
}

// JuiceFS exposes .control in every directory. Its inode-based requests bypass
// the sandbox's path view, so worker mounts must use --no-internal. .config is
// still exposed at a JuiceFS mount root with that flag; never grant that root.
func checkJuiceFSControls(source string) error {
	for _, name := range []string{".control", ".jfs.control", ".config", ".jfs.config"} {
		info, err := os.Lstat(filepath.Join(source, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		// JuiceFS ConfigInode (upstream pkg/vfs/internal.go). Keep the
		// controller independent of the JuiceFS Go module.
		const configInode = 0x7FFFFFFF00000000 + 4
		if strings.HasSuffix(name, "control") || info.Sys().(*syscall.Stat_t).Ino == configInode {
			return fmt.Errorf("unsafe JuiceFS source %s: %s is exposed; mount with --no-internal and grant only subdirectories", source, name)
		}
	}
	return nil
}

func bubblewrapArgs(s Spec) []string {
	args := []string{
		"--unshare-all", "--unshare-user", "--unshare-cgroup", "--die-with-parent", "--new-session",
		"--uid", strconv.FormatUint(uint64(s.Identity.UID), 10),
		"--gid", strconv.FormatUint(uint64(s.Identity.GID), 10),
		"--cap-drop", "ALL", "--disable-userns", "--assert-userns-disabled",
		"--clearenv", "--setenv", "PATH", "/usr/local/bin:/usr/bin:/bin",
		"--setenv", "HOME", "/work", "--setenv", "TMPDIR", "/tmp",
		"--ro-bind", s.RuntimeRoot, "/",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp",
	}
	for _, m := range s.Mounts {
		option := "--ro-bind"
		if m.Writable {
			option = "--bind"
		}
		args = append(args, option, m.Source, m.Target)
	}
	args = append(args, "--chdir", "/work", "--")
	return append(args, s.Command...)
}

type cgroup struct {
	path string
	dir  *os.File
	stop *os.File
}

// writeControl deliberately omits O_CREATE: a missing controller must fail.
func writeControl(file, value string) error {
	f, err := os.OpenFile(file, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, value)
	return errors.Join(err, f.Close())
}

func newCgroup(parent string, limits Limits) (_ *cgroup, err error) {
	if err := realDirectory(parent); err != nil {
		return nil, err
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(parent, &stat); err != nil {
		return nil, err
	}
	if stat.Type != 0x63677270 { // CGROUP2_SUPER_MAGIC
		return nil, fmt.Errorf("cgroup parent must be on cgroup v2")
	}
	dir, err := os.MkdirTemp(parent, "juicefs-task-")
	if err != nil {
		return nil, err
	}
	cg := &cgroup{path: dir}
	defer func() {
		if err != nil {
			err = errors.Join(err, cg.close())
		}
	}()
	for _, control := range []struct{ name, value string }{
		{"memory.max", strconv.FormatInt(limits.MemoryBytes, 10)},
		{"memory.swap.max", "0"},
		{"memory.oom.group", "1"},
		{"pids.max", strconv.FormatInt(limits.PIDs, 10)},
		{"cpu.max", fmt.Sprintf("%d 100000", limits.CPUQuota)},
	} {
		if err := writeControl(filepath.Join(dir, control.name), control.value); err != nil {
			return nil, fmt.Errorf("configure cgroup %s: %w", control.name, err)
		}
	}
	cg.stop, err = os.OpenFile(filepath.Join(dir, "cgroup.kill"), os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	cg.dir, err = os.Open(dir)
	if err != nil {
		return nil, err
	}
	return cg, nil
}

func (c *cgroup) kill() error {
	_, err := c.stop.WriteAt([]byte("1"), 0)
	return err
}

func (c *cgroup) close() error {
	var err error
	if c.stop != nil {
		err = c.kill()
		err = errors.Join(err, c.stop.Close())
	}
	if c.dir != nil {
		err = errors.Join(err, c.dir.Close())
	}
	// cgroup.kill is asynchronous. Wait for descendants to exit before rmdir;
	// never recursively delete or migrate surviving processes to the parent.
	deadline := time.Now().Add(5 * time.Second)
	for {
		events, readErr := os.ReadFile(filepath.Join(c.path, "cgroup.events"))
		if readErr != nil {
			return errors.Join(err, readErr)
		}
		if strings.Contains(string(events), "populated 0\n") {
			return errors.Join(err, os.Remove(c.path))
		}
		if time.Now().After(deadline) {
			return errors.Join(err, fmt.Errorf("cgroup remains populated: %s", c.path))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
