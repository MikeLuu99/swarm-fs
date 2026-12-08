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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	specs "github.com/opencontainers/runtime-spec/specs-go"
)

func (r GVisorRunner) Run(ctx context.Context, s Spec, stdout, stderr io.Writer) error {
	return r.launch(ctx, s, nil, stdout, stderr, true)
}

func (r GVisorRunner) RunWorker(ctx context.Context, s Spec, stdin io.Reader, stdout, stderr io.Writer) error {
	return r.launch(ctx, s, stdin, stdout, stderr, false)
}

func (r GVisorRunner) launch(ctx context.Context, s Spec, stdin io.Reader, stdout, stderr io.Writer, task bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.validate(task); err != nil {
		return err
	}
	if !filepath.IsAbs(r.Executable) {
		return fmt.Errorf("runsc executable must be an absolute trusted path")
	}
	if os.Geteuid() != 0 || os.Getegid() != 0 || s.Identity.UID == 0 || s.Identity.GID == 0 {
		return fmt.Errorf("gVisor requires a root worker and a non-root task UID/GID")
	}
	return inMountNamespace(s, r.Executable, r.CgroupParent, func() error { return r.run(ctx, s, stdin, stdout, stderr) })
}

func (r GVisorRunner) run(ctx context.Context, s Spec, stdin io.Reader, stdout, stderr io.Writer) (err error) {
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
	// The bundle holds only controller-generated configuration and runtime state,
	// never credentials. Remove it only after every runtime descendant has died.
	bundle, err := os.MkdirTemp("", "swarm-gvisor-")
	if err != nil {
		return errors.Join(err, cg.close())
	}
	defer func() {
		closeErr := cg.close()
		err = errors.Join(err, closeErr)
		if closeErr == nil {
			err = errors.Join(err, os.RemoveAll(bundle))
		}
	}()
	data, err := json.Marshal(gvisorSpec(s))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(bundle, "config.json"), data, 0600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, r.Executable, gvisorArgs(bundle)...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	cmd.Dir = "/"
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	// Limits apply to startup as well as the sentry, gofer and application.
	// runsc must not create or move processes into a different host cgroup.
	// Its rootless path must also perform FUSE syscalls as the controller's host
	// identity. An ordinary rootful gofer mapped to host nobody cannot chmod
	// controller-owned JuiceFS files, even when the guest owns them.
	// Namespace capabilities below belong only to trusted runsc startup; runsc
	// drops them from the sentry and the guest receives no capabilities.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		UseCgroupFD: true, CgroupFD: int(cg.dir.Fd()),
		Cloneflags:  syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: int(s.Identity.UID), HostID: 0, Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: int(s.Identity.GID), HostID: 0, Size: 1}},
		Credential:  &syscall.Credential{Uid: s.Identity.UID, Gid: s.Identity.GID, NoSetGroups: true},
		AmbientCaps: []uintptr{unix.CAP_CHOWN, unix.CAP_DAC_OVERRIDE, unix.CAP_DAC_READ_SEARCH, unix.CAP_FOWNER, unix.CAP_FSETID, unix.CAP_SYS_CHROOT, unix.CAP_SETUID, unix.CAP_SETGID, unix.CAP_SYS_ADMIN, unix.CAP_SETPCAP},
		Pdeathsig:   syscall.SIGKILL,
	}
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

func gvisorArgs(bundle string) []string {
	return []string{
		"--root=" + filepath.Join(bundle, "state"),
		"--rootless=true", "--platform=systrap", "--network=none", "--gofer-network-namespace=new",
		"--ignore-cgroups=true", "--directfs=false", "--overlay2=none",
		"--file-access-mounts=shared", "--host-uds=none", "--host-fifo=none",
		"run", "--bundle=" + bundle, "task",
	}
}

