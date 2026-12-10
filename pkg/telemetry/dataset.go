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

// Package telemetry records harness model calls and prepares training examples
// from authorized Swarm-FS episodes.
package telemetry

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"

	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
)

const ModelSchema = "observed-chat-v1"

// ModelInput contains the JSON chat body actually sent by the harness. Capture
// the body only, with credentials supplied separately to the model transport.
type ModelInput struct {
	Schema            string          `json:"schema"`
	PolicyRevision    string          `json:"policy_revision"`
	Body              json.RawMessage `json:"body"`
	TokenizerRevision string          `json:"tokenizer_revision,omitempty"`
	PromptTokenIDs    []int           `json:"prompt_token_ids,omitempty"`
}

// ModelOutput contains the visible model action. Callers project the response
// onto Message; provider reasoning and transport headers are outside this API.
type ModelOutput struct {
	Schema             string      `json:"schema"`
	PolicyRevision     string      `json:"policy_revision"`
	Model              string      `json:"model"`
	RequestID          string      `json:"request_id,omitempty"`
	Message            ChatMessage `json:"message"`
	FinishReason       string      `json:"finish_reason"`
	CompletionTokenIDs []int       `json:"completion_token_ids,omitempty"`
	LogProbabilities   []float64   `json:"log_probabilities,omitempty"`
}

type ChatMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
}

type chatRequest struct {
	Model    string          `json:"model"`
	Messages []ChatMessage   `json:"messages"`
	Tools    json.RawMessage `json:"tools,omitempty"`
}

type Reward struct {
	Verifier       string   `json:"verifier"`
	Score          *float64 `json:"score"`
	ArtifactSHA256 string   `json:"artifact_sha256,omitempty"`
}

// TrainingExample is a conversational prompt/completion record. Train on the
// completion; the prompt may include prior assistant actions and tool results.
type TrainingExample struct {
	Prompt     []ChatMessage   `json:"prompt"`
	Completion []ChatMessage   `json:"completion"`
	Tools      json.RawMessage `json:"tools,omitempty"`
	Provenance Provenance      `json:"provenance"`
}

type Provenance struct {
	Project           string    `json:"project"`
	Owner             string    `json:"owner"`
	Run               string    `json:"run"`
	Task              string    `json:"task,omitempty"`
	Attempt           string    `json:"attempt"`
	PolicyRevision    string    `json:"policy_revision"`
	Model             string    `json:"model"`
	TokenizerRevision string    `json:"tokenizer_revision,omitempty"`
	PromptTokenIDs    []int     `json:"prompt_token_ids,omitempty"`
	CompletionTokens  []int     `json:"completion_token_ids,omitempty"`
	LogProbabilities  []float64 `json:"log_probabilities,omitempty"`
	Reward            Reward    `json:"reward"`
}

type observedTurn struct {
	input ModelInput
	chat  chatRequest
}

// Dataset validates the entire trace before producing any training rows. The
// harness asserts model provenance; the validator checks its consistency.
func Dataset(episode protocol.TraceResponse) ([]TrainingExample, error) {
	h := episode.Header
	if h == nil || h.State != "complete" || !h.Training || !h.CaptureContent ||
		!productionPolicy(h.BehaviorPolicy) || strings.TrimSpace(h.Harness) == "" {
		return nil, fmt.Errorf("a sealed, non-fixture training episode with a behavior policy is required")
	}
	pending := make(map[string]observedTurn)
	seen := make(map[string]bool)
	var rows []TrainingExample
	var reward Reward
	var goal bool
	for index, record := range episode.Records {
		event := record.Event
		if record.Sequence != index+1 || event.ContentGap || fixturePayload(event.Data) {
			return nil, fmt.Errorf("sequence %d has missing or fixture data", record.Sequence)
		}
		switch event.Kind {
		case "start", "goal":
			goal = goal || len(event.Data) > 0
		case "model_request":
			var input ModelInput
			if record.Origin != "harness" || !protocol.ValidTraceID(event.Attempt) || seen[event.Attempt] ||
				decodeObserved(event.Data, &input) != nil || input.PolicyRevision != h.BehaviorPolicy {
				return nil, fmt.Errorf("attempt %q has invalid model input provenance", event.Attempt)
			}
			chat, err := input.chat()
			if err != nil {
				return nil, fmt.Errorf("attempt %q: %w", event.Attempt, err)
			}
			seen[event.Attempt] = true
			pending[event.Attempt] = observedTurn{input: input, chat: chat}
		case "model_response":
			turn, ok := pending[event.Attempt]
			var output ModelOutput
			if !ok || record.Origin != "harness" || event.Status != "ok" ||
				decodeObserved(event.Data, &output) != nil || output.Validate() != nil ||
				output.PolicyRevision != h.BehaviorPolicy || output.Model != turn.chat.Model {
				return nil, fmt.Errorf("attempt %q has no matching valid model output", event.Attempt)
			}
			rows = append(rows, buildExample(h, event.Attempt, turn, output))
			delete(pending, event.Attempt)
		case "reward":
			reward = Reward{}
			if json.Unmarshal(event.Data, &reward) != nil || strings.TrimSpace(reward.Verifier) == "" ||
				reward.Score == nil || math.IsNaN(*reward.Score) || math.IsInf(*reward.Score, 0) {
				return nil, fmt.Errorf("reward %q requires a verifier and finite score", event.ID)
			}
		}
	}
	if !goal || len(rows) == 0 || len(pending) != 0 || reward.Score == nil ||
		episode.Records[len(episode.Records)-1].Event.Kind != "seal" {
		return nil, fmt.Errorf("episode needs a goal, completed observed model turns, a reward and a seal")
	}
	for i := range rows {
		rows[i].Provenance.Reward = reward
	}
	return rows, nil
}

