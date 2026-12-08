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
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func (r BubblewrapRunner) Run(ctx context.Context, s Spec, stdout, stderr io.Writer) error {
	return r.launch(ctx, s, nil, stdout, stderr, true)
}

func (r BubblewrapRunner) RunWorker(ctx context.Context, s Spec, stdin io.Reader, stdout, stderr io.Writer) error {
	return r.launch(ctx, s, stdin, stdout, stderr, false)
}

// launch runs a task, or a worker that serves an explicit protocol stream on
// task stdin. Neither inherits the controller's stdin, terminal, environment,
// or extra descriptors.
func (r BubblewrapRunner) launch(ctx context.Context, s Spec, stdin io.Reader, stdout, stderr io.Writer, task bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.validate(task); err != nil {
		return err
	}
	if !filepath.IsAbs(r.Executable) {
		return fmt.Errorf("bubblewrap executable must be an absolute trusted path")
	}
	return inMountNamespace(s, r.Executable, r.CgroupParent, func() error { return r.run(ctx, s, stdin, stdout, stderr) })
}

func (r BubblewrapRunner) run(ctx context.Context, s Spec, stdin io.Reader, stdout, stderr io.Writer) (err error) {
	mounts, unstage, err := stageMounts(s.Mounts)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unstage()) }()
	s.Mounts = mounts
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
	_, killErr := c.stop.WriteAt([]byte("1"), 0)
	if killErr == nil {
		return nil
	}
	if err := c.killFrozenProcesses(); err != nil {
		return errors.Join(fmt.Errorf("write cgroup.kill: %w", killErr), err)
	}
	return nil
}

// Tasks cannot delegate or migrate processes out of this leaf. Freeze it
// before enumerating so descendants cannot fork during fallback cleanup.
func (c *cgroup) killFrozenProcesses() error {
	if err := writeControl(filepath.Join(c.path, "cgroup.freeze"), "1"); err != nil {
		return fmt.Errorf("freeze task cgroup: %w", err)
	}
	if err := c.waitForEvent("frozen 1", time.Second); err != nil {
		return err
	}
	procs := filepath.Join(c.path, "cgroup.procs")
	data, err := os.ReadFile(procs)
	if err != nil {
		return err
	}
	var signalErr error
	for _, name := range strings.Fields(string(data)) {
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 {
			return fmt.Errorf("invalid PID in %s: %q", procs, name)
		}
		signalErr = errors.Join(signalErr, killCgroupProcess(procs, name, pid))
	}
	return signalErr
}

func killCgroupProcess(procs, name string, pid int) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	// Check membership after pinning the PID. A PID recycled since the
	// first enumeration must never result in signaling an unrelated task.
	data, err := os.ReadFile(procs)
	if err != nil {
		return err
	}
	if !slices.Contains(strings.Fields(string(data)), name) {
		return nil
	}
	err = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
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
	if waitErr := c.waitForEvent("populated 0", 5*time.Second); waitErr != nil {
		return errors.Join(err, waitErr)
	}
	return errors.Join(err, os.Remove(c.path))
}

func (c *cgroup) waitForEvent(want string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		events, err := os.ReadFile(filepath.Join(c.path, "cgroup.events"))
		if err != nil {
			return err
		}
		if slices.Contains(strings.Split(string(events), "\n"), want) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("cgroup %s did not reach %q: %s", c.path, want, strings.TrimSpace(string(events)))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
