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

	"github.com/MikeLuu99/swarm-fs/internal/fileworker"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/localhost"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
)

func runCommand(args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprintln(os.Stdout, `swarm-fs — RBAC filesystem built on JuiceFS (swarm-file-system, anton, and anton-fs are compatible aliases)

Commands:
  version                          Print the CLI version
  update   [--check | --version TAG] Update a release installation
  host     init|up|down|status|logs  Host locally with Docker / OrbStack
  doctor   [--mount [--backend fskit]]
  dashboard [--state-dir DIR] [--listen 127.0.0.1:8787]
  board    channels|create-channel|read|post|wait  Optional messaging
  board    serve --config FILE  Run the independent local board service
  fs       ls|read|write|mkdir|rename|rm  Files without a local mount
  publish  put|get|history  Optional versioned artifacts
  trace    help|start|record|show|task|flush|export|dataset  Telemetry and Trace
  exec     [--profile FILE] PROJECT -- COMMAND [ARGS...]  Remote gVisor execution
  experiment init|stage|save|restore  Run manifests, inputs, and checkpoints
  diff     [--name-status | --json] PROJECT FROM_RUN TO_RUN [-- PATH...]  Compare run manifests
  mcp      [--profile FILE] [--tools GROUPS] PROJECT  Stdio MCP adapter
  serve    -config gateway.json
  login    -server HOST:PORT -user NAME -identity KEY -host-key HOST_KEY.pub
  login    --local --user NAME --identity KEY [--state-dir DIR]
  projects [-profile FILE]
  mount    [-profile FILE] [-backend fskit] PROJECT LOCAL_DIRECTORY
  unmount  LOCAL_DIRECTORY

Local task launcher:
  swarm-fs -config policy.json -agent NAME [-timeout 5m] -- COMMAND [ARGS...]

Mounts require SSHFS and the platform's FUSE support. Login uses an
administrator-approved SSH key and a host public key supplied by the admin.`)
		return nil
	}
	if args[0] == "version" || args[0] == "--version" {
		if len(args) != 1 {
			return fmt.Errorf("usage: swarm-fs version")
		}
		_, err := fmt.Fprintln(os.Stdout, releaseVersion)
		return err
	}
	if args[0] == "sftp-worker" {
		f := flag.NewFlagSet("sftp-worker", flag.ContinueOnError)
		revision := f.String("view-revision", "", "trusted gateway policy revision")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *revision != "" {
			return fileworker.ServeView("/project", f.Args(), *revision, os.Stdin, os.Stdout)
		}
		return fileworker.Serve("/project", f.Args(), os.Stdin, os.Stdout)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if args[0] == "update" {
		return updateCommand(ctx, args[1:])
	}
	if args[0] == "host" {
		return hostCommand(ctx, args[1:])
	}
	if args[0] == "doctor" {
		return doctorCommand(ctx, args[1:])
	}
	if args[0] == "dashboard" {
		return dashboardCommand(ctx, args[1:])
	}
	if args[0] == "board" {
		return boardCommand(ctx, args[1:])
	}
	if args[0] == "fs" || args[0] == "exec" {
		return clientCommand(ctx, args, os.Stdout)
	}
	if args[0] == "experiment" {
		return experimentCommand(ctx, args[1:], os.Stdout)
	}
	if args[0] == "diff" {
		return diffCommand(ctx, args[1:], os.Stdout)
	}
	if args[0] == "publish" {
		return publishCommand(ctx, args[1:])
	}
	if args[0] == "trace" {
		return traceCommand(ctx, args[1:], os.Stdin, os.Stdout)
	}
	if args[0] == "mcp" {
		return mcpCommand(ctx, args[1:])
	}
	if args[0] == "board-worker" {
		return boardWorker(ctx, args[1:])
	}
	if args[0] == "team-provision" {
		if len(args) != 2 {
			return fmt.Errorf("team worker expects a deployment namespace")
		}
		return localhost.ProvisionTeam("/srv/juicefs", args[1])
	}
	f := flag.NewFlagSet(args[0], flag.ContinueOnError)
	if args[0] == "serve" {
		config := f.String("config", "", "administrator-owned gateway JSON")
		cgroupParent := f.String("cgroup-parent", "", "trusted worker cgroup parent override")
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if *config == "" || f.NArg() != 0 {
			return fmt.Errorf("usage: swarm-fs serve -config gateway.json")
		}
		cfg, err := gateway.ReadFilesystemConfig(*config)
		if err != nil {
			return err
		}
		listener, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			return err
		}
		defer func() { _ = listener.Close() }()
		log.Printf("anton-fs gateway listening on %s", listener.Addr())
		return (gateway.Server{ConfigFile: *config, CgroupParent: *cgroupParent, Log: log.Default()}).Serve(ctx, listener)
	}
	if args[0] == "unmount" {
		if err := f.Parse(args[1:]); err != nil {
			return err
		}
		if f.NArg() != 1 {
			return fmt.Errorf("usage: swarm-fs unmount LOCAL_DIRECTORY")
		}
		return mountclient.Unmount(ctx, f.Arg(0), os.Stderr)
	}
	if args[0] != "login" && args[0] != "projects" && args[0] != "mount" {
		return fmt.Errorf("unknown command %q; run swarm-fs help", args[0])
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
	var local *bool
	var stateDir *string
	if args[0] == "login" {
		defaultDir, err := localhost.DefaultDir()
		if err != nil {
			return err
		}
		local = f.Bool("local", false, "use the local host address and pinned public host key")
		stateDir = f.String("state-dir", defaultDir, "private local deployment directory for --local")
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
		if *local {
			if *server != "" || *hostKey != "" {
				return fmt.Errorf("--local cannot be combined with --server or --host-key")
			}
			*server, *hostKey, err = localLogin(*stateDir)
			if err != nil {
				return err
			}
		}
		if *server == "" || *user == "" || *hostKey == "" || f.NArg() != 0 {
			return fmt.Errorf("usage: swarm-fs login -server HOST:PORT -user NAME -identity KEY -host-key HOST_KEY.pub")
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
		_, _ = fmt.Fprintln(os.Stdout, "Signed in. Available projects:")
		for _, p := range projects {
			_, _ = fmt.Fprintln(os.Stdout, p)
		}
		return nil
	}
	p, err := mountclient.Load(*profile)
	if err != nil {
		return fmt.Errorf("load profile (run swarm-fs login first): %w", err)
	}
	switch args[0] {
	case "projects":
		if f.NArg() != 0 {
			return fmt.Errorf("usage: swarm-fs projects [-profile FILE]")
		}
		projects, err := mountclient.Projects(ctx, p, os.Stderr)
		if err != nil {
			return err
		}
		for _, project := range projects {
			_, _ = fmt.Fprintln(os.Stdout, project)
		}
		return nil
	case "mount":
		if f.NArg() != 2 {
			return fmt.Errorf("usage: swarm-fs mount [-profile FILE] [-backend fskit] PROJECT LOCAL_DIRECTORY")
		}
		if *backend == "" {
			if err := mountclient.CheckMountHost(); err != nil {
				return fmt.Errorf("mount: %w", err)
			}
		}
		if err := mountclient.Mount(ctx, p, f.Arg(0), f.Arg(1), *backend, os.Stdout, os.Stderr); err != nil {
			return fmt.Errorf("mount: %w", err)
		}
		return nil
	}
	return nil
}
