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

// telemetry-chat demonstrates the model-call hook with a local Ollama chat call.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/MikeLuu99/swarm-fs/pkg/client"
	"github.com/MikeLuu99/swarm-fs/pkg/protocol"
	"github.com/MikeLuu99/swarm-fs/pkg/telemetry"
)

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	profile := flag.String("profile", "", "pinned Swarm-FS profile")
	project := flag.String("project", "", "Swarm-FS project")
	episode := flag.String("run", "", "active trace episode")
	attempt := flag.String("attempt", "", "stable model attempt ID")
	checkpoint := flag.String("policy", "", "exact model checkpoint revision")
	request := flag.String("request", "", "local JSON chat request body")
	endpoint := flag.String("endpoint", "http://127.0.0.1:11434/api/chat", "local Ollama chat endpoint")
	spool := flag.String("spool", "", "optional private trace spool directory")
	view := flag.String("capture-view", "", "view_revision from the trace start response")
	flag.Parse()
	parsed, err := url.Parse(*endpoint)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || !isLoopback(parsed.Hostname()) {
		return fmt.Errorf("use a loopback HTTP model endpoint")
	}
	if *profile == "" || *project == "" || *request == "" || *checkpoint == "" ||
		!protocol.ValidTraceID(*episode) || !protocol.ValidTraceID(*attempt) {
		return fmt.Errorf("provide --profile, --project, --run, --attempt, --policy and --request")
	}
	if *view != "" && !protocol.ValidTraceRevision(*view) {
		return fmt.Errorf("provide a valid --capture-view revision")
	}
	body, err := readInput(*request)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	remote, err := client.FromProfile(ctx, *profile, *project)
	if err != nil {
		return err
	}
	var queue *telemetry.Queue
	if *spool != "" {
		queue, err = telemetry.OpenQueue(*spool, remote.TraceScope())
		if err != nil {
			log.Printf("telemetry spool unavailable (%v). Background delivery will continue.", err)
		}
	}
	observer := telemetry.NewObserver(ctx, remote, queue, *episode, true, *view, log.Default())
	input := telemetry.ModelInput{PolicyRevision: *checkpoint, Body: body}
	output, err := telemetry.ObserveModelTurn(ctx, observer, *attempt, input, nil,
		func(ctx context.Context, body json.RawMessage) (telemetry.ModelOutput, error) {
			return chat(ctx, parsed.String(), body)
		})
	if output.Message.Role != "" {
		err = errors.Join(json.NewEncoder(os.Stdout).Encode(output), err)
	}
	// Keep the one-shot process alive briefly after printing its result.
	drain, stop := context.WithTimeout(ctx, 4*time.Second)
	defer stop()
	if flushErr := observer.Wait(drain); flushErr != nil {
		log.Printf("model telemetry remains pending: %v", flushErr)
	}
	return err
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

func readInput(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, protocol.MaxTracePayload+1))
	if err != nil {
		return nil, err
	}
	var wire struct{ Stream *bool }
	if len(body) > protocol.MaxTracePayload || json.Unmarshal(body, &wire) != nil || wire.Stream == nil || *wire.Stream {
		return nil, fmt.Errorf("provide one bounded JSON chat request with stream set to false")
	}
	return body, nil
}

func chat(ctx context.Context, endpoint string, body json.RawMessage) (telemetry.ModelOutput, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return telemetry.ModelOutput{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	httpClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	reply, err := httpClient.Do(req)
	if err != nil {
		return telemetry.ModelOutput{}, err
	}
	defer func() { _ = reply.Body.Close() }()
	if reply.StatusCode != http.StatusOK {
		return telemetry.ModelOutput{}, fmt.Errorf("model endpoint returned HTTP %d", reply.StatusCode)
	}
	var visible struct {
		Model   string                `json:"model"`
		Message telemetry.ChatMessage `json:"message"`
		Reason  string                `json:"done_reason"`
		Done    bool                  `json:"done"`
	}
	data, err := io.ReadAll(io.LimitReader(reply.Body, (1<<20)+1))
	if err != nil {
		return telemetry.ModelOutput{}, err
	}
	if len(data) > 1<<20 || json.Unmarshal(data, &visible) != nil || !visible.Done {
		return telemetry.ModelOutput{}, fmt.Errorf("invalid or oversized model response")
	}
	return telemetry.ModelOutput{
		Model: visible.Model, Message: visible.Message, FinishReason: visible.Reason,
		RequestID: reply.Header.Get("X-Request-ID"),
	}, nil
}
