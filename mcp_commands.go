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
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/mcpserver"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

func mcpCommand(ctx context.Context, args []string) error {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		_, err := fmt.Fprintln(os.Stderr, `Mount-free MCP server over stdin/stdout:
  swarm-fs mcp [--profile FILE] [--tools GROUPS] [--trace RUN [--trace-content [--trace-view REV]] [--trace-spool DIR]] PROJECT

Groups: files, board, exec, publish, bash, view_media.
Defaults: --tools files, --timeout 30s, --exec-timeout 5m.
Use --tools bash,view_media for a two-tool harness.
One trusted profile and project are fixed at startup. Tool groups select what is
advertised, never permissions. Board and remote execution are optional; execution
requires the gateway's gVisor policy and never runs on this computer.
Telemetry is off by default. Use --trace with a trace-enabled gateway to opt in.
Standard output is reserved for MCP JSON-RPC. No local mount is required.`)
		return err
	}
	profile, err := mountclient.DefaultProfile()
	if err != nil {
		return err
	}
	flags := flag.NewFlagSet("mcp", flag.ContinueOnError)
	profileFile := flags.String("profile", profile, "existing pinned SSH profile")
	tools := flags.String("tools", "files", "comma-separated groups: files,board,exec,publish,bash,view_media")
	timeout := flags.Duration("timeout", 30*time.Second, "maximum file/board tool duration")
	executionTimeout := flags.Duration("exec-timeout", 5*time.Minute, "maximum remote execution tool duration")
	traceRun := flags.String("trace", "", "record tool calls in an existing trace episode")
	traceContent := flags.Bool("trace-content", false, "capture tool arguments and results in that episode")
	traceView := flags.String("trace-view", "", "initial view_revision returned by trace start")
	traceSpoolPath := flags.String("trace-spool", "", "private directory for pending trace results")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return fmt.Errorf("usage: swarm-fs mcp [--profile FILE] [--tools GROUPS] PROJECT")
	}
	if *traceRun == "" && *traceSpoolPath != "" {
		return fmt.Errorf("--trace-spool requires --trace")
	}
	if *traceView != "" && (*traceRun == "" || !*traceContent || !protocol.ValidTraceRevision(*traceView)) {
		return fmt.Errorf("--trace-view requires --trace, --trace-content, and a valid capture revision")
	}
	groups, err := mcpserver.ParseGroups(*tools)
	if err != nil {
		return err
	}
	remote, err := client.FromProfile(ctx, *profileFile, flags.Arg(0))
	if err != nil {
		return fmt.Errorf("load pinned SSH profile (login first): %w", err)
	}
	options := mcpserver.Options{Groups: groups, Timeout: *timeout, ExecutionTimeout: *executionTimeout,
		TraceRun: *traceRun, TraceContent: *traceContent, TraceRevision: *traceView}
	if *traceRun != "" {
		options.Trace = remote
		options.TraceQueue, err = openTraceQueue(remote, *traceSpoolPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "telemetry spool unavailable (%v). Background delivery will continue.\n", err)
		}
	}
	return mcpserver.Serve(ctx, remote, options, os.Stdin, os.Stdout)
}
