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

package mcpserver

import (
	"context"
	"strings"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ExecutionInput struct {
	Command        []string `json:"command" jsonschema:"Remote guest argv beginning with an absolute executable, e.g. [/bin/sh,-c,command]. Never runs on the MCP host."`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"Requested remote limit; 0 uses server policy. The operator's MCP execution timeout also applies."`
}

type BashInput struct {
	Command        string `json:"command" jsonschema:"Bash script to run in the remote sandbox."`
	Cwd            string `json:"cwd,omitempty" jsonschema:"Clean absolute guest directory under /project, /work or /output. Defaults to /project."`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"Requested remote limit in seconds. 0 uses server policy."`
}

func addBash(server *mcp.Server, remote Backend, timeout time.Duration) {
	addTool(server, "bash", "Run Bash in a fresh remote sandbox using the agent's project grants. Save durable artifacts in /project. Combine related commands in one script.", timeout, false, true,
		func(ctx context.Context, in BashInput) (client.RunResult, error) {
			if strings.TrimSpace(in.Command) == "" || strings.ContainsRune(in.Command, 0) {
				return client.RunResult{}, invalid("command must be a nonempty Bash script without NUL bytes")
			}
			if in.TimeoutSeconds < 0 || time.Duration(in.TimeoutSeconds) > timeout/time.Second {
				return client.RunResult{}, invalid("timeout_seconds must be within the MCP execution limit")
			}
			if in.Cwd == "" {
				in.Cwd = "/project"
			}
			if err := checkPath(in.Cwd); err != nil || !inBashWorkspace(in.Cwd) {
				return client.RunResult{}, invalid("cwd must be a clean absolute guest directory under /project, /work or /output")
			}
			// Bash receives cwd as a positional argument, separate from script text.
			script := "cd -- \"$1\" || exit \"$?\"\nshift\n" + in.Command
			return remote.Run(ctx, client.RunRequest{
				Command: []string{"/bin/bash", "-c", script, "bash", in.Cwd}, TimeoutSeconds: in.TimeoutSeconds,
			})
		})
}

func inBashWorkspace(cwd string) bool {
	for _, root := range []string{"/project", "/work", "/output"} {
		if cwd == root || strings.HasPrefix(cwd, root+"/") {
			return true
		}
	}
	return false
}

func addExecution(server *mcp.Server, remote Backend, timeout time.Duration) {
	addTool(server, "swarm_exec", "Run a fresh remote sandbox through the trusted gateway. Runtime, grants, network isolation and quotas come from server policy. Never falls back to local execution or retries automatically. Save durable artifacts in granted /project paths; /work and /output are per-run.", timeout, false, true,
		func(ctx context.Context, in ExecutionInput) (client.RunResult, error) {
			if len(in.Command) == 0 || in.TimeoutSeconds < 0 || time.Duration(in.TimeoutSeconds) > timeout/time.Second {
				return client.RunResult{}, invalid("an absolute guest command and timeout within the MCP execution limit are required")
			}
			if err := checkPath(in.Command[0]); err != nil {
				return client.RunResult{}, err
			}
			return remote.Run(ctx, client.RunRequest{Command: in.Command, TimeoutSeconds: in.TimeoutSeconds})
		})
}
