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

package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

// ObserveModelTurn observes a model call without gating dispatch or rewriting
// its result. Capture failures mark a gap in the optional observation.
func ObserveModelTurn(ctx context.Context, observer *Observer, attempt string, input ModelInput,
	sources []string, call func(context.Context, json.RawMessage) (ModelOutput, error)) (ModelOutput, error) {
	input.Schema = ModelSchema
	input.Body = bytes.Clone(input.Body)
	var revision string
	if observer != nil {
		revision = observer.Revision()
	}
	start := protocol.TraceEvent{ID: attempt + "-input", Kind: "model_request", Attempt: attempt}
	if revision != "" {
		data, err := json.Marshal(input)
		chat, invalid := input.chat()
		if err == nil && invalid == nil && len(data) <= protocol.MaxTracePayload {
			start.Name, start.Data, start.Sources = chat.Model, data, slices.Clone(sources)
		}
	}
	start.ContentGap = len(start.Data) == 0
	began := time.Now()
	output, callErr := call(ctx, input.Body)
	output.Schema, output.PolicyRevision = ModelSchema, input.PolicyRevision
	if observer != nil {
		end := protocol.TraceEvent{
			ID: attempt + "-output", Kind: "model_response", Attempt: attempt, Name: start.Name,
			DurationMS: time.Since(began).Milliseconds(), Status: "ok", ContentGap: true,
		}
		if callErr != nil {
			end.Status = "error"
		} else if !start.ContentGap {
			data, err := json.Marshal(output)
			if err == nil && len(data) <= protocol.MaxTracePayload && output.Validate() == nil {
				end.Data, end.Sources, end.ContentGap = data, start.Sources, false
			}
		}
		observer.Offer(revision, start, end)
	}
	return output, callErr
}