func buildExample(h *protocol.TraceHeader, attempt string, turn observedTurn, output ModelOutput) TrainingExample {
	return TrainingExample{
		Prompt: turn.chat.Messages, Completion: []ChatMessage{output.Message}, Tools: turn.chat.Tools,
		Provenance: Provenance{
			Project: h.Project, Owner: h.Owner, Run: h.Run, Task: h.Task, Attempt: attempt,
			PolicyRevision: h.BehaviorPolicy, Model: output.Model,
			TokenizerRevision: turn.input.TokenizerRevision, PromptTokenIDs: turn.input.PromptTokenIDs,
			CompletionTokens: output.CompletionTokenIDs, LogProbabilities: output.LogProbabilities,
		},
	}
}

func productionPolicy(value string) bool {
	policy := strings.ToLower(strings.TrimSpace(value))
	return policy != "" && !strings.HasPrefix(policy, "synthetic") && !strings.HasPrefix(policy, "fixture")
}

func fixturePayload(data json.RawMessage) bool {
	var marker struct {
		Fixture   bool `json:"fixture"`
		Synthetic bool `json:"synthetic"`
	}
	return json.Unmarshal(data, &marker) == nil && (marker.Fixture || marker.Synthetic)
}

func decodeObserved[T ModelInput | ModelOutput](data json.RawMessage, dest *T) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("expected one model event")
	}
	return nil
}

func (input ModelInput) chat() (chatRequest, error) {
	var chat chatRequest
	if input.Schema != ModelSchema || !productionPolicy(input.PolicyRevision) || fixturePayload(input.Body) ||
		json.Unmarshal(input.Body, &chat) != nil || strings.TrimSpace(chat.Model) == "" ||
		len(chat.Messages) == 0 || !arrayOrEmpty(chat.Tools) ||
		!validTokens(input.PromptTokenIDs) || (len(input.PromptTokenIDs) > 0 && input.TokenizerRevision == "") {
		return chatRequest{}, fmt.Errorf("invalid observed chat request")
	}
	for _, message := range chat.Messages {
		if !message.valid() {
			return chatRequest{}, fmt.Errorf("invalid role or content in model request")
		}
	}
	return chat, nil
}

func (output ModelOutput) Validate() error {
	if output.Schema != ModelSchema || !productionPolicy(output.PolicyRevision) ||
		strings.TrimSpace(output.Model) == "" || strings.TrimSpace(output.FinishReason) == "" ||
		output.Message.Role != "assistant" || !output.Message.valid() || !validTokens(output.CompletionTokenIDs) ||
		(len(output.LogProbabilities) > 0 && len(output.LogProbabilities) != len(output.CompletionTokenIDs)) {
		return fmt.Errorf("invalid observed chat response")
	}
	for _, logp := range output.LogProbabilities {
		if math.IsNaN(logp) || math.IsInf(logp, 0) || logp > 0 {
			return fmt.Errorf("invalid behavior log probability")
		}
	}
	return nil
}

func validTokens(tokens []int) bool {
	for _, token := range tokens {
		if token < 0 {
			return false
		}
	}
	return true
}

func (m ChatMessage) valid() bool {
	switch m.Role {
	case "system", "developer", "user", "assistant", "tool":
	default:
		return false
	}
	content := bytes.TrimSpace(m.Content)
	if len(content) == 0 || bytes.Equal(content, []byte("null")) {
		calls := bytes.TrimSpace(m.ToolCalls)
		return m.Role == "assistant" && len(calls) > 2 && arrayOrEmpty(calls)
	}
	return (content[0] == '"' || content[0] == '[') && json.Valid(content) &&
		arrayOrEmpty(m.ToolCalls) && (m.Role != "tool" || m.ToolCallID != "")
}

func arrayOrEmpty(data json.RawMessage) bool {
	data = bytes.TrimSpace(data)
	return len(data) == 0 || bytes.Equal(data, []byte("null")) || (data[0] == '[' && json.Valid(data))
}
