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

// Package cli implements the commands and trusted task launcher for swarm-fs.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/sandbox"
)

// Run dispatches the CLI and returns the process exit status.
func Run(version string) int {
	releaseVersion = version
	err := run()
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return 0
	}
	fmt.Fprintln(os.Stderr, err)
	var status guestStatus
	if errors.As(err, &status) {
		return status.code
	}
	return 1
}

func run() error {
	if len(os.Args) == 1 || !strings.HasPrefix(os.Args[1], "-") || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "--version" {
		return runCommand(os.Args[1:])
	}
	config := flag.String("config", "", "trusted controller JSON configuration")
	agent := flag.String("agent", "", "controller-selected agent identity")
	timeout := flag.Duration("timeout", 5*time.Minute, "maximum task duration")
	flag.Parse()
	if *config == "" || *agent == "" || *timeout <= 0 || flag.NArg() == 0 {
		return fmt.Errorf("usage: swarm-fs -config policy.json -agent NAME [-timeout 5m] -- /bin/sh -c 'command'")
	}
	f, err := os.Open(*config)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var cfg struct {
		Policy sandbox.Policy
		Runner sandbox.RunnerConfig
	}
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("configuration must contain one JSON object")
	}
	spec, dir, err := cfg.Policy.Prepare(*agent, flag.Args())
	if dir != "" {
		fmt.Fprintln(os.Stderr, "run directory:", dir)
	}
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	return cfg.Runner.Run(ctx, spec, os.Stdout, os.Stderr)
}
