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
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"anton-fs/internal/fileworker"
	"anton-fs/internal/gateway"
	"anton-fs/internal/mountclient"
)

func runCommand(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(os.Stdout, `anton-fs — RBAC filesystem built on JuiceFS

Commands:
  serve    -config gateway.json
  login    -server HOST:PORT -user NAME -identity KEY -host-key HOST_KEY.pub
  projects [-profile FILE]
  mount    [-profile FILE] [-backend fskit] PROJECT LOCAL_DIRECTORY
  unmount  LOCAL_DIRECTORY

Local task launcher:
  anton-fs -config policy.json -agent NAME [-timeout 5m] -- COMMAND [ARGS...]

Mounts require SSHFS and the platform's FUSE support. Login uses an
administrator-approved SSH key and a host public key supplied by the admin.`)
		return nil
	}
	if args[0] == "sftp-worker" {
		return fileworker.Serve("/project", args[1:], os.Stdin, os.Stdout)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	if args[0] == "serve" {
		config := f.String("config", "", "administrator-owned gateway JSON")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *config == "" || f.NArg() != 0 {
			return fmt.Errorf("usage: anton-fs serve -config gateway.json")
		}
		cfg, err := gateway.ReadConfig(*config)
		if err != nil {
			return err
		}
		listener, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			return err
		}
		defer listener.Close()
		log.Printf("anton-fs gateway listening on %s", listener.Addr())
		return (gateway.Server{ConfigFile: *config, Log: log.Default()}).Serve(ctx, listener)
	}
	if args[0] == "unmount" {
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return fmt.Errorf("usage: anton-fs unmount LOCAL_DIRECTORY")
		}
		return mountclient.Unmount(ctx, f.Arg(0), os.Stderr)
	}
	if args[0] != "login" && args[0] != "projects" && args[0] != "mount" {
		return fmt.Errorf("unknown command %q; run anton-fs help", args[0])
	}
	defaultProfile, err := mountclient.DefaultProfile()
	if err != nil {
		return err
	}
	profile := f.String("profile", defaultProfile, "local client profile")
	var backend *string
	if args[0] == "mount" {
		backend = f.String("backend", "", "SSHFS backend: empty for platform default, or fskit on macOS")
	}
	var server, user, identity, hostKey *string
	if args[0] == "login" {
		server = f.String("server", "", "gateway hostname:port")
		user = f.String("user", "", "administrator-assigned user name")
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		identity = f.String("identity", filepath.Join(home, ".ssh", "id_ed25519"), "approved private key file (encrypted keys need ssh-agent)")
		hostKey = f.String("host-key", "", "gateway host public key file supplied by admin")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if args[0] == "login" {
		if *server == "" || *user == "" || *hostKey == "" || f.NArg() != 0 {
			return fmt.Errorf("usage: anton-fs login -server HOST:PORT -user NAME -identity KEY -host-key HOST_KEY.pub")
		}
		key, err := mountclient.HostKeyText(*hostKey)
		if err != nil {
			return err
		}
		absolute, err := filepath.Abs(*identity)
		if err != nil {
			return err
		}
		projects, err := mountclient.Login(ctx, *profile, mountclient.Profile{Server: *server, User: *user, IdentityFile: absolute, HostKey: key}, os.Stderr)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stdout, "Signed in. Available projects:")
		for _, p := range projects {
			fmt.Fprintln(os.Stdout, p)
		}
		return nil
	}
	p, err := mountclient.Load(*profile)
	if err != nil {
		return fmt.Errorf("load profile (run anton-fs login first): %w", err)
	}
	switch args[0] {
	case "projects":
		if f.NArg() != 0 {
			return fmt.Errorf("usage: anton-fs projects [-profile FILE]")
		}
		projects, err := mountclient.Projects(ctx, p, os.Stderr)
		if err != nil {
			return err
		}
		for _, project := range projects {
			fmt.Fprintln(os.Stdout, project)
		}
		return nil
	case "mount":
		if f.NArg() != 2 {
			return fmt.Errorf("usage: anton-fs mount [-profile FILE] [-backend fskit] PROJECT LOCAL_DIRECTORY")
		}
		return mountclient.Mount(ctx, p, f.Arg(0), f.Arg(1), *backend, os.Stdout, os.Stderr)
	}
	return nil
}
