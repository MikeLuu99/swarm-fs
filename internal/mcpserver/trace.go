/*
 * Swarm-FS, Copyright 2026, The Swarm-FS Authors.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     https://www.apache.org/licenses/LICENSE-2.0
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
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func traceTools(options Options) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			call, ok := request.(*mcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil {
				return next(ctx, method, request)
			}
			attempt := rand.Text()
			revision := options.observer.Revision()
			started := time.Now()
			ctx = client.WithTrace(ctx, protocol.TraceLink{Run: options.TraceRun, Attempt: attempt})
			result, toolErr := next(ctx, method, request)

			start := protocol.TraceEvent{ID: attempt + "-start", Kind: "tool_start", Attempt: attempt, Name: call.Params.Name}
			finish := protocol.TraceEvent{
				ID: attempt + "-result", Kind: "tool_result", Attempt: attempt, Name: call.Params.Name,
				DurationMS: time.Since(started).Milliseconds(), Status: "ok",
			}
			bodyResult, _ := result.(*mcp.CallToolResult)
			if toolErr != nil || (bodyResult != nil && bodyResult.IsError) {
				finish.Status = "error"
			}
			if options.TraceContent && revision == "" {
				start.ContentGap, finish.ContentGap = true, true
			} else if options.TraceContent {
				input := call.Params.Arguments
				if len(input) == 0 {
					input = json.RawMessage("{}")
				}
				setTraceBody(&start, input)
				setTraceBody(&finish, bodyResult)
			}
			options.observer.Offer(revision, start, finish)
			return result, toolErr
		}
	}
}

// CONTRACT: The value is an MCP JSON tool request or response.
func setTraceBody[T json.RawMessage | *mcp.CallToolResult](event *protocol.TraceEvent, value T) {
	data, err := json.Marshal(value)
	if err != nil || len(data) > protocol.MaxTracePayload || string(data) == "null" {
		event.ContentGap = true
		return
	}
	event.Data = data
}
