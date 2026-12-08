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
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// viewLink owns only a symlink and the original, empty mount directory. The
// original directory is renamed aside so its ownership and permissions survive.
type viewLink struct {
	path, staging, target string
}

type transportCleanupError struct {
	path string
	err  error
}

func (e *transportCleanupError) Error() string {
	return fmt.Sprintf("transport cleanup failed; unmount %s: %v", e.path, e.err)
}

func (e *transportCleanupError) Unwrap() error { return e.err }

func newViewLink(path, target string) (*viewLink, error) {
	dir, err := os.MkdirTemp(filepath.Dir(path), ".swarm-fs-link-")
	if err != nil {
		return nil, err
	}
	v := &viewLink{path: path, staging: dir, target: target}
	original := filepath.Join(dir, "original")
	if err := os.Rename(path, original); err != nil {
		_ = os.Remove(dir)
		return nil, err
	}
	// Recheck after the rename: never hide files added during mount setup.
	entries, err := os.ReadDir(original)
	if err != nil || len(entries) != 0 {
		restoreErr := os.Rename(original, path)
		_ = os.Remove(dir)
		return nil, errors.Join(fmt.Errorf("mountpoint must remain empty"), err, restoreErr)
	}
	if err := os.Symlink(target, path); err != nil {
		restoreErr := os.Rename(original, path)
		_ = os.Remove(dir)
		return nil, errors.Join(err, restoreErr)
	}
	return v, nil
}

func (v *viewLink) swap(target string) error {
	current, err := os.Readlink(v.path)
	if err != nil || current != v.target {
		return fmt.Errorf("managed mount path changed outside swarm-fs: %s", v.path)
	}
	next := filepath.Join(v.staging, "next")
	if err := os.Symlink(target, next); err != nil {
		return err
	}
	defer func() { _ = os.Remove(next) }()
	if err := os.Rename(next, v.path); err != nil {
		return err
	}
	v.target = target
	return nil
}

func (v *viewLink) restore() error {
	current, err := os.Readlink(v.path)
	if err != nil || current != v.target {
		return fmt.Errorf("mount path changed; original directory retained at %s", filepath.Join(v.staging, "original"))
	}
	if err := os.Remove(v.path); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(v.staging, "original"), v.path); err != nil {
		return err
	}
	return os.Remove(v.staging)
}

// A subprocess keeps FUSE descriptors out of the mount owner's fork/exec path,
// and allows cancellation of a probe blocked on a disconnected filesystem.
func probeView(ctx context.Context, physical, revision string, stopped <-chan struct{}) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		select {
		case <-stopped:
			return "", fmt.Errorf("SSHFS stopped before the authorized view was ready")
		default:
		}
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return "", err
		}
		target := filepath.Join(physical, fmt.Sprintf("v-%s-%x", revision, nonce))
		cmd := exec.CommandContext(ctx, "/bin/ls", "-d", "--", target)
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
		cmd.WaitDelay = 2 * time.Second
		if err := cmd.Run(); err == nil && ctx.Err() == nil {
			return target, nil
		}
		if err := viewRetry(ctx, 100*time.Millisecond); err != nil {
			return "", err
		}
	}
}

func viewRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

type synchronizedWriter struct {
	sync.Mutex
	io.Writer
}

func (w *synchronizedWriter) Write(p []byte) (int, error) {
	w.Lock()
	defer w.Unlock()
	return w.Writer.Write(p)
}

