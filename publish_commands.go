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
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

func publishCommand(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(os.Stdout, `Versioned artifacts for publish-enabled projects:
  swarm-fs publish put --expect N --request-id ID [--run-id ID] [--profile FILE] PROJECT DRAFT TARGET
  swarm-fs publish get [--version N] [--json] [--profile FILE] PROJECT TARGET
  swarm-fs publish history [--after N] [--profile FILE] PROJECT TARGET

DRAFT is an authorized remote file. TARGET is a managed artifact name.
Use --expect 0 to create the first version. Get writes the artifact bytes to stdout.
Put and history return JSON. Each operation accepts --timeout (default 30s).`)
		return err
	}

	req := protocol.PublishRequest{Action: args[0]}
	flags := flag.NewFlagSet("publish "+req.Action, flag.ContinueOnError)
	profile, err := mountclient.DefaultProfile()
	if err != nil {
		return err
	}
	profileFile := flags.String("profile", profile, "existing pinned SSH login profile")
	timeout := flags.Duration("timeout", 30*time.Second, "operation deadline")
	nargs := 2
	var expect uint64
	var metadata bool
	switch req.Action {
	case "put":
		nargs = 3
		flags.Uint64Var(&expect, "expect", 0, "expected current version; 0 creates the artifact")
		flags.StringVar(&req.ID, "request-id", "", "stable ID for retrying this publication")
		flags.StringVar(&req.Run, "run-id", "", "optional run correlation ID")
	case "get":
		flags.Uint64Var(&req.Version, "version", 0, "version to retrieve; 0 reads the latest")
		flags.BoolVar(&metadata, "json", false, "return the version and base64-encoded artifact together")
	case "history":
		flags.Uint64Var(&req.After, "after", 0, "return events after this version")
	default:
		return fmt.Errorf("unknown publish operation; run swarm-fs publish help")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != nargs || *timeout <= 0 || *timeout > 24*time.Hour {
		return fmt.Errorf("invalid publish arguments; run swarm-fs publish help")
	}
	req.Path = flags.Arg(nargs - 1)
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "expect" {
			req.Expected = &expect
		}
	})
	if err := req.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	remote, err := client.FromProfile(ctx, *profileFile, flags.Arg(0))
	if err != nil {
		return err
	}
	if req.Action == "put" {
		req.Data, err = remote.ReadFile(ctx, flags.Arg(1), protocol.MaxPublishBytes)
		if err != nil {
			return err
		}
	}
	result, err := remote.Publish(ctx, req)
	if req.Action == "get" && err == nil && !metadata {
		_, err = os.Stdout.Write(result.Data)
		return err
	}
	if err != nil && result.Error == "" {
		return err
	}
	if encodeErr := json.NewEncoder(os.Stdout).Encode(result); encodeErr != nil {
		return encodeErr
	}
	return err
}
