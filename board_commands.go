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
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/MikeLuu99/swarm-fs/internal/board"
	"github.com/MikeLuu99/swarm-fs/internal/gateway"
	"github.com/MikeLuu99/swarm-fs/internal/mountclient"
)

func boardCommand(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, _ = fmt.Fprintln(os.Stdout, `Project-scoped message boards (same SSH login as filesystem mounts):
  swarm-fs board channels [--profile FILE] PROJECT
  swarm-fs board create-channel --channel NAME [--description TEXT] PROJECT
  swarm-fs board read [--channel general] [--after CURSOR] [--thread ID] [--limit 50] PROJECT
  swarm-fs board post [--channel general] [--reply-to ID] [--request-id ID] --body TEXT PROJECT
  swarm-fs board post [--channel general] [--request-id ID] --body-file FILE PROJECT

All subcommands accept --profile FILE. Responses are JSON. Put flags before
PROJECT. Reuse a request ID to safely retry an uncertain post. --body-file -
reads stdin. Board authors and project access come from SSH authentication.
The board uses separate local SQLite storage, not JuiceFS metadata.`)
		return nil
	}
	action := args[0]
	if action != "channels" && action != "create-channel" && action != "read" && action != "post" {
		return fmt.Errorf("unknown board command; run swarm-fs board help")
	}
	defaultProfile, err := mountclient.DefaultProfile()
	if err != nil {
		return err
	}
	f := flag.NewFlagSet("board "+action, flag.ContinueOnError)
	profile := f.String("profile", defaultProfile, "existing pinned SSH profile")
	request := board.Request{Action: action}
	f.StringVar(&request.Channel, "channel", "general", "project channel")
	var body, bodyFile string
	switch action {
	case "create-channel":
		f.StringVar(&request.Description, "description", "", "channel description")
	case "read":
		request.Action = "messages"
		f.Int64Var(&request.After, "after", 0, "resume after this message ID")
		f.Int64Var(&request.Thread, "thread", 0, "read a root message and its replies")
		f.IntVar(&request.Limit, "limit", 50, "maximum messages (1..100)")
	case "post":
		f.StringVar(&body, "body", "", "message body")
		f.StringVar(&bodyFile, "body-file", "", "body file, or - for stdin")
		f.StringVar(&request.RequestID, "request-id", "", "stable retry ID; generated if omitted")
		f.Int64Var(&request.ParentID, "reply-to", 0, "top-level message ID to reply to")
	}
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 1 {
		return fmt.Errorf("select one PROJECT after flags; run swarm-fs board help")
	}
	if action == "post" {
		if (body == "") == (bodyFile == "") {
			return fmt.Errorf("choose exactly one of --body or --body-file")
		}
		if bodyFile != "" {
			var input io.Reader = os.Stdin
			if bodyFile != "-" {
				file, err := os.Open(bodyFile)
				if err != nil {
					return err
				}
				defer func() { _ = file.Close() }()
				input = file
			}
			data, err := io.ReadAll(io.LimitReader(input, board.MaxBodyBytes+1))
			if err != nil {
				return err
			}
			body = string(data)
		}
		if len(body) > board.MaxBodyBytes {
			return fmt.Errorf("message exceeds 16384 bytes")
		}
		request.Body = body
		if request.RequestID == "" {
			request.RequestID = rand.Text()
		}
		fmt.Fprintln(os.Stderr, "request ID:", request.RequestID)
	}
	p, err := mountclient.Load(*profile)
	if err != nil {
		return fmt.Errorf("load SSH profile (login first): %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	response, err := mountclient.Board(ctx, p, f.Arg(0), request, os.Stderr)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(response)
}

// boardWorker is a controller-only Docker exec entry point. SSH clients can
// invoke only the bounded "board" RPC, which never reaches this command.
func boardWorker(ctx context.Context, args []string) error {
	f := flag.NewFlagSet("board-worker", flag.ContinueOnError)
	config := f.String("config", "/run/anton-fs/gateway.json", "trusted gateway configuration")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected board worker arguments")
	}
	cfg, err := gateway.ReadConfig(*config)
	if err != nil {
		return fmt.Errorf("cannot read board policy")
	}
	if cfg.Board == nil {
		return fmt.Errorf("board not enabled; start or upgrade the local worker")
	}
	var input board.AdminRequest
	if err := board.Decode(os.Stdin, &input); err != nil {
		return err
	}
	if _, ok := cfg.Projects[input.Project]; !ok {
		return fmt.Errorf("project not found")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	store, err := board.Open(ctx, *cfg.Board)
	if err != nil {
		return fmt.Errorf("local board storage unavailable")
	}
	defer func() { _ = store.Close() }()
	response, err := store.Handle(ctx, input.Project, board.Actor{Name: "local-admin", Kind: "admin"}, input.Request)
	if err != nil {
		response.Error = "Board request failed; check the fields and retry with the same request ID."
	}
	return json.NewEncoder(os.Stdout).Encode(response)
}
