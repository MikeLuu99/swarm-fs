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
	"io"
	"math"
	"os"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/pkg/sftp"
)

func clientCommand(ctx context.Context, args []string) error {
	execution := args[0] == "exec"
	if len(args) < 2 || args[1] == "help" || args[1] == "--help" || args[1] == "-h" {
		_, _ = fmt.Fprintln(os.Stdout, `Mount-free authenticated clients:
  swarm-fs fs ls|read|mkdir|rm [--profile FILE] PROJECT PATH
  swarm-fs fs write [--profile FILE] --body TEXT PROJECT PATH
  swarm-fs fs rename [--profile FILE] [--replace] PROJECT PATH DESTINATION
  swarm-fs exec [--profile FILE] [--timeout 1m] PROJECT -- /bin/sh -c 'COMMAND'

Put flags before PROJECT. File commands support --timeout (default 30s).
exec uses server limits unless --timeout is set; it requires explicit project
execution permission and gVisor. Commands run remotely, with networking disabled.
Use board commands for messages. Native executions are never retried automatically.`)
		return nil
	}
	action, rest := "exec", args[1:]
	if !execution {
		action, rest = args[1], args[2:]
	}
	if action != "exec" && action != "ls" && action != "read" && action != "write" && action != "mkdir" && action != "rm" && action != "rename" {
		return fmt.Errorf("unknown file operation; run swarm-fs fs help")
	}
	profile, err := mountclient.DefaultProfile()
	if err != nil {
		return err
	}
	f := flag.NewFlagSet(args[0]+" "+action, flag.ContinueOnError)
	profileFile := f.String("profile", profile, "existing pinned SSH login profile")
	defaultTimeout := 30 * time.Second
	if execution {
		defaultTimeout = 0
	}
	timeout := f.Duration("timeout", defaultTimeout, "operation duration; exec defaults to server policy")
	body := f.String("body", "", "file contents for write")
	var replace bool
	if action == "rename" {
		f.BoolVar(&replace, "replace", false, "use POSIX rename; may replace an existing destination (required on gVisor shared mounts)")
	}
	if err := f.Parse(rest); err != nil {
		return err
	}
	if *timeout < 0 || *timeout > 24*time.Hour {
		return fmt.Errorf("timeout must be between zero and 24h")
	}
	if !execution && *timeout == 0 {
		return fmt.Errorf("file operations require a positive timeout")
	}
	if f.NArg() < 2 {
		return fmt.Errorf("provide PROJECT and path or command; run swarm-fs %s help", args[0])
	}
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}
	remote, err := client.FromProfile(ctx, *profileFile, f.Arg(0))
	if err != nil {
		return err
	}
	if execution {
		command := f.Args()[1:]
		if command[0] == "--" {
			command = command[1:]
		}
		if len(command) == 0 {
			return fmt.Errorf("provide an absolute guest command")
		}
		result, runErr := remote.Run(ctx, client.RunRequest{Command: command, TimeoutSeconds: int(math.Ceil(timeout.Seconds()))})
		_, outErr := io.WriteString(os.Stdout, result.Stdout)
		_, errErr := io.WriteString(os.Stderr, result.Stderr)
		if result.RunID != "" {
			fmt.Fprintln(os.Stderr, "run ID:", result.RunID)
		}
		if result.Truncated {
			fmt.Fprintln(os.Stderr, "output truncated; save large output in a granted project directory")
		}
		if runErr != nil {
			return runErr
		}
		if outErr != nil {
			return outErr
		}
		return errErr
	}
	expected := 2
	if action == "rename" {
		expected = 3
	}
	if f.NArg() != expected {
		return fmt.Errorf("incorrect number of file operation arguments")
	}
	name := f.Arg(1)
	if action == "write" {
		supplied := false
		f.Visit(func(v *flag.Flag) {
			if v.Name == "body" {
				supplied = true
			}
		})
		if !supplied {
			return fmt.Errorf("write requires --body; empty text is allowed")
		}
		return remote.WriteFile(ctx, name, []byte(*body))
	}
	switch action {
	case "mkdir":
		return remote.MkdirAll(ctx, name)
	case "rename":
		if replace {
			return remote.PosixRename(ctx, name, f.Arg(2))
		}
		return remote.Rename(ctx, name, f.Arg(2))
	case "rm":
		return remote.Remove(ctx, name)
	}
	return remote.WithFiles(ctx, func(files *sftp.Client) error {
		switch action {
		case "ls":
			entries, err := files.ReadDir(name)
			if err != nil {
				return err
			}
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				names = append(names, entry.Name())
			}
			return json.NewEncoder(os.Stdout).Encode(names)
		case "read":
			file, err := files.Open(name)
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			_, err = io.Copy(os.Stdout, file)
			return err
		}
		return nil
	})
}
