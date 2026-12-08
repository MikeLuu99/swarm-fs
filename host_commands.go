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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/localhost"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
)

func hostCommand(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprintln(os.Stdout, `Host swarm-fs locally with Docker / OrbStack:
  swarm-fs host init --env .env --gateway gateway.json [--dry-run] [--no-board] [--host-key KEY] [--source CHECKOUT | --image IMAGE]
  swarm-fs host init --preset demo [--dry-run] [--state-dir DIR] [--port PORT] [--source CHECKOUT | --image IMAGE]
  swarm-fs host up [--build=false] [--cache]
  swarm-fs host status
  swarm-fs host logs [--follow]
  swarm-fs host down

Every host command accepts --state-dir DIR. The default is the private
anton-fs/local directory under your OS configuration directory.
Initialization copies trusted configuration and preserves users and role grants.
Use --dry-run to validate the planned deployment without creating its files.
An omitted --host-key generates a new gateway identity for a new deployment.
The default deployment mounts existing PostgreSQL/R2 storage. The demo preset
uses a new private Docker volume, synthetic data, and two SSH profiles.
Only localhost is exposed.
New deployments retain a worker read cache on a dedicated Docker volume.
Use host up --cache to opt an older deployment into persistence.
Run 'swarm-fs doctor' to check Docker or 'swarm-fs doctor --mount' for client tools.`)
		return nil
	}
	action := args[0]
	if action != "init" && action != "up" && action != "down" && action != "status" && action != "logs" {
		return fmt.Errorf("unknown host command %q; run swarm-fs host help", action)
	}
	defaultDir, err := localhost.DefaultDir()
	if err != nil {
		return err
	}
	f := flag.NewFlagSet("host "+action, flag.ContinueOnError)
	dir := f.String("state-dir", defaultDir, "private local deployment directory")
	var env, gatewayFile, hostKey, source, image, preset *string
	var port *int
	var build, follow, cache, dryRun, noBoard bool
	if action == "init" {
		preset = f.String("preset", "", "demo for a self-contained training workspace")
		env = f.String("env", ".env", "existing trusted PostgreSQL/R2 shell configuration")
		gatewayFile = f.String("gateway", "", "existing administrator-owned gateway JSON")
		hostKey = f.String("host-key", "", "existing unencrypted gateway host private key; omit to generate a new key")
		source = f.String("source", "", "swarm-fs checkout to build; defaults to current directory")
		image = f.String("image", "", "existing hosted worker image, instead of building source")
		port = f.Int("port", 2223, "localhost gateway port")
		f.BoolVar(&dryRun, "dry-run", false, "validate without creating deployment files")
		f.BoolVar(&noBoard, "no-board", false, "omit the optional board service and volume")
	}
	if action == "up" {
		f.BoolVar(&cache, "cache", false, "opt an existing deployment into persistent read caching")
		f.BoolVar(&build, "build", true, "build the worker if this deployment has a source checkout")
	}
	if action == "logs" {
		f.BoolVar(&follow, "follow", false, "stream gateway lifecycle logs")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments; run swarm-fs host %s --help", action)
	}
	if action == "init" {
		used := make(map[string]bool)
		f.Visit(func(arg *flag.Flag) { used[arg.Name] = true })
		if *preset != "" && *preset != "demo" {
			return fmt.Errorf("unknown host preset %q", *preset)
		}
		demo := *preset == "demo"
		if demo {
			if used["env"] || used["gateway"] || used["host-key"] {
				return fmt.Errorf("demo creates its own storage and SSH identities; use a new state directory without --env, --gateway, or --host-key")
			}
			if !used["state-dir"] {
				*dir = filepath.Join(filepath.Dir(defaultDir), "demo")
			}
			if !used["port"] {
				*port = 2224
			}
			*env = ""
			if *source == "" && *image == "" && releaseVersion != "dev" {
				*image = "swarm-fs-worker:" + releaseVersion
			}
		}
		if err := localhost.Init(ctx, localhost.Options{Dir: *dir, Env: *env, Gateway: *gatewayFile, HostKey: *hostKey, Source: *source, Image: *image, Port: *port, DryRun: dryRun, NoBoard: noBoard, Demo: demo}); err != nil {
			return err
		}
		if dryRun {
			_, _ = fmt.Fprintln(os.Stdout, "Local deployment configuration is valid. Run host init without --dry-run to create it.")
			return nil
		}
		_, _ = fmt.Fprintln(os.Stdout, "Prepared private local deployment:", *dir)
		_, _ = fmt.Fprintln(os.Stdout, "Run swarm-fs host up with the same --state-dir.")
		return nil
	}
	if cache {
		if err := localhost.EnableCache(ctx, *dir); err != nil {
			return err
		}
	}
	if err := localhost.Run(ctx, *dir, action, build, follow, os.Stdout, os.Stderr); err != nil {
		return err
	}
	if action == "up" {
		address, err := localhost.Address(*dir)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintln(os.Stdout, "Gateway is listening at", address)
		host, err := localhost.Load(*dir)
		if err != nil {
			return err
		}
		if host.PersistentCache {
			_, _ = fmt.Fprintln(os.Stdout, "Worker read cache uses a persistent Docker volume; budgets are in storage.secret.")
		}
		if host.Demo {
			_, _ = fmt.Fprintln(os.Stdout, "Demo project: lab. Use writer.json or reviewer.json from the state directory with --profile.")
			return nil
		}
		_, _ = fmt.Fprintln(os.Stdout, "Sign in: swarm-fs login --local --user NAME --identity KEY (use the same --state-dir).")
		_, _ = fmt.Fprintln(os.Stdout, "Use swarm-fs projects to verify authentication; the worker health check verifies its listener.")
	}
	if action == "down" {
		_, _ = fmt.Fprintln(os.Stdout, "Local worker stopped. Deployment keys and storage are retained.")
	}
	return nil
}

func doctorCommand(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("doctor", flag.ContinueOnError)
	mount := f.Bool("mount", false, "check local mount client dependencies instead of Docker")
	backend := f.String("backend", "", "mount backend: fskit on macOS, empty for platform default")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || (!*mount && *backend != "") {
		return fmt.Errorf("usage: swarm-fs doctor [--mount [--backend fskit]]")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if !*mount {
		return localhost.Doctor(ctx, os.Stdout)
	}
	if err := mountclient.CheckDependencies(ctx, *backend); err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("fusermount3"); err != nil {
			return fmt.Errorf("install fuse3 (fusermount3 is required for unmounting)")
		}
	}
	_, _ = fmt.Fprintln(os.Stdout, "OK: OpenSSH and SSHFS client tools.")
	if runtime.GOOS == "darwin" {
		_, _ = fmt.Fprintln(os.Stdout, "macFUSE must also be installed and its extension enabled; a real mount verifies that setup.")
	}
	_, _ = fmt.Fprintln(os.Stdout, "No mount or cloud connection performed.")
	return nil
}

func localLogin(dir string) (server, hostKey string, err error) {
	server, err = localhost.Address(dir)
	if err != nil {
		return "", "", err
	}
	return server, filepath.Join(dir, "host_key.pub"), nil
}