func gvisorSpec(s Spec) specs.Spec {
	mounts := []specs.Mount{
		{Destination: "/proc", Type: "proc", Source: "proc", Options: []string{"nosuid", "nodev", "noexec"}},
		{Destination: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "noexec", "mode=755"}},
		{Destination: "/tmp", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "nodev", "mode=1777"}},
	}
	for _, m := range s.Mounts {
		access := "ro"
		if m.Writable {
			access = "rw"
		}
		mounts = append(mounts, specs.Mount{Destination: m.Target, Type: "bind", Source: m.Source, Options: []string{"bind", access, "nosuid", "nodev"}})
	}
	period := uint64(100000)
	errno := uint(syscall.EPERM)
	unavailable := uint(syscall.ENOSYS)
	seccomp := &specs.LinuxSeccomp{DefaultAction: specs.ActAllow, Syscalls: []specs.LinuxSyscall{
		{Names: []string{"unshare", "setns", "mount", "umount2", "pivot_root", "move_mount", "open_tree", "fsopen", "fsconfig", "fsmount", "mount_setattr"}, Action: specs.ActErrno, ErrnoRet: &errno},
		// clone3's namespace flags are behind a pointer. Return ENOSYS so runtimes
		// can use ordinary clone, whose flags the filter can inspect.
		{Names: []string{"clone3"}, Action: specs.ActErrno, ErrnoRet: &unavailable},
	}}
	for _, flag := range []uint64{unix.CLONE_NEWUSER, unix.CLONE_NEWNS, unix.CLONE_NEWNET, unix.CLONE_NEWPID, unix.CLONE_NEWIPC, unix.CLONE_NEWUTS, unix.CLONE_NEWCGROUP} {
		seccomp.Syscalls = append(seccomp.Syscalls, specs.LinuxSyscall{Names: []string{"clone"}, Action: specs.ActErrno, ErrnoRet: &errno, Args: []specs.LinuxSeccompArg{{Index: 0, Value: flag, ValueTwo: flag, Op: specs.OpMaskedEqual}}})
	}
	return specs.Spec{
		Version: "1.2.1",
		Root:    &specs.Root{Path: s.RuntimeRoot, Readonly: true},
		Process: &specs.Process{
			User: specs.User{UID: s.Identity.UID, GID: s.Identity.GID},
			Args: append([]string(nil), s.Command...), Cwd: "/work",
			Env:             []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/work", "TMPDIR=/tmp"},
			NoNewPrivileges: true, Capabilities: &specs.LinuxCapabilities{},
			Rlimits: []specs.POSIXRlimit{{Type: "RLIMIT_NOFILE", Soft: 4096, Hard: 4096}, {Type: "RLIMIT_NPROC", Soft: uint64(s.Limits.PIDs), Hard: uint64(s.Limits.PIDs)}},
		},
		Mounts: mounts,
		Linux: &specs.Linux{
			Seccomp: seccomp,
			Namespaces: []specs.LinuxNamespace{
				{Type: specs.PIDNamespace}, {Type: specs.NetworkNamespace}, {Type: specs.IPCNamespace},
				{Type: specs.UTSNamespace}, {Type: specs.MountNamespace}, {Type: specs.UserNamespace},
			},
			// The launcher maps its host identity to the task UID/GID in an
			// outer user namespace. runsc then uses its single-ID rootless
			// mapping, including for the gofer's FUSE operations.
			UIDMappings: []specs.LinuxIDMapping{{ContainerID: s.Identity.UID, HostID: s.Identity.UID, Size: 1}},
			GIDMappings: []specs.LinuxIDMapping{{ContainerID: s.Identity.GID, HostID: s.Identity.GID, Size: 1}},
			Resources: &specs.LinuxResources{
				Memory: &specs.LinuxMemory{Limit: &s.Limits.MemoryBytes},
				CPU:    &specs.LinuxCPU{Quota: &s.Limits.CPUQuota, Period: &period},
				Pids:   &specs.LinuxPids{Limit: s.Limits.PIDs},
			},
		},
	}
}
