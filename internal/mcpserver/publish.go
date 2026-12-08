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
	"encoding/base64"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type PublishPutInput struct {
	Draft     string  `json:"draft" jsonschema:"Remote SFTP path to a draft of at most 64 KiB."`
	Path      string  `json:"path" jsonschema:"Managed artifact path in the caller's project view."`
	Expected  *uint64 `json:"expected" jsonschema:"Expected current version; use 0 to create a new artifact."`
	RequestID string  `json:"request_id" jsonschema:"Stable request ID reused with the same draft bytes when retrying."`
	RunID     string  `json:"run_id,omitempty" jsonschema:"Optional run correlation ID."`
}

type PublishGetInput struct {
	Path    string `json:"path" jsonschema:"Managed artifact path in the caller's project view."`
	Version uint64 `json:"version,omitempty" jsonschema:"Version to read; omit for the latest."`
}

type PublishHistoryInput struct {
	Path  string `json:"path" jsonschema:"Managed artifact path in the caller's project view."`
	After uint64 `json:"after,omitempty" jsonschema:"Return versions after this cursor."`
}

type PublishSnapshot struct {
	Event *protocol.PublishEvent `json:"event,omitempty"`
	Data  string                 `json:"data" jsonschema:"Base64-encoded artifact bytes."`
}

func addPublish(server *mcp.Server, remote Backend, timeout time.Duration) {
	publish := func(ctx context.Context, req protocol.PublishRequest) (protocol.PublishResponse, error) {
		if err := req.Validate(); err != nil {
			return protocol.PublishResponse{}, invalid(err.Error())
		}
		return remote.Publish(ctx, req)
	}
	addTool(server, "swarm_publish_put", "Commit an authorized draft if its expected version matches. A conflict preserves the draft and reports the current version.", timeout, false, true,
		func(ctx context.Context, in PublishPutInput) (protocol.PublishResponse, error) {
			req := protocol.PublishRequest{Action: "put", Path: in.Path, Expected: in.Expected, ID: in.RequestID, Run: in.RunID}
			if err := req.Validate(); err != nil {
				return protocol.PublishResponse{}, invalid(err.Error())
			}
			if err := checkPath(in.Draft); err != nil {
				return protocol.PublishResponse{}, err
			}
			data, err := remote.ReadFile(ctx, in.Draft, protocol.MaxPublishBytes)
			if err != nil {
				return protocol.PublishResponse{}, err
			}
			req.Data = data
			return remote.Publish(ctx, req)
		})
	addTool(server, "swarm_publish_get", "Read a managed artifact, with its version and base64-encoded bytes.", timeout, true, false,
		func(ctx context.Context, in PublishGetInput) (PublishSnapshot, error) {
			result, err := publish(ctx, protocol.PublishRequest{Action: "get", Path: in.Path, Version: in.Version})
			return PublishSnapshot{Event: result.Event, Data: base64.StdEncoding.EncodeToString(result.Data)}, err
		})
	addTool(server, "swarm_publish_history", "Read up to 32 attributed versions of a managed artifact.", timeout, true, false,
		func(ctx context.Context, in PublishHistoryInput) (protocol.PublishResponse, error) {
			return publish(ctx, protocol.PublishRequest{Action: "history", Path: in.Path, After: in.After})
		})
}
