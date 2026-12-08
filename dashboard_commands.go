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

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/admin"
	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/localhost"
)

func dashboardCommand(ctx context.Context, args []string) error {
	defaultDir, err := localhost.DefaultDir()
	if err != nil {
		return err
	}
	f := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	dir := f.String("state-dir", defaultDir, "local deployment configuration directory")
	listen := f.String("listen", "127.0.0.1:8787", "loopback-only dashboard address")
	assets := f.String("assets", dashboardAssets(), "built Astro dashboard assets")
	config := f.String("config", "", "optional standalone gateway policy file (no Docker delivery)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("usage: swarm-fs dashboard [--state-dir DIR] [--listen 127.0.0.1:8787] [--assets PATH]")
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("dashboard requires a loopback IP; use 127.0.0.1:8787")
	}
	o := admin.Options{ConfigFile: *config, AssetsDir: *assets}
	if *config == "" {
		o.GatewayAddress, err = localhost.Address(*dir)
		if err != nil {
			return err
		}
		o.ConfigFile = filepath.Join(*dir, "gateway.secret")
		o.Publish = func(ctx context.Context, data []byte) (bool, error) {
			return localhost.PublishPolicy(ctx, *dir, data)
		}
		o.Board = func(ctx context.Context, input board.AdminRequest) (board.Response, error) {
			return localhost.Board(ctx, *dir, input)
		}
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	o.Address = listener.Addr().String()
	handler, err := admin.New(o)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	if _, err := fmt.Fprintf(os.Stdout, "swarm-fs dashboard: http://%s\nLocal admin access code: %s\nKeep this terminal open. Enter the code in the dashboard; do not share it.\n", o.Address, handler.LoginCode()); err != nil {
		return err
	}

	done := make(chan struct{})
	shutdown := make(chan error, 1)
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err := server.Shutdown(stop)
			if err != nil {
				err = errors.Join(err, server.Close())
			}
			shutdown <- err
		case <-done:
		}
	}()
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return <-shutdown
	}
	return err
}
