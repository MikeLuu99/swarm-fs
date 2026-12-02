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
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ExecutionInput struct {
	Command        []string `json:"command" jsonschema:"Remote guest argv beginning with an absolute executable, e.g. [/bin/sh,-c,command]. Never runs on the MCP host."`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"Requested remote limit; 0 uses server policy. The operator's MCP execution timeout also applies."`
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
