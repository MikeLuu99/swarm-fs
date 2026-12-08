/*
 * Copyright 2026 swarm-fs contributors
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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Keep staging mounts out of the worker namespace. The runtime inherits this
// thread's namespace and the kernel releases it when the last process exits.
func inMountNamespace(s Spec, executable, cgroupParent string, run func() error) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
			runtime.UnlockOSThread()
			done <- fmt.Errorf("create sandbox mount namespace: %w", err)
			return
		}
		// Go retires the locked thread when this goroutine exits. Reusing
		// it would leak the task's namespace into an unrelated launch.
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			done <- fmt.Errorf("isolate sandbox mount propagation: %w", err)
			return
		}
		trees := []string{s.RuntimeRoot}
		for _, mount := range s.Mounts {
			trees = append(trees, mount.Source)
		}
		if err := detachClientMounts(trees, []string{executable, cgroupParent, os.TempDir()}); err != nil {
			done <- err
			return
		}
		done <- run()
	}()
	return <-done
}

// A Linux SSHFS client running on the same host may already have mounted its
// view when it opens SFTP. Keeping that mount alive here would make client
// unmount wait for the SFTP worker, which in turn is waiting for the client.
func detachClientMounts(trees, workerPaths []string) error {
	data, err := os.ReadFile("/proc/thread-self/mountinfo")
	if err != nil {
		return err
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.SplitSeq(string(data), "\n") {
		mount, _, ok := strings.Cut(line, " - fuse.sshfs ")
		if !ok {
			continue
		}
		fields := strings.Fields(mount)
		if len(fields) < 5 {
			return fmt.Errorf("invalid SSHFS entry in mountinfo")
		}
		target := unescape.Replace(fields[4])
		if slices.ContainsFunc(trees, func(path string) bool { return overlaps(target, path) }) ||
			slices.ContainsFunc(workerPaths, func(path string) bool { return within(target, path) }) {
			continue
		}
		err := unix.Unmount(target, unix.MNT_DETACH|unix.UMOUNT_NOFOLLOW)
		if err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("detach inherited SSHFS client mount %s: %w", target, err)
		}
	}
	return nil
}

func openMountSource(source string) (int, error) {
	fd, err := unix.Openat2(unix.AT_FDCWD, source, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return -1, fmt.Errorf("open sandbox source %s: %w", source, err)
	}
	if err := checkJuiceFSControlsAt(fd, source); err != nil {
		return -1, errors.Join(err, unix.Close(fd))
	}
	return fd, nil
}

// JuiceFS exposes .control in every directory. Workers must use --no-internal.
// .config is still exposed at a JuiceFS mount root with that flag.
func checkJuiceFSControlsAt(fd int, source string) error {
	for _, name := range []string{".control", ".jfs.control", ".config", ".jfs.config"} {
		var stat unix.Stat_t
		err := unix.Fstatat(fd, name, &stat, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect sandbox source %s: %w", source, err)
		}
		const configInode = 0x7FFFFFFF00000000 + 4
		if strings.HasSuffix(name, "control") || stat.Ino == configInode {
			return fmt.Errorf("unsafe JuiceFS source %s: %s is exposed; mount with --no-internal and grant only subdirectories", source, name)
		}
	}
	return nil
}

// Both runtimes resolve source paths during setup. Give them names under a
// controller-only directory, backed by the exact directories checked above.
func stageMounts(mounts []Mount) (_ []Mount, _ func() error, err error) {
	root, err := os.MkdirTemp("", "swarm-mounts-")
	if err != nil {
		return nil, nil, err
	}
	staged := slices.Clone(mounts)
	var bound []string
	cleanup := func() error {
		var err error
		for _, target := range slices.Backward(bound) {
			err = errors.Join(err, unix.Unmount(target, unix.MNT_DETACH))
		}
		// Use rmdir exclusively. A failed unmount must never cause a
		// recursive removal of files on the source filesystem.
		for _, target := range bound {
			err = errors.Join(err, os.Remove(target))
		}
		return errors.Join(err, os.Remove(root))
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, cleanup())
		}
	}()
	for i, mount := range mounts {
		target := filepath.Join(root, strconv.Itoa(i))
		fd, err := openMountSource(mount.Source)
		if err != nil {
			return nil, nil, err
		}
		if err := os.Mkdir(target, 0700); err != nil {
			return nil, nil, errors.Join(err, unix.Close(fd))
		}
		err = unix.Mount("/proc/self/fd/"+strconv.Itoa(fd), target, "", unix.MS_BIND, "")
		closeErr := unix.Close(fd)
		if err != nil {
			return nil, nil, errors.Join(fmt.Errorf("stage sandbox source %s: %w", mount.Source, err), closeErr, os.Remove(target))
		}
		bound = append(bound, target)
		staged[i].Source = target
		if err := errors.Join(unix.Mount("", target, "", unix.MS_PRIVATE, ""), closeErr); err != nil {
			return nil, nil, err
		}
	}
	return staged, cleanup, nil
}
