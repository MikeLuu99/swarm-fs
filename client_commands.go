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
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"syscall"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/pkg/sftp"
)

// guestStatus is the exit status of a guest command that ran and exited nonzero.
type guestStatus struct{ code int }

func (s guestStatus) Error() string {
	return fmt.Sprintf("remote command exited with status %d", s.code)
}

func clientCommand(ctx context.Context, args []string, stdout io.Writer) (err error) {
	execution := args[0] == "exec"
	if len(args) < 2 || args[1] == "help" || args[1] == "--help" || args[1] == "-h" {
		_, _ = fmt.Fprintln(stdout, `Mount-free authenticated clients:
  swarm-fs fs ls|read|mkdir|rm [--profile FILE] PROJECT PATH
  swarm-fs fs read-many [--profile FILE] [--max-bytes 65536] PROJECT PATH [PATH...]
  swarm-fs fs write [--profile FILE] (--body TEXT | --body-file FILE) PROJECT PATH
  swarm-fs fs rename [--profile FILE] [--replace] PROJECT PATH DESTINATION
  swarm-fs exec [--profile FILE] [--timeout 1m] [--json] [--trace RUN] PROJECT -- /bin/sh -c 'COMMAND'

Put flags before PROJECT. File commands support --timeout (default 30s).
Use --body-file - to stream standard input.
exec uses server limits unless --timeout is set; it requires explicit project
execution permission and gVisor. Commands run remotely, with networking disabled.
exec exits with the remote command's status, or 1 when it could not run.
Use board commands for messages. Native executions are never retried automatically.`)
		return nil
	}
	action, rest := "exec", args[1:]
	if !execution {
		action, rest = args[1], args[2:]
	}
	if action != "exec" && action != "ls" && action != "read" && action != "read-many" && action != "write" && action != "mkdir" && action != "rm" && action != "rename" {
		return fmt.Errorf("unknown file operation; run swarm-fs fs help")
	}
	f := flag.NewFlagSet(args[0]+" "+action, flag.ContinueOnError)
	profileFile := f.String("profile", "", "existing pinned SSH login profile (defaults to the saved login)")
	defaultTimeout := 30 * time.Second
	if execution {
		defaultTimeout = 0
	}
	timeout := f.Duration("timeout", defaultTimeout, "operation duration; exec defaults to server policy")
	body := f.String("body", "", "file contents for write")
	var bodyFile string
	var maxReadBytes int64
	var replace, jsonRun bool
	var traceRun, traceAttempt string
	if action == "read-many" {
		f.Int64Var(&maxReadBytes, "max-bytes", 64<<10, "maximum total decoded bytes across the files")
	}
	if action == "write" {
		f.StringVar(&bodyFile, "body-file", "", "read file bytes from this path or - for stdin")
	}
	if execution {
		f.BoolVar(&jsonRun, "json", false, "write a JSON execution result")
		f.StringVar(&traceRun, "trace", "", "record gateway execution in an existing trace")
		f.StringVar(&traceAttempt, "trace-attempt", "", "require durable duplicate-dispatch protection for this execution ID")
	}
	if action == "rename" {
		f.BoolVar(&replace, "replace", false, "use POSIX rename; may replace an existing destination (required on gVisor shared mounts)")
	}
	err = f.Parse(rest)
	var result client.RunResult
	localCode := "invalid_argument"
	if jsonRun && !errors.Is(err, flag.ErrHelp) {
		defer func() {
			if err != nil && result.Outcome == "" {
				result = client.RunResult{Code: localCode, Outcome: protocol.RunNotStarted, ExitCode: -1, Error: err.Error()}
			}
			err = errors.Join(err, json.NewEncoder(stdout).Encode(result))
		}()
	}
	if err != nil {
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
	command := f.Args()[1:]
	if execution {
		if command[0] == "--" {
			command = command[1:]
		}
		if len(command) == 0 {
			return fmt.Errorf("provide an absolute guest command")
		}
	}
	localCode = "profile_error"
	if *profileFile == "" {
		*profileFile, err = mountclient.DefaultProfile()
		if err != nil {
			return err
		}
	}
	remote, err := client.FromProfile(ctx, *profileFile, f.Arg(0))
	if err != nil {
		return err
	}
	if execution {
		request := client.RunRequest{Command: command, TimeoutSeconds: int(math.Ceil(timeout.Seconds()))}
		if traceRun != "" || traceAttempt != "" {
			idempotent := traceAttempt != ""
			if !protocol.ValidTraceID(traceRun) || (traceAttempt != "" && !protocol.ValidTraceID(traceAttempt)) {
				return fmt.Errorf("provide valid trace and attempt IDs")
			}
			if traceAttempt == "" {
				traceAttempt = rand.Text()
			}
			request.Trace = &protocol.TraceLink{Run: traceRun, Attempt: traceAttempt, Idempotent: idempotent}
		}
		result, err = remote.Run(ctx, request)
		// A guest command that exited reports that status, like a local command.
		// The gateway reports a nonzero exit as execution_failed with the code.
		// Transport, admission, cancellation, and sandbox failures exit with 1.
		var runErr *client.RunError
		if known := err == nil || (errors.As(err, &runErr) && runErr.Code == "execution_failed"); known && result.ExitCode > 0 && result.ExitCode <= 255 {
			err = guestStatus{result.ExitCode}
		}
		if jsonRun {
			return err
		}
		_, outErr := io.WriteString(stdout, result.Stdout)
		_, errErr := io.WriteString(os.Stderr, result.Stderr)
		if result.RunID != "" {
			fmt.Fprintln(os.Stderr, "run ID:", result.RunID)
		}
		if result.Truncated {
			fmt.Fprintln(os.Stderr, "output truncated; save large output in a granted project directory")
		}
		if err != nil {
			return err
		}
		if outErr != nil {
			return outErr
		}
		return errErr
	}
	if action == "read-many" {
		paths := f.Args()[1:]
		contents, err := remote.ReadFiles(ctx, paths, maxReadBytes)
		if err != nil {
			return err
		}
		result := make([]protocol.FileContent, len(paths))
		for i, path := range paths {
			result[i] = protocol.EncodeFile(path, contents[i])
		}
		return json.NewEncoder(stdout).Encode(result)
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
		var supplied, fileSupplied bool
		f.Visit(func(v *flag.Flag) {
			if v.Name == "body" {
				supplied = true
			}
			if v.Name == "body-file" {
				fileSupplied = true
			}
		})
		if supplied == fileSupplied {
			return fmt.Errorf("write requires exactly one of --body or --body-file")
		}
		if supplied {
			return remote.WriteFile(ctx, name, []byte(*body))
		}
		source := os.Stdin
		if bodyFile != "-" {
			source, err = openRegularFile(bodyFile)
			if err != nil {
				return fmt.Errorf("--body-file: %w; use --body-file - for standard input", err)
			}
			defer func() { _ = source.Close() }()
		}
		stop := context.AfterFunc(ctx, func() { _ = source.Close() })
		defer stop()
		return remote.WriteFileFrom(ctx, name, source)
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
			return json.NewEncoder(stdout).Encode(names)
		case "read":
			file, err := files.Open(name)
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			_, err = io.Copy(stdout, file)
			return err
		}
		return nil
	})
}

func openRegularFile(name string) (*os.File, error) {
	// A FIFO must fail validation without waiting for a writer.
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%q requires a regular file", name)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