// mountViews keeps one transport mounted and publishes only a fresh,
// revision-matching namespace through an atomic local symlink replacement.
func mountViews(ctx context.Context, p Profile, project, mountpoint, config string, stdout, stderr io.Writer) (result error) {
	stderr = &synchronizedWriter{Writer: stderr}
	started := time.Now()
	var watch *accessWatch
	var err error
	for {
		watch, err = watchAccess(ctx, config, p.User+"+"+project)
		if err == nil {
			break
		}
		if time.Since(started) > 20*time.Second || ctx.Err() != nil {
			return fmt.Errorf("cannot establish managed FSKit access; verify identity and upgrade the gateway: %w", err)
		}
		if err := viewRetry(ctx, time.Second); err != nil {
			return err
		}
	}
	defer func() {
		if watch != nil {
			watch.close()
		}
	}()
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root, err := os.MkdirTemp(home, ".swarm-fs-mount-")
	if err != nil {
		return err
	}
	physical := filepath.Join(root, "fs")
	// owner.json is a regular file. Traversing through it fails even for a
	// caller opening the public root with O_CREATE; no offline file is created.
	unavailable := filepath.Join(root, "owner.json", "unavailable")
	var link *viewLink
	var mountCancel context.CancelFunc
	var mountDone chan struct{}
	var mountErr, stopErr error
	defer func() {
		if link != nil {
			result = errors.Join(result, link.swap(unavailable))
		}
		if mountCancel != nil {
			mountCancel()
			<-mountDone
			result = errors.Join(result, stopErr)
		}
		if link != nil {
			result = errors.Join(result, link.restore())
		}
		// Never recurse through the transport: a failed unmount must not turn
		// cleanup into deletion of remote data. Preserve metadata on failure.
		if err := os.Remove(physical); err != nil && !os.IsNotExist(err) {
			result = errors.Join(result, &transportCleanupError{path: physical, err: err})
			return
		}
		if err := os.Remove(filepath.Join(root, "owner.json")); err != nil && !os.IsNotExist(err) {
			result = errors.Join(result, err)
		}
		result = errors.Join(result, os.Remove(root))
	}()
	if err := os.Mkdir(physical, 0700); err != nil {
		return err
	}
	owner, err := json.Marshal(struct{ Mountpoint string }{mountpoint})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, "owner.json"), owner, 0600); err != nil {
		return err
	}
	link, err = newViewLink(mountpoint, unavailable)
	if err != nil {
		return err
	}
	mountCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(mountCtx, "sshfs", mountArgs(p, project, config, physical, "fskit")...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Cancel = func() error {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopErr = Unmount(stop, physical, stderr)
		if stopErr != nil {
			return errors.Join(stopErr, cmd.Process.Kill())
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	mountCancel = cancel
	mountDone = make(chan struct{})
	go func() { mountErr = cmd.Wait(); close(mountDone) }()
	published := false
	for {
		if watch == nil {
			watch, err = watchAccess(ctx, config, p.User+"+"+project)
			if err != nil {
				if !published && time.Since(started) > 35*time.Second {
					return fmt.Errorf("authorized FSKit view did not become ready: %w", err)
				}
				select {
				case <-mountDone:
					return mountErr
				default:
				}
				if err := viewRetry(ctx, time.Second); err != nil {
					return err
				}
				continue
			}
		}
		target, err := probeView(watch.ctx, physical, watch.revision, mountDone)
		if err != nil {
			select {
			case <-mountDone:
				if published && mountErr == nil {
					return nil
				}
				return errors.Join(err, mountErr)
			default:
			}
			watch.close()
			watch = nil
			if !published && time.Since(started) > 35*time.Second {
				return fmt.Errorf("authorized FSKit view did not become ready: %w", err)
			}
			if err := viewRetry(ctx, time.Second); err != nil {
				return err
			}
			continue
		}
		if watch.ctx.Err() != nil {
			watch.close()
			watch = nil
			continue
		}
		if err := link.swap(target); err != nil {
			return err
		}
		if !published {
			_, _ = fmt.Fprintf(stderr, "swarm-fs: filesystem ready at %s\n", mountpoint)
		} else {
			_, _ = fmt.Fprintln(stderr, "swarm-fs: filesystem view refreshed; reopen files and re-enter working directories")
		}
		published = true
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-mountDone:
			return mountErr
		case <-watch.ctx.Done():
			if err := link.swap(unavailable); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(stderr, "swarm-fs: filesystem view unavailable; retrying authorization")
			watch.close()
			watch = nil
		}
	}
}

// managedMountpoint resolves only our private mount metadata, not a server-
// supplied path. Unmount can therefore address a hidden transport even while
// the public symlink is intentionally dangling after revocation.
func managedMountpoint(path string) (string, bool, error) {
	target, err := os.Readlink(path)
	if err != nil {
		return "", false, nil
	}
	root := filepath.Dir(target)
	if filepath.Base(root) == "fs" {
		root = filepath.Dir(root)
	} else if filepath.Base(root) == "owner.json" && filepath.Base(target) == "unavailable" {
		root = filepath.Dir(root)
	} else {
		return "", false, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false, err
	}
	if filepath.Dir(root) != home || !strings.HasPrefix(filepath.Base(root), ".swarm-fs-mount-") {
		return "", false, nil
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", true, fmt.Errorf("invalid managed mount directory")
	}
	data, err := os.ReadFile(filepath.Join(root, "owner.json"))
	if err != nil {
		return "", true, err
	}
	var owner struct{ Mountpoint string }
	if err := json.Unmarshal(data, &owner); err != nil || owner.Mountpoint != path {
		return "", true, fmt.Errorf("managed mount owner does not match %s", path)
	}
	return filepath.Join(root, "fs"), true, nil
}
