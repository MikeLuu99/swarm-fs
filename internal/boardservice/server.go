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

package boardservice

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/boardrpc"
	"golang.org/x/sys/unix"
)

// Listen creates a controller-only Unix endpoint. A lifetime lock allows safe
// reclamation of this service's stale socket after a worker/process crash.
func Listen(socket string) (*net.UnixListener, func(), error) {
	if err := boardrpc.ValidateSocket(socket); err != nil {
		return nil, nil, err
	}
	parent := filepath.Dir(socket)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return nil, nil, err
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return nil, nil, fmt.Errorf("board socket parent must be a real directory")
	}
	info, err := os.Stat(parent)
	if err != nil {
		return nil, nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().Perm()&0022 != 0 || stat.Uid != uint32(os.Getuid()) {
		return nil, nil, fmt.Errorf("board socket parent must be controller-owned and not writable by others")
	}
	lock, err := os.OpenFile(socket+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, nil, err
	}
	unlock := func() { _ = unix.Flock(int(lock.Fd()), unix.LOCK_UN); _ = lock.Close() }
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		return nil, nil, fmt.Errorf("board service already owns this socket")
	}
	if old, err := os.Lstat(socket); err == nil {
		stat, ok := old.Sys().(*syscall.Stat_t)
		if !ok || old.Mode()&os.ModeSocket == 0 || stat.Uid != uint32(os.Getuid()) {
			unlock()
			return nil, nil, fmt.Errorf("refusing to replace a non-socket or another owner's socket")
		}
		conn, dialErr := net.DialTimeout("unix", socket, 200*time.Millisecond)
		if dialErr == nil {
			_ = conn.Close()
			unlock()
			return nil, nil, fmt.Errorf("board socket is in use")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			unlock()
			return nil, nil, fmt.Errorf("cannot confirm that the board socket is stale")
		}
		if err := os.Remove(socket); err != nil {
			unlock()
			return nil, nil, err
		}
	} else if !os.IsNotExist(err) {
		unlock()
		return nil, nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		unlock()
		return nil, nil, err
	}
	if err := os.Chmod(socket, 0600); err != nil {
		_ = listener.Close()
		unlock()
		return nil, nil, err
	}
	cleanup := func() { _ = listener.Close(); unlock() }
	return listener, cleanup, nil
}

func Serve(ctx context.Context, configFile, socket string) error {
	listener, cleanup, err := Listen(socket)
	if err != nil {
		return err
	}
	defer cleanup()
	return New(configFile).Serve(ctx, listener)
}

func (s *Service) Serve(ctx context.Context, listener net.Listener) error {
	socket := listener.Addr().String()
	s.socket.Store(&socket)
	server := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	defer func() { _ = server.Close() }()
	err := server.Serve(listener)
	if ctx.Err() != nil {
		return nil
	}
	return err
}
